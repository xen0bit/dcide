package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

// SessionTarget is where a child session writes its trace and requests, and
// any recorded trace it repeats.
type SessionTarget struct {
	Trace   *Trace
	Decider Decider
	Replay  *Replay
	// Done is called with the session's result when it ends.
	Done func(path []string, r RunResult[json.RawMessage]) error
}

// SessionHost gives child sessions their storage and replays.
type SessionHost interface {
	Open(ctx context.Context, path []string, d Decider) (SessionTarget, error)
}

type memoryHost struct{}

func (memoryHost) Open(_ context.Context, _ []string, d Decider) (SessionTarget, error) {
	return SessionTarget{Trace: NewTrace(), Decider: d}, nil
}

// MemoryHost keeps child sessions in memory alone.
func MemoryHost() SessionHost { return memoryHost{} }

// Semaphore limits how many operations run at once.
type Semaphore chan struct{}

// NewSemaphore allows limit at once (at least 1).
func NewSemaphore(limit int) Semaphore { return make(Semaphore, max(1, limit)) }

// Use runs work under the semaphore.
func (s Semaphore) Use(ctx context.Context, work func() error) error {
	select {
	case s <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s }()
	return work()
}

type throttled struct {
	Decider
	sem Semaphore
}

// Throttled wraps d so at most the semaphore's limit of requests are in
// flight at once, across cases and their child sessions.
func Throttled(d Decider, sem Semaphore) Decider { return throttled{d, sem} }

func (t throttled) Decide(ctx context.Context, r Request) (Result, error) {
	var res Result
	err := t.sem.Use(ctx, func() error {
		var err error
		res, err = t.Decider.Decide(ctx, r)
		return err
	})
	return res, err
}

// SessionSummary is the steps and ending across a root's child sessions.
type SessionSummary struct {
	Steps int
	Ended Ending
	Error string
}

type tracker struct {
	mu sync.Mutex
	SessionSummary
}

func mergeEnding(a, b Ending) Ending {
	if a == Failed || b == Failed {
		return Failed
	}
	if a == StepLimit || b == StepLimit {
		return StepLimit
	}
	return Done
}

// SessionOptions make a root session.
type SessionOptions struct {
	Shared  Shared
	Decider Decider
	Case    string
	// Host stores child sessions; in memory when nil.
	Host SessionHost
}

// Session spawns named child sessions under one decider, concurrency cap,
// trace tree and replay store. It is safe for concurrent use.
type Session struct {
	shared  Shared
	decider Decider
	caseID  string
	host    SessionHost
	tracker *tracker
	prefix  []string

	mu   sync.Mutex
	used map[string]bool
}

// NewSession is a root session.
func NewSession(o SessionOptions) *Session {
	h := o.Host
	if h == nil {
		h = MemoryHost()
	}
	return &Session{shared: o.Shared, decider: o.Decider, caseID: o.Case, host: h, tracker: &tracker{SessionSummary: SessionSummary{Ended: Done}}, used: map[string]bool{}}
}

// Summary is the root's tally of every child session so far.
func (s *Session) Summary() SessionSummary {
	s.tracker.mu.Lock()
	defer s.tracker.mu.Unlock()
	return s.tracker.SessionSummary
}

// Path is the session's path below its root.
func (s *Session) Path() []string { return append([]string(nil), s.prefix...) }

// Shared is the domain the session runs under.
func (s *Session) Shared() Shared { return s.shared }

// Decider is the session's decider.
func (s *Session) Decider() Decider { return s.decider }

func (s *Session) claim(name string) error {
	if strings.TrimSpace(name) == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("invalid session name %q", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.used[name] {
		return fmt.Errorf("session name %q was already used under the same parent", name)
	}
	s.used[name] = true
	return nil
}

// RunChild runs machine as the child session name of parent, under the same
// model, concurrency cap and trace tree; limits, when not nil, replace the
// parent's.
func RunChild[S any](ctx context.Context, parent *Session, name string, m Machine[S], limits *Limits) (RunResult[S], error) {
	if err := parent.claim(name); err != nil {
		return RunResult[S]{}, err
	}
	path := append(parent.Path(), name)
	target, err := parent.host.Open(ctx, path, parent.decider)
	if err != nil {
		return RunResult[S]{}, err
	}
	shared := parent.shared
	if limits != nil {
		shared.Limits = *limits
	}
	child := &Session{shared: shared, decider: target.Decider, caseID: parent.caseID, host: parent.host, tracker: parent.tracker, prefix: path, used: map[string]bool{}}
	label := strings.Join(path, "/")
	if parent.caseID != "" {
		label = parent.caseID + "/" + label
	}
	r, runErr := Run(ctx, shared, m, target.Decider, RunOptions{Trace: target.Trace, Case: label, Session: child, Replay: target.Replay})
	if runErr != nil {
		target.Trace.Thrown(runErr.Error())
		if target.Done != nil {
			_ = target.Done(path, RunResult[json.RawMessage]{Steps: len(asked(target.Trace)), Ended: Failed, Error: runErr.Error(), State: json.RawMessage("null")})
		}
		return r, runErr
	}
	if target.Done != nil {
		raw, _ := marshalNoEscape(r.State)
		if err := target.Done(path, RunResult[json.RawMessage]{Steps: r.Steps, Ended: r.Ended, Error: r.Error, Trace: r.Trace, State: raw}); err != nil {
			return r, err
		}
	}
	t := parent.tracker
	t.mu.Lock()
	t.Steps += r.Steps
	t.Ended = mergeEnding(t.Ended, r.Ended)
	if t.Error == "" && r.Error != "" {
		t.Error = r.Error
	}
	t.mu.Unlock()
	return r, nil
}

func asked(t *Trace) []Entry {
	var out []Entry
	for _, e := range t.Entries() {
		if e.Type == EntryQuestions {
			out = append(out, e)
		}
	}
	return out
}

// Parallel runs each of works at once and waits for all, returning their
// errors joined. It is how a domain fans out child sessions.
func Parallel(works ...func() error) error {
	errs := make([]error, len(works))
	var wg sync.WaitGroup
	for i, w := range works {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = w()
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
