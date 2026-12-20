package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
)

// PickID is the id of the pick question that Picking asks, unless its
// domain names another.
const PickID = "pick"

// ChoiceError is a choice function that gave choices a pick cannot offer:
// two with one key or one text, or a label that is none of them.
type ChoiceError struct{ Msg string }

func (e *ChoiceError) Error() string { return e.Msg }

// OfferChoices are the choices the model sees: the choices, checked, and at
// most room of them, those of lowest priority, in the order given.
func OfferChoices(choices []Choice, room int) ([]Choice, error) {
	keys := map[string]bool{}
	texts := map[string]bool{}
	for _, c := range choices {
		if keys[c.Key] {
			return nil, &ChoiceError{fmt.Sprintf("two choices share the key %s", c.Key)}
		}
		if texts[c.Text] {
			return nil, &ChoiceError{fmt.Sprintf("two choices share the text %q", c.Text)}
		}
		keys[c.Key], texts[c.Text] = true, true
	}
	idx := make([]int, len(choices))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return choices[idx[a]].Priority < choices[idx[b]].Priority })
	if room < 0 {
		room = 0
	}
	if room < len(idx) {
		idx = idx[:room]
	}
	kept := map[int]bool{}
	for _, i := range idx {
		kept[i] = true
	}
	var out []Choice
	for i, c := range choices {
		if kept[i] {
			out = append(out, c)
		}
	}
	return out, nil
}

// PickLabel is the label of the index-th choice of a pick: o1, o2, ...
func PickLabel(index int) string { return "o" + strconv.Itoa(index+1) }

// Pick is a pick of a state: its choice question and the choices behind its
// labels, in order.
type Pick struct {
	Question Question
	Choices  []Choice
}

type pickFacts struct {
	Key  string          `json:"key"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
}

// PickQuestion is the pick question over choices, or nil when there are
// none: at most limit of them under short labels. Its Data says what each
// label stands for and how many choices the limit cut.
func PickQuestion(choices []Choice, instructions string, limit int) (*Pick, error) {
	offered, err := OfferChoices(choices, limit)
	if err != nil {
		return nil, err
	}
	if len(offered) == 0 {
		return nil, nil
	}
	q := Question{Type: TypeChoice, Instructions: instructions}
	labels := Object{}
	for i, c := range offered {
		l := PickLabel(i)
		q.Labels = append(q.Labels, Label{l, c.Text})
		labels = labels.With(l, pickFacts{Key: c.Key, Type: c.Type, Data: compactOrNil(c.Data)})
	}
	data := Object{}.With("choices", labels)
	if cut := len(choices) - len(offered); cut > 0 {
		data = data.With("cut", cut)
	}
	q.Data = RawOf(data)
	return &Pick{Question: q, Choices: offered}, nil
}

// PickKeys is the key behind each label of a pick, from the facts
// PickQuestion writes; nil for a question that is no pick.
func PickKeys(q Question) map[string]string {
	if q.Type != TypeChoice || len(q.Data) == 0 {
		return nil
	}
	var data struct {
		Choices map[string]json.RawMessage `json:"choices"`
	}
	if json.Unmarshal(q.Data, &data) != nil || data.Choices == nil {
		return nil
	}
	keys := map[string]string{}
	for label, raw := range data.Choices {
		var f pickFacts
		if json.Unmarshal(raw, &f) == nil && f.Key != "" {
			keys[label] = f.Key
		}
	}
	return keys
}

// PickFacts is what a pick's Data says of each label: its key, type and
// data; nil for a question that is no pick.
func PickFacts(q Question) map[string]Choice {
	if q.Type != TypeChoice || len(q.Data) == 0 {
		return nil
	}
	var data struct {
		Choices map[string]pickFacts `json:"choices"`
	}
	if json.Unmarshal(q.Data, &data) != nil || data.Choices == nil {
		return nil
	}
	out := map[string]Choice{}
	for label, f := range data.Choices {
		text, _ := q.LabelText(label)
		out[label] = Choice{Type: f.Type, Key: f.Key, Text: text, Data: f.Data}
	}
	return out
}

// PickCut is how many choices a pick's limit cut.
func PickCut(q Question) int {
	var data struct {
		Cut int `json:"cut"`
	}
	_ = json.Unmarshal(q.Data, &data)
	return data.Cut
}

// Picked is the choice that answer picked in p.
func (p *Pick) Picked(a Answer, ok bool) (Choice, error) {
	if !ok || a.Type != TypeChoice {
		return Choice{}, &ChoiceError{"the pick has no choice answer"}
	}
	i := p.Question.LabelIndex(a.Choice)
	if i < 0 || i >= len(p.Choices) {
		return Choice{}, &ChoiceError{fmt.Sprintf("the label %s is none of the pick's choices", a.Choice)}
	}
	return p.Choices[i], nil
}

// PickSpec is what a machine that picks in each state needs.
type PickSpec[S any] struct {
	// Instructions are the pick question's.
	Instructions string
	// Limit is the most choices one pick shows.
	Limit int
	// ID is the pick question's id; PickID when "".
	ID string
	// Choices is the choice function; a state with none asks nothing.
	Choices func(state S) ([]Choice, error)
	// Transition is the state after the model picked choice.
	Transition func(ctx context.Context, state S, choice Choice) (S, error)
}

// Picking is the question and transition functions of a machine that asks
// one pick in each state.
type Picking[S any] struct{ Spec PickSpec[S] }

func (p Picking[S]) id() string {
	if p.Spec.ID == "" {
		return PickID
	}
	return p.Spec.ID
}

// PickIn is the pick of state, or nil.
func (p Picking[S]) PickIn(state S) (*Pick, error) {
	cs, err := p.Spec.Choices(state)
	if err != nil {
		return nil, err
	}
	return PickQuestion(cs, p.Spec.Instructions, p.Spec.Limit)
}

// Questions are the pick of state, or none.
func (p Picking[S]) Questions(state S) (Questions, error) {
	pk, err := p.PickIn(state)
	if err != nil || pk == nil {
		return nil, err
	}
	return Questions{{p.id(), pk.Question}}, nil
}

// Transition is the state after the picked choice.
func (p Picking[S]) Transition(ctx context.Context, state S, answers Answers) (S, error) {
	pk, err := p.PickIn(state)
	if err != nil {
		return state, err
	}
	if pk == nil {
		return state, &ChoiceError{"the state has no choices to pick from"}
	}
	a, ok := answers[p.id()]
	c, err := pk.Picked(a, ok)
	if err != nil {
		return state, err
	}
	return p.Spec.Transition(ctx, state, c)
}

// TypedKey is the key of a choice of typ whose key within the type is key.
func TypedKey(typ, key string) string { return typ + ":" + key }

// TypedChoice is one choice of a ChoiceType, before its type is added.
type TypedChoice[A any] struct {
	Key      string
	Text     string
	Arg      A
	Priority int
	Data     json.RawMessage
}

// ChoiceType is one type of choice: its part of the choice function and of
// the transition function, with a typed argument.
type ChoiceType[S, A any] struct {
	Type       string
	Choices    func(state S) ([]TypedChoice[A], error)
	Transition func(ctx context.Context, state S, arg A, key string) (S, error)
}

// Bound is a ChoiceType's choices in a state, each carrying its transition.
type Bound[S any] func(state S) ([]BoundChoice[S], error)

// BoundChoice is a choice with its transition.
type BoundChoice[S any] struct {
	Choice
	Next func(ctx context.Context, state S) (S, error)
}

// Bind readies a choice type to join others.
func Bind[S, A any](t ChoiceType[S, A]) Bound[S] {
	return func(state S) ([]BoundChoice[S], error) {
		cs, err := t.Choices(state)
		if err != nil {
			return nil, err
		}
		out := make([]BoundChoice[S], len(cs))
		for i, c := range cs {
			key := TypedKey(t.Type, c.Key)
			arg := c.Arg
			out[i] = BoundChoice[S]{
				Choice: Choice{Type: t.Type, Key: key, Text: c.Text, Priority: c.Priority, Data: c.Data},
				Next: func(ctx context.Context, s S) (S, error) {
					return t.Transition(ctx, s, arg, key)
				},
			}
		}
		return out, nil
	}
}

// JoinTypes is the choice and transition functions of several choice types,
// as a PickSpec takes them, with the types' choices in this order.
func JoinTypes[S any](types ...Bound[S]) (func(S) ([]Choice, error), func(context.Context, S, Choice) (S, error)) {
	all := func(state S) ([]BoundChoice[S], error) {
		var out []BoundChoice[S]
		for _, t := range types {
			cs, err := t(state)
			if err != nil {
				return nil, err
			}
			out = append(out, cs...)
		}
		return out, nil
	}
	choices := func(state S) ([]Choice, error) {
		bs, err := all(state)
		if err != nil {
			return nil, err
		}
		out := make([]Choice, len(bs))
		for i, b := range bs {
			out[i] = b.Choice
		}
		return out, nil
	}
	transition := func(ctx context.Context, state S, c Choice) (S, error) {
		bs, err := all(state)
		if err != nil {
			return state, err
		}
		for _, b := range bs {
			if b.Key == c.Key {
				return b.Next(ctx, state)
			}
		}
		return state, &ChoiceError{fmt.Sprintf("no choice %s in this state", c.Key)}
	}
	return choices, transition
}
