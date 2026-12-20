package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
)

// ReplayError is a replay that does not repeat its trace.
type ReplayError struct{ Msg string }

func (e *ReplayError) Error() string { return e.Msg }

func replayErrorf(format string, args ...any) error {
	return &ReplayError{fmt.Sprintf(format, args...)}
}

// RecordedStep is one recorded step: the questions answered and the answers.
type RecordedStep struct {
	Questions Questions
	Answers   Answers
}

// RecordedEnd is how a recorded run ended.
type RecordedEnd struct {
	Ended Ending
	Steps int
	Error string
}

// Replay is what a run takes again from a recorded trace: it repeats the
// recorded answers and takes the recorded states, so no transition runs and
// the model is not asked for the steps it repeats.
type Replay struct {
	Start Start
	// States are the recorded states by step: the initial state first.
	States []json.RawMessage
	// Steps are the recorded steps the run repeats.
	Steps []RecordedStep
	// Ending is how the recorded run ended; nil for a fork, after which the
	// model goes on.
	Ending *RecordedEnd
}

// ReplayOf is what a run repeats of entries: the whole run, or with fork > 0
// (fork >= 0 when isFork) the first fork steps.
func ReplayOf(entries []Entry, fork int, isFork bool) (*Replay, error) {
	start, err := StartOf(entries)
	if err != nil {
		return nil, &ReplayError{err.Error()}
	}
	var states []json.RawMessage
	for _, e := range entries {
		if e.Type != EntryState {
			continue
		}
		if e.Step != len(states) {
			return nil, replayErrorf("the trace's states skip to step %d", e.Step)
		}
		states = append(states, e.State)
	}
	asked := map[int]Questions{}
	var steps []RecordedStep
	for _, e := range entries {
		if e.Type == EntryQuestions {
			asked[e.Step] = e.Questions
		}
		if e.Type != EntryAnswers {
			continue
		}
		if e.Step != len(steps)+1 {
			return nil, replayErrorf("the trace's answers skip to step %d", e.Step)
		}
		qs, ok := asked[e.Step]
		if !ok {
			return nil, replayErrorf("the trace has no questions of step %d", e.Step)
		}
		steps = append(steps, RecordedStep{qs, e.Answers})
	}
	r := &Replay{Start: start, States: states, Steps: steps}
	if isFork {
		most := min(len(steps), len(states)-1)
		if fork > most {
			return nil, replayErrorf("the trace has %d steps that a fork can repeat, fewer than the fork's %d", most, fork)
		}
		if fork < 0 {
			return nil, replayErrorf("a fork repeats at least 0 steps")
		}
		r.Steps = steps[:fork]
		return r, nil
	}
	end, ok := EndOf(entries)
	if !ok {
		return nil, &ReplayError{"the trace's run did not end: it stopped before"}
	}
	r.Ending = &RecordedEnd{end.Ended, end.Steps, end.Error}
	return r, nil
}

// StateAt is the recorded state after step steps.
func (r *Replay) StateAt(step int) (json.RawMessage, error) {
	if step < 0 || step >= len(r.States) {
		return nil, replayErrorf("the trace has no state after step %d", step)
	}
	return r.States[step], nil
}

// recordedDecider is the decider of a replay that repeats everything: the
// trace's model, which is never asked.
type recordedDecider struct{ model string }

// RecordedModel is the decider of a whole replay of entries.
func RecordedModel(entries []Entry) Decider {
	s, _ := StartOf(entries)
	return recordedDecider{s.Model}
}

func (d recordedDecider) Model() string          { return d.model }
func (d recordedDecider) Window() int            { return math.MaxInt32 }
func (d recordedDecider) CharsPerToken() float64 { return 3 }
func (d recordedDecider) Decide(context.Context, Request) (Result, error) {
	return Result{}, &ReplayError{"a replay of the whole trace asks the model nothing"}
}

// fitted is a recorded step's answers, fitted to the questions the domain
// asks now: the same ids and types, and choices it still has.
func fitted(rec RecordedStep, qs Questions, step int) (Answers, error) {
	ids := qs.IDs()
	answered := sortedKeys(rec.Answers)
	same := len(ids) == len(answered)
	for _, id := range ids {
		if _, ok := rec.Answers[id]; !ok {
			same = false
		}
	}
	if !same {
		return nil, replayErrorf("step %d asks %s, but the trace answered %s", step, joinIDs(ids), joinIDs(answered))
	}
	out := Answers{}
	for _, n := range qs {
		before, _ := rec.Questions.Get(n.ID)
		a, err := fitAnswer(n.ID, n.Question, before, rec.Answers[n.ID])
		if err != nil {
			return nil, err
		}
		out[n.ID] = a
	}
	return out, nil
}

func fitAnswer(id string, q, before Question, a Answer) (Answer, error) {
	if a.Type != q.Type {
		return a, replayErrorf("the trace has a %s answer to %s, which is a %s question now", a.Type, id, q.Type)
	}
	if a.Type != TypeChoice {
		return a, nil
	}
	was, now := PickKeys(before), PickKeys(q)
	if was != nil && now != nil {
		return relabeled(id, a, was, now)
	}
	text, ok := before.LabelText(a.Choice)
	nowText, nowOK := q.LabelText(a.Choice)
	if !ok || !nowOK || nowText != text {
		shown := a.Choice
		if ok {
			shown = text
		}
		return a, replayErrorf("the recorded answer to %s, %q, is not among its choices any more", id, shown)
	}
	return a, nil
}

// relabeled is a recorded pick found by its choices' keys among the labels
// of the pick now; a choice that is gone loses its probability.
func relabeled(id string, a Answer, was, now map[string]string) (Answer, error) {
	labelOf := map[string]string{}
	for label, key := range now {
		labelOf[key] = label
	}
	label := func(old string) (string, bool) {
		l, ok := labelOf[was[old]]
		return l, ok && was[old] != ""
	}
	choice, ok := label(a.Choice)
	if !ok {
		key := was[a.Choice]
		if key == "" {
			key = a.Choice
		}
		return a, replayErrorf("the recorded answer to %s, %s, is not among its choices any more", id, key)
	}
	probs := map[string]float64{}
	for old, p := range a.Probabilities {
		if to, ok := label(old); ok {
			probs[to] = p
		}
	}
	out := a
	out.Choice, out.Probabilities = choice, probs
	return out, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func joinIDs(ids []string) string {
	if len(ids) == 0 {
		return "nothing"
	}
	out := ids[0]
	for _, id := range ids[1:] {
		out += ", " + id
	}
	return out
}
