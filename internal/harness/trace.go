package harness

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
)

// Trace entry types.
const (
	EntryStart     = "start"
	EntryState     = "state"
	EntryQuestions = "questions"
	EntryAnswers   = "answers"
	EntryEnded     = "ended"
	EntryNote      = "note"
	EntryThrown    = "thrown"
)

// Start is what a run was: its domain, definition, case, model and limits.
type Start struct {
	Domain     string
	Version    string
	Definition string
	// Case is the case's id; "" when the run was given none (null in JSON).
	Case   string
	Model  string
	Limits Limits
}

// Entry is one line of a trace. Which fields it has depends on Type.
type Entry struct {
	Type string
	// start
	Start Start
	// state, questions, answers
	Step      int
	State     json.RawMessage
	Questions Questions
	Answers   Answers
	// Repeated: the answers came from a recorded trace.
	Repeated bool
	// ended
	Ended Ending
	Steps int
	// Error is why an ended run failed ("": null), or a thrown error.
	Error string
	// note
	Message string
}

// MarshalJSON writes the entry in switch's shape and member order.
func (e Entry) MarshalJSON() ([]byte, error) {
	o := Object{}.With("type", e.Type)
	switch e.Type {
	case EntryStart:
		var c any
		if e.Start.Case != "" {
			c = e.Start.Case
		}
		o = o.With("domain", e.Start.Domain).With("version", e.Start.Version).
			With("definition", e.Start.Definition).With("case", c).With("model", e.Start.Model).
			With("limits", e.Start.Limits)
	case EntryState:
		state := e.State
		if len(state) == 0 {
			state = json.RawMessage("{}")
		}
		o = o.With("step", e.Step).With("state", state)
	case EntryQuestions:
		qs := e.Questions
		if qs == nil {
			qs = Questions{}
		}
		o = o.With("step", e.Step).With("questions", qs)
	case EntryAnswers:
		as := e.Answers
		if as == nil {
			as = Answers{}
		}
		o = o.With("step", e.Step).With("answers", orderedAnswers(as, e.Questions))
		if e.Repeated {
			o = o.With("repeated", true)
		}
	case EntryEnded:
		var errv any
		if e.Error != "" {
			errv = e.Error
		}
		o = o.With("ended", e.Ended).With("steps", e.Steps).With("error", errv)
	case EntryNote:
		o = o.With("message", e.Message)
	case EntryThrown:
		o = o.With("error", e.Error)
	default:
		return nil, fmt.Errorf("a trace entry of type %q", e.Type)
	}
	return json.Marshal(o)
}

// orderedAnswers are the answers in the order of their questions when
// known, then the rest by id.
func orderedAnswers(as Answers, qs Questions) Object {
	o := Object{}
	done := map[string]bool{}
	for _, id := range qs.IDs() {
		if a, ok := as[id]; ok {
			o = o.With(id, a)
			done[id] = true
		}
	}
	for _, id := range sortedKeys(as) {
		if !done[id] {
			o = o.With(id, as[id])
		}
	}
	return o
}

// UnmarshalJSON reads one line of a trace, checking it.
func (e *Entry) UnmarshalJSON(b []byte) error {
	var raw struct {
		Type       string          `json:"type"`
		Domain     *string         `json:"domain"`
		Version    *string         `json:"version"`
		Definition *string         `json:"definition"`
		Case       *string         `json:"case"`
		Model      *string         `json:"model"`
		Limits     *Limits         `json:"limits"`
		Step       *int            `json:"step"`
		State      json.RawMessage `json:"state"`
		Questions  json.RawMessage `json:"questions"`
		Answers    Answers         `json:"answers"`
		Repeated   bool            `json:"repeated"`
		Ended      *Ending         `json:"ended"`
		Steps      *int            `json:"steps"`
		Error      *string         `json:"error"`
		Message    *string         `json:"message"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	out := Entry{Type: raw.Type}
	need := func(ok bool, what string) error {
		if !ok {
			return fmt.Errorf("a %s entry has %s", raw.Type, what)
		}
		return nil
	}
	switch raw.Type {
	case EntryStart:
		if err := need(raw.Domain != nil && raw.Version != nil && raw.Definition != nil && raw.Model != nil && raw.Limits != nil, "its domain, version, definition, model and limits"); err != nil {
			return err
		}
		out.Start = Start{Domain: *raw.Domain, Version: *raw.Version, Definition: *raw.Definition, Model: *raw.Model, Limits: *raw.Limits}
		if raw.Case != nil {
			out.Start.Case = *raw.Case
		}
	case EntryState:
		if err := need(raw.Step != nil && isObject(raw.State), "its step and state object"); err != nil {
			return err
		}
		out.Step, out.State = *raw.Step, append(json.RawMessage(nil), raw.State...)
	case EntryQuestions:
		if err := need(raw.Step != nil && len(raw.Questions) > 0, "its step and questions"); err != nil {
			return err
		}
		out.Step = *raw.Step
		if err := json.Unmarshal(raw.Questions, &out.Questions); err != nil {
			return err
		}
	case EntryAnswers:
		if err := need(raw.Step != nil && raw.Answers != nil, "its step and answers"); err != nil {
			return err
		}
		out.Step, out.Answers, out.Repeated = *raw.Step, raw.Answers, raw.Repeated
	case EntryEnded:
		if err := need(raw.Ended != nil && raw.Steps != nil, "its ending and steps"); err != nil {
			return err
		}
		switch *raw.Ended {
		case Done, StepLimit, Failed:
		default:
			return fmt.Errorf("a run ends done, step limit or failed, not %q", *raw.Ended)
		}
		out.Ended, out.Steps = *raw.Ended, *raw.Steps
		if raw.Error != nil {
			out.Error = *raw.Error
		}
	case EntryNote:
		if err := need(raw.Message != nil, "its message"); err != nil {
			return err
		}
		out.Message = *raw.Message
	case EntryThrown:
		if err := need(raw.Error != nil, "its error"); err != nil {
			return err
		}
		out.Error = *raw.Error
	default:
		return fmt.Errorf("a trace entry is start, state, questions, answers, ended, note or thrown, not %q", raw.Type)
	}
	*e = out
	return nil
}

func isObject(b json.RawMessage) bool {
	b = bytes.TrimSpace(b)
	return len(b) > 0 && b[0] == '{'
}

// Trace records a run as a list of entries. It is safe for concurrent use.
type Trace struct {
	mu      sync.Mutex
	entries []Entry
	onEntry []func(Entry)
}

// NewTrace is an empty trace; each of onEntry sees every entry as it is
// written, such as to stream it to a file.
func NewTrace(onEntry ...func(Entry)) *Trace { return &Trace{onEntry: onEntry} }

// OnEntry adds a function that sees every entry written after it.
func (t *Trace) OnEntry(f func(Entry)) {
	t.mu.Lock()
	t.onEntry = append(t.onEntry, f)
	t.mu.Unlock()
}

// Entries is a copy of the entries so far.
func (t *Trace) Entries() []Entry {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]Entry(nil), t.entries...)
}

func (t *Trace) push(e Entry) {
	t.mu.Lock()
	t.entries = append(t.entries, e)
	fs := append([]func(Entry){}, t.onEntry...)
	t.mu.Unlock()
	for _, f := range fs {
		f(e)
	}
}

// Started records what ran.
func (t *Trace) Started(s Start) { t.push(Entry{Type: EntryStart, Start: s}) }

// State records the state after step steps: the initial state at step 0.
func (t *Trace) State(step int, state json.RawMessage) {
	t.push(Entry{Type: EntryState, Step: step, State: state})
}

// Asked records the questions of a step.
func (t *Trace) Asked(step int, qs Questions) {
	t.push(Entry{Type: EntryQuestions, Step: step, Questions: qs})
}

// Answered records the answers of a step, in the order of its questions;
// repeated when they came from a recorded trace.
func (t *Trace) Answered(step int, qs Questions, as Answers, repeated bool) {
	t.push(Entry{Type: EntryAnswers, Step: step, Questions: qs, Answers: as, Repeated: repeated})
}

// EndedWith records why the run ended.
func (t *Trace) EndedWith(ended Ending, steps int, errMsg string) {
	t.push(Entry{Type: EntryEnded, Ended: ended, Steps: steps, Error: errMsg})
}

// Note records a note.
func (t *Trace) Note(message string) { t.push(Entry{Type: EntryNote, Message: message}) }

// Thrown records the error that stopped the case.
func (t *Trace) Thrown(err string) { t.push(Entry{Type: EntryThrown, Error: err}) }

// ParseTrace reads a trace from JSON Lines, checking every entry.
func ParseTrace(r io.Reader) ([]Entry, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<30)
	var out []Entry
	line := 0
	for sc.Scan() {
		line++
		text := strings.TrimSpace(sc.Text())
		if text == "" {
			continue
		}
		var e Entry
		if err := json.Unmarshal([]byte(text), &e); err != nil {
			return nil, fmt.Errorf("line %d of the trace: %w", line, err)
		}
		out = append(out, e)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// StartOf is the first entry of a trace, which says what ran.
func StartOf(entries []Entry) (Start, error) {
	if len(entries) == 0 || entries[0].Type != EntryStart {
		return Start{}, errors.New("a trace starts with its start entry")
	}
	return entries[0].Start, nil
}

// EndOf is the trace's ended entry, if it has one.
func EndOf(entries []Entry) (Entry, bool) {
	for _, e := range entries {
		if e.Type == EntryEnded {
			return e, true
		}
	}
	return Entry{}, false
}
