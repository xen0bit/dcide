package webui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/flow"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/session"
)

// checkQuestions is POST /ui/api/questions/check {"questions": OBJECT}:
// each question checked on its own, as the builder shows it beside the
// question, and the whole.
func (h *Handler) checkQuestions(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Questions json.RawMessage `json:"questions"`
	}
	if !h.readJSON(w, r, &req) {
		return
	}
	out := map[string]any{"errors": map[string]string{}}
	v, err := prompt.DecodeOrdered(req.Questions)
	if err != nil {
		out["error"] = "the questions are not JSON: " + err.Error()
		writeJSON(w, http.StatusOK, out)
		return
	}
	o, ok := v.(prompt.Object)
	if !ok {
		out["error"] = "the questions are a JSON object, name to question"
		writeJSON(w, http.StatusOK, out)
		return
	}
	errs := out["errors"].(map[string]string)
	for _, m := range o {
		if _, err := prompt.ParseQuestion(m.Value); err != nil {
			errs[m.Key] = err.Error()
		}
	}
	if len(o) == 0 {
		out["error"] = "add a question"
	} else if _, err := session.ParseSchema(req.Questions); err != nil {
		out["error"] = err.Error()
	}
	writeJSON(w, http.StatusOK, out)
}

// InputOptions are how videos and sounds are read, as the Ask tab's
// inputs set them.
type InputOptions struct {
	Start   float64 `json:"start,omitempty"`
	End     float64 `json:"end,omitempty"`
	NoAudio bool    `json:"no_audio,omitempty"`
	// Segment is "" (auto), "whole", or seconds a pass.
	Segment      string `json:"segment,omitempty"`
	MinFrameSide int    `json:"min_frame_side,omitempty"`
}

func (o InputOptions) options() (input.Options, error) {
	seg, err := input.ParseSegment(o.Segment)
	if err != nil {
		return input.Options{}, err
	}
	if o.MinFrameSide < 0 {
		return input.Options{}, fmt.Errorf("the smallest frame side is a positive number of pixels, not %d", o.MinFrameSide)
	}
	if o.Start < 0 || o.End < 0 || o.End > 0 && o.End <= o.Start {
		return input.Options{}, fmt.Errorf("from %gs to %gs is not a stretch of time", o.Start, o.End)
	}
	return input.Options{Start: o.Start, End: o.End, NoAudio: o.NoAudio, Segment: seg, MinFrameSide: o.MinFrameSide}, nil
}

// askRequest is POST /ui/api/ask.
type askRequest struct {
	Questions json.RawMessage `json:"questions"`
	Inputs    []Input         `json:"inputs"`
	InputOptions
	Options engine.Options `json:"options,omitzero"`
	// Stream asks for the answer as newline-delimited JSON: progress
	// lines ({"progress": progress.Snapshot}) as the work moves on, then
	// {"result": askResponse} or {"error", "input", "status"}.
	Stream bool `json:"stream,omitempty"`
}

// job is the request as a job, and its questions as written.
func (h *Handler) job(questions json.RawMessage, ins []Input, io InputOptions, opts engine.Options) (engine.Job, []byte, error) {
	var job engine.Job
	sc, err := session.ParseSchema(questions)
	if err != nil {
		return job, nil, err
	}
	if len(sc.Named) == 0 {
		return job, nil, errors.New("no questions")
	}
	schema, err := session.SchemaJSON(sc.Object)
	if err != nil {
		return job, nil, err
	}
	if job.Input, err = io.options(); err != nil {
		return job, nil, err
	}
	if job.Sources, err = h.sources(ins); err != nil {
		return job, nil, err
	}
	job.Questions, job.Options = sc.Named, opts
	return job, schema, nil
}

// askResponse is an answer as the page draws it.
type askResponse struct {
	Names       []string        `json:"names"`
	Answers     json.RawMessage `json:"answers"`
	InputTokens int             `json:"input_tokens"`
	Seconds     float64         `json:"seconds"`
	Device      string          `json:"device"`
	Fallback    string          `json:"fallback,omitempty"`
	Segments    int             `json:"segments,omitempty"`
	// Lines are the answers as `dcide -a` prints them, a line each.
	Lines []string `json:"lines"`
	// StateText is what the model read as text, which a read's span
	// indexes; "" when it is not known.
	StateText string `json:"state_text,omitempty"`
	// Run is the ask as the history keeps it.
	Run *flow.Run `json:"run,omitempty"`
}

// ask is POST /ui/api/ask: questions about inputs, answered whole.
func (h *Handler) ask(w http.ResponseWriter, r *http.Request) {
	var req askRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	job, schema, err := h.job(req.Questions, req.Inputs, req.InputOptions, req.Options)
	if err != nil {
		failInputs(w, err)
		return
	}
	if len(job.Sources) == 0 {
		fail(w, http.StatusBadRequest, "nothing to ask about: add files or type text")
		return
	}
	began := time.Now()
	ctx := r.Context()
	var s *stream
	reply := func(out *askResponse, err error) {
		switch {
		case s == nil && err != nil:
			failErr(w, err)
		case s == nil:
			writeJSON(w, http.StatusOK, out)
		case err != nil:
			code, e := errorOf(err)
			s.send(map[string]any{"error": e.Error, "input": e.Input, "status": code})
		default:
			s.send(map[string]any{"result": out})
		}
	}
	if req.Stream {
		s = newStream(w)
		var stop func()
		ctx, stop = s.meter(ctx)
		defer stop()
	}
	res, err := h.o.Model.Ask(ctx, job)
	if err != nil {
		if r.Context().Err() != nil {
			return // the page went away, or cancelled
		}
		reply(nil, err)
		return
	}
	out, err := h.answer(res, job.Sources)
	if err != nil {
		reply(nil, err)
		return
	}
	out.Run = flow.AskRun(askName(res.Names), res, schema, recordInputs(req.Inputs, h), h.o.Model.Model(), began)
	reply(out, nil)
}

// answer is a result as the page draws it.
func (h *Handler) answer(res *engine.Result, sources []input.Source) (*askResponse, error) {
	answers, err := res.MarshalAnswers()
	if err != nil {
		return nil, err
	}
	out := &askResponse{
		Names: res.Names, Answers: json.RawMessage(bytes.TrimSpace(answers)), InputTokens: res.InputTokens,
		Seconds: res.Seconds, Device: res.Device, Fallback: res.Fallback, Segments: res.Segments,
	}
	for _, n := range res.Names {
		v, err := session.Scalar(res.Answers[n])
		if err != nil {
			v = "(" + err.Error() + ")"
		}
		out.Lines = append(out.Lines, v)
	}
	state := res.State
	if state == nil {
		state = singleText(sources)
	}
	if state != nil {
		out.StateText, _ = prompt.StateText(state)
	}
	return out, nil
}

// singleText is the one text input's text, which is what the model read
// when it is the only input.
func singleText(sources []input.Source) any {
	if len(sources) != 1 {
		return nil
	}
	s := sources[0]
	data := s.Data
	if s.Path != "" {
		if input.IsDocument(s.Path) {
			return nil
		}
		var err error
		if data, err = readSmall(s.Path); err != nil {
			return nil
		}
	}
	k, err := input.Sniff(data)
	if err != nil || k != input.Text {
		return nil
	}
	return strings.TrimRight(string(data), "\n")
}

// askName names an ask by its questions, as the window does.
func askName(names []string) string {
	s := strings.Join(names, ", ")
	if r := []rune(s); len(r) > 60 {
		s = string(r[:59]) + "…"
	}
	return s
}

// recordInputs are the inputs as a run records them: a file by its name,
// text whole.
func recordInputs(ins []Input, h *Handler) []flow.Input {
	out := make([]flow.Input, 0, len(ins))
	for _, in := range ins {
		fi := flow.Input{Name: in.Name, Kind: in.Kind, Item: in.Item}
		if fi.Kind == "auto" {
			fi.Kind = ""
		}
		if in.Media != "" {
			name := in.Name
			if m, ok := h.media.get(in.Media); ok {
				name = m.Name
			}
			fi.Name, fi.Path = "", name
			if in.Name != "" && in.Name != name {
				fi.Name = in.Name
			}
		} else {
			fi.Text = in.Text
			if fi.Name == "" {
				fi.Name = "text"
			}
		}
		out = append(out, fi)
	}
	return out
}

// commandRequest is POST /ui/api/command: the Ask tab's form, to copy as
// a dcide command line and as curl commands.
type commandRequest struct {
	Questions json.RawMessage `json:"questions"`
	Inputs    []Input         `json:"inputs"`
	Each      bool            `json:"each,omitempty"`
	InputOptions
	Options engine.Options `json:"options,omitzero"`
	// URL is where the page is served, which the curl commands post to.
	URL string `json:"url"`
}

// command is POST /ui/api/command.
func (h *Handler) command(w http.ResponseWriter, r *http.Request) {
	var req commandRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	sc, err := session.ParseSchema(req.Questions)
	if err != nil {
		fail(w, http.StatusBadRequest, "%v", err)
		return
	}
	schema, err := prompt.PythonJSON(sc.Object, -1)
	if err != nil {
		fail(w, http.StatusBadRequest, "%v", err)
		return
	}
	q := session.ShellQuote
	args := []string{"dcide"}
	if req.Each {
		args = append(args, "--each", "files")
	}
	var texts []Input
	var files []session.CurlFile
	for _, in := range req.Inputs {
		if in.Media == "" {
			texts = append(texts, in)
			continue
		}
		name := in.Name
		kind := input.Kind(in.Kind)
		if m, ok := h.media.get(in.Media); ok {
			name = m.Name
			if kind == "" || kind == input.Auto {
				kind = m.Kind
			}
		}
		args = append(args, "-f", q(name))
		switch kind {
		case input.Image, input.Video, input.Audio:
			files = append(files, session.CurlFile{Path: name, Kind: kind})
		default:
			texts = append(texts, in)
		}
	}
	for _, t := range texts {
		if t.Media != "" {
			continue
		}
		args = append(args, "--state", q(t.Text))
		if t.Kind != "" && t.Kind != "auto" {
			args = append(args, "-t", t.Kind)
		}
	}
	if req.Start != 0 {
		args = append(args, "--start", strconv.FormatFloat(req.Start, 'g', -1, 64))
	}
	if req.End != 0 {
		args = append(args, "--end", strconv.FormatFloat(req.End, 'g', -1, 64))
	}
	if req.NoAudio {
		args = append(args, "--no-audio")
	}
	if req.Segment != "" {
		args = append(args, "--segment", q(req.Segment))
	}
	if req.MinFrameSide > 0 {
		args = append(args, "--min-frame-side", strconv.Itoa(req.MinFrameSide))
	}
	args = append(args, "-s", q(schema))
	o := req.Options
	if o.SetSize > 0 {
		args = append(args, "--set-size", strconv.Itoa(o.SetSize))
	}
	if o.Uncalibrated {
		args = append(args, "--uncalibrated")
	}
	if o.ScoreReadout != "" {
		args = append(args, "--score-readout", o.ScoreReadout)
	}
	if o.AbstainBelow != nil {
		args = append(args, "--abstain-below", strconv.FormatFloat(*o.AbstainBelow, 'g', -1, 64))
	}
	model := h.o.Model.Model()
	args = append(args, "--model", model)

	// The curl commands: one, or one a file when each is asked about on
	// its own.
	var notes []string
	if req.Start != 0 || req.End != 0 {
		notes = append(notes, "the HTTP API reads whole videos and sounds: the start and end are left out")
	}
	if req.NoAudio {
		notes = append(notes, `the HTTP API reads videos' sound tracks: "frames only" is left out`)
	}
	if req.Segment != "" {
		notes = append(notes, "the HTTP API reads long videos in auto segments: how this one is read is left out")
	}
	if req.MinFrameSide > 0 {
		notes = append(notes, "the HTTP API keeps frames at the daemon's smallest size: the setting is left out")
	}
	if o.Uncalibrated {
		notes = append(notes, "the HTTP API answers calibrated: uncalibrated is left out")
	}
	readout := o.ScoreReadout
	if readout == "" {
		readout = prompt.ScoreMedian
	}
	tail := prompt.Object{{Key: "score_readout", Value: readout}}
	if o.AbstainBelow != nil {
		tail = append(tail, prompt.Member{Key: "abstain_below", Value: *o.AbstainBelow})
	}
	if o.SetSize > 0 {
		tail = append(tail, prompt.Member{Key: "set_size", Value: o.SetSize})
	}
	url := strings.TrimSuffix(req.URL, "/") + "/v1/systemone"
	if req.URL == "" {
		url = "http://127.0.0.1:8080/v1/systemone"
	}
	sets := [][]session.CurlFile{files}
	if req.Each && len(files) > 0 {
		sets = nil
		for _, f := range files {
			sets = append(sets, []session.CurlFile{f})
		}
	}
	var state any
	var stateSources []input.Source
	for _, t := range texts {
		src, err := h.source(t, 0)
		if err != nil {
			failInputs(w, err)
			return
		}
		stateSources = append(stateSources, src)
	}
	if len(stateSources) > 0 {
		if state, _, err = input.Load(stateSources, input.Options{}); err != nil {
			fail(w, http.StatusBadRequest, "%v", err)
			return
		}
	}
	var curls []string
	for _, fs := range sets {
		body := prompt.Object{{Key: "model", Value: model}}
		if state != nil {
			body = append(body, prompt.Member{Key: "state", Value: state})
		}
		body = append(body, prompt.Member{Key: "questions", Value: sc.Object})
		body = append(body, tail...)
		cmd, err := session.CurlCommand(url, h.o.Auth, body, fs)
		if err != nil {
			fail(w, http.StatusBadRequest, "%v", err)
			return
		}
		curls = append(curls, cmd)
	}
	writeJSON(w, http.StatusOK, map[string]any{"command": strings.Join(args, " "), "curl": curls, "notes": notes})
}
