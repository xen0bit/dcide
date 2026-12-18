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

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/input"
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
}

// InputError is a job whose inputs could not be read: the caller's to fix,
// and not a fault of the model.
type InputError struct{ Err error }

func (e *InputError) Error() string { return e.Err.Error() }
func (e *InputError) Unwrap() error { return e.Err }

// ErrNothingToAsk is a job whose inputs are all empty.
var ErrNothingToAsk = errors.New("nothing to ask about: the input is empty")

// Prepare reads a job's inputs into the request the model takes. It is
// separate from Ask so a caller can refuse bad input before it loads a model.
func Prepare(j Job) (d1.Request, error) {
	if len(j.Questions) == 0 {
		return d1.Request{}, errors.New("no questions")
	}
	state, media, err := input.Load(j.Sources, j.Input)
	if err != nil {
		return d1.Request{}, &InputError{err}
	}
	if state == nil && len(media) == 0 {
		return d1.Request{}, &InputError{ErrNothingToAsk}
	}
	return d1.Request{
		State: state, Questions: j.Questions, Media: media,
		SetSize: j.Options.SetSize, Uncalibrated: j.Options.Uncalibrated,
		Answer: prompt.AnswerOptions{ScoreReadout: j.Options.ScoreReadout, AbstainBelow: j.Options.AbstainBelow, BoxAlways: j.Options.BoxAlways},
	}, nil
}

// Ask runs a prepared request.
func Ask(ctx context.Context, m Model, req d1.Request) (*Result, error) {
	resp, err := m.Ask(ctx, req)
	if err != nil {
		return nil, err
	}
	info := m.Info()
	r := &Result{Answers: resp.Answers, InputTokens: resp.InputTokens, Seconds: resp.Seconds, Device: info.Device, Fallback: info.Fallback, State: req.State}
	for _, q := range req.Questions {
		r.Names = append(r.Names, q.Name)
	}
	return r, nil
}

// Run is Prepare then Ask.
func Run(ctx context.Context, m Model, j Job) (*Result, error) {
	req, err := Prepare(j)
	if err != nil {
		return nil, err
	}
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
