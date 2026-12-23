package d1

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xen0bit/dcide/internal/d1/ort"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/d1/vision"
	"github.com/xen0bit/dcide/internal/progress"
)

// Media is one picture, video or sound of a request.
type Media struct {
	// Sound is a clip an omni model hears itself: one channel at 16 kHz.
	Sound   []float32
	Picture *vision.Picture   // a picture
	Frames  []*vision.Picture // a video's frames, all one size
	FPS     float64           // the frames' rate
	// Times, when set, says Frames are already the sample the model reads,
	// resized by vision.VideoSize - as internal/d1/video decodes a file - each at
	// this many seconds into the clip; FPS is then unused.
	Times []float64
}

// Request is a state, its questions, and its media.
type Request struct {
	State     any // text, a JSON value, or nil with media alone
	Questions []prompt.Named
	Media     []Media
	// SetSize is how many questions are read together after the state: the
	// model's trained size (16) when 0. Larger is faster and costs some
	// accuracy on text.
	SetSize int
	Answer  prompt.AnswerOptions
	// Uncalibrated skips calibration.json: option scores without the
	// release's temperature, typed answers without its tables.
	Uncalibrated bool
}

// Response is a request's answers and what it cost.
type Response struct {
	Answers     map[string]any
	InputTokens int
	Seconds     float64
}

// MaxRowTokens bounds one packed row. The model reads 128k positions, the
// card says answers grow less reliable past 64k of state, and a CPU forward
// pass over that many takes minutes: past it the request is refused with
// what to change rather than left to run.
const MaxRowTokens = 65536

// ErrUnsupported is a request for something the model cannot read or
// answer: a picture for a model without a vision encoder, say.
var ErrUnsupported = errors.New("not supported by this model")

// ErrOutOfMemory is a forward pass ONNX Runtime could not allocate for.
var ErrOutOfMemory = errors.New("d1 ran out of memory")

// ErrTooLong is a request with more text than the model reads at once: the
// caller's to shorten, and no fault of the model.
var ErrTooLong = errors.New("too long for the model")

// tooLong is an ErrTooLong that says how long, in its own words.
type tooLong string

func (e tooLong) Error() string        { return string(e) }
func (e tooLong) Is(target error) bool { return target == ErrTooLong }

func tooLongf(format string, args ...any) error { return tooLong(fmt.Sprintf(format, args...)) }

// outOfMemory turns ONNX Runtime's arena failure into an error that says what
// to change; any other error comes back as it was. The raw message ("Non-zero
// status code ... BFCArena::AllocateRawInternal ... Failed to allocate memory
// for requested buffer of size 2361370624") names a kernel, not a cause.
func (m *Model) outOfMemory(err error, tokens int, what string) error {
	msg := err.Error()
	if !strings.Contains(msg, "Failed to allocate memory") && !strings.Contains(msg, "out of memory") {
		return err
	}
	return fmt.Errorf("%w on the %s for a %d-token %s (trim the state, ask fewer questions at once with SetSize, set DCIDE_MAX_TOKENS (--max-tokens) below %d to refuse such requests up front, or use device cpu): %w",
		ErrOutOfMemory, m.info.Device, tokens, what, tokens, err)
}

// Ask answers a request in one forward pass a row (a state and up to 16 of
// its questions), plus one vision encoder pass a picture and per two video
// frames.
func (m *Model) Ask(ctx context.Context, req Request) (*Response, error) {
	start := time.Now()
	if len(req.Questions) == 0 {
		return nil, fmt.Errorf("no questions")
	}
	if req.State == nil && len(req.Media) == 0 {
		return nil, fmt.Errorf("a request needs a state, media, or both")
	}
	images := 0
	for _, md := range req.Media {
		switch {
		case md.Picture != nil:
			images++
			fallthrough
		case len(md.Frames) > 0:
			if m.vis == nil {
				return nil, fmt.Errorf("%w: %s reads no pictures or video", ErrUnsupported, m.info.Model)
			}
			if md.Picture == nil && m.lfm2 != nil {
				return nil, fmt.Errorf("%w: %s reads pictures, not video", ErrUnsupported, m.info.Model)
			}
		case md.Sound != nil:
			if m.aud == nil {
				return nil, fmt.Errorf("%w: %s does not hear sound itself", ErrUnsupported, m.info.Model)
			}
		}
	}
	for _, q := range req.Questions {
		if !m.info.Answers(q.Question.Type) {
			return nil, fmt.Errorf("%w: %s does not answer %s questions (%s)", ErrUnsupported, m.info.Model, q.Question.Type, q.Name)
		}
	}
	if m.marker != nil {
		return m.askMarkers(ctx, req, start)
	}
	if m.omni != nil {
		return m.askOmni(ctx, req, start)
	}
	if prompt.NeedsOneImage(req.Questions) && images != 1 {
		return nil, fmt.Errorf("a box or boxes question reads exactly one picture in Media; this request has %d", images)
	}
	cfg := m.builder.Config()

	// Media first: their markup heads every row, their features fill its
	// placeholders, pictures, videos and sounds each in their order. Sound is
	// heard here, before the forward pass's lock: the audio encoder is its own
	// session.
	var markup string
	var imageInputs, videoInputs []vision.Input
	var sounds []float32
	nSound := 0
	for i, md := range req.Media {
		if md.Sound != nil {
			m.mu.Lock()
			closed := m.aud == nil
			var f []float32
			var mk string
			var err error
			if !closed {
				progress.Stage(ctx, progress.Hearing)
				f, mk, err = m.hear(ctx, md.Sound)
			}
			m.mu.Unlock()
			if closed {
				return nil, fmt.Errorf("the model is closed")
			}
			if err != nil {
				return nil, fmt.Errorf("media %d: %w", i, err)
			}
			markup += mk
			sounds = append(sounds, f...)
			nSound += len(f) / hiddenSize
			continue
		}
		var vm vision.Media
		var err error
		switch {
		case md.Picture != nil && m.lfm2 != nil:
			vm, err = vision.ImageLFM2(md.Picture, *m.lfm2, cfg.VisionMax, cfg.ImageToken)
		case md.Picture != nil:
			vm, err = vision.Image(md.Picture, cfg.VisionMax, cfg.ImageToken)
		case len(md.Frames) > 0 && md.Times != nil:
			vm, err = vision.VideoAt(md.Frames, md.Times, cfg.VideoToken)
		case len(md.Frames) > 0:
			vm, err = vision.Video(md.Frames, md.FPS, cfg.VideoToken)
		default:
			err = fmt.Errorf("empty media item")
		}
		if err != nil {
			return nil, fmt.Errorf("media %d: %w", i, err)
		}
		markup += vm.Markup
		if vm.Video {
			videoInputs = append(videoInputs, vm.Inputs...)
		} else {
			imageInputs = append(imageInputs, vm.Inputs...)
		}
	}
	rows, err := m.builder.Rows(req.State, req.Questions, markup, req.SetSize)
	if err != nil {
		return nil, err
	}
	limit := m.MaxTokens()
	for _, r := range rows {
		if len(r.IDs) > limit {
			return nil, tooLongf("the state and its questions are %d tokens; d1 reads at most %d in one pass (trim the state, ask fewer questions at once with SetSize, or raise DCIDE_MAX_TOKENS (--max-tokens) up to %d)", len(r.IDs), limit, MaxRowTokens)
		}
	}

	if !m.mu.TryLock() {
		progress.Stage(ctx, progress.Queued)
		m.mu.Lock()
	}
	defer m.mu.Unlock()
	if m.dec == nil {
		return nil, fmt.Errorf("the model is closed")
	}
	setStatus(Status{State: StateBusy, Device: m.info.Device})
	defer setStatus(Status{State: StateReady, Device: m.info.Device})

	imageFeatures, err := m.features(ctx, imageInputs, "picture")
	if err != nil {
		return nil, err
	}
	videoFeatures, err := m.features(ctx, videoInputs, "frame pair")
	if err != nil {
		return nil, err
	}
	if sounds == nil {
		sounds = []float32{}
	}
	soundFeatures := ort.F32Tensor(sounds, int64(nSound), hiddenSize)
	outs := make([]prompt.RowOutput, len(rows))
	progress.Stage(ctx, progress.Thinking)
	for i, row := range rows {
		if len(rows) > 1 {
			progress.Count(ctx, "pass", i, len(rows), "")
		}
		outs[i], err = m.forward(ctx, row, imageFeatures, videoFeatures, soundFeatures)
		if err != nil {
			return nil, err
		}
	}
	cal := m.cal
	if req.Uncalibrated {
		cal = nil
	}
	answers, err := m.builder.Answers(req.State, req.Questions, rows, outs, cal, req.Answer)
	if err != nil {
		return nil, err
	}
	return &Response{Answers: answers, InputTokens: prompt.Tokens(rows), Seconds: time.Since(start).Seconds()}, nil
}

// features runs the vision encoder over each input, concatenating rows.
// features encodes inputs, reporting progress a unit (an input) at a time.
func (m *Model) features(ctx context.Context, inputs []vision.Input, unit string) (ort.Tensor, error) {
	if len(inputs) > 0 {
		progress.Stage(ctx, progress.Seeing)
	}
	var all []float32
	n, width := 0, int64(hiddenSize)
	mf, qwen := m.marker.(mediaFamily)
	if qwen {
		width = int64(mf.rules().hidden)
	}
	for i, in := range inputs {
		if len(inputs) > 1 {
			progress.Count(ctx, unit, i, len(inputs), "")
		}
		var feeds map[string]ort.Tensor
		switch {
		case qwen: // Qwen3.5's encoder: one picture or pair of frames a call
			feeds = map[string]ort.Tensor{
				"pixel_values":   ort.F32Tensor(in.Pixels, int64(in.Tokens()*4), vision.PatchDim),
				"image_grid_thw": ort.I64Tensor([]int64{1, int64(in.GH * 2), int64(in.GW * 2)}, 1, 3),
			}
		case in.PatchRows == 0:
			feeds = map[string]ort.Tensor{
				"pixel_values": ort.F32Tensor(in.Pixels, int64(in.GH), int64(in.GW), 2, 2, vision.PatchDim),
			}
		default: // SigLIP2: one tile, unpadded
			n := int64(in.PatchRows * in.PatchCols)
			mask := make([]int64, n)
			for i := range mask {
				mask[i] = 1
			}
			feeds = map[string]ort.Tensor{
				"pixel_values":         ort.F32Tensor(in.Pixels, 1, n, int64(len(in.Pixels))/n),
				"pixel_attention_mask": ort.I64Tensor(mask, 1, n),
				"spatial_shapes":       ort.I64Tensor([]int64{int64(in.PatchRows), int64(in.PatchCols)}, 1, 2),
			}
		}
		out, err := m.vis.Run(ctx, feeds, []string{"image_features"})
		if err != nil {
			return ort.Tensor{}, m.outOfMemory(fmt.Errorf("vision encoder: %w", err), in.Tokens(), "image")
		}
		f := out["image_features"]
		if len(f.Shape) != 2 || f.Shape[0] != int64(in.Tokens()) {
			return ort.Tensor{}, fmt.Errorf("vision encoder returned %v for %d tokens", f.Shape, in.Tokens())
		}
		width = f.Shape[1]
		all = append(all, f.F32...)
		n += int(f.Shape[0])
	}
	if all == nil {
		all = []float32{}
	}
	return ort.F32Tensor(all, int64(n), width), nil
}

const hiddenSize = 2048

// forward runs the decoder over one row.
func (m *Model) forward(ctx context.Context, row prompt.Row, images, videos, sounds ort.Tensor) (prompt.RowOutput, error) {
	t := int64(len(row.IDs))
	ids := make([]int64, t)
	mask := make([]int64, t)
	pos := make([]int64, t)
	for i, id := range row.IDs {
		ids[i], mask[i], pos[i] = int64(id), 1, int64(i)
	}
	slots := row.SlotPositions()
	outputs := []string{"logits"}
	if row.NeedsHidden() {
		outputs = append(outputs, "hidden_states")
	}
	inputs := map[string]ort.Tensor{
		"input_ids":      ort.I64Tensor(ids, 1, t),
		"attention_mask": ort.I64Tensor(mask, 1, t),
		"position_ids":   ort.I64Tensor(pos, 1, t),
		"question_ids":   ort.I64Tensor(row.QuestionIDs, 1, t),
		"slot_positions": ort.I64Tensor(slots, int64(len(slots))),
		"image_features": images,
		"video_features": videos,
	}
	if m.audioInput {
		inputs["audio_features"] = sounds
	}
	for name := range inputs { // a graph that does without one (d1-3B's: positions, video) is not given it
		if !m.dec.HasInput(name) {
			delete(inputs, name)
		}
	}
	out, err := m.dec.Run(ctx, inputs, outputs)
	if err != nil {
		return prompt.RowOutput{}, m.outOfMemory(fmt.Errorf("decoder: %w", err), len(row.IDs), "row")
	}
	logits := out["logits"]
	if len(logits.Shape) != 2 || logits.Shape[0] != int64(len(slots)) {
		return prompt.RowOutput{}, fmt.Errorf("decoder returned logits %v for %d slots", logits.Shape, len(slots))
	}
	v := int(logits.Shape[1])
	ro := prompt.RowOutput{Logits: make([][]float32, len(slots))}
	for i := range ro.Logits {
		ro.Logits[i] = logits.F32[i*v : (i+1)*v]
	}
	if h, ok := out["hidden_states"]; ok {
		d := int(h.Shape[len(h.Shape)-1])
		ro.Hidden = make([][]float32, t)
		for i := range ro.Hidden {
			ro.Hidden[i] = h.F32[i*d : (i+1)*d]
		}
	}
	return ro, nil
}
