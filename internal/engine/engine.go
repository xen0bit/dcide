// Package engine is dcide's one way of answering: inputs and questions in,
// ordered answers out. The command line runs it against a model it loaded
// itself, and the daemon runs it against the model it keeps loaded, so the
// two cannot drift apart.
package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/progress"
)

// Model is what is asked: a loaded d1.Model, or a fake.
type Model interface {
	Ask(ctx context.Context, req d1.Request) (*d1.Response, error)
	Info() d1.Info
	Close()
}

// Options are the per-request knobs of d1.Request.
type Options struct {
	SetSize      int      `json:"set_size,omitempty"`
	Uncalibrated bool     `json:"uncalibrated,omitempty"`
	ScoreReadout string   `json:"score_readout,omitempty"`
	AbstainBelow *float64 `json:"abstain_below,omitempty"`
	BoxAlways    bool     `json:"box_always,omitempty"` // see prompt.AnswerOptions
}

// Job is one request: its questions, its inputs and how to read them.
type Job struct {
	Questions []prompt.Named
	Sources   []input.Source
	Input     input.Options
	Options   Options
}

// Result is a job's answers, in its questions' order.
type Result struct {
	Names       []string
	Answers     map[string]any
	InputTokens int
	Seconds     float64
	Device      string
	Fallback    string
	// State is what the model read as text, when known (nil from a
	// daemon): a read's span indexes prompt.StateText(State).
	State any
	// Segments is how many passes read a video in segments (0: none was);
	// each answer then has its own .segments.
	Segments int
}

// InputError is a job whose inputs could not be read: the caller's to fix,
// and not a fault of the model.
type InputError struct{ Err error }

func (e *InputError) Error() string { return e.Err.Error() }
func (e *InputError) Unwrap() error { return e.Err }

// ErrNothingToAsk is a job whose inputs are all empty.
var ErrNothingToAsk = errors.New("nothing to ask about: the input is empty")

// Request is a job read into what the model takes: a d1.Request, and the
// video read in segments when there is one. Close it when done.
type Request struct {
	d1.Request
	Segments *input.Segments
	// shared is a request from a read cache, which closes it.
	shared bool
}

// Close lets go of what a segmented video holds open.
func (r Request) Close() {
	if !r.shared {
		r.Segments.Close()
	}
}

// Prepare reads a job's inputs into the request the model takes. It is
// separate from Ask so a caller can refuse bad input before it loads a model.
func Prepare(j Job) (Request, error) {
	if len(j.Questions) == 0 {
		return Request{}, errors.New("no questions")
	}
	l, err := input.LoadAll(j.Sources, j.Input)
	if err != nil {
		return Request{}, &InputError{err}
	}
	if l.State == nil && len(l.Media) == 0 {
		return Request{}, &InputError{ErrNothingToAsk}
	}
	return Request{Request: d1.Request{
		State: l.State, Questions: j.Questions, Media: l.Media,
		SetSize: j.Options.SetSize, Uncalibrated: j.Options.Uncalibrated,
		Answer: answerOptions(j.Options),
	}, Segments: l.Segments}, nil
}

func answerOptions(o Options) prompt.AnswerOptions {
	return prompt.AnswerOptions{ScoreReadout: o.ScoreReadout, AbstainBelow: o.AbstainBelow, BoxAlways: o.BoxAlways}
}

// Ask runs a prepared request: once a segment, when its video is read in
// segments, and the answers combined.
//
// It reports its progress (see package progress) as a loop: of one ask, or
// of a segment a pass.
func Ask(ctx context.Context, m Model, req Request) (*Result, error) {
	var resp *d1.Response
	var err error
	if req.Segments != nil {
		resp, err = askSegments(ctx, m, req.Request, req.Segments)
	} else {
		progress.Count(ctx, "ask", 0, 1, "")
		resp, err = m.Ask(progress.Inside(ctx), req.Request)
		if err == nil {
			progress.Count(ctx, "ask", 1, 1, "")
		}
	}
	if err != nil {
		return nil, err
	}
	info := m.Info()
	r := &Result{Answers: resp.Answers, InputTokens: resp.InputTokens, Seconds: resp.Seconds, Device: info.Device, Fallback: info.Fallback, State: req.State}
	if req.Segments != nil {
		r.Segments = req.Segments.Len()
	}
	for _, q := range req.Questions {
		r.Names = append(r.Names, q.Name)
	}
	if text, ok := req.State.(string); ok {
		addLines(r.Answers, text)
	}
	return r, nil
}

// addLines says which lines of a text each read's span is on, first and
// last, counted from 1: "lines" beside "span". JSON is laid out anew before
// it is read, so its lines are nobody's; its reads have a "path".
func addLines(answers map[string]any, text string) {
	var breaks []int // where each line ends, in characters as spans count
	for _, a := range answers {
		m, ok := a.(map[string]any)
		if !ok {
			continue
		}
		span, ok := m["span"].([]any)
		if !ok || len(span) != 2 {
			continue
		}
		from, okFrom := span[0].(int)
		to, okTo := span[1].(int)
		if !okFrom || !okTo {
			continue
		}
		if breaks == nil {
			breaks = []int{}
			i := 0
			for _, c := range text {
				if c == '\n' {
					breaks = append(breaks, i)
				}
				i++
			}
		}
		line := func(at int) int { return 1 + sort.SearchInts(breaks, at) }
		m["lines"] = []any{line(from), line(max(from, to-1))}
	}
}

// Run is Prepare then Ask.
func Run(ctx context.Context, m Model, j Job) (*Result, error) {
	progress.Stage(ctx, progress.Reading)
	req, err := PrepareCached(ctx, j)
	if err != nil {
		return nil, err
	}
	defer req.Close()
	return Ask(ctx, m, req)
}

// OrderedAnswers renders answers by name in the given order.
func OrderedAnswers(names []string, answers map[string]any) ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, n := range names {
		if i > 0 {
			b.WriteByte(',')
		}
		k, err := marshal(n)
		if err != nil {
			return nil, err
		}
		v, err := marshal(answers[n])
		if err != nil {
			return nil, fmt.Errorf("answer %q: %w", n, err)
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// MarshalAnswers is r's answers as an ordered JSON object.
func (r *Result) MarshalAnswers() ([]byte, error) { return OrderedAnswers(r.Names, r.Answers) }

func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}
