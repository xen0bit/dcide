package flow

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/xen0bit/dcide/internal/d1/prompt"
)

// Cond is one test of a branch, on an answer or a variable.
//
// Ref names what is tested: a question of the node itself ("spam"), a
// question an earlier node asked ("triage.spam"), a variable ("vars.risk"),
// or a sub-flow node's ending ("ending", or "check.ending").
//
// Every field given must hold, and Not turns the result over:
//
//   - Is: a yes-or-no answer is "yes" or "no" (yes at a probability of 0.5
//     or more); a choice is that option (or, for a multiple choice, has
//     it); a score is that level; a text, date or number reads that; a
//     variable or an ending equals it.
//   - Above and Below: the answer's number is over or under them. That is
//     the probability of yes, the probability of the option Is names (or
//     the choice's confidence), the score's level counted from 0, the
//     number read or estimated, the count of boxes, a box's found
//     probability, or a variable's number.
//   - Found: a read (text, number, date) or a box was found, or not.
//   - Answered: what is tested is there, or not: a question that was
//     asked, a variable that is set. Ref can also be a node, which the run
//     passed through or not.
//
// Any other condition on something that is not there fails, so with Not it
// holds: "not (dedup.same is yes)" of a node that never ran does.
//
// A choice is the option Is names when that is the likeliest, however
// unlikely; with Above too, only when it is that probable.
//
// Expr is a condition of its own: an expression, which holds when it is
// true. It takes no Ref.
//
// A condition with none of them holds for an answer of yes, a choice
// made, a read found, and a variable that is set and not false, 0 or "".
type Cond struct {
	Ref   string   `json:"ref"`
	Is    string   `json:"is,omitempty"`
	Above *float64 `json:"above,omitempty"`
	Below *float64 `json:"below,omitempty"`
	Found *bool    `json:"found,omitempty"`
	Not   bool     `json:"not,omitempty"`

	Answered *bool  `json:"answered,omitempty"`
	Expr     string `json:"expr,omitempty"`
}

func num(f float64) string { return strconv.FormatFloat(f, 'g', -1, 64) }

// String is the condition as words: "spam is yes", "total above 100".
func (c Cond) String() string {
	if c.Expr != "" {
		if c.Not {
			return "not (" + c.Expr + ")"
		}
		return c.Expr
	}
	var parts []string
	if c.Is != "" {
		parts = append(parts, "is "+c.Is)
	}
	if c.Above != nil {
		parts = append(parts, "above "+num(*c.Above))
	}
	if c.Below != nil {
		parts = append(parts, "below "+num(*c.Below))
	}
	if c.Found != nil {
		if *c.Found {
			parts = append(parts, "found")
		} else {
			parts = append(parts, "not found")
		}
	}
	if c.Answered != nil {
		if *c.Answered {
			parts = append(parts, "answered")
		} else {
			parts = append(parts, "not answered")
		}
	}
	s := c.Ref
	if len(parts) > 0 {
		s += " " + strings.Join(parts, ", ")
	}
	if c.Not {
		s = "not (" + s + ")"
	}
	return s
}

// splitRef is a ref's node ("" for the node's own question, "vars" for a
// variable) and name.
func splitRef(ref string) (node, name string) {
	if a, b, ok := strings.Cut(ref, "."); ok {
		return a, b
	}
	return "", ref
}

// checkCond says what is wrong with a condition of node n, or "".
func checkCond(f *Flow, n Node, c Cond, asked map[string][]QuestionType) string {
	if c.Expr != "" {
		if c.Ref != "" || c.Is != "" || c.Above != nil || c.Below != nil || c.Found != nil || c.Answered != nil {
			return "a condition with an expr has nothing else but not"
		}
		return "" // checkExprs checks it
	}
	if c.Answered != nil && !*c.Answered && (c.Is != "" || c.Above != nil || c.Below != nil || c.Found != nil) {
		return fmt.Sprintf("%s: what was not answered has no value to test", c.Ref)
	}
	if c.testsNode(f, n) {
		return ""
	}
	if strings.TrimSpace(c.Ref) == "" {
		return "a condition names what it tests"
	}
	node, name := splitRef(c.Ref)
	if node == "vars" {
		if !validVar(name) {
			return fmt.Sprintf("%q is not a variable", c.Ref)
		}
		return ""
	}
	if name == "ending" && (node == "" && n.Kind == KindFlow || node != "" && f.Node(node) != nil && f.Node(node).Kind == KindFlow) {
		return ""
	}
	owner := n
	if node != "" {
		o := f.Node(node)
		if o == nil {
			return fmt.Sprintf("%s: no node %q", c.Ref, node)
		}
		owner = *o
	}
	if owner.Kind == KindEach {
		if slices.Contains(eachAnswers, name) && name != "endings" && name != "errors" {
			return ""
		}
		return fmt.Sprintf("%s: %s is an each node, whose answers to test are count, failed and collected", c.Ref, owner.ID)
	}
	if owner.Kind == KindFlow {
		if validVar(name) {
			return "" // a variable of the sub-flow's, or its result
		}
		return fmt.Sprintf("%s: %q is not a variable of the sub-flow's", c.Ref, name)
	}
	if owner.Kind != KindAsk {
		if node == "" {
			return fmt.Sprintf("%q: a %s node asks nothing; name a node's question as NODE.%s, or a variable as vars.%s", c.Ref, n.Kind, name, name)
		}
		return fmt.Sprintf("%s: %s asks nothing", c.Ref, node)
	}
	qs := asked[owner.ID]
	if qs == nil {
		return "" // the node's questions say what is wrong
	}
	for _, q := range qs {
		if q.Name != name {
			continue
		}
		if c.Is != "" && len(q.Values) > 0 && !containsFold(q.Values, c.Is) {
			return fmt.Sprintf("%s is never %q: it is %s", c.Ref, c.Is, strings.Join(q.Values, ", "))
		}
		if c.Found != nil && !(q.Type == prompt.Text || q.Type == prompt.Number || q.Type == prompt.Date || q.Type == prompt.Box || q.Type == prompt.Boxes) {
			return fmt.Sprintf("%s is a %s question; only reads and boxes are found or not", c.Ref, q.Type)
		}
		return ""
	}
	return fmt.Sprintf("%s asks no question %q", owner.ID, name)
}

func containsFold(xs []string, s string) bool {
	for _, x := range xs {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// facts are what a run knows so far: each node's answers, and the
// variables.
type facts struct {
	answers map[string]map[string]any
	vars    map[string]any
	// path are the nodes passed, inputs the run's as expressions see them,
	// and ending how it ended, once it has.
	path   []string
	inputs []any
	ending string
	// more is what a test's assertions can name besides.
	more map[string]any
}

// lookup is what a condition of node at tests.
func (k facts) lookup(at, ref string) (any, bool) {
	node, name := splitRef(ref)
	if node == "vars" {
		v, ok := k.vars[name]
		return v, ok
	}
	if node == "" {
		node = at
	}
	a, ok := k.answers[node][name]
	return a, ok
}

// holds reports whether c holds for node at, with the probability behind
// it when there is one (-1 when not).
func (c Cond) holds(k facts, at string) (bool, float64) {
	v, ok := k.lookup(at, c.Ref)
	ok, p := c.test(v, ok)
	if c.Not {
		ok = !ok
		if p >= 0 {
			p = 1 - p
		}
	}
	return ok, p
}

// test is the condition, without Not, on a value (ok false: there is none).
func (c Cond) test(v any, present bool) (bool, float64) {
	if c.Answered != nil {
		if present != *c.Answered {
			return false, -1
		}
		if c.Is == "" && c.Above == nil && c.Below == nil && c.Found == nil {
			return true, -1
		}
	}
	if !present {
		return c.Found != nil && !*c.Found, -1
	}
	a, isAnswer := v.(map[string]any)
	if !isAnswer || a["type"] == nil {
		return c.testValue(v)
	}
	typ, _ := a["type"].(string)
	var value float64
	hasValue := false
	prob := -1.0
	found := true
	isMatch := true
	switch typ {
	case prompt.Noul:
		p, _ := toNum(a["noul"])
		value, hasValue, prob = p, true, p
		if c.Is != "" {
			yes := p >= 0.5
			switch strings.ToLower(c.Is) {
			case "yes", "true":
				isMatch = yes
			case "no", "false":
				isMatch, prob = !yes, 1-p
			default:
				isMatch = false
			}
		} else {
			isMatch = p >= 0.5
		}
	case prompt.Choice:
		probs, _ := a["probabilities"].(map[string]any)
		if chosen, multiple := a["choices"].([]any); multiple {
			if c.Is != "" {
				isMatch = false
				for _, x := range chosen {
					if s, _ := x.(string); strings.EqualFold(s, c.Is) {
						isMatch = true
					}
				}
				if p, ok := probFold(probs, c.Is); ok {
					value, hasValue, prob = p, true, p
				}
			} else {
				isMatch = len(chosen) > 0
			}
			break
		}
		choice, _ := a["choice"].(string)
		conf, _ := toNum(a["confidence"])
		value, hasValue, prob = conf, true, conf
		if c.Is != "" {
			isMatch = strings.EqualFold(choice, c.Is)
			if p, ok := probFold(probs, c.Is); ok {
				value, prob = p, p
			}
		}
	case prompt.Score:
		s, _ := toNum(a["score"])
		value, hasValue = s, true
		conf, _ := toNum(a["confidence"])
		prob = conf
		if c.Is != "" {
			legend, _ := a["legend"].(map[string]any)
			level, _ := legend[strconv.Itoa(int(math.Round(s)))].(string)
			isMatch = strings.EqualFold(level, c.Is)
			if probs, ok := a["probabilities"].(map[string]any); ok {
				for k, l := range legend {
					if ls, _ := l.(string); strings.EqualFold(ls, c.Is) {
						if p, ok := toNum(probs[k]); ok {
							prob = p
						}
					}
				}
			}
		}
	case prompt.Number:
		n, ok := toNum(a[prompt.Number])
		value, hasValue = n, ok
		found = ok
		if f, ok := toNum(a["found"]); ok {
			prob = f
		}
		if c.Is != "" {
			want, err := strconv.ParseFloat(strings.TrimSpace(c.Is), 64)
			isMatch = ok && err == nil && n == want
		}
	case prompt.Text, prompt.Date:
		s, ok := a[typ].(string)
		found = ok
		if f, ok := toNum(a["found"]); ok {
			prob = f
		}
		if c.Is != "" {
			isMatch = ok && strings.EqualFold(strings.TrimSpace(s), strings.TrimSpace(c.Is))
		} else {
			isMatch = ok
		}
	case prompt.Box:
		f, _ := toNum(a["found"])
		found = a["box"] != nil && f >= 0.5
		value, hasValue, prob = f, true, f
		isMatch = found
	case prompt.Boxes:
		boxes, _ := a["boxes"].([]any)
		value, hasValue = float64(len(boxes)), true
		found = len(boxes) > 0
		isMatch = found
	default:
		return false, -1
	}
	if c.Found != nil {
		if found != *c.Found {
			return false, prob
		}
		if c.Is == "" && c.Above == nil && c.Below == nil {
			return true, prob
		}
	}
	if c.Is != "" || c.Above == nil && c.Below == nil && c.Found == nil {
		if !isMatch {
			return false, prob
		}
	}
	if c.Above != nil && !(hasValue && value > *c.Above) {
		return false, prob
	}
	if c.Below != nil && !(hasValue && value < *c.Below) {
		return false, prob
	}
	return true, prob
}

// testValue tests a variable's value, or an ending.
func (c Cond) testValue(v any) (bool, float64) {
	if c.Found != nil {
		set := v != nil
		if set != *c.Found {
			return false, -1
		}
	}
	n, isNum := toNum(v)
	if c.Is != "" {
		switch x := v.(type) {
		case bool:
			want := strings.EqualFold(c.Is, "true") || strings.EqualFold(c.Is, "yes")
			if x != want {
				return false, -1
			}
		case string:
			if !strings.EqualFold(strings.TrimSpace(x), strings.TrimSpace(c.Is)) {
				return false, -1
			}
		default:
			want, err := strconv.ParseFloat(c.Is, 64)
			if !isNum || err != nil || n != want {
				return false, -1
			}
		}
	}
	if c.Above != nil && !(isNum && n > *c.Above) {
		return false, -1
	}
	if c.Below != nil && !(isNum && n < *c.Below) {
		return false, -1
	}
	if c.Is == "" && c.Above == nil && c.Below == nil && c.Found == nil {
		return truthy(v), -1
	}
	return true, -1
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	}
	if n, ok := toNum(v); ok {
		return n != 0
	}
	return true
}

func probFold(probs map[string]any, key string) (float64, bool) {
	for k, p := range probs {
		if strings.EqualFold(k, key) {
			return toNum(p)
		}
	}
	return 0, false
}

func toNum(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	}
	return 0, false
}

// testsNode reports whether c tests that a node ran, rather than an answer.
func (c Cond) testsNode(f *Flow, n Node) bool {
	if c.Answered == nil || strings.Contains(c.Ref, ".") || f.Node(c.Ref) == nil {
		return false
	}
	return !slices.ContainsFunc(n.QuestionTypes(), func(q QuestionType) bool { return q.Name == c.Ref })
}

// evalCond is whether c holds for node at, the probability behind it (-1
// for none), and, when it does not, what there was instead.
func (e *evaluator) evalCond(c Cond, k facts, at string) (bool, float64, string, error) {
	if c.Expr != "" {
		v, err := e.eval(c.Expr, k, nil)
		if err != nil {
			return false, -1, "", err
		}
		ok, isBool := v.(bool)
		if !isBool {
			return false, -1, "", fmt.Errorf("%s: a condition is true or false, not %s", clipText(c.Expr, 80), clipText(orNil(v), 40))
		}
		return ok != c.Not, -1, exprValues(e, c.Expr, k), nil
	}
	v, present := k.lookup(at, c.Ref)
	if !present && c.Answered != nil && !strings.Contains(c.Ref, ".") && slices.Contains(k.path, c.Ref) {
		present = true // the node itself
	}
	ok, p := c.test(v, present)
	if c.Not {
		ok = !ok
		if p >= 0 {
			p = 1 - p
		}
	}
	return ok, p, describe(v, present, c.Is), nil
}

func orNil(v any) string {
	if v == nil {
		return "nil"
	}
	return show(v)
}

// exprValues are what the things src names were: "vars.n = 3, ...".
func exprValues(e *evaluator, src string, k facts) string {
	refs, err := exprRefs(src)
	if err != nil {
		return ""
	}
	var parts []string
	for _, r := range refs {
		s := "not passed"
		text := r.text
		if r.root == "visited" {
			if slices.Contains(k.path, r.names[0]) {
				s = "passed"
			}
		} else {
			v := k.env()[r.root]
			there := true
			for _, n := range r.names {
				switch m := v.(type) {
				case map[string]any:
					v, there = m[n]
				default:
					v, there = nil, false
				}
			}
			if s = describe(v, there, ""); !there && r.root == "vars" {
				s = "not set"
			}
		}
		if p := text + ": " + s; !slices.Contains(parts, p) {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "; ")
}

// describe is a value in a few words, for saying why a test failed.
func describe(v any, present bool, opt string) string {
	if !present {
		return "never answered"
	}
	a, ok := v.(map[string]any)
	if !ok || a["type"] == nil {
		return clipText(orNil(v), 80)
	}
	pct := func(p float64) string { return strconv.FormatFloat(math.Round(p*100)/100, 'g', -1, 64) }
	switch a["type"] {
	case prompt.Noul:
		p, _ := toNum(a["noul"])
		if p >= 0.5 {
			return "yes at " + pct(p)
		}
		return "no, yes at " + pct(p)
	case prompt.Choice:
		s := show(a["choice"])
		if c, ok := a["choices"]; ok {
			s = show(c)
		} else if p, ok := toNum(a["confidence"]); ok {
			s += " at " + pct(p)
		}
		if p, ok := prob(v, opt); opt != "" && ok && !strings.EqualFold(opt, show(a["choice"])) {
			s += ", " + opt + " at " + pct(p)
		}
		return s
	case prompt.Score:
		s, _ := toNum(a["score"])
		return show(plainAnswer(v)) + " (level " + pct(s) + ")"
	case prompt.Box, prompt.Boxes:
		if n, ok := a["boxes"].([]any); ok {
			return strconv.Itoa(len(n)) + " found"
		}
	default:
		if x := plainAnswer(v); x != nil {
			return clipText(show(x), 80)
		}
	}
	if a["box"] != nil {
		return "found"
	}
	f, _ := toNum(a["found"])
	return "not found, " + pct(f) + " likely there"
}

// plainAnswer is an answer's value without how likely it is.
func plainAnswer(v any) any {
	a, ok := v.(map[string]any)
	if !ok {
		return v
	}
	typ, _ := a["type"].(string)
	switch typ {
	case "":
		return v
	case prompt.Noul:
		p, _ := toNum(a["noul"])
		return p >= 0.5
	case prompt.Choice:
		if c, ok := a["choices"]; ok {
			return c
		}
		return a["choice"]
	case prompt.Score:
		s, _ := toNum(a["score"])
		if legend, ok := a["legend"].(map[string]any); ok {
			return legend[strconv.Itoa(int(math.Round(s)))]
		}
		return s
	}
	return a[typ]
}
