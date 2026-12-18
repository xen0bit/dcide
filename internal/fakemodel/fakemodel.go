// Package fakemodel is a stand-in for d1-2B that answers instantly and
// predictably, for testing everything around the model: the daemon, batches,
// the command line. It is linked into a real binary only with the
// dcide_fakemodel build tag.
//
// Its yes-or-no answer is 0.9 when the state's text contains "yes" (any
// case) or the request has pictures or videos, else 0.1; every other type
// gets a fixed answer of its own shape.
package fakemodel

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/prompt"
)

// Model is a fake d1-2B.
type Model struct {
	// Delay is how long each Ask takes, or a function of the state.
	Delay   time.Duration
	DelayOf func(state any) time.Duration
	// Fail, when it returns an error for a state, makes Ask fail with it.
	Fail func(state any) error
	// Name and Modalities stand in for the model's: unset, those of the
	// model it was opened as (d1-2B's by default).
	Name       string
	Modalities []string

	mu          sync.Mutex
	inFlight    int
	maxInFlight int
	asks        int
	closed      bool
	canceled    int
	options     d1.Options
	lastState   any
	lastMedia   int
}

// Open is an Opener that returns a new fake.
func Open(_ context.Context, o d1.Options) (*Model, error) {
	return &Model{options: o}, nil
}

// Ask answers req.
func (m *Model) Ask(ctx context.Context, req d1.Request) (*d1.Response, error) {
	m.mu.Lock()
	m.inFlight++
	m.asks++
	m.lastState = req.State
	m.lastMedia = len(req.Media)
	m.maxInFlight = max(m.maxInFlight, m.inFlight)
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.inFlight--
		m.mu.Unlock()
	}()
	delay := m.Delay
	if m.DelayOf != nil {
		delay = m.DelayOf(req.State)
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			m.mu.Lock()
			m.canceled++
			m.mu.Unlock()
			return nil, ctx.Err()
		}
	}
	if m.Fail != nil {
		if err := m.Fail(req.State); err != nil {
			return nil, err
		}
	}
	yes := 0.1
	if s := fmt.Sprint(req.State); strings.Contains(strings.ToLower(s), "yes") || len(req.Media) > 0 {
		yes = 0.9
	}
	out := map[string]any{}
	for _, q := range req.Questions {
		out[q.Name] = answer(q.Question, yes, req.Answer)
	}
	return &d1.Response{Answers: out, InputTokens: 10 * len(req.Questions), Seconds: delay.Seconds()}, nil
}

// answer is a fixed answer in the shape d1's are: every option and level
// with its probability, and a box not found when the fake says no.
func answer(q prompt.Question, yes float64, opts prompt.AnswerOptions) map[string]any {
	switch q.Type {
	case prompt.Noul:
		return map[string]any{"type": prompt.Noul, "noul": yes}
	case prompt.Choice:
		if q.Multiple {
			return map[string]any{"type": prompt.Choice, "choices": []any{q.Options[0].Name}, "probabilities": map[string]any{q.Options[0].Name: 0.9}}
		}
		ps := map[string]any{}
		for i, o := range q.Options {
			ps[o.Name] = share(i, len(q.Options), 0.9)
		}
		return map[string]any{"type": prompt.Choice, "choice": q.Options[0].Name, "confidence": 0.9, "probabilities": ps}
	case prompt.Score:
		ps, legend := map[string]any{}, map[string]any{}
		for i, l := range q.Levels {
			k := i // level 1, the score given, is the likeliest
			if i < 2 {
				k = 1 - i
			}
			ps[strconv.Itoa(i)] = share(k, len(q.Levels), 0.8)
			legend[strconv.Itoa(i)] = l
		}
		return map[string]any{"type": prompt.Score, "score": 1.0, "confidence": 0.8, "probabilities": ps, "legend": legend}
	case prompt.Number:
		return map[string]any{"type": prompt.Number, "number": 42.0, "found": 0.9}
	case prompt.Box:
		if yes < 0.5 && !opts.BoxAlways {
			return map[string]any{"type": prompt.Box, "box": nil, "found": yes, "confidence": 0.0}
		}
		return map[string]any{"type": prompt.Box, "box": map[string]any{"top": 0.1, "bottom": 0.9, "left": 0.1, "right": 0.9}, "found": yes, "confidence": 0.8}
	case prompt.Boxes:
		return map[string]any{"type": prompt.Boxes, "boxes": []any{}, "count": 0.0}
	}
	return map[string]any{"type": q.Type, q.Type: "fake", "found": 0.9}
}

// share is the i'th of n probabilities: top for the first, the rest of 1
// split evenly among the others.
func share(i, n int, top float64) float64 {
	if i == 0 {
		return top
	}
	return (1 - top) / float64(n-1)
}

// Info says the fake runs on "fake".
func (m *Model) Info() d1.Info {
	name, mods := m.Name, m.Modalities
	if name == "" || mods == nil {
		n, v, err := assets.DecisionVariantOf(m.options.Model)
		if err == nil {
			if name == "" {
				name = n
			}
			if mods == nil {
				mods = v.Modalities
			}
		}
	}
	return d1.Info{Model: name, Repo: "fake", Revision: "fake", Variant: "fake", Device: "fake", ModelSource: "fake", Calibrated: true, Modalities: mods}
}

// Close marks the fake closed.
func (m *Model) Close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
}

// Stats is what the fake has seen.
type Stats struct {
	Asks, MaxInFlight, Canceled int
	Closed                      bool
	Options                     d1.Options
	// LastState is the state of the last request, and LastMedia how many
	// pictures and videos it had.
	LastState any
	LastMedia int
}

// Stats reports what the fake has seen.
func (m *Model) Stats() Stats {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Stats{Asks: m.asks, MaxInFlight: m.maxInFlight, Canceled: m.canceled, Closed: m.closed, Options: m.options, LastState: m.lastState, LastMedia: m.lastMedia}
}
