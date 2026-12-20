package deciders

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/session"
)

// LocalWindow is the window of dcide's own models: the most tokens one
// packed row reads.
const LocalWindow = d1.MaxRowTokens

// Local asks dcide's own model: the one this process loads, or the one the
// daemon keeps loaded, through a session.Asker.
type Local struct {
	Asker session.Asker
	// Name is the model's name, as the run records it: dcide/<model>.
	Name string
	// Tokens is the window; LocalWindow when 0.
	Tokens int
	// Options are the per-request knobs; the score is always read as the
	// mean level, as the System One API reads it.
	Options engine.Options
	// Now is the clock; time.Now when nil.
	Now func() time.Time
}

// Model is dcide/<model>.
func (l *Local) Model() string { return l.Name }

// Window is the model's window.
func (l *Local) Window() int {
	if l.Tokens > 0 {
		return l.Tokens
	}
	return LocalWindow
}

// CharsPerToken is 3, safe for English and JSON.
func (l *Local) CharsPerToken() float64 { return 3 }

func (l *Local) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

// Decide asks the model. A request it refuses, such as one too long for its
// window or a question type it does not answer, is a failed result; only a
// canceled context is an error.
func (l *Local) Decide(ctx context.Context, req harness.Request) (harness.Result, error) {
	start := l.now()
	res := harness.Result{API: "dcide", Provider: "dcide", Model: l.Name, Timestamp: start.UnixMilli()}
	fail := func(err error) (harness.Result, error) {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		res.StopReason = harness.StopError
		res.ErrorMessage = err.Error()
		res.TooLong = harness.TooLongMessage(res.ErrorMessage)
		res.Answers = harness.Answers{}
		res.Milliseconds = float64(l.now().Sub(start).Microseconds()) / 1000
		return res, nil
	}
	work, err := WorkOf(req)
	if err != nil {
		return fail(err)
	}
	work.Job.Options = l.Options
	work.Job.Options.ScoreReadout = prompt.ScoreMean
	out, err := l.Asker.Ask(ctx, work)
	if err != nil {
		return fail(err)
	}
	raw, err := out.MarshalAnswers()
	if err != nil {
		return fail(err)
	}
	answers, err := ParseAnswers(req.Questions, raw)
	if err != nil {
		return fail(err)
	}
	res.StopReason = harness.StopOK
	res.Answers = answers
	res.Usage = &harness.Usage{Input: out.InputTokens, TotalTokens: out.InputTokens}
	res.Milliseconds = out.Seconds * 1000
	if res.Milliseconds == 0 {
		res.Milliseconds = float64(l.now().Sub(start).Microseconds()) / 1000
	}
	return res, nil
}

// Close closes the asker.
func (l *Local) Close() { l.Asker.Close() }

// WorkOf is a harness request as dcide asks it: the state as a JSON input,
// each picture as a picture input, and the questions as --schema takes
// them.
func WorkOf(req harness.Request) (session.Work, error) {
	schema, err := SchemaOf(req.Questions)
	if err != nil {
		return session.Work{}, err
	}
	var qv any
	if qv, err = prompt.DecodeOrdered(schema); err != nil {
		return session.Work{}, err
	}
	named, err := prompt.ParseQuestions(qv)
	if err != nil {
		return session.Work{}, err
	}
	var sources []input.Source
	if req.State != nil {
		b, err := harness.MarshalJSON(req.State)
		if err != nil {
			return session.Work{}, fmt.Errorf("the state: %w", err)
		}
		if string(b) != "null" {
			sources = append(sources, input.Source{Name: "state", Data: b, Kind: input.JSON})
		}
	}
	for i, im := range req.Images {
		if len(im.Data) == 0 {
			return session.Work{}, fmt.Errorf("picture %d (%s) is empty", i+1, im.Label)
		}
		name := im.Label
		if name == "" {
			name = fmt.Sprintf("picture %d", i+1)
		}
		sources = append(sources, input.Source{Name: name, Data: im.Data, Kind: input.Image})
	}
	if len(sources) == 0 {
		return session.Work{}, errors.New("the request has no state and no pictures")
	}
	return session.Work{Job: engine.Job{Questions: named, Sources: sources}, Schema: json.RawMessage(schema)}, nil
}
