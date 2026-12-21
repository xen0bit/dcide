package webui

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/jpeg"
	"math"
	"net/http"
	"time"

	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/audio"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/progress"
)

// transcribeRequest is POST /ui/api/transcribe: sounds and videos to write
// down, between start and end seconds.
type transcribeRequest struct {
	Inputs []Input `json:"inputs"`
	Start  float64 `json:"start,omitempty"`
	End    float64 `json:"end,omitempty"`
}

// transcribed is one file written down, as `dcide transcribe --json`
// prints it.
type transcribed struct {
	Input   string     `json:"input"`
	Text    string     `json:"text"`
	Words   []asr.Word `json:"words"`
	Seconds float64    `json:"seconds"`
	// Duration is the sound's, in seconds.
	Duration float64 `json:"duration"`
}

// transcribe is POST /ui/api/transcribe, answered as newline-delimited
// JSON: {"loading"} while the speech model loads, an {"item"} a file, then
// {"done"} or {"error"}.
func (h *Handler) transcribe(w http.ResponseWriter, r *http.Request) {
	if h.o.Model.Transcribe == nil {
		fail(w, http.StatusNotImplemented, "this server has no speech model")
		return
	}
	var req transcribeRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	if len(req.Inputs) == 0 {
		fail(w, http.StatusBadRequest, "add a sound or video file")
		return
	}
	if req.Start < 0 || req.End < 0 || req.End > 0 && req.End <= req.Start {
		fail(w, http.StatusBadRequest, "from %gs to %gs is not a stretch of time", req.Start, req.End)
		return
	}
	srcs, err := h.sources(req.Inputs)
	if err != nil {
		failInputs(w, err)
		return
	}
	// Every input is decoded before the model loads, so a bad one is
	// refused before a download.
	pcms := make([]audio.PCM, len(srcs))
	for i, src := range srcs {
		if src.Path == "" {
			fail(w, http.StatusBadRequest, "%s: a sound or video file, not text", src.Name)
			return
		}
		if pcms[i], err = audio.DecodeFile(src.Path, req.Start, req.End); err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, apiError{Error: fmt.Sprintf("%s: %v", src.Name, err), Input: true})
			return
		}
	}
	s := newStream(w)
	s.send(map[string]any{"loading": true})
	ctx, stop := s.meter(r.Context())
	defer stop()
	for i, src := range srcs {
		began := time.Now()
		progress.Count(ctx, "file", i, len(srcs), src.Name)
		progress.Stage(progress.Inside(ctx), progress.Transcribe)
		x, err := h.o.Model.Transcribe(progress.Inside(ctx), pcms[i])
		if err != nil {
			if r.Context().Err() == nil {
				s.send(map[string]any{"error": fmt.Sprintf("%s: %v", src.Name, err)})
			}
			return
		}
		words := x.Words
		if words == nil {
			words = []asr.Word{}
		}
		s.send(map[string]any{"item": transcribed{
			Input: src.Name, Text: x.Text, Words: words,
			Seconds:  math.Round(time.Since(began).Seconds()*1000) / 1000,
			Duration: pcms[i].Seconds(),
		}})
	}
	progress.Count(ctx, "file", len(srcs), len(srcs), "")
	stop()
	s.send(map[string]any{"done": len(srcs)})
}

// frameRequest is how a video is read, as an ask reads it.
type frameRequest struct {
	Media string `json:"media"`
	InputOptions
	// Pass is the pass whose frames are wanted.
	Pass int `json:"pass,omitempty"`
}

// planResponse is how a video is cut into passes.
type planResponse struct {
	input.Plan
	Passes int `json:"passes"`
}

func (h *Handler) frameOptions(w http.ResponseWriter, r *http.Request) (frameRequest, *media, input.Options, bool) {
	var req frameRequest
	if !h.readJSON(w, r, &req) {
		return req, nil, input.Options{}, false
	}
	m, ok := h.media.get(req.Media)
	if !ok {
		failInputs(w, errNoMedia{req.Media})
		return req, nil, input.Options{}, false
	}
	o, err := req.options()
	if err != nil {
		fail(w, http.StatusBadRequest, "%v", err)
		return req, nil, input.Options{}, false
	}
	o.Video = h.o.Model.VideoRules()
	return req, m, o, true
}

// framePlan is POST /ui/api/frames/plan: how an ask cuts a video into
// passes, and the frames' size.
func (h *Handler) framePlan(w http.ResponseWriter, r *http.Request) {
	_, m, o, ok := h.frameOptions(w, r)
	if !ok {
		return
	}
	p, err := input.PlanVideo(m.path, o)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, apiError{Error: err.Error(), Input: true})
		return
	}
	writeJSON(w, http.StatusOK, planResponse{Plan: p, Passes: p.Len()})
}

// frame is one frame as the model reads it.
type frame struct {
	Time float64 `json:"time"` // seconds into the clip
	W    int     `json:"w"`
	H    int     `json:"h"`
	Src  string  `json:"src"` // a JPEG data URL
}

// framePass is POST /ui/api/frames/pass: one pass's frames, as the model
// is given them.
func (h *Handler) framePass(w http.ResponseWriter, r *http.Request) {
	req, m, o, ok := h.frameOptions(w, r)
	if !ok {
		return
	}
	p, err := input.PlanVideo(m.path, o)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, apiError{Error: err.Error(), Input: true})
		return
	}
	if req.Pass < 0 || req.Pass >= p.Len() {
		fail(w, http.StatusBadRequest, "the video is read in %d passes, not %d", p.Len(), req.Pass+1)
		return
	}
	frames, from, err := input.SampleVideoBy(o.Video, m.path, p.Starts[req.Pass], p.Ends[req.Pass])
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, apiError{Error: err.Error(), Input: true})
		return
	}
	out := make([]frame, 0, len(frames))
	var buf bytes.Buffer
	for _, f := range frames {
		pic := f.Picture
		img := image.NewRGBA(image.Rect(0, 0, pic.W, pic.H))
		for i, o := 0, 0; i+2 < len(pic.Pix); i, o = i+3, o+4 {
			img.Pix[o], img.Pix[o+1], img.Pix[o+2], img.Pix[o+3] = pic.Pix[i], pic.Pix[i+1], pic.Pix[i+2], 255
		}
		buf.Reset()
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 82}); err != nil {
			fail(w, http.StatusInternalServerError, "%v", err)
			return
		}
		out = append(out, frame{Time: from + f.Time, W: pic.W, H: pic.H, Src: "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())})
	}
	writeJSON(w, http.StatusOK, map[string]any{"pass": req.Pass, "start": p.Starts[req.Pass], "end": p.Ends[req.Pass], "frames": out})
}
