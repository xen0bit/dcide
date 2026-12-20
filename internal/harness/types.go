// Package harness is dcide's agent loop for decision models, a Go rewrite of
// switch (github.com/osolmaz/switch, MIT). A domain gives each case as a
// state machine: an initial state, a question function that gives the typed
// questions the model must answer in a state, and a transition function that
// gives the next state from the answers. The loop asks the questions of each
// state until the domain asks nothing more.
//
// Traces, requests files, results and run records are written in switch's
// JSON shapes, so a run made by dcide reads in switch's tools and the other
// way round.
package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
)

// Question types, as switch and pi-ai name them. dcide's own name for a
// yes-or-no question is "noul"; Bool is that question here.
const (
	TypeBool   = "bool"
	TypeChoice = "choice"
	TypeScore  = "score"
)

// Label is one answer a choice question offers: its label and the text the
// model reads for it.
type Label struct {
	Label string
	Text  string
}

// Question is one typed question. Which criteria it has depends on its type:
// True and False for a bool, Labels for a choice, Levels (lowest first) for
// a score. Data is the harness's own facts about the question, such as what
// each label of a pick stands for; the model never sees it.
type Question struct {
	Type         string
	Instructions string
	True, False  string
	Labels       []Label
	Levels       []string
	Data         json.RawMessage
}

// BoolQuestion is a yes-or-no question.
func BoolQuestion(instructions, yes, no string) Question {
	return Question{Type: TypeBool, Instructions: instructions, True: yes, False: no}
}

// ChoiceQuestion is a question whose answer is one of labels.
func ChoiceQuestion(instructions string, labels ...Label) Question {
	return Question{Type: TypeChoice, Instructions: instructions, Labels: labels}
}

// ScoreQuestion is a question whose answer is a level on a scale.
func ScoreQuestion(instructions string, levels ...string) Question {
	return Question{Type: TypeScore, Instructions: instructions, Levels: levels}
}

// LabelText is the text of label in a choice question, and whether it has
// the label.
func (q Question) LabelText(label string) (string, bool) {
	for _, l := range q.Labels {
		if l.Label == label {
			return l.Text, true
		}
	}
	return "", false
}

// LabelIndex is the position of label among the question's labels, or -1.
func (q Question) LabelIndex(label string) int {
	for i, l := range q.Labels {
		if l.Label == label {
			return i
		}
	}
	return -1
}

// Sendable is the question as the model reads it: without Data.
func (q Question) Sendable() Question {
	q.Data = nil
	return q
}

// Check reports what is wrong with the question, if anything.
func (q Question) Check() error {
	switch q.Type {
	case TypeBool:
	case TypeChoice:
		if len(q.Labels) == 0 {
			return errors.New("a choice question needs at least one label")
		}
		seen := map[string]bool{}
		for _, l := range q.Labels {
			if l.Label == "" {
				return errors.New("a choice's label is empty")
			}
			if seen[l.Label] {
				return fmt.Errorf("two choices share the label %q", l.Label)
			}
			seen[l.Label] = true
		}
	case TypeScore:
		if len(q.Levels) < 2 {
			return errors.New("a score question needs at least two levels")
		}
	default:
		return fmt.Errorf("a question is a bool, choice or score, not %q", q.Type)
	}
	return nil
}

type questionJSON struct {
	Type         string          `json:"type"`
	Instructions string          `json:"instructions"`
	Criteria     json.RawMessage `json:"criteria"`
	Data         json.RawMessage `json:"data,omitempty"`
}

// MarshalJSON writes the question as switch does: its criteria by type.
func (q Question) MarshalJSON() ([]byte, error) {
	var criteria []byte
	var err error
	switch q.Type {
	case TypeBool:
		criteria, err = json.Marshal(struct {
			True  string `json:"true"`
			False string `json:"false"`
		}{q.True, q.False})
	case TypeChoice:
		o := Object{}
		for _, l := range q.Labels {
			o = o.With(l.Label, l.Text)
		}
		criteria, err = json.Marshal(o)
	case TypeScore:
		levels := q.Levels
		if levels == nil {
			levels = []string{}
		}
		criteria, err = json.Marshal(levels)
	default:
		return nil, fmt.Errorf("a question of type %q", q.Type)
	}
	if err != nil {
		return nil, err
	}
	return marshalNoEscape(questionJSON{Type: q.Type, Instructions: q.Instructions, Criteria: criteria, Data: compactOrNil(q.Data)})
}

// UnmarshalJSON reads a question as switch writes it.
func (q *Question) UnmarshalJSON(b []byte) error {
	var raw questionJSON
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	out := Question{Type: raw.Type, Instructions: raw.Instructions}
	if len(raw.Data) > 0 && !bytes.Equal(bytes.TrimSpace(raw.Data), []byte("null")) {
		out.Data = append(json.RawMessage(nil), raw.Data...)
	}
	switch raw.Type {
	case TypeBool:
		var c struct {
			True  *string `json:"true"`
			False *string `json:"false"`
		}
		if err := json.Unmarshal(raw.Criteria, &c); err != nil {
			return fmt.Errorf("a bool question's criteria: %w", err)
		}
		if c.True == nil || c.False == nil {
			return errors.New(`a bool question's criteria are {"true": ..., "false": ...}`)
		}
		out.True, out.False = *c.True, *c.False
	case TypeChoice:
		var o Object
		if err := json.Unmarshal(raw.Criteria, &o); err != nil {
			return fmt.Errorf("a choice question's criteria: %w", err)
		}
		for _, m := range o {
			var text string
			if err := json.Unmarshal(m.Value, &text); err != nil {
				return fmt.Errorf("the criteria of choice %q: %w", m.Key, err)
			}
			out.Labels = append(out.Labels, Label{m.Key, text})
		}
	case TypeScore:
		if err := json.Unmarshal(raw.Criteria, &out.Levels); err != nil {
			return fmt.Errorf("a score question's criteria: %w", err)
		}
	default:
		return fmt.Errorf("a question is a bool, choice or score, not %q", raw.Type)
	}
	*q = out
	return nil
}

// Named is a question with its id.
type Named struct {
	ID       string
	Question Question
}

// Questions are the questions of one step, by id, in order. The answers come
// back under the same ids. In JSON they are an object.
type Questions []Named

// Q is a step's questions from id, question pairs.
func Q(pairs ...any) Questions {
	var qs Questions
	for i := 0; i+1 < len(pairs); i += 2 {
		qs = append(qs, Named{pairs[i].(string), pairs[i+1].(Question)})
	}
	return qs
}

// IDs are the questions' ids in order.
func (qs Questions) IDs() []string {
	ids := make([]string, len(qs))
	for i, n := range qs {
		ids[i] = n.ID
	}
	return ids
}

// Get is the question with id.
func (qs Questions) Get(id string) (Question, bool) {
	for _, n := range qs {
		if n.ID == id {
			return n.Question, true
		}
	}
	return Question{}, false
}

// MarshalJSON writes the questions as one object, in order.
func (qs Questions) MarshalJSON() ([]byte, error) {
	o := make(Object, 0, len(qs))
	for _, n := range qs {
		b, err := json.Marshal(n.Question)
		if err != nil {
			return nil, err
		}
		o = append(o, Member{n.ID, b})
	}
	return json.Marshal(o)
}

// UnmarshalJSON reads an object of questions, keeping its order.
func (qs *Questions) UnmarshalJSON(b []byte) error {
	var o Object
	if err := json.Unmarshal(b, &o); err != nil {
		return err
	}
	out := make(Questions, 0, len(o))
	for _, m := range o {
		var q Question
		if err := json.Unmarshal(m.Value, &q); err != nil {
			return fmt.Errorf("question %q: %w", m.Key, err)
		}
		out = append(out, Named{m.Key, q})
	}
	*qs = out
	return nil
}

// Answer is the model's answer to one question, with its probabilities:
// Probability (of true) for a bool; Choice, Probabilities and Confidence for
// a choice; Score and Confidence for a score.
type Answer struct {
	Type          string
	Probability   float64
	Choice        string
	Probabilities map[string]float64
	Confidence    float64
	Score         float64
}

// BoolAnswer is a yes-or-no answer.
func BoolAnswer(p float64) Answer { return Answer{Type: TypeBool, Probability: p} }

// ChoiceAnswer is the answer choice, with probs for each label; its
// confidence is the picked label's probability.
func ChoiceAnswer(choice string, probs map[string]float64) Answer {
	return Answer{Type: TypeChoice, Choice: choice, Probabilities: probs, Confidence: probs[choice]}
}

// ScoreAnswer is a score with its confidence.
func ScoreAnswer(score, confidence float64) Answer {
	return Answer{Type: TypeScore, Score: score, Confidence: confidence}
}

// MarshalJSON writes the answer as switch does.
func (a Answer) MarshalJSON() ([]byte, error) {
	switch a.Type {
	case TypeBool:
		return marshalNoEscape(struct {
			Type        string  `json:"type"`
			Probability float64 `json:"probability"`
		}{a.Type, finite(a.Probability)})
	case TypeChoice:
		probs := Object{}
		keys := make([]string, 0, len(a.Probabilities))
		for k := range a.Probabilities {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			probs = probs.With(k, finite(a.Probabilities[k]))
		}
		return marshalNoEscape(struct {
			Type          string  `json:"type"`
			Choice        string  `json:"choice"`
			Probabilities Object  `json:"probabilities"`
			Confidence    float64 `json:"confidence"`
		}{a.Type, a.Choice, probs, finite(a.Confidence)})
	case TypeScore:
		return marshalNoEscape(struct {
			Type       string  `json:"type"`
			Score      float64 `json:"score"`
			Confidence float64 `json:"confidence"`
		}{a.Type, finite(a.Score), finite(a.Confidence)})
	}
	return nil, fmt.Errorf("an answer of type %q", a.Type)
}

// UnmarshalJSON reads an answer as switch writes it.
func (a *Answer) UnmarshalJSON(b []byte) error {
	var raw struct {
		Type          string             `json:"type"`
		Probability   *float64           `json:"probability"`
		Choice        *string            `json:"choice"`
		Probabilities map[string]float64 `json:"probabilities"`
		Confidence    *float64           `json:"confidence"`
		Score         *float64           `json:"score"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	out := Answer{Type: raw.Type}
	switch raw.Type {
	case TypeBool:
		if raw.Probability == nil {
			return errors.New("a bool answer has its probability")
		}
		out.Probability = *raw.Probability
	case TypeChoice:
		if raw.Choice == nil || raw.Confidence == nil {
			return errors.New("a choice answer has its choice, probabilities and confidence")
		}
		out.Choice, out.Probabilities, out.Confidence = *raw.Choice, raw.Probabilities, *raw.Confidence
		if out.Probabilities == nil {
			out.Probabilities = map[string]float64{}
		}
	case TypeScore:
		if raw.Score == nil || raw.Confidence == nil {
			return errors.New("a score answer has its score and confidence")
		}
		out.Score, out.Confidence = *raw.Score, *raw.Confidence
	default:
		return fmt.Errorf("an answer is a bool, choice or score, not %q", raw.Type)
	}
	*a = out
	return nil
}

// Answers are a step's answers by question id.
type Answers map[string]Answer

// Image is a picture the model reads with the state. Label names it in the
// requests file, which keeps no picture bytes; the model never sees it.
type Image struct {
	Label    string
	MimeType string
	Data     []byte
}

// View is what the model reads in a state: the state (a JSON object) and
// any pictures.
type View struct {
	State  any
	Images []Image
}

// Request is one request to the decision model.
type Request struct {
	State     any
	Images    []Image
	Questions Questions
}

// Usage is the token counts of one request, and their cost in US dollars
// where the provider prices them: a local model costs nothing.
type Usage struct {
	Input        int      `json:"input"`
	Output       int      `json:"output"`
	CacheRead    int      `json:"cacheRead"`
	CacheWrite   int      `json:"cacheWrite"`
	CacheWrite1h *int     `json:"cacheWrite1h,omitempty"`
	Reasoning    *int     `json:"reasoning,omitempty"`
	TotalTokens  int      `json:"totalTokens"`
	Cost         UsageUSD `json:"cost"`
}

// UsageUSD is what a request cost.
type UsageUSD struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite"`
	Total      float64 `json:"total"`
}

// Add is the sum of two usages.
func (u Usage) Add(v Usage) Usage {
	opt := func(a, b *int) *int {
		if a == nil && b == nil {
			return nil
		}
		n := 0
		if a != nil {
			n += *a
		}
		if b != nil {
			n += *b
		}
		return &n
	}
	return Usage{
		Input: u.Input + v.Input, Output: u.Output + v.Output,
		CacheRead: u.CacheRead + v.CacheRead, CacheWrite: u.CacheWrite + v.CacheWrite,
		CacheWrite1h: opt(u.CacheWrite1h, v.CacheWrite1h), Reasoning: opt(u.Reasoning, v.Reasoning),
		TotalTokens: u.TotalTokens + v.TotalTokens,
		Cost: UsageUSD{
			Input: u.Cost.Input + v.Cost.Input, Output: u.Cost.Output + v.Cost.Output,
			CacheRead: u.Cost.CacheRead + v.Cost.CacheRead, CacheWrite: u.Cost.CacheWrite + v.Cost.CacheWrite,
			Total: u.Cost.Total + v.Cost.Total,
		},
	}
}

// Stop reasons.
const (
	StopOK      = "stop"
	StopError   = "error"
	StopAborted = "aborted"
)

// Result is the model's answer to one request. Answers is empty when
// StopReason is not StopOK. TooLong says the request was larger than the
// model's window, so a smaller view may fit.
type Result struct {
	Answers      Answers `json:"decisionAnswers"`
	Usage        *Usage  `json:"decisionUsage,omitempty"`
	API          string  `json:"api"`
	Provider     string  `json:"provider"`
	Model        string  `json:"model"`
	StopReason   string  `json:"stopReason"`
	ErrorMessage string  `json:"errorMessage,omitempty"`
	Timestamp    int64   `json:"timestamp"`
	TooLong      bool    `json:"tooLong"`
	Milliseconds float64 `json:"milliseconds"`
}

// Decider is a decision model. Decide's error is for what stops the case,
// such as a canceled context; a request the model refused is a Result with
// StopReason StopError.
type Decider interface {
	// Model names the model, as provider/id.
	Model() string
	// Window is the model's window in tokens.
	Window() int
	// CharsPerToken is the characters per token of the size estimate; lower
	// is safer.
	CharsPerToken() float64
	Decide(ctx context.Context, req Request) (Result, error)
}

// Limits bound a run.
type Limits struct {
	// Steps is the most steps of a run, a safety net; 0 is none.
	Steps int `json:"steps,omitempty"`
	// WindowShare is the share of the model's window a request may fill.
	WindowShare float64 `json:"windowShare"`
}

// Check reports bad limits.
func (l Limits) Check() error {
	if l.Steps < 0 {
		return errors.New("the step limit is a positive whole number")
	}
	if l.WindowShare <= 0 || l.WindowShare > 1 {
		return fmt.Errorf("the window share is above 0 and at most 1, not %v", l.WindowShare)
	}
	return nil
}

// Ending is why a run ended.
type Ending string

// Endings.
const (
	Done      Ending = "done"
	StepLimit Ending = "step limit"
	Failed    Ending = "failed"
)

// RunResult is how a run ended and its last state.
type RunResult[S any] struct {
	Steps int
	Ended Ending
	// Error is why the run failed; "" when it did not.
	Error string
	Trace *Trace
	State S
}

// Machine is one case as a state machine: the interface between a domain
// and the loop. A state is JSON-marshalable, so the trace keeps every one.
type Machine[S any] interface {
	// Initial is the state before the first step.
	Initial(ctx context.Context) (S, error)
	// Questions are what the model must answer in a state; none ends the run.
	Questions(state S) (Questions, error)
	// Transition is the next state from the state and the model's answers.
	// session runs child sessions; it is never nil.
	Transition(ctx context.Context, state S, answers Answers, session *Session) (S, error)
}

// SessionStarter is a machine whose initial state may run child sessions,
// such as a flow that starts with a child flow. The loop calls InitialIn in
// place of Initial; a replay takes the initial state from the trace.
type SessionStarter[S any] interface {
	InitialIn(ctx context.Context, session *Session) (S, error)
}

// Viewer is a machine with a view: what the model reads in a state, in at
// most tokens tokens as EstimateTokens counts them at charsPerToken.
// Without one, the model reads the state as it is.
type Viewer[S any] interface {
	View(ctx context.Context, state S, tokens int, charsPerToken float64) (View, error)
}

// Choice is one answer a pick offers.
type Choice struct {
	// Type is what sort of choice it is, for the trace.
	Type string
	// Key is unique among the choices of a state.
	Key string
	// Text is what the model reads.
	Text string
	// Priority: lower keeps the choice when the choices must be cut.
	Priority int
	// Data is facts about the choice for tools that read the trace.
	Data json.RawMessage
}

// Definition is what a domain lets a run vary, such as the texts that tell
// the model what to do, and the limits: what a run records.
type Definition struct {
	Name    string          `json:"name"`
	Hash    string          `json:"hash"`
	Content json.RawMessage `json:"content"`
}

// finite keeps NaN and infinities out of JSON, which has neither.
func finite(f float64) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

func compactOrNil(b json.RawMessage) json.RawMessage {
	if len(b) == 0 {
		return nil
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		return b
	}
	if buf.String() == "null" {
		return nil
	}
	return buf.Bytes()
}
