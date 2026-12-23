package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"slices"
	"strings"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/parser"
	"github.com/expr-lang/expr/types"
	"github.com/expr-lang/expr/vm"
	"github.com/itchyny/gojq"
)

// Expressions compute what conditions and constants cannot: a severity from
// two answers, a count, a list of findings filtered and sorted. They are
// written in expr-lang/expr's language, over a run's JSON values, and have
// no way to change anything or to loop for ever.
//
// Reading a field of something missing gives nil rather than an error, as
// most of a flow's nodes do not run in any one run; comparing nil with a
// number is still an error, which ?? answers: (answers.a.q.noul ?? 0) > 0.5.

// exprNames are what every expression can name.
var exprNames = []string{"vars", "answers", "inputs", "path", "ending"}

// testNames are what a test's assertions can name besides.
var testNames = []string{"result", "outputs", "error"}

// maxTicks bounds the predicate calls of one expression: lists filtered
// inside lists.
const maxTicks = 5_000_000

// maxText bounds the text a template makes.
const maxText = 16 << 20

// evaluator runs one run's expressions. It is not for several goroutines.
type evaluator struct {
	ctx      context.Context
	programs map[string]*vm.Program
	jqs      map[string]*gojq.Code
	k        facts
	ticks    int
	// text is the text of the input called name, and which part of it, in
	// characters, is read.
	text func(name string) (t *inputText, from, to int, err error)
	// pieces cuts what an item reads into items of up to size characters
	// that fit the model; none when it is no longer than that.
	pieces func(item any, size, over int) ([]any, error)
	// sized is the largest size an expression gave windows.
	sized int
	// lineSized is a size too small to be of characters, when one was given.
	lineSized float64
	// runs are an each node's runs, for a test's assertions.
	runs func(node string) []any
}

func newEvaluator(ctx context.Context) *evaluator {
	return &evaluator{ctx: ctx, programs: map[string]*vm.Program{}, jqs: map[string]*gojq.Code{}}
}

// tolerant makes every field access give nil when what it is read from is
// nil, has a field of a list refused, which would otherwise be nil too, and
// has each call of a predicate counted.
type tolerant struct{}

func (tolerant) Visit(n *ast.Node) {
	switch m := (*n).(type) {
	case *ast.MemberNode:
		if !m.Method {
			if _, named := m.Property.(*ast.StringNode); named {
				m.Node = &ast.CallNode{Callee: &ast.IdentifierNode{Value: fieldName}, Arguments: []ast.Node{m.Node, m.Property}}
			}
			m.Optional = true
			ast.Patch(n, &ast.ChainNode{Node: m})
		}
	case *ast.PredicateNode:
		m.Node = &ast.CallNode{Callee: &ast.IdentifierNode{Value: tickName}, Arguments: []ast.Node{m.Node}}
	}
}

const (
	tickName  = "__tick"
	fieldName = "__fields"
)

// hasFields is v, unless it is a list, which has items and no fields.
func hasFields(a ...any) (any, error) {
	if v := reflect.ValueOf(a[0]); v.IsValid() && v.Kind() == reflect.Slice {
		return nil, fmt.Errorf("a list has no field %s, its items may: map(list, .%s), or list[0].%s for the first one's", show(a[1]), show(a[1]), show(a[1]))
	}
	return a[0], nil
}

// compile checks an expression that can name extras too.
func (e *evaluator) compile(src string, extras ...string) (*vm.Program, error) {
	if strings.TrimSpace(src) == "" {
		return nil, errors.New("the expression is empty")
	}
	key := strings.Join(extras, ",") + "\x00" + src
	if p, ok := e.programs[key]; ok {
		return p, nil
	}
	env := types.Map{}
	for _, n := range slices.Concat(exprNames, extras) {
		env[n] = types.Any
	}
	opts := []expr.Option{expr.Env(env), expr.Patch(tolerant{}), expr.DisableBuiltin("now")}
	opts = append(opts, e.functions()...)
	p, err := expr.Compile(src, opts...)
	if err != nil {
		return nil, exprError(src, err)
	}
	e.programs[key] = p
	return p, nil
}

// exprError is an error of an expression on one line, with the hints its
// two commonest causes need.
func exprError(src string, err error) error {
	msg, _, _ := strings.Cut(err.Error(), "\n")
	switch {
	case strings.Contains(msg, "<nil>"):
		msg += "; something it reads is missing (a node that did not run, a variable not set): give it a value with ??, as in (x ?? 0)"
	case strings.Contains(msg, "index out of range"):
		msg += "; look before you take an item that may not be there: len(list) > 0 ? list[0] : nil"
	case strings.Contains(msg, `unexpected token Operator(":")`):
		msg += "; inside map or filter, an object needs braces of its own: map(list, { {\"a\": .a} })"
	}
	return fmt.Errorf("%s: %s", clipText(src, 80), msg)
}

// eval is an expression's value, as JSON has it.
func (e *evaluator) eval(src string, k facts, extra map[string]any) (any, error) {
	p, err := e.compile(src, sortedKeys(extra)...)
	if err != nil {
		return nil, err
	}
	env := k.env()
	for n, v := range extra {
		env[n] = v
	}
	e.k, e.ticks = k, 0
	v, err := expr.Run(p, env)
	if err != nil {
		if e.ctx.Err() != nil {
			return nil, e.ctx.Err()
		}
		return nil, exprError(src, err)
	}
	out, err := jsonValue(v)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", clipText(src, 80), err)
	}
	return out, nil
}

// env is what expressions see of a run.
func (k facts) env() map[string]any {
	answers := make(map[string]any, len(k.answers))
	for n, a := range k.answers {
		answers[n] = a
	}
	path := make([]any, len(k.path))
	for i, p := range k.path {
		path[i] = p
	}
	vars := k.vars
	if vars == nil {
		vars = map[string]any{}
	}
	inputs := k.inputs
	if inputs == nil {
		inputs = []any{}
	}
	env := map[string]any{"vars": vars, "answers": answers, "inputs": inputs, "path": path, "ending": k.ending}
	for n, v := range k.more {
		env[n] = v
	}
	return env
}

// function is one the expressions have besides expr's own.
type function struct {
	name string
	// use is how it is called, and help what it gives.
	use, help string
	typ       any
	call      func(e *evaluator, args []any) (any, error)
	// tests are those only a test's assertions have.
	tests bool
}

// functions, in the order the guide lists them.
var functions []function

func init() {
	functions = []function{
		{name: "yes", use: "yes(answer)", help: "whether a yes-or-no answer is yes; false when it was never asked", typ: new(func(any) bool),
			call: func(_ *evaluator, a []any) (any, error) { p, _ := prob(a[0], ""); return p >= 0.5, nil }},
		{name: "value", use: "value(answer)", help: "an answer's plain value: true or false, the option, the level's name, the number, the text; nil when never asked or not found", typ: new(func(any) any),
			call: func(_ *evaluator, a []any) (any, error) { return plainAnswer(a[0]), nil }},
		{name: "prob", use: `prob(answer) or prob(answer, "option")`, help: "the probability of yes, of an option or level, or of what was chosen; 0 when never asked", typ: new(func(any, ...string) float64),
			call: func(_ *evaluator, a []any) (any, error) {
				opt := ""
				if len(a) > 1 {
					opt, _ = a[1].(string)
				}
				p, _ := prob(a[0], opt)
				return p, nil
			}},
		{name: "visited", use: `visited("node")`, help: "whether the run passed through a node", typ: new(func(string) bool),
			call: func(e *evaluator, a []any) (any, error) {
				n, _ := a[0].(string)
				return slices.Contains(e.k.path, n), nil
			}},
		{name: "passes", use: `passes("a", "b", ...)`, help: "whether the run passed through these nodes in this order, others between them or not", typ: new(func(...string) bool),
			call: func(e *evaluator, a []any) (any, error) {
				i := 0
				for _, p := range e.k.path {
					if i < len(a) && a[i] == any(p) {
						i++
					}
				}
				return i == len(a), nil
			}},
		{name: "overlaps", use: "overlaps(a, b)", help: "whether two line ranges meet: [from, to] pairs, or anything with lines (an answer, a finding); of two with a file, only in the same one", typ: new(func(any, any) bool),
			call: func(_ *evaluator, a []any) (any, error) { return overlap(a[0], a[1]), nil }},
		{name: "dedupe", use: `dedupe(list, "file", "lines", ...)`, help: "the list with repeats merged into the first of each: records alike in every field named (lines are alike when they overlap); the ones merged are kept in its duplicates", typ: new(func(any, ...string) []any),
			call: func(_ *evaluator, a []any) (any, error) { return dedupe(a[0], a[1:]) }},
		{name: "countBy", use: `countBy(list, "field")`, help: "how many records have each value of a field: {\"high\": 2, \"low\": 5}", typ: new(func(any, string) map[string]any),
			call: func(_ *evaluator, a []any) (any, error) { return countBy(a[0], a[1]) }},
		{name: "merge", use: "merge(a, b, ...)", help: "one object with the fields of all, a later one's over an earlier's", typ: new(func(...any) map[string]any),
			call: func(_ *evaluator, a []any) (any, error) {
				out := map[string]any{}
				for _, x := range a {
					if x == nil {
						continue
					}
					m, err := object(x)
					if err != nil {
						return nil, fmt.Errorf("merge: %w", err)
					}
					for k, v := range m {
						out[k] = v
					}
				}
				return out, nil
			}},
		{name: "windows", use: "windows(inputs)", help: "each file as pieces that fit the model, for an each node to run over: {\"file\", \"window\": [first line, last line]}, and \"chars\": [from, to] too when a long line is cut. Pieces are up to 3000 characters and overlap by a tenth; windows(inputs, size, overlap) sets both, in characters", typ: new(func(any, ...int) []any),
			call: func(e *evaluator, a []any) (any, error) { return e.windows(a) }},
		{name: "snippet", use: "snippet(file, lines) or snippet(file, lines, around)", help: "lines [from, to] of an input's text, with around more on each side", typ: new(func(any, any, ...int) string),
			call: func(e *evaluator, a []any) (any, error) { return e.snippet(a) }},
		{name: "fixed", use: "fixed(number, digits)", help: "a number written with so many decimals", typ: new(func(any, int) string),
			call: func(_ *evaluator, a []any) (any, error) {
				n, ok := number(a[0])
				d, _ := number(a[1])
				if !ok || d < 0 || d > 20 {
					return nil, errors.New("fixed takes a number, and 0 to 20 decimals")
				}
				return fmt.Sprintf("%.*f", int(d), n), nil
			}},
		{name: "keys", typ: new(func(any) []any), use: "keys(object)", help: "an object's keys, sorted",
			call: func(_ *evaluator, a []any) (any, error) { return pairs(a[0], 0) }},
		{name: "values", typ: new(func(any) []any), use: "values(object)", help: "its values, in the order of its keys",
			call: func(_ *evaluator, a []any) (any, error) { return pairs(a[0], 1) }},
		{name: "toPairs", typ: new(func(any) []any), use: "toPairs(object)", help: "its [key, value] pairs, in the order of its keys",
			call: func(_ *evaluator, a []any) (any, error) { return pairs(a[0], 2) }},
		{name: "runs", use: `runs("node")`, help: "in a test's assertions: an each or sub-flow node's runs, {\"item\", \"ending\", \"path\", \"answers\", \"vars\", \"result\", \"error\"} each", typ: new(func(string) []any), tests: true,
			call: func(e *evaluator, a []any) (any, error) {
				n, _ := a[0].(string)
				if e.runs == nil {
					return nil, errors.New("runs is for a test's assertions")
				}
				return e.runs(n), nil
			}},
	}
}

func (e *evaluator) functions() []expr.Option {
	out := []expr.Option{expr.Function(tickName, func(a ...any) (any, error) {
		e.ticks++
		if e.ticks > maxTicks {
			return nil, errors.New("it goes over too many items")
		}
		if e.ticks%1024 == 0 && e.ctx.Err() != nil {
			return nil, e.ctx.Err()
		}
		return a[0], nil
	}, new(func(any) any)), expr.Function(fieldName, hasFields, new(func(any, string) any))}
	for _, f := range functions {
		out = append(out, expr.Function(f.name, func(a ...any) (any, error) { return f.call(e, a) }, f.typ))
	}
	return out
}

// --- values ----------------------------------------------------------------

// jsonValue is v as decoding its JSON would give it, so that a run computes
// the same from its record as it did at first.
func jsonValue(v any) (any, error) {
	switch x := v.(type) {
	case nil, bool, string:
		return v, nil
	case json.Number:
		f, err := x.Float64()
		return f, err
	case *big.Int:
		return bigNumber(x), nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, fmt.Errorf("the result is not a number (%v): is something divided by 0?", x)
		}
		return x, nil
	}
	r := reflect.ValueOf(v)
	switch r.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(r.Int()), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(r.Uint()), nil
	case reflect.Float32:
		return jsonValue(r.Float())
	case reflect.Slice, reflect.Array:
		out := make([]any, r.Len())
		for i := range out {
			x, err := jsonValue(r.Index(i).Interface())
			if err != nil {
				return nil, err
			}
			out[i] = x
		}
		return out, nil
	case reflect.Map:
		out := make(map[string]any, r.Len())
		for it := r.MapRange(); it.Next(); {
			x, err := jsonValue(it.Value().Interface())
			if err != nil {
				return nil, err
			}
			out[show(it.Key().Interface())] = x
		}
		return out, nil
	}
	return nil, fmt.Errorf("the result is a %T, not a JSON value", v)
}

// show is a value as text: a template's, or a key.
func show(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		return fmt.Sprint(x)
	}
	if n, ok := number(v); ok {
		return num(n)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// number is v's, whatever type of number it is.
func number(v any) (float64, bool) {
	if f, ok := toNum(v); ok {
		return f, true
	}
	if v == nil {
		return 0, false
	}
	r := reflect.ValueOf(v)
	switch {
	case r.CanInt():
		return float64(r.Int()), true
	case r.CanUint():
		return float64(r.Uint()), true
	case r.CanFloat():
		return r.Float(), true
	}
	return 0, false
}

func object(v any) (map[string]any, error) {
	j, err := jsonValue(v)
	if err != nil {
		return nil, err
	}
	m, ok := j.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s is not an object", clipText(show(j), 40))
	}
	return m, nil
}

func list(v any) ([]any, error) {
	if v == nil {
		return []any{}, nil
	}
	j, err := jsonValue(v)
	if err != nil {
		return nil, err
	}
	l, ok := j.([]any)
	if !ok {
		return nil, fmt.Errorf("%s is not a list", clipText(show(j), 40))
	}
	return l, nil
}

// pairs are an object's keys (0), values (1) or both (2), by key.
func pairs(v any, what int) (any, error) {
	if v == nil {
		return []any{}, nil
	}
	m, err := object(v)
	if err != nil {
		return nil, err
	}
	out := []any{}
	for _, k := range sortedKeys(m) {
		switch what {
		case 0:
			out = append(out, k)
		case 1:
			out = append(out, m[k])
		default:
			out = append(out, []any{k, m[k]})
		}
	}
	return out, nil
}

func countBy(v, field any) (any, error) {
	l, err := list(v)
	if err != nil {
		return nil, fmt.Errorf("countBy: %w", err)
	}
	f, _ := field.(string)
	out := map[string]any{}
	for _, x := range l {
		m, _ := x.(map[string]any)
		k := show(m[f])
		if m[f] == nil {
			k = "none"
		}
		n, _ := toNum(out[k])
		out[k] = n + 1
	}
	return out, nil
}

// linesOf is a [from, to] pair, or the lines of what has them.
func linesOf(v any) (from, to float64, ok bool) {
	if m, isMap := v.(map[string]any); isMap {
		v = m["lines"]
	}
	if v == nil {
		return 0, 0, false
	}
	r := reflect.ValueOf(v)
	if r.Kind() != reflect.Slice || r.Len() != 2 {
		return 0, 0, false
	}
	a, okA := number(r.Index(0).Interface())
	b, okB := number(r.Index(1).Interface())
	return a, b, okA && okB
}

func overlap(a, b any) bool {
	if ma, ok := a.(map[string]any); ok {
		if mb, ok := b.(map[string]any); ok && ma["file"] != nil && mb["file"] != nil && ma["file"] != mb["file"] {
			return false
		}
	}
	a0, a1, okA := linesOf(a)
	b0, b1, okB := linesOf(b)
	return okA && okB && a0 <= b1 && b0 <= a1
}

func dedupe(v any, fields []any) (any, error) {
	l, err := list(v)
	if err != nil {
		return nil, fmt.Errorf("dedupe: %w", err)
	}
	if len(fields) == 0 {
		return nil, errors.New(`dedupe: name the fields that make two records the same, as in dedupe(vars.findings, "file", "lines")`)
	}
	alike := func(a, b map[string]any) bool {
		for _, f := range fields {
			name, _ := f.(string)
			if name == "lines" {
				if !overlap(a["lines"], b["lines"]) {
					return false
				}
			} else if !reflect.DeepEqual(a[name], b[name]) {
				return false
			}
		}
		return true
	}
	out := []any{}
	for _, x := range l {
		m, ok := x.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("dedupe: %s is not a record", clipText(show(x), 40))
		}
		merged := false
		for _, y := range out {
			first := y.(map[string]any)
			if alike(first, m) {
				dups, _ := first["duplicates"].([]any)
				first["duplicates"] = append(dups, m)
				merged = true
				break
			}
		}
		if !merged {
			out = append(out, m) // jsonValue made m a copy
		}
	}
	return out, nil
}

// prob is the probability in an answer: of opt, or of what was answered.
func prob(v any, opt string) (float64, bool) {
	a, _ := v.(map[string]any)
	if a == nil {
		return 0, false
	}
	if p, ok := toNum(a["noul"]); ok {
		if strings.EqualFold(opt, "no") {
			return 1 - p, true
		}
		return p, true
	}
	probs, _ := a["probabilities"].(map[string]any)
	if opt != "" {
		if legend, ok := a["legend"].(map[string]any); ok {
			for i, l := range legend {
				if s, _ := l.(string); strings.EqualFold(s, opt) {
					return toNum(probs[i])
				}
			}
		}
		return probFold(probs, opt)
	}
	for _, f := range []string{"confidence", "found"} {
		if p, ok := toNum(a[f]); ok {
			return p, true
		}
	}
	return 0, false
}

// --- what an expression names ----------------------------------------------

// exprRef is something of the run an expression names: answers.node,
// answers.node.question.field, vars.name, or visited("node").
type exprRef struct {
	root  string // "answers", "vars" or "visited"
	names []string
	// from and to are where the first name is written, in characters.
	from, to int
	// text is the reference as it would be written.
	text string
}

// exprRefs are what src names.
func exprRefs(src string) ([]exprRef, error) {
	tree, err := parser.Parse(src)
	if err != nil {
		return nil, exprError(src, err)
	}
	w := &refWalker{}
	ast.Walk(&tree.Node, w)
	// answers.a.b holds answers.a: only the longest of each is told.
	var out []exprRef
	for i, r := range w.refs {
		longest := true
		for j, o := range w.refs {
			if i != j && o.root == r.root && o.from == r.from && len(o.names) > len(r.names) {
				longest = false
			}
		}
		if longest {
			out = append(out, r)
		}
	}
	return out, nil
}

type refWalker struct{ refs []exprRef }

func (w *refWalker) Visit(n *ast.Node) {
	switch m := (*n).(type) {
	case *ast.CallNode:
		id, ok := m.Callee.(*ast.IdentifierNode)
		if !ok || id.Value != "visited" && id.Value != "passes" && id.Value != "runs" {
			return
		}
		for _, a := range m.Arguments {
			if s, ok := a.(*ast.StringNode); ok {
				w.refs = append(w.refs, exprRef{root: "visited", names: []string{s.Value}, from: s.Location().From, to: s.Location().To, text: s.Value})
			}
		}
	case *ast.MemberNode:
		var names []string
		var first *ast.StringNode
		var at ast.Node = m
		for {
			if c, ok := at.(*ast.ChainNode); ok {
				at = c.Node
				continue
			}
			x, ok := at.(*ast.MemberNode)
			if !ok {
				break
			}
			s, ok := x.Property.(*ast.StringNode)
			if !ok {
				return // answers[expr], or a list's item
			}
			names, first, at = append([]string{s.Value}, names...), s, x.Node
		}
		id, ok := at.(*ast.IdentifierNode)
		if !ok || id.Value != "answers" && id.Value != "vars" {
			return
		}
		w.refs = append(w.refs, exprRef{root: id.Value, names: names, from: first.Location().From, to: first.Location().To, text: id.Value + "." + strings.Join(names, ".")})
	}
}

// renameNode is src with the node from called to.
func renameNode(src, from, to string) string {
	refs, err := exprRefs(src)
	if err != nil {
		return src
	}
	slices.SortFunc(refs, func(a, b exprRef) int { return b.from - a.from })
	r := []rune(src)
	seen := map[int]bool{}
	for _, x := range refs {
		if x.root == "vars" || x.names[0] != from || seen[x.from] || x.to > len(r) {
			continue
		}
		seen[x.from] = true
		q, _ := json.Marshal(to)
		start, with := x.from, string(q)
		if c := r[x.from]; c != '"' && c != '\'' && c != '`' { // answers.from
			with = to
			if !validVar(to) || to[0] >= '0' && to[0] <= '9' {
				with = "[" + string(q) + "]"
				for start > 0 && r[start-1] != '.' {
					start--
				}
				start--
			}
		}
		r = slices.Concat(r[:start], []rune(with), r[x.to:])
	}
	return string(r)
}
