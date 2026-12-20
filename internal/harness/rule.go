package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// Rule kinds.
const (
	RuleLeaf    = "leaf"
	RuleAll     = "all"
	RuleAny     = "any"
	RuleNot     = "not"
	RuleIf      = "if"
	RuleAtLeast = "atLeast"
)

// Rule is a composable boolean expression over named leaf checks. In JSON a
// leaf is its id, a string; the rest are {"all": [...]}, {"any": [...]},
// {"not": r}, {"if": r, "then": r} and {"atLeast": n, "of": [...]}.
type Rule struct {
	Kind string
	// Leaf is a leaf's check id.
	Leaf string
	// Of are all's, any's and atLeast's branches.
	Of []Rule
	// Not is not's operand; If and Then are if/then's.
	Not      *Rule
	If, Then *Rule
	// N is atLeast's count.
	N int
}

// LeafRule is a leaf naming check id.
func LeafRule(id string) Rule { return Rule{Kind: RuleLeaf, Leaf: id} }

// MarshalJSON writes the rule as switch does.
func (r Rule) MarshalJSON() ([]byte, error) {
	switch r.Kind {
	case RuleLeaf:
		return marshalNoEscape(r.Leaf)
	case RuleAll, RuleAny:
		of := r.Of
		if of == nil {
			of = []Rule{}
		}
		return json.Marshal(Object{}.With(r.Kind, of))
	case RuleNot:
		if r.Not == nil {
			return nil, errors.New("a not rule has its operand")
		}
		return json.Marshal(Object{}.With("not", *r.Not))
	case RuleIf:
		if r.If == nil || r.Then == nil {
			return nil, errors.New("an if rule has if and then")
		}
		return json.Marshal(Object{}.With("if", *r.If).With("then", *r.Then))
	case RuleAtLeast:
		of := r.Of
		if of == nil {
			of = []Rule{}
		}
		return json.Marshal(Object{}.With("atLeast", r.N).With("of", of))
	}
	return nil, fmt.Errorf("a rule of kind %q", r.Kind)
}

// UnmarshalJSON reads a rule strictly, as switch's schema does.
func (r *Rule) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		if s == "" {
			return errors.New("a rule's leaf names a check")
		}
		*r = LeafRule(s)
		return nil
	}
	var o Object
	if err := json.Unmarshal(b, &o); err != nil {
		return fmt.Errorf("a rule is a check id or an object of all, any, not, if/then or atLeast/of: %w", err)
	}
	keys := make([]string, len(o))
	for i, m := range o {
		keys[i] = m.Key
	}
	has := func(want ...string) bool {
		if len(keys) != len(want) {
			return false
		}
		for _, w := range want {
			if _, ok := o.Get(w); !ok {
				return false
			}
		}
		return true
	}
	list := func(key string) ([]Rule, error) {
		raw, _ := o.Get(key)
		var rs []Rule
		if err := json.Unmarshal(raw, &rs); err != nil {
			return nil, err
		}
		if len(rs) == 0 {
			return nil, fmt.Errorf("a rule's %s has at least one branch", key)
		}
		return rs, nil
	}
	one := func(key string) (*Rule, error) {
		raw, _ := o.Get(key)
		var x Rule
		if err := json.Unmarshal(raw, &x); err != nil {
			return nil, err
		}
		return &x, nil
	}
	var err error
	out := Rule{}
	switch {
	case has("all"):
		out.Kind = RuleAll
		out.Of, err = list("all")
	case has("any"):
		out.Kind = RuleAny
		out.Of, err = list("any")
	case has("not"):
		out.Kind = RuleNot
		out.Not, err = one("not")
	case has("if", "then"):
		out.Kind = RuleIf
		if out.If, err = one("if"); err == nil {
			out.Then, err = one("then")
		}
	case has("atLeast", "of"):
		out.Kind = RuleAtLeast
		raw, _ := o.Get("atLeast")
		if err = json.Unmarshal(raw, &out.N); err != nil || out.N < 0 {
			return errors.New("a rule's atLeast is a whole number of at least 0")
		}
		out.Of, err = list("of")
	default:
		return fmt.Errorf("a rule object is one of all, any, not, if/then or atLeast/of, not {%s}", strings.Join(keys, ", "))
	}
	if err != nil {
		return err
	}
	*r = out
	return nil
}

// Children are the rule's operands.
func (r Rule) Children() []Rule {
	switch r.Kind {
	case RuleAll, RuleAny, RuleAtLeast:
		return r.Of
	case RuleNot:
		if r.Not != nil {
			return []Rule{*r.Not}
		}
	case RuleIf:
		var out []Rule
		if r.If != nil {
			out = append(out, *r.If)
		}
		if r.Then != nil {
			out = append(out, *r.Then)
		}
		return out
	}
	return nil
}

// Leaves are the rule's unique leaf ids, in order of first appearance.
func (r Rule) Leaves() []string {
	seen := map[string]bool{}
	var out []string
	var walk func(Rule)
	walk = func(x Rule) {
		if x.Kind == RuleLeaf {
			if !seen[x.Leaf] {
				seen[x.Leaf] = true
				out = append(out, x.Leaf)
			}
			return
		}
		for _, c := range x.Children() {
			walk(c)
		}
	}
	walk(r)
	return out
}

// String is the rule in a short infix form, for people.
func (r Rule) String() string {
	join := func(sep string) string {
		parts := make([]string, len(r.Of))
		for i, c := range r.Of {
			parts[i] = c.String()
		}
		return "(" + strings.Join(parts, sep) + ")"
	}
	switch r.Kind {
	case RuleLeaf:
		return r.Leaf
	case RuleAll:
		return join(" AND ")
	case RuleAny:
		return join(" OR ")
	case RuleNot:
		if r.Not == nil {
			return "NOT ?"
		}
		return "NOT " + r.Not.String()
	case RuleIf:
		if r.If == nil || r.Then == nil {
			return "IF ? THEN ?"
		}
		return "(IF " + r.If.String() + " THEN " + r.Then.String() + ")"
	case RuleAtLeast:
		return fmt.Sprintf("AT LEAST %d OF %s", r.N, join(", "))
	}
	return "?"
}

// Check reports a rule that is not well formed, such as one that names a
// check that known does not have (when known is not nil).
func (r Rule) Check(known map[string]bool) error {
	switch r.Kind {
	case RuleLeaf:
		if r.Leaf == "" {
			return errors.New("a rule's leaf names a check")
		}
		if known != nil && !known[r.Leaf] {
			return fmt.Errorf("the rule names the check %q, which is not there", r.Leaf)
		}
		return nil
	case RuleAll, RuleAny, RuleAtLeast:
		if len(r.Of) == 0 {
			return fmt.Errorf("a rule's %s has at least one branch", r.Kind)
		}
		if r.Kind == RuleAtLeast && (r.N < 0 || r.N > len(r.Of)) {
			return fmt.Errorf("at least %d of %d branches can never hold", r.N, len(r.Of))
		}
	case RuleNot:
		if r.Not == nil {
			return errors.New("a not rule has its operand")
		}
	case RuleIf:
		if r.If == nil || r.Then == nil {
			return errors.New("an if rule has if and then")
		}
	default:
		return fmt.Errorf("a rule of kind %q", r.Kind)
	}
	for _, c := range r.Children() {
		if err := c.Check(known); err != nil {
			return err
		}
	}
	return nil
}

// EvaluateRule evaluates r against an async leaf checker. Each leaf id is
// checked at most once; branches of all, any and atLeast run in parallel;
// if/then checks if first and skips then when if is false.
func EvaluateRule(ctx context.Context, r Rule, check func(ctx context.Context, id string) (bool, error)) (bool, error) {
	type memo struct {
		once sync.Once
		v    bool
		err  error
	}
	var mu sync.Mutex
	memos := map[string]*memo{}
	leaf := func(id string) (bool, error) {
		mu.Lock()
		m, ok := memos[id]
		if !ok {
			m = &memo{}
			memos[id] = m
		}
		mu.Unlock()
		m.once.Do(func() { m.v, m.err = check(ctx, id) })
		return m.v, m.err
	}
	var eval func(Rule) (bool, error)
	parallel := func(rs []Rule) ([]bool, error) {
		out := make([]bool, len(rs))
		errs := make([]error, len(rs))
		var wg sync.WaitGroup
		for i, c := range rs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				out[i], errs[i] = eval(c)
			}()
		}
		wg.Wait()
		return out, errors.Join(errs...)
	}
	eval = func(x Rule) (bool, error) {
		switch x.Kind {
		case RuleLeaf:
			return leaf(x.Leaf)
		case RuleAll, RuleAny, RuleAtLeast:
			vs, err := parallel(x.Of)
			if err != nil {
				return false, err
			}
			n := 0
			for _, v := range vs {
				if v {
					n++
				}
			}
			switch x.Kind {
			case RuleAll:
				return n == len(vs), nil
			case RuleAny:
				return n > 0, nil
			}
			return n >= x.N, nil
		case RuleNot:
			if x.Not == nil {
				return false, errors.New("a not rule has its operand")
			}
			v, err := eval(*x.Not)
			return !v, err
		case RuleIf:
			if x.If == nil || x.Then == nil {
				return false, errors.New("an if rule has if and then")
			}
			v, err := eval(*x.If)
			if err != nil || !v {
				return true, err
			}
			return eval(*x.Then)
		}
		return false, fmt.Errorf("a rule of kind %q", x.Kind)
	}
	return eval(r)
}
