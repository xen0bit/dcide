package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// Shared is what every case of a domain shares, as the loop needs it.
type Shared struct {
	Name    string
	Version string
	Limits  Limits
	// Definition is the domain's own; nil means its limits.
	Definition *Definition
}

// Def is the domain's definition: its own, or its limits.
func (s Shared) Def() Definition {
	if s.Definition != nil {
		return *s.Definition
	}
	return LimitsDefinition(s.Name, s.Limits)
}

// RunOptions shape one run.
type RunOptions struct {
	// Trace records the run; a new one when nil.
	Trace *Trace
	// Replay is a trace to repeat: its answers and states, under its limits.
	Replay *Replay
	// Case is the case's id, for the trace.
	Case string
	// Session runs child sessions; a memory-only one when nil.
	Session *Session
}

const (
	// shrink is how much smaller each retry's view is after the model said
	// a request did not fit its window.
	shrink = 0.7
	// attempts is the most requests for one batch: the first and retries.
	attempts = 3
	// questionShare is the share of a request one batch's questions take.
	questionShare = 0.4
)

type loop[S any] struct {
	shared  Shared
	machine Machine[S]
	decider Decider
	limits  Limits
	trace   *Trace
	replay  *Replay
	session *Session
}

// Run runs one case's state machine: from the initial state, the model
// answers the questions of each state and the transition gives the next
// state, until the domain asks nothing more. An error is one that stopped
// the case: the domain's, a replay that does not repeat, or the context.
func Run[S any](ctx context.Context, shared Shared, m Machine[S], d Decider, o RunOptions) (RunResult[S], error) {
	var zero RunResult[S]
	limits := shared.Limits
	if o.Replay != nil {
		limits = o.Replay.Start.Limits
	}
	trace := o.Trace
	if trace == nil {
		trace = NewTrace()
	}
	zero.Trace = trace
	start := Start{Domain: shared.Name, Version: shared.Version, Definition: shared.Def().Hash, Case: o.Case, Model: d.Model(), Limits: limits}
	trace.Started(start)
	if o.Replay != nil {
		if err := checkReplay(o.Replay, start, trace); err != nil {
			return zero, err
		}
	}
	session := o.Session
	if session == nil {
		session = NewSession(SessionOptions{Shared: shared, Decider: d, Case: o.Case})
	}
	l := &loop[S]{shared: shared, machine: m, decider: d, limits: limits, trace: trace, replay: o.Replay, session: session}
	var initial S
	if o.Replay == nil {
		var err error
		if st, ok := m.(SessionStarter[S]); ok {
			initial, err = st.InitialIn(ctx, session)
		} else {
			initial, err = m.Initial(ctx)
		}
		if err != nil {
			return zero, err
		}
	} else {
		raw, err := o.Replay.StateAt(0)
		if err != nil {
			return zero, err
		}
		if err := json.Unmarshal(raw, &initial); err != nil {
			return zero, replayErrorf("the trace's initial state: %v", err)
		}
	}
	raw, err := stateJSON(initial)
	if err != nil {
		return zero, err
	}
	trace.State(0, raw)
	r, err := l.takeSteps(ctx, initial)
	if err != nil {
		return zero, err
	}
	trace.EndedWith(r.Ended, r.Steps, r.Error)
	r.Trace = trace
	return r, nil
}

func stateJSON(state any) (json.RawMessage, error) {
	b, err := marshalNoEscape(state)
	if err != nil {
		return nil, fmt.Errorf("the state is not JSON: %w", err)
	}
	if !isObject(b) {
		return nil, fmt.Errorf("a state is a JSON object, not %s", short(b))
	}
	return b, nil
}

func short(b []byte) string {
	s := string(b)
	if len(s) > 40 {
		s = s[:40] + "..."
	}
	return s
}

func checkReplay(r *Replay, start Start, trace *Trace) error {
	rec := r.Start
	if rec.Domain != start.Domain {
		return replayErrorf("the trace is of the domain %s, not of %s", rec.Domain, start.Domain)
	}
	if rec.Case != "" && start.Case != "" && rec.Case != start.Case {
		return replayErrorf("the trace is of the case %s, not of %s", rec.Case, start.Case)
	}
	if rec.Definition != start.Definition {
		trace.Note(fmt.Sprintf("the trace's definition was %s; this run's is %s", rec.Definition, start.Definition))
	}
	return nil
}

func (l *loop[S]) takeSteps(ctx context.Context, initial S) (RunResult[S], error) {
	state := initial
	for step := 1; ; step++ {
		if err := ctx.Err(); err != nil {
			return RunResult[S]{}, err
		}
		qs, err := l.machine.Questions(state)
		if err != nil {
			return RunResult[S]{}, err
		}
		for _, n := range qs {
			if err := n.Question.Check(); err != nil {
				return RunResult[S]{}, fmt.Errorf("question %s: %w", n.ID, err)
			}
		}
		if len(qs) == 0 {
			if err := l.checkDone(step - 1); err != nil {
				return RunResult[S]{}, err
			}
			return RunResult[S]{Steps: step - 1, Ended: Done, State: state}, nil
		}
		if l.limits.Steps > 0 && step > l.limits.Steps {
			return RunResult[S]{Steps: step - 1, Ended: StepLimit, State: state}, nil
		}
		l.trace.Asked(step, qs)
		answers, repeated, failure, err := l.answersAt(ctx, step, state, qs)
		if err != nil {
			return RunResult[S]{}, err
		}
		if failure != "" {
			return RunResult[S]{Steps: step, Ended: Failed, Error: failure, State: state}, nil
		}
		l.trace.Answered(step, qs, answers, repeated)
		state, err = l.nextState(ctx, step, state, answers)
		if err != nil {
			return RunResult[S]{}, err
		}
		raw, err := stateJSON(state)
		if err != nil {
			return RunResult[S]{}, err
		}
		l.trace.State(step, raw)
	}
}

func (l *loop[S]) checkDone(steps int) error {
	r := l.replay
	if r == nil {
		return nil
	}
	var ok bool
	if r.Ending == nil {
		ok = steps >= len(r.Steps)
	} else {
		ok = r.Ending.Ended == Done && steps == r.Ending.Steps
	}
	if !ok {
		return replayErrorf("the domain asks nothing after step %d, where the recorded run asked more", steps)
	}
	return nil
}

func (l *loop[S]) nextState(ctx context.Context, step int, state S, answers Answers) (S, error) {
	if r := l.replay; r != nil && step <= len(r.Steps) {
		raw, err := r.StateAt(step)
		if err != nil {
			return state, err
		}
		var next S
		if err := json.Unmarshal(raw, &next); err != nil {
			return state, replayErrorf("the trace's state after step %d: %v", step, err)
		}
		return next, nil
	}
	return l.machine.Transition(ctx, state, answers, l.session)
}

func (l *loop[S]) answersAt(ctx context.Context, step int, state S, qs Questions) (Answers, bool, string, error) {
	r := l.replay
	if r != nil && step-1 < len(r.Steps) {
		as, err := fitted(r.Steps[step-1], qs, step)
		return as, true, "", err
	}
	if r == nil || r.Ending == nil {
		as, failure, err := l.askModel(ctx, state, qs)
		return as, false, failure, err
	}
	e := r.Ending
	if e.Ended != Failed || step != e.Steps {
		return nil, false, "", replayErrorf("the recorded run ended with %s after %d steps, but this run goes on", e.Ended, e.Steps)
	}
	l.trace.Note("the recorded request failed here")
	msg := e.Error
	if msg == "" {
		msg = "the recorded request failed"
	}
	return nil, false, msg, nil
}

func failureOf(r Result) string {
	if r.StopReason == StopOK {
		return "the model gave no answer"
	}
	if r.ErrorMessage != "" {
		return r.ErrorMessage
	}
	return r.StopReason
}

func (l *loop[S]) askModel(ctx context.Context, state S, qs Questions) (Answers, string, error) {
	room := int(math.Floor(float64(l.decider.Window()) * l.limits.WindowShare * questionShare))
	sent := make(Questions, len(qs))
	for i, n := range qs {
		sent[i] = Named{n.ID, n.Question.Sendable()}
	}
	answers := Answers{}
	for _, batch := range Batches(sent, room, l.decider.CharsPerToken()) {
		res, err := l.askSplitting(ctx, state, batch)
		if err != nil {
			return nil, "", err
		}
		if res.StopReason != StopOK {
			return nil, failureOf(res), nil
		}
		for id, a := range res.Answers {
			answers[id] = a
		}
	}
	out := Answers{}
	for _, n := range qs {
		if msg := misfitOf(n.ID, n.Question, answers[n.ID], hasKey(answers, n.ID)); msg != "" {
			return nil, msg, nil
		}
		out[n.ID] = answers[n.ID]
	}
	return out, "", nil
}

func hasKey(as Answers, id string) bool { _, ok := as[id]; return ok }

func misfitOf(id string, q Question, a Answer, ok bool) string {
	if !ok {
		return "no answer to " + id
	}
	if a.Type != q.Type {
		return fmt.Sprintf("the answer to %s is a %s answer, not a %s one", id, a.Type, q.Type)
	}
	if a.Type == TypeChoice && q.LabelIndex(a.Choice) < 0 {
		return fmt.Sprintf("the model answered %s to %s, which is none of its labels", a.Choice, id)
	}
	return ""
}

// Batches are questions in groups whose estimated size stays under room
// tokens; a single larger question gets its own group.
func Batches(qs Questions, room int, charsPerToken float64) []Questions {
	var groups []Questions
	size := 0
	for _, n := range qs {
		tokens := EstimateTokens(Questions{n}, charsPerToken)
		if len(groups) == 0 || size+tokens > room {
			groups = append(groups, Questions{n})
			size = tokens
		} else {
			groups[len(groups)-1] = append(groups[len(groups)-1], n)
			size += tokens
		}
	}
	return groups
}

func (l *loop[S]) viewOf(ctx context.Context, state S, tokens int) (View, bool, error) {
	if v, ok := l.machine.(Viewer[S]); ok {
		view, err := v.View(ctx, state, tokens, l.decider.CharsPerToken())
		return view, true, err
	}
	return View{State: state}, false, nil
}

// ask sends one request; when the model says it did not fit its window, it
// asks the view function for a smaller view and sends it again.
func (l *loop[S]) ask(ctx context.Context, state S, qs Questions) (Result, error) {
	budget := int(math.Floor(float64(l.decider.Window()) * l.limits.WindowShare))
	room := budget - EstimateTokens(qs, l.decider.CharsPerToken())
	_, hasView := l.machine.(Viewer[S])
	most := 1
	if hasView {
		most = attempts
	}
	for attempt := 1; ; attempt++ {
		view, _, err := l.viewOf(ctx, state, room)
		if err != nil {
			return Result{}, err
		}
		res, err := l.decider.Decide(ctx, Request{State: view.State, Images: view.Images, Questions: qs})
		if err != nil {
			return Result{}, err
		}
		if !res.TooLong || attempt == most {
			return res, nil
		}
		room = int(math.Floor(float64(room) * shrink))
		l.trace.Note(fmt.Sprintf("the request did not fit the model's window; trying a view of %d tokens", room))
	}
}

// askSplitting sends one batch as ask does; when it is still too long and
// has more than one question, it asks each half on its own.
func (l *loop[S]) askSplitting(ctx context.Context, state S, qs Questions) (Result, error) {
	res, err := l.ask(ctx, state, qs)
	if err != nil || !res.TooLong || len(qs) < 2 {
		return res, err
	}
	l.trace.Note(fmt.Sprintf("the request did not fit the model's window; asking its %d questions in two halves", len(qs)))
	half := (len(qs) + 1) / 2
	first, err := l.askSplitting(ctx, state, qs[:half])
	if err != nil || first.StopReason != StopOK {
		return first, err
	}
	second, err := l.askSplitting(ctx, state, qs[half:])
	if err != nil || second.StopReason != StopOK {
		return second, err
	}
	merged := Answers{}
	for id, a := range first.Answers {
		merged[id] = a
	}
	for id, a := range second.Answers {
		merged[id] = a
	}
	second.Answers = merged
	return second, nil
}

// TooLongMessage reports whether a model's error says the request was
// larger than its window: pi-ai's providers', llama-server's and d1's.
func TooLongMessage(msg string) bool {
	m := strings.ToLower(msg)
	for _, s := range []string{"max_tokens_exceeded", "context length", "too long", "too many tokens", "in one pass", "exceeds the context", "context size"} {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}
