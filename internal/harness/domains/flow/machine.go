package flow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/xen0bit/dcide/internal/harness"
)

// Name is the domain's name.
const Name = "flow"

// Version is the version of the interpreter; the flow file is the
// definition, recorded apart with its hash.
const Version = "0.1.0"

// maxMoves bounds the nodes a run passes without asking the model, so a
// loop of set and rule nodes cannot spin for ever.
const maxMoves = 10_000

// State is where a run of a flow is.
type State struct {
	// Node is the question or pick node that asks next, or the end node.
	Node  string         `json:"node"`
	Input map[string]any `json:"input"`
	Vars  map[string]any `json:"vars"`
	// Path are the nodes passed, in order.
	Path []string `json:"path"`
	// Visits counts the child sessions each child node ran, for names.
	Visits map[string]int `json:"visits,omitempty"`
	Done   bool           `json:"done"`
	// Result is the end node's result, or its id.
	Result string `json:"result,omitempty"`
}

func (s State) root() map[string]any { return map[string]any{"input": s.Input, "vars": s.Vars} }

func (s State) copyOf() State {
	c := s
	c.Vars, _ = clone(s.Vars).(map[string]any)
	if c.Vars == nil {
		c.Vars = map[string]any{}
	}
	c.Path = append([]string(nil), s.Path...)
	c.Visits = map[string]int{}
	for k, v := range s.Visits {
		c.Visits[k] = v
	}
	return c
}

// Machine runs a flow from one start node.
type Machine struct {
	f     *File
	start string
	input map[string]any
}

// NewMachine is the machine of f from start with input.
func NewMachine(f *File, start string, input map[string]any) *Machine {
	if input == nil {
		input = map[string]any{}
	}
	return &Machine{f: f, start: start, input: input}
}

// InitialIn walks from the start node to the first node that asks.
func (m *Machine) InitialIn(ctx context.Context, session *harness.Session) (State, error) {
	s := State{Node: m.start, Input: m.input, Vars: map[string]any{}, Path: []string{}}
	return m.advance(ctx, s, m.start, session)
}

// Initial is InitialIn without child sessions, for flows that start with
// none.
func (m *Machine) Initial(ctx context.Context) (State, error) { return m.InitialIn(ctx, nil) }

func (m *Machine) node(id string) (*Node, error) {
	n := m.f.Node(id)
	if n == nil {
		return nil, fmt.Errorf("the flow has no node %q", id)
	}
	return n, nil
}

// advance moves the state to node to and on through the nodes that ask
// nothing, until one that asks or an end.
func (m *Machine) advance(ctx context.Context, s State, to string, session *harness.Session) (State, error) {
	s = s.copyOf()
	for moves := 0; ; moves++ {
		if moves > maxMoves {
			return s, fmt.Errorf("the flow passed %d nodes without asking anything; it loops", maxMoves)
		}
		if to == "" {
			// A port that goes nowhere ends the run where it is.
			s.Done = true
			return s, nil
		}
		n, err := m.node(to)
		if err != nil {
			return s, err
		}
		s.Node = n.ID
		s.Path = append(s.Path, n.ID)
		switch n.Kind {
		case KindStart:
			to = n.Next
		case KindQuestion:
			return s, nil
		case KindPick:
			cs, err := m.options(*n, s)
			if err != nil {
				return s, err
			}
			if len(cs) == 0 {
				to = n.Next
				continue
			}
			if len(cs) == 1 {
				// One choice is no pick worth a request.
				to = m.picked(*n, &s, cs[0].Key)
				continue
			}
			return s, nil
		case KindRule:
			ok, err := m.test(ctx, *n, s)
			if err != nil {
				return s, err
			}
			if ok {
				to = n.Yes
			} else {
				to = n.No
			}
		case KindSet:
			if err := m.set(*n, &s); err != nil {
				return s, err
			}
			to = n.Next
		case KindChild:
			if session == nil {
				return s, fmt.Errorf("child node %s runs without a session", n.ID)
			}
			out, err := m.child(ctx, *n, &s, session)
			if err != nil {
				return s, err
			}
			s.Vars[n.StoreName()] = clone(out) // as a replay reads it back
			to = n.Next
		case KindEnd:
			s.Done = true
			s.Result = n.Result
			if s.Result == "" {
				s.Result = n.ID
			}
			return s, nil
		default:
			return s, fmt.Errorf("node %s has no kind %q", n.ID, n.Kind)
		}
	}
}

func truthy(v any, threshold float64) bool {
	switch x := v.(type) {
	case bool:
		return x
	case float64:
		return x >= threshold
	case string:
		return x != ""
	case nil:
		return false
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return false
}

func equal(v any, want string) bool {
	switch x := v.(type) {
	case string:
		return x == want
	case bool:
		return strconv.FormatBool(x) == want
	case float64:
		f, err := strconv.ParseFloat(want, 64)
		return err == nil && f == x
	case nil:
		return want == "null"
	}
	b, _ := json.Marshal(v)
	return string(b) == want
}

func (m *Machine) test(ctx context.Context, n Node, s State) (bool, error) {
	th := 0.5
	if n.Threshold != nil {
		th = *n.Threshold
	}
	root := s.root()
	return harness.EvaluateRule(ctx, *n.Rule, func(_ context.Context, leaf string) (bool, error) {
		path, want, eq := strings.Cut(leaf, "=")
		v, ok := get(root, strings.TrimSpace(path))
		if eq {
			return ok && equal(v, strings.TrimSpace(want)), nil
		}
		return ok && truthy(v, th), nil
	})
}

func (m *Machine) set(n Node, s *State) error {
	for k, raw := range n.Set {
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("node %s sets %s to bad JSON: %w", n.ID, k, err)
		}
		s.Vars[k] = v
	}
	for k, d := range n.Add {
		cur, _ := s.Vars[k].(float64)
		s.Vars[k] = cur + d
	}
	root := s.root()
	for k, p := range n.Copy {
		v, _ := get(root, p)
		s.Vars[k] = clone(v)
	}
	return nil
}

func (m *Machine) child(ctx context.Context, n Node, s *State, session *harness.Session) (any, error) {
	in := s.Input
	if n.Input != "" {
		v, _ := get(s.root(), n.Input)
		switch x := clone(v).(type) {
		case map[string]any:
			in = x
		default:
			in = map[string]any{"value": x}
		}
	}
	if s.Visits == nil {
		s.Visits = map[string]int{}
	}
	s.Visits[n.ID]++
	name := n.ID
	if s.Visits[n.ID] > 1 {
		name += "-" + strconv.Itoa(s.Visits[n.ID])
	}
	r, err := harness.RunChild[State](ctx, session, name, NewMachine(m.f, n.Flow, in), nil)
	if err != nil {
		return nil, err
	}
	return OutcomeOf(m.f, r.State, r.Ended), nil
}

// Choice options of a pick.
func (m *Machine) options(n Node, s State) ([]harness.Choice, error) {
	var out []harness.Choice
	for _, o := range n.Options {
		out = append(out, harness.Choice{Type: "option", Key: o.Key, Text: o.Text, Priority: o.Priority})
	}
	if n.From != "" {
		v, _ := get(s.root(), n.From)
		list, _ := v.([]any)
		for i, it := range list {
			switch x := it.(type) {
			case string:
				out = append(out, harness.Choice{Type: "item", Key: x, Text: x})
			case map[string]any:
				key, _ := x["key"].(string)
				text, _ := x["text"].(string)
				if key == "" {
					key = strconv.Itoa(i)
				}
				if text == "" {
					text = key
				}
				out = append(out, harness.Choice{Type: "item", Key: key, Text: text})
			default:
				b, _ := json.Marshal(x)
				out = append(out, harness.Choice{Type: "item", Key: strconv.Itoa(i), Text: string(b)})
			}
		}
	}
	return out, nil
}

func (m *Machine) picked(n Node, s *State, key string) string {
	s.Vars[n.StoreName()] = key
	if to, ok := n.Routes[key]; ok {
		return to
	}
	return n.Next
}

func (m *Machine) pickOf(n Node, s State) (*harness.Pick, error) {
	cs, err := m.options(n, s)
	if err != nil {
		return nil, err
	}
	limit := n.Limit
	if limit == 0 {
		limit = 20
	}
	instr := n.Instructions
	if instr == "" {
		instr = "Pick the best choice."
	}
	return harness.PickQuestion(cs, instr, limit)
}

// Questions are the node's questions, or its pick.
func (m *Machine) Questions(s State) (harness.Questions, error) {
	if s.Done {
		return nil, nil
	}
	n, err := m.node(s.Node)
	if err != nil {
		return nil, err
	}
	switch n.Kind {
	case KindQuestion:
		return n.Questions, nil
	case KindPick:
		pk, err := m.pickOf(*n, s)
		if err != nil || pk == nil {
			return nil, err
		}
		return harness.Questions{{ID: harness.PickID, Question: pk.Question}}, nil
	}
	return nil, nil
}

func answerValue(a harness.Answer) any {
	switch a.Type {
	case harness.TypeBool:
		return a.Probability
	case harness.TypeChoice:
		return a.Choice
	}
	return a.Score
}

// Transition keeps the answers and walks on.
func (m *Machine) Transition(ctx context.Context, s State, a harness.Answers, session *harness.Session) (State, error) {
	n, err := m.node(s.Node)
	if err != nil {
		return s, err
	}
	s = s.copyOf()
	switch n.Kind {
	case KindQuestion:
		kept := map[string]any{}
		for _, q := range n.Questions {
			if ans, ok := a[q.ID]; ok {
				kept[q.ID] = answerValue(ans)
			}
		}
		s.Vars[n.StoreName()] = kept
		return m.advance(ctx, s, n.Next, session)
	case KindPick:
		pk, err := m.pickOf(*n, s)
		if err != nil {
			return s, err
		}
		if pk == nil {
			return s, &harness.ChoiceError{Msg: "the pick has no choices"}
		}
		ans, ok := a[harness.PickID]
		c, err := pk.Picked(ans, ok)
		if err != nil {
			return s, err
		}
		return m.advance(ctx, s, m.picked(*n, &s, c.Key), session)
	}
	return s, fmt.Errorf("node %s asks nothing", n.ID)
}

// View is the node's task and the paths it shows.
func (m *Machine) View(_ context.Context, s State, _ int, _ float64) (harness.View, error) {
	n, err := m.node(s.Node)
	if err != nil {
		return harness.View{}, err
	}
	obj := harness.Object{}
	if n.Task != "" {
		obj = obj.With("task", n.Task)
	}
	if len(n.Show) == 0 {
		obj = obj.With("input", s.Input).With("vars", s.Vars)
	} else {
		root := s.root()
		for _, p := range n.Show {
			v, ok := get(root, p)
			if ok {
				obj = obj.With(p, v)
			}
		}
	}
	return harness.View{State: obj}, nil
}

// Outcome is how a run of a flow ended.
type Outcome struct {
	Result string         `json:"result"`
	Node   string         `json:"node"`
	Vars   map[string]any `json:"vars"`
}

// OutcomeOf is a run's outcome: the end node's result and the variables it
// reports, or the node where the run stopped.
func OutcomeOf(f *File, s State, ended harness.Ending) Outcome {
	o := Outcome{Node: s.Node, Vars: map[string]any{}}
	switch {
	case s.Done:
		o.Result = s.Result
	case ended == harness.StepLimit:
		o.Result = "step limit"
	default:
		o.Result = string(ended)
	}
	var want []string
	if n := f.Node(s.Node); n != nil && n.Kind == KindEnd {
		want = n.Outcome
	}
	if len(want) == 0 {
		for k, v := range s.Vars {
			o.Vars[k] = v
		}
	} else {
		for _, k := range want {
			if v, ok := s.Vars[k]; ok {
				o.Vars[k] = v
			}
		}
	}
	if o.Result == "" {
		o.Result = "done"
	}
	return o
}

func indent(b []byte) []byte {
	var out bytes.Buffer
	if json.Indent(&out, b, "", "  ") != nil {
		return b
	}
	out.WriteByte('\n')
	return out.Bytes()
}
