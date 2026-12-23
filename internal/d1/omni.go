package d1

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"time"

	"github.com/xen0bit/dcide/internal/d1/ort"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/d1/tokenizer"
	"github.com/xen0bit/dcide/internal/d1/vision"
	"github.com/xen0bit/dcide/internal/progress"
)

// omni is d1-omni-600M's prompt, as its prompt.py writes it: each question
// one sequence,
//
//	<bos> <state> state <q> instructions <opt> <mask> option </opt> ... <decide>
//
// after a prefix of picture or sound embeddings, the delimiters from the
// tokenizer's reserved block. The model scores each <mask> and the answer is
// the softmax over a question's options, tempered by config.json's
// temperatures for text alone.
type omni struct {
	tok                                 *tokenizer.Tokenizer
	bos, state, q, opt, optEnd, decide  int64
	mask                                int64
	temps                               map[string]float64
	maxLength, imageLength, audioLength int
}

// omniConfig is the keys of d1-omni-600M's config.json this reads.
type omniConfig struct {
	MaxLength    int                `json:"max_length"`
	ImageLength  int                `json:"image_text_length"`
	AudioLength  int                `json:"audio_text_length"`
	BOS          *int64             `json:"bos_token_id"`
	Temperatures map[string]float64 `json:"temperatures"`
}

func newOmni(tok *tokenizer.Tokenizer, config []byte) (*omni, error) {
	c := omniConfig{MaxLength: omniMaxLength, ImageLength: 896, AudioLength: 15360}
	if len(config) > 0 {
		if err := json.Unmarshal(config, &c); err != nil {
			return nil, fmt.Errorf("config.json: %w", err)
		}
	}
	o := &omni{tok: tok, temps: c.Temperatures, maxLength: c.MaxLength, imageLength: c.ImageLength, audioLength: c.AudioLength}
	ids := map[string]*int64{
		"<|reserved_7|>": &o.state, "<|reserved_8|>": &o.q, "<|reserved_9|>": &o.opt,
		"<|reserved_10|>": &o.optEnd, "<|reserved_11|>": &o.decide, "<|mask|>": &o.mask,
	}
	for s, p := range ids {
		id, err := tokenID(tok, s)
		if err != nil {
			return nil, err
		}
		*p = id
	}
	if c.BOS != nil {
		o.bos = *c.BOS
	} else {
		id, err := tokenID(tok, "<|startoftext|>")
		if err != nil {
			return nil, err
		}
		o.bos = id
	}
	return o, nil
}

// omniSpecial is what prompt.py rewrites so caller text cannot forge a
// delimiter or a marker: <|name|> becomes <¦name¦>.
var omniSpecial = regexp.MustCompile(`<\|([A-Za-z0-9_]+)\|>`)

func (o *omni) enc(s string) []int64 {
	return encode64(o.tok, omniSpecial.ReplaceAllString(s, "<¦$1¦>"))
}

// Media kinds a question is read after.
const (
	omniText = iota
	omniPictures
	omniSound
)

// options are prompt.py's render_options: a noul as [false, true].
func (o *omni) options(q prompt.Question, media int) []string {
	switch q.Type {
	case prompt.Choice:
		out := make([]string, len(q.Options))
		for i, op := range q.Options {
			described := op.Desc != nil && *op.Desc != ""
			switch {
			case media == omniSound && described:
				out[i] = fmt.Sprintf("option_%03d: %s", i, *op.Desc)
			case media == omniSound:
				out[i] = fmt.Sprintf("option_%03d: %s", i, op.Name)
			case described:
				out[i] = op.Name + ": " + *op.Desc
			default:
				out[i] = op.Name
			}
		}
		return out
	case prompt.Score:
		out := make([]string, len(q.Levels))
		for i, l := range q.Levels {
			out[i] = fmt.Sprintf("level %d: %s", i, l)
		}
		return out
	}
	if media == omniSound {
		return []string{"false: no", "true: yes"}
	}
	no, yes := "no, the statement does not hold", "yes, the statement holds"
	if !q.HasNoul && media == omniPictures { // how picture questions were trained
		no, yes = "no", "yes"
	}
	if q.NoulNo != nil && *q.NoulNo != "" {
		no = *q.NoulNo
	}
	if q.NoulYes != nil && *q.NoulYes != "" {
		yes = *q.NoulYes
	}
	return []string{"false: " + no, "true: " + yes}
}

var omniTypes = map[string]int64{prompt.Choice: 0, prompt.Score: 1, prompt.Noul: 2}

// encode is prompt.py's encode: one question's ids and its markers'
// positions. The options get max(96, min(24k + 32, maxLen / 2)) tokens,
// shared evenly; the state is cut on the right to the room left.
func (o *omni) encode(state string, q prompt.Question, maxLen, media int) ([]int64, []int64, error) {
	ids, markers, _, err := o.encodeCut(state, q, maxLen, media)
	return ids, markers, err
}

// encodeCut is encode, saying how many of the state's tokens it left out.
func (o *omni) encodeCut(state string, q prompt.Question, maxLen, media int) (all, at []int64, cut int, err error) {
	opts := o.options(q, media)
	budget := max(96, min(len(opts)*24+32, maxLen/2))
	per := max(2, (budget-3*len(opts))/len(opts))
	question := append([]int64{o.q}, o.enc(q.Instructions)...)
	if len(question) > max(16, budget) {
		question = question[:max(16, budget)]
	}
	markers := make([]int64, 0, len(opts))
	for _, text := range opts {
		markers = append(markers, int64(len(question)+1))
		ids := o.enc(" " + text)
		if len(ids) > per {
			ids = ids[:per]
		}
		question = append(question, o.opt, o.mask)
		question = append(question, ids...)
		question = append(question, o.optEnd)
	}
	question = append(question, o.decide)
	room := max(0, maxLen-len(question)-2)
	stateIDs := o.enc(state)
	if len(stateIDs) > room {
		cut = len(stateIDs) - room
		stateIDs = stateIDs[:room]
	}
	ids := append([]int64{o.bos, o.state}, stateIDs...)
	ids = append(ids, question...)
	if len(ids) > maxLen {
		ids = ids[:maxLen]
	}
	shift := int64(2 + len(stateIDs))
	for i := range markers {
		markers[i] += shift
	}
	if markers[len(markers)-1] >= int64(maxLen) {
		return nil, nil, 0, fmt.Errorf("the options do not fit in the %d tokens d1-omni reads", maxLen)
	}
	return ids, markers, cut, nil
}

// temperature is a text question's, by its type and option count.
func (o *omni) temperature(q prompt.Question, n int) float64 {
	bucket := "11+"
	switch {
	case n <= 2:
		bucket = "2"
	case n <= 5:
		bucket = "3-5"
	case n <= 10:
		bucket = "6-10"
	}
	if t, ok := o.temps[q.Type+":"+bucket]; ok && t > 0 {
		return t
	}
	if t, ok := o.temps[q.Type]; ok && t > 0 {
		return t
	}
	return 1
}

// omniSamples is a clip as audio.py's waveform takes it: at most 30 s,
// padded with silence to half a second.
func omniSamples(s []float32) []float32 {
	const rate = 16000
	if len(s) > 30*rate {
		s = s[:30*rate]
	}
	if len(s) < rate/2 {
		s = append(append([]float32(nil), s...), make([]float32, rate/2-len(s))...)
	}
	return s
}

// askOmni answers a request on d1-omni: pictures or one sound, not both.
func (m *Model) askOmni(ctx context.Context, req Request, start time.Time) (*Response, error) {
	o := m.omni
	media := omniText
	var sound []float32
	var pics []*vision.Picture
	for _, md := range req.Media {
		switch {
		case md.Sound != nil:
			if sound != nil {
				return nil, fmt.Errorf("%w: %s hears one sound a request", ErrUnsupported, m.info.Model)
			}
			sound, media = omniSamples(md.Sound), omniSound
		case md.Picture != nil:
			pics = append(pics, md.Picture)
		}
	}
	if sound != nil && pics != nil {
		return nil, fmt.Errorf("%w: %s reads pictures or a sound in one request, not both", ErrUnsupported, m.info.Model)
	}
	if pics != nil {
		media = omniPictures
	}
	for _, q := range req.Questions {
		if q.Question.Multiple {
			return nil, fmt.Errorf("%w: %s answers one choice a question, not several (%s)", ErrUnsupported, m.info.Model, q.Name)
		}
	}
	var tiles []vision.Input
	for i, p := range pics {
		vm, err := vision.ImageLFM2(p, *m.lfm2, 0, "")
		if err != nil {
			return nil, fmt.Errorf("media %d: %w", i, err)
		}
		tiles = append(tiles, vm.Inputs...)
	}
	stateValue := req.State
	if media == omniSound && stateValue == nil {
		stateValue = map[string]any{} // how sound questions were trained
	}
	state, err := stateText(stateValue)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dec == nil {
		return nil, fmt.Errorf("the model is closed")
	}
	setStatus(Status{State: StateBusy, Device: m.info.Device})
	defer setStatus(Status{State: StateReady, Device: m.info.Device})

	var prefix []float32
	switch media {
	case omniPictures:
		f, err := m.features(ctx, tiles, "picture")
		if err != nil {
			return nil, err
		}
		prefix = f.F32
	case omniSound:
		progress.Stage(ctx, progress.Hearing)
		out, err := m.aud.Run(ctx, map[string]ort.Tensor{"input_values": ort.F32Tensor(sound, 1, int64(len(sound)))}, []string{"audio_embeds"})
		if err != nil {
			return nil, fmt.Errorf("audio encoder: %w", err)
		}
		prefix = out["audio_embeds"].F32
	}
	const width = 1024
	if len(prefix)%width != 0 {
		return nil, fmt.Errorf("the media encoder returned %d values, not rows of %d", len(prefix), width)
	}
	p := len(prefix) / width
	maxLen := o.maxLength
	switch media {
	case omniPictures:
		maxLen = min(o.imageLength, o.maxLength-p)
	case omniSound:
		maxLen = min(o.audioLength, o.maxLength-p)
	}
	if maxLen < 64 {
		return nil, fmt.Errorf("the media take %d of the %d positions %s reads; send fewer pictures", p, o.maxLength, m.info.Model)
	}
	if limit := m.MaxTokens(); p+maxLen > limit {
		maxLen = limit - p
		if maxLen < 64 {
			return nil, fmt.Errorf("the media are %d tokens, past the %d DCIDE_MAX_TOKENS (--max-tokens) allows", p, limit)
		}
	}

	answers := map[string]any{}
	tokens := 0
	progress.Stage(ctx, progress.Thinking)
	for _, nq := range req.Questions {
		q := nq.Question
		ids, markers, cut, err := o.encodeCut(state, q, maxLen, media)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", nq.Name, err)
		}
		if cut > 0 && media == omniText {
			return nil, tooLongf("the state is %d tokens too long; with this question %s reads at most %d (trim the state)", cut, m.info.Model, maxLen)
		}
		tokens += p + len(ids)
		emb, err := m.embed.Run(ctx, map[string]ort.Tensor{"input_ids": ort.I64Tensor(ids, 1, int64(len(ids)))}, []string{"inputs_embeds"})
		if err != nil {
			return nil, m.outOfMemory(fmt.Errorf("token embedding: %w", err), len(ids), "question")
		}
		embeds := append(append(make([]float32, 0, len(prefix)+len(ids)*width), prefix...), emb["inputs_embeds"].F32...)
		n := int64(p + len(ids))
		ones := make([]int64, n)
		for i := range ones {
			ones[i] = 1
		}
		k := int64(len(markers))
		out, err := m.runDecoder(ctx, map[string]ort.Tensor{
			"inputs_embeds":  ort.F32Tensor(embeds, 1, n, width),
			"attention_mask": ort.I64Tensor(ones, 1, n),
			"prefix_len":     ort.I64Tensor([]int64{int64(p)}, 1),
			"marker_pos":     ort.I64Tensor(markers, 1, k),
			"marker_mask":    ort.I64Tensor(ones[:k], 1, k),
			"qtype":          ort.I64Tensor([]int64{omniTypes[q.Type]}, 1),
		}, []string{"logits"}, int(n), "forward pass")
		if err != nil {
			return nil, err
		}
		z := out["logits"].F32
		if len(z) < len(markers) {
			return nil, fmt.Errorf("%s returned %d logits for %d options", m.info.Model, len(z), len(markers))
		}
		z = z[:len(markers)]
		if media == omniText && !req.Uncalibrated {
			t := float32(o.temperature(q, len(markers)))
			scaled := make([]float32, len(z))
			for i, x := range z {
				scaled[i] = x / t
			}
			z = scaled
		}
		answers[nq.Name] = markerAnswer(q, softmax32(z), 1, req.Answer)
	}
	return &Response{Answers: answers, InputTokens: tokens, Seconds: time.Since(start).Seconds()}, nil
}
