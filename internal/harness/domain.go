package harness

import (
	"context"
	"encoding/json"
)

// Domain is a domain as a harness runs it on case folders: what every case
// shares, and the state machine of a case folder.
type Domain[S any] struct {
	Shared
	// CaseID is a case folder's id, read without loading the whole case.
	CaseID func(folder string) (string, error)
	// Load is a case folder's state machine.
	Load func(ctx context.Context, folder string) (Machine[S], error)
	// Outcome is how the case ended in the domain's terms; nil for none.
	Outcome func(r RunResult[S]) any
}

// SessionDomain is a domain whose case runs child sessions directly instead
// of one top-level state machine.
type SessionDomain struct {
	Shared
	CaseID func(folder string) (string, error)
	// Run runs the case through session and gives its outcome.
	Run func(ctx context.Context, folder string, session *Session) (any, error)
}

// CaseRun is one case run from its folder.
type CaseRun struct {
	Case   string
	Result RunResult[json.RawMessage]
	// Outcome is nil when the domain reports none.
	Outcome json.RawMessage
}

// CaseOptions shape one case's run.
type CaseOptions struct {
	Trace       *Trace
	Replay      *Replay
	SessionHost SessionHost
}

// Runner is a domain without its state type, so that a program can keep
// domains of different state types together.
type Runner interface {
	Name() string
	Version() string
	Definition() Definition
	Limits() Limits
	CaseID(folder string) (string, error)
	Run(ctx context.Context, folder string, d Decider, o CaseOptions) (CaseRun, error)
}

type stateRunner[S any] struct{ d Domain[S] }

// RunnerOf is the runner of a domain.
func RunnerOf[S any](d Domain[S]) Runner { return stateRunner[S]{d} }

func (r stateRunner[S]) Name() string                         { return r.d.Name }
func (r stateRunner[S]) Version() string                      { return r.d.Version }
func (r stateRunner[S]) Definition() Definition               { return r.d.Def() }
func (r stateRunner[S]) Limits() Limits                       { return r.d.Shared.Limits }
func (r stateRunner[S]) CaseID(folder string) (string, error) { return r.d.CaseID(folder) }

func (r stateRunner[S]) Run(ctx context.Context, folder string, d Decider, o CaseOptions) (CaseRun, error) {
	id, err := r.d.CaseID(folder)
	if err != nil {
		return CaseRun{}, err
	}
	shared := r.d.Shared
	def := shared.Def()
	shared.Definition = &def
	session := NewSession(SessionOptions{Shared: shared, Decider: d, Case: id, Host: o.SessionHost})
	m, err := r.d.Load(ctx, folder)
	if err != nil {
		return CaseRun{Case: id}, err
	}
	res, err := Run(ctx, shared, m, d, RunOptions{Trace: o.Trace, Replay: o.Replay, Case: id, Session: session})
	if err != nil {
		return CaseRun{Case: id}, err
	}
	raw, _ := marshalNoEscape(res.State)
	out := CaseRun{Case: id, Result: RunResult[json.RawMessage]{Steps: res.Steps, Ended: res.Ended, Error: res.Error, Trace: res.Trace, State: raw}}
	if r.d.Outcome != nil {
		if v := r.d.Outcome(res); v != nil {
			out.Outcome = RawOf(v)
		}
	}
	return out, nil
}

type sessionRunner struct{ d SessionDomain }

// SessionRunner is the runner of a session domain.
func SessionRunner(d SessionDomain) Runner { return sessionRunner{d} }

func (r sessionRunner) Name() string                         { return r.d.Name }
func (r sessionRunner) Version() string                      { return r.d.Version }
func (r sessionRunner) Definition() Definition               { return r.d.Def() }
func (r sessionRunner) Limits() Limits                       { return r.d.Shared.Limits }
func (r sessionRunner) CaseID(folder string) (string, error) { return r.d.CaseID(folder) }

func (r sessionRunner) Run(ctx context.Context, folder string, d Decider, o CaseOptions) (CaseRun, error) {
	id, err := r.d.CaseID(folder)
	if err != nil {
		return CaseRun{}, err
	}
	trace := o.Trace
	if trace == nil {
		trace = NewTrace()
	}
	limits := r.d.Shared.Limits
	if o.Replay != nil {
		limits = o.Replay.Start.Limits
	}
	def := r.d.Def()
	trace.Started(Start{Domain: r.d.Name, Version: r.d.Version, Definition: def.Hash, Case: id, Model: d.Model(), Limits: limits})
	trace.State(0, json.RawMessage("{}"))
	shared := r.d.Shared
	shared.Limits = limits
	shared.Definition = &def
	session := NewSession(SessionOptions{Shared: shared, Decider: d, Case: id, Host: o.SessionHost})
	outcome, err := r.d.Run(ctx, folder, session)
	if err != nil {
		return CaseRun{Case: id}, err
	}
	sum := session.Summary()
	trace.EndedWith(sum.Ended, sum.Steps, sum.Error)
	raw := RawOf(outcome)
	return CaseRun{Case: id, Result: RunResult[json.RawMessage]{Steps: sum.Steps, Ended: sum.Ended, Error: sum.Error, Trace: trace, State: raw}, Outcome: raw}, nil
}
