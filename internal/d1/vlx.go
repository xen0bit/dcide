package d1

import (
	"encoding/json"
	"fmt"

	"github.com/xen0bit/dcide/internal/d1/ort"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/d1/tokenizer"
	"github.com/xen0bit/dcide/internal/d1/vision"
)

// vlx is VLX-Decide: one question a pass, its options listed under
// single-token codes, after the request's pictures and videos. The graph
// (export_vlx_decide.py) reads the ids, their 3D rotary positions, the
// vision encoder's rows for the placeholders and each option's last token,
// and returns the code readout plus the pointer readout for each option.
type vlx struct {
	tok   *tokenizer.Tokenizer
	codes []string
}

// VLX-Decide's media (vlx_decide's core_runtime and Qwen3.5's config).
const (
	vlxImageMinPixels = 65536
	vlxImageMaxPixels = 1638400
	vlxVideoMaxTokens = 16384
	vlxImageToken     = "<|image_pad|>"
	vlxVideoToken     = "<|video_pad|>"
	vlxImageID        = 248056
	vlxVideoID        = 248057
	vlxHidden         = 2048
)

// vlxMedia is a request's pictures and videos as VLX-Decide reads them:
// the pictures, then the videos, in their order (vlx_decide's prompt
// lists them so); markup heads the user's turn, and inputs are the vision
// encoder's calls, one a picture or pair of video frames, in prompt order.
type vlxMedia struct {
	markup string
	inputs []vision.Input
}

// vlxPrepare reads a request's media as VLX-Decide does.
func vlxPrepare(media []Media) (vlxMedia, error) {
	var pics, vids []vision.Media
	videoTokens := 0
	for i, md := range media {
		var vm vision.Media
		var err error
		switch {
		case md.Picture != nil:
			vm, err = vision.ImageWithin(md.Picture, vlxImageMinPixels, vlxImageMaxPixels, vlxImageToken)
		case len(md.Frames) > 0 && md.Times != nil:
			vm, err = vision.VideoAt(md.Frames, md.Times, vlxVideoToken)
		case len(md.Frames) > 0:
			vm, err = vision.VLXVideo.Video(md.Frames, md.FPS, vlxVideoToken)
		default:
			err = fmt.Errorf("%w: VLX-Decide reads pictures and video, not sound", ErrUnsupported)
		}
		if err != nil {
			return vlxMedia{}, fmt.Errorf("media %d: %w", i, err)
		}
		if vm.Video {
			vids = append(vids, vm)
			videoTokens += vm.Tokens()
		} else {
			pics = append(pics, vm)
		}
	}
	if videoTokens > vlxVideoMaxTokens {
		return vlxMedia{}, fmt.Errorf("%w: the videos take %d input tokens, over the %d VLX-Decide spends on video in one request; send fewer or shorter videos", ErrUnsupported, videoTokens, vlxVideoMaxTokens)
	}
	var out vlxMedia
	for _, vm := range append(pics, vids...) {
		out.markup += vm.Markup
		out.inputs = append(out.inputs, vm.Inputs...)
	}
	return out, nil
}

// vlxPositions are Qwen3.5's 3D rotary positions (get_rope_index): a text
// token is one past the one before on every axis; a run of placeholders,
// one encoder call's features, all start where the text left off, rising
// by row on the second axis and by column on the third, and the text after
// it starts as far past as the larger of its rows and columns.
func vlxPositions(ids []int64, inputs []vision.Input) ([]int64, error) {
	n := len(ids)
	pos := make([]int64, 3*n)
	at, next := int64(0), 0
	for i := 0; i < n; {
		if ids[i] != vlxImageID && ids[i] != vlxVideoID {
			pos[i], pos[n+i], pos[2*n+i] = at, at, at
			at++
			i++
			continue
		}
		if next == len(inputs) {
			return nil, fmt.Errorf("the prompt has more picture placeholders than the media has pictures")
		}
		in := inputs[next]
		next++
		if i+in.Tokens() > n {
			return nil, fmt.Errorf("a picture's %d placeholders run past the prompt", in.Tokens())
		}
		for r := 0; r < in.GH; r++ {
			for c := 0; c < in.GW; c++ {
				k := i + r*in.GW + c
				if ids[k] != ids[i] {
					return nil, fmt.Errorf("a picture has fewer placeholders than its %d features", in.Tokens())
				}
				pos[k], pos[n+k], pos[2*n+k] = at, at+int64(r), at+int64(c)
			}
		}
		i += in.Tokens()
		at += int64(max(in.GH, in.GW))
	}
	if next != len(inputs) {
		return nil, fmt.Errorf("the prompt holds %d pictures' placeholders, and the media %d", next, len(inputs))
	}
	return pos, nil
}

func newVLX(tok *tokenizer.Tokenizer, decision []byte) (*vlx, error) {
	var d struct {
		Codes []string `json:"codes"`
	}
	if err := json.Unmarshal(decision, &d); err != nil {
		return nil, fmt.Errorf("decision_config.json: %w", err)
	}
	if len(d.Codes) < prompt.VLXMaxOptions {
		return nil, fmt.Errorf("decision_config.json lists %d answer codes, not %d", len(d.Codes), prompt.VLXMaxOptions)
	}
	return &vlx{tok: tok, codes: d.Codes}, nil
}

func (v *vlx) noulTrue() int { return 1 }

func (v *vlx) labels(q prompt.Question) []string {
	switch q.Type {
	case prompt.Choice:
		out := make([]string, len(q.Options))
		for i, o := range q.Options {
			out[i] = o.Name
		}
		return out
	case prompt.Score:
		return q.Levels
	}
	return []string{"false", "true"}
}

func (v *vlx) rows(state any, qs []prompt.Named) ([]markerRow, error) {
	return v.rowsWith(state, qs, vlxMedia{}, ort.F32Tensor([]float32{}, 0, vlxHidden))
}

// rowsWith is rows after media, whose encoded features are features.
func (v *vlx) rowsWith(state any, qs []prompt.Named, media vlxMedia, features ort.Tensor) ([]markerRow, error) {
	rows := make([]markerRow, 0, len(qs))
	for qi, nq := range qs {
		text, spans, err := prompt.VLXPrompt(state, nq.Question, v.codes, media.markup)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", nq.Name, err)
		}
		ids32, offsets := v.tok.EncodeOffsets(text)
		ids := make([]int64, len(ids32))
		for i, id := range ids32 {
			ids[i] = int64(id)
		}
		// An option's last token is the last one overlapping its text
		// (vlx_decide.data.Collator._option_index, pointer pool "last").
		last := make([]int64, len(spans))
		for j, s := range spans {
			last[j] = -1
			for t, o := range offsets {
				if o.End > o.Start && o.Start < s[1] && o.End > s[0] {
					last[j] = int64(t)
				}
			}
			if last[j] < 0 {
				return nil, fmt.Errorf("%s: option %d has no tokens", nq.Name, j+1)
			}
		}
		pos, err := vlxPositions(ids, media.inputs)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", nq.Name, err)
		}
		rows = append(rows, markerRow{
			ids: ids, markers: last,
			spans: []markerSpan{{question: qi, n: len(spans)}},
			extra: map[string]ort.Tensor{
				"input_ids":        ort.I64Tensor(ids, 1, int64(len(ids))),
				"position_ids":     ort.I64Tensor(pos, 3, 1, int64(len(ids))),
				"vision_features":  features,
				"option_positions": ort.I64Tensor(last, int64(len(last))),
			},
		})
	}
	return rows, nil
}

func (v *vlx) feeds(r markerRow) map[string]ort.Tensor { return r.extra }
