// Package duplicates finds the items of a list that check the same thing,
// such as two criteria of a rubric that ask for one requirement in other
// words, in n questions and not one per pair: a find step asks, for each
// item, which other item checks the same thing; a check step asks, for each
// pair it named, whether each item covers the other.
package duplicates

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/harness/domains"
)

// Item is one item of a list.
type Item struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// List is a case: its id and items.
type List struct {
	Domain string `json:"domain,omitempty"`
	ID     string `json:"id"`
	Items  []Item `json:"items"`
}

// Check reports what is wrong with a list.
func (l List) Check() error {
	if l.ID == "" {
		return errors.New("a list has an id")
	}
	if len(l.Items) < 2 {
		return errors.New("a list has at least two items")
	}
	seen := map[string]bool{}
	for i, it := range l.Items {
		if it.ID == "" || strings.TrimSpace(it.Text) == "" {
			return fmt.Errorf("item %d has an id and a text", i+1)
		}
		if seen[it.ID] {
			return errors.New("two items share an id")
		}
		seen[it.ID] = true
	}
	return nil
}

// Candidate is a pair the find step named, with the highest probability
// with which the model named one for the other.
type Candidate struct {
	A     string  `json:"a"`
	B     string  `json:"b"`
	Found float64 `json:"found"`
}

// Checked is a candidate after the check step.
type Checked struct {
	Candidate
	ACoversB float64 `json:"aCoversB"`
	BCoversA float64 `json:"bCoversA"`
}

// State is where a search is.
type State struct {
	Step       string      `json:"step"`
	Candidates []Candidate `json:"candidates"`
	Checked    []Checked   `json:"checked"`
}

// Texts are what the model reads, and the thresholds: the definition.
type Texts struct {
	Find      string  `json:"find"`
	None      string  `json:"none"`
	Covers    string  `json:"covers"`
	Yes       string  `json:"yes"`
	No        string  `json:"no"`
	Candidate float64 `json:"candidate"`
	CoversAt  float64 `json:"coversAt"`
	Choices   int     `json:"choices"`
}

// DefaultTexts are switch's.
var DefaultTexts = Texts{
	Find:      "Which other item of the list checks the same thing as this item, in full or in part? Two items check the same thing when an answer that meets one would, for the same reason, meet the other, or would meet a part of the other. Pick none when every other item checks something different, even when it is on the same subject.",
	None:      "None: no other item checks the same thing",
	Covers:    "Does every answer that meets the first item also meet the second item?",
	Yes:       "Yes: an answer cannot meet the first item and fail the second",
	No:        "No: an answer can meet the first item and still fail the second, because the second asks for something more or something else",
	Candidate: 0.25,
	CoversAt:  0.5,
	Choices:   255,
}

// Limits are two steps and a safety net.
var Limits = harness.Limits{Steps: 3, WindowShare: 0.9}

// Shared is the domain as the loop needs it.
func Shared(t Texts) harness.Shared {
	content := harness.Object{}
	b, _ := json.Marshal(t)
	var o harness.Object
	_ = json.Unmarshal(b, &o)
	content = append(content, o...)
	content = content.With("limits", Limits)
	def, _ := harness.DefinitionOf("duplicates", content)
	return harness.Shared{Name: "duplicates", Version: "0.1.0", Limits: Limits, Definition: &def}
}

func findID(i int) string               { return fmt.Sprintf("find.%d", i) }
func coversID(i int, way string) string { return fmt.Sprintf("covers.%d.%s", i, way) }

// Machine is one list's search.
type Machine struct {
	List  List
	Texts Texts
	byID  map[string]Item
}

// NewMachine is the search of l.
func NewMachine(l List, t Texts) *Machine {
	m := &Machine{List: l, Texts: t, byID: map[string]Item{}}
	for _, it := range l.Items {
		m.byID[it.ID] = it
	}
	return m
}

func (m *Machine) find(place int) (*harness.Pick, error) {
	item := m.List.Items[place]
	var cs []harness.Choice
	for i, o := range m.List.Items {
		if i != place {
			cs = append(cs, harness.Choice{Type: "item", Key: o.ID, Text: o.ID, Data: harness.RawOf(map[string]int{"place": i})})
		}
	}
	cs = append(cs, harness.Choice{Type: "none", Key: "none", Text: m.Texts.None, Priority: -1})
	p, err := harness.PickQuestion(cs, fmt.Sprintf("Item %s: %s\n\n%s", item.ID, item.Text, m.Texts.Find), m.Texts.Choices)
	if err == nil && p == nil {
		err = errors.New("the find question is missing")
	}
	return p, err
}

func (m *Machine) covers(first, second Item) harness.Question {
	return harness.BoolQuestion(fmt.Sprintf("First item, %s: %s\n\nSecond item, %s: %s\n\n%s", first.ID, first.Text, second.ID, second.Text, m.Texts.Covers), m.Texts.Yes, m.Texts.No)
}

// Initial is the find step.
func (m *Machine) Initial(context.Context) (State, error) {
	return State{Step: "find", Candidates: []Candidate{}, Checked: []Checked{}}, nil
}

// Questions are the find picks, then the check questions.
func (m *Machine) Questions(s State) (harness.Questions, error) {
	var qs harness.Questions
	switch s.Step {
	case "find":
		for i := range m.List.Items {
			p, err := m.find(i)
			if err != nil {
				return nil, err
			}
			qs = append(qs, harness.Named{ID: findID(i), Question: p.Question})
		}
	case "check":
		for i, c := range s.Candidates {
			a, b := m.byID[c.A], m.byID[c.B]
			qs = append(qs, harness.Named{ID: coversID(i, "ab"), Question: m.covers(a, b)}, harness.Named{ID: coversID(i, "ba"), Question: m.covers(b, a)})
		}
	}
	return qs, nil
}

// Candidates are the pairs the find answers name, each once, in the order
// of the list, with the higher probability.
func (m *Machine) Candidates(answers harness.Answers) ([]Candidate, error) {
	type pair struct {
		first, second int
		found         float64
	}
	n := len(m.List.Items)
	pairs := map[int]pair{}
	for place := range m.List.Items {
		p, err := m.find(place)
		if err != nil {
			return nil, err
		}
		a, ok := answers[findID(place)]
		if !ok || a.Type != harness.TypeChoice {
			continue
		}
		type named struct {
			place int
			p     float64
		}
		var found []named
		for i, c := range p.Choices {
			prob := a.Probabilities[p.Question.Labels[i].Label]
			if c.Type == "item" && prob >= m.Texts.Candidate {
				found = append(found, named{placeOf(c), prob})
			}
		}
		if picked, err := p.Picked(a, true); err == nil && picked.Type == "item" {
			pl := placeOf(picked)
			seen := false
			for _, f := range found {
				seen = seen || f.place == pl
			}
			if !seen {
				found = append(found, named{pl, a.Confidence})
			}
		}
		for _, f := range found {
			first, second := min(place, f.place), max(place, f.place)
			key := first*n + second
			prev := pairs[key]
			pairs[key] = pair{first, second, max(f.p, prev.found)}
		}
	}
	keys := make([]int, 0, len(pairs))
	for k := range pairs {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	out := []Candidate{}
	for _, k := range keys {
		p := pairs[k]
		out = append(out, Candidate{A: m.List.Items[p.first].ID, B: m.List.Items[p.second].ID, Found: p.found})
	}
	return out, nil
}

func placeOf(c harness.Choice) int {
	var d struct {
		Place int `json:"place"`
	}
	_ = json.Unmarshal(c.Data, &d)
	return d.Place
}

func probability(a harness.Answer, ok bool) float64 {
	if !ok || a.Type != harness.TypeBool {
		return 0
	}
	return a.Probability
}

// Transition is the next step.
func (m *Machine) Transition(_ context.Context, s State, answers harness.Answers, _ *harness.Session) (State, error) {
	if s.Step == "find" {
		cs, err := m.Candidates(answers)
		if err != nil {
			return s, err
		}
		next := "done"
		if len(cs) > 0 {
			next = "check"
		}
		return State{Step: next, Candidates: cs, Checked: []Checked{}}, nil
	}
	checked := make([]Checked, len(s.Candidates))
	for i, c := range s.Candidates {
		ab, okAB := answers[coversID(i, "ab")]
		ba, okBA := answers[coversID(i, "ba")]
		checked[i] = Checked{Candidate: c, ACoversB: probability(ab, okAB), BCoversA: probability(ba, okBA)}
	}
	s.Step, s.Checked = "done", checked
	return s, nil
}

// View is the list's items by id, in every step.
func (m *Machine) View(context.Context, State, int, float64) (harness.View, error) {
	items := harness.Object{}
	for _, it := range m.List.Items {
		items = items.With(it.ID, it.Text)
	}
	return harness.View{State: harness.Object{}.With("items", items)}, nil
}

// Kind is what a checked pair is: duplicate, overlap or separate.
func Kind(c Checked, coversAt float64) string {
	ways := 0
	if c.ACoversB >= coversAt {
		ways++
	}
	if c.BCoversA >= coversAt {
		ways++
	}
	switch ways {
	case 2:
		return "duplicate"
	case 1:
		return "overlap"
	}
	return "separate"
}

// OutcomePair is a checked pair with its kind.
type OutcomePair struct {
	Checked
	Kind string `json:"kind"`
}

// Outcome is how a search ended.
type Outcome struct {
	Duplicates int           `json:"duplicates"`
	Overlaps   int           `json:"overlaps"`
	Pairs      []OutcomePair `json:"pairs"`
}

// OutcomeOf is a search's outcome.
func OutcomeOf(s State, coversAt float64) Outcome {
	o := Outcome{Pairs: []OutcomePair{}}
	for _, c := range s.Checked {
		k := Kind(c, coversAt)
		o.Pairs = append(o.Pairs, OutcomePair{c, k})
		switch k {
		case "duplicate":
			o.Duplicates++
		case "overlap":
			o.Overlaps++
		}
	}
	return o
}

// Load reads a case folder's list.
func Load(folder string) (List, error) {
	b, err := os.ReadFile(filepath.Join(folder, "case.json"))
	if err != nil {
		return List{}, err
	}
	var l List
	if err := domains.StrictJSON(b, &l); err != nil {
		return List{}, fmt.Errorf("%s: %w", filepath.Join(folder, "case.json"), err)
	}
	if err := l.Check(); err != nil {
		return List{}, fmt.Errorf("%s: %w", filepath.Join(folder, "case.json"), err)
	}
	return l, nil
}

// Domain is the duplicates domain.
func Domain(t Texts) harness.Domain[State] {
	return harness.Domain[State]{
		Shared: Shared(t),
		CaseID: func(folder string) (string, error) {
			l, err := Load(folder)
			return l.ID, err
		},
		Load: func(_ context.Context, folder string) (harness.Machine[State], error) {
			l, err := Load(folder)
			if err != nil {
				return nil, err
			}
			return NewMachine(l, t), nil
		},
		Outcome: func(r harness.RunResult[State]) any { return OutcomeOf(r.State, t.CoversAt) },
	}
}

//go:embed examples
var examples embed.FS

func init() {
	sub, _ := fs.Sub(examples, "examples")
	domains.Register(domains.Setup{
		Name:    "duplicates",
		Summary: "Find the items of a list that check the same thing, in n questions and not one per pair",
		Flags: []domains.Flag{{Name: "texts", Value: "file", File: true,
			Usage: "a JSON file of the texts and thresholds (find, none, covers, yes, no, candidate, coversAt, choices) to use instead of the defaults"}},
		New: func(flags map[string]string) (harness.Runner, error) {
			t := DefaultTexts
			if f := flags["texts"]; f != "" {
				b, err := os.ReadFile(f)
				if err != nil {
					return nil, err
				}
				if err := domains.StrictJSON(b, &t); err != nil {
					return nil, fmt.Errorf("%s: %w", f, err)
				}
			}
			return harness.RunnerOf(Domain(t)), nil
		},
		NewCase: func(id string) json.RawMessage {
			b, _ := json.MarshalIndent(List{Domain: "duplicates", ID: id, Items: []Item{{ID: "A", Text: "The first item."}, {ID: "B", Text: "The second item."}}}, "", "  ")
			return b
		},
		CheckCase: func(raw json.RawMessage) error {
			var l List
			if err := domains.StrictJSON(raw, &l); err != nil {
				return err
			}
			return l.Check()
		},
		Examples: sub,
	})
}
