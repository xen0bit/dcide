package flow

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"runtime/metrics"
	"slices"
	"strings"
	"time"

	"github.com/itchyny/gojq"
)

// A jq node reshapes what the run knows with a jq program: it groups,
// joins and pairs up what expressions can only filter. The program gets
// {"vars", "answers", "inputs", "path"} as its input and gives one value.
// It reaches nothing else: no files, no modules, no environment, no clock.

// jqInput are the fields of a jq program's input.
var jqInput = []string{"vars", "answers", "inputs", "path"}

// jqBarred are jq's functions that would make a run depend on more than
// its answers, and what to say of each.
var jqBarred = map[string]string{
	"now": "a flow has no clock", "localtime": "a flow has no time zone", "strflocaltime": "a flow has no time zone",
	"input": "the program's one input is .", "inputs": "the program's one input is . (the run's files are .inputs)",
	"env": "a flow does not see the environment", "$ENV": "a flow does not see the environment",
	"input_filename": "the run's files are .inputs", "input_line_number": "the program's one input is .",
	"debug": "a flow has no terminal to write to", "stderr": "a flow has no terminal to write to",
	"halt": "end a run with an end node", "halt_error": "stop a run with error(\"why\")",
}

const (
	// jqTime bounds how long a program runs: one can loop for ever.
	jqTime = 30 * time.Second
	// jqMemory bounds what the heap grows by while it does.
	jqMemory = 1 << 30
)

// jqCompile parses and compiles a program.
func jqCompile(src string) (*gojq.Query, *gojq.Code, error) {
	if strings.TrimSpace(src) == "" {
		return nil, nil, errors.New("write the jq program")
	}
	q, err := gojq.Parse(src)
	if err != nil {
		var pe *gojq.ParseError
		if errors.As(err, &pe) {
			line := 1 + strings.Count(src[:min(max(pe.Offset, 0), len(src))], "\n")
			return nil, nil, fmt.Errorf("jq: line %d: %w", line, err)
		}
		return nil, nil, fmt.Errorf("jq: %w", err)
	}
	if len(q.Imports) > 0 {
		return nil, nil, errors.New("jq: a flow's program imports no modules")
	}
	for _, name := range jqCalls(q) {
		if why, ok := jqBarred[name]; ok {
			return nil, nil, fmt.Errorf("jq: %s is not for flows: %s", name, why)
		}
	}
	code, err := gojq.Compile(q)
	if err != nil {
		return nil, nil, fmt.Errorf("jq: %w", err)
	}
	return q, code, nil
}

// jq is the value a program gives.
func (e *evaluator) jq(src string, k facts) (any, error) {
	code := e.jqs[src]
	if code == nil {
		var err error
		if _, code, err = jqCompile(src); err != nil {
			return nil, err
		}
		e.jqs[src] = code
	}
	env, in := k.env(), map[string]any{}
	for _, name := range jqInput {
		// A copy, in the types jq knows.
		v, err := jsonValue(env[name])
		if err != nil {
			return nil, fmt.Errorf("jq: %s: %w", name, err)
		}
		in[name] = v
	}
	ctx, cancel := context.WithTimeoutCause(e.ctx, jqTime, fmt.Errorf("it ran for more than %d s: does it loop?", int(jqTime.Seconds())))
	defer cancel()
	ctx, tooMuch := context.WithCancelCause(ctx)
	defer tooMuch(nil)
	defer watchHeap(jqMemory, func() { tooMuch(errors.New("it takes too much memory")) })()

	it := code.RunWithContext(ctx, in)
	var out any
	for n := 0; ; n++ {
		v, ok := it.Next()
		if !ok {
			if n == 0 {
				return nil, errors.New("jq: the program gave nothing: give null, or put [ ] around it for a list")
			}
			break
		}
		if err, bad := v.(error); bad {
			if e.ctx.Err() != nil {
				return nil, e.ctx.Err()
			}
			if ctx.Err() != nil {
				err = context.Cause(ctx)
			}
			return nil, fmt.Errorf("jq: %w", err)
		}
		if n > 0 {
			return nil, errors.New("jq: the program gave more than one value: put [ ] around it for a list")
		}
		out = v
	}
	out, err := jsonValue(out)
	if err != nil {
		return nil, fmt.Errorf("jq: %w", err)
	}
	return out, nil
}

// watchHeap calls full once if the heap grows by more than limit before
// the function it gives is called.
func watchHeap(limit uint64, full func()) (stop func()) {
	read := func() uint64 {
		s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
		metrics.Read(s)
		if s[0].Value.Kind() != metrics.KindUint64 {
			return 0
		}
		return s[0].Value.Uint64()
	}
	done, began := make(chan struct{}), read()
	go func() {
		t := time.NewTicker(20 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if read() > began+limit {
					full()
					return
				}
			}
		}
	}()
	return func() { close(done) }
}

// bigNumber is a jq integer too large for an int.
func bigNumber(x *big.Int) float64 {
	f, _ := new(big.Float).SetInt(x).Float64()
	return f
}

// jqWalk calls query for every part of a program, with whether its input
// is still the program's own, and call for every function it names. What it
// cannot tell it takes for another input.
type jqWalk struct {
	term func(t *gojq.Term, own bool)
}

func (w jqWalk) query(q *gojq.Query, own bool) {
	if q == nil {
		return
	}
	for _, d := range q.FuncDefs {
		w.query(d.Body, false)
	}
	w.walkTerm(q.Term, own)
	w.query(q.Left, own)
	right := own
	switch q.Op {
	case gojq.OpPipe:
		right = own && (len(q.Patterns) > 0 || q.Left != nil && q.Left.Term != nil && q.Left.Term.Type == gojq.TermTypeIdentity && len(q.Left.Term.SuffixList) == 0)
	case gojq.OpModify:
		right = false
	}
	for _, p := range q.Patterns {
		w.pattern(p)
	}
	w.query(q.Right, right)
}

func (w jqWalk) pattern(p *gojq.Pattern) {
	if p == nil {
		return
	}
	for _, a := range p.Array {
		w.pattern(a)
	}
	for _, o := range p.Object {
		w.str(o.KeyString, false)
		w.query(o.KeyQuery, false)
		w.pattern(o.Val)
	}
}

func (w jqWalk) str(s *gojq.String, own bool) {
	if s != nil {
		for _, q := range s.Queries {
			w.query(q, own)
		}
	}
}

func (w jqWalk) index(i *gojq.Index, own bool) {
	if i != nil {
		w.str(i.Str, own)
		w.query(i.Start, own)
		w.query(i.End, own)
	}
}

func (w jqWalk) walkTerm(t *gojq.Term, own bool) {
	if t == nil {
		return
	}
	w.term(t, own)
	w.index(t.Index, own)
	if t.Func != nil {
		for _, a := range t.Func.Args {
			w.query(a, false) // map's sees each item, first's the input
		}
	}
	if t.Object != nil {
		for _, kv := range t.Object.KeyVals {
			w.str(kv.KeyString, own)
			w.query(kv.KeyQuery, own)
			w.query(kv.Val, own)
		}
	}
	if t.Array != nil {
		w.query(t.Array.Query, own)
	}
	if t.Unary != nil {
		w.walkTerm(t.Unary.Term, own)
	}
	w.str(t.Str, own)
	if t.If != nil {
		w.query(t.If.Cond, own)
		w.query(t.If.Then, own)
		for _, e := range t.If.Elif {
			w.query(e.Cond, own)
			w.query(e.Then, own)
		}
		w.query(t.If.Else, own)
	}
	if t.Try != nil {
		w.query(t.Try.Body, own)
		w.query(t.Try.Catch, false)
	}
	if t.Reduce != nil {
		w.query(t.Reduce.Query, own)
		for _, p := range t.Reduce.Patterns {
			w.pattern(p)
		}
		w.query(t.Reduce.Start, own)
		w.query(t.Reduce.Update, false)
	}
	if t.Foreach != nil {
		w.query(t.Foreach.Query, own)
		for _, p := range t.Foreach.Patterns {
			w.pattern(p)
		}
		w.query(t.Foreach.Start, own)
		w.query(t.Foreach.Update, false)
		w.query(t.Foreach.Extract, false)
	}
	if t.Label != nil {
		w.query(t.Label.Body, own)
	}
	w.query(t.Query, own)
	for _, s := range t.SuffixList {
		w.index(s.Index, own)
	}
}

// jqCalls are the functions a program names, but those it defines.
func jqCalls(q *gojq.Query) []string {
	var out []string
	w := jqWalk{term: func(t *gojq.Term, _ bool) {
		if t.Func != nil {
			out = append(out, t.Func.Name)
		}
	}}
	w.query(q, true)
	return out
}

// jqRefs are what a program names of its input for certain: .vars.name,
// .answers.node.question. Names of its input that it has not are wrong.
func jqRefs(q *gojq.Query) (refs []exprRef, wrong []string) {
	w := jqWalk{term: func(t *gojq.Term, own bool) {
		if !own || t.Type != gojq.TermTypeIndex || t.Index == nil {
			return
		}
		root, ok := jqKey(t.Index)
		if !ok {
			return
		}
		if !slices.Contains(jqInput, root) {
			wrong = append(wrong, root)
			return
		}
		if root != "vars" && root != "answers" {
			return
		}
		var names []string
		for _, s := range t.SuffixList {
			name, ok := jqKey(s.Index)
			if !ok {
				break
			}
			names = append(names, name)
		}
		if len(names) > 0 {
			refs = append(refs, exprRef{root: root, names: names, text: root + "." + strings.Join(names, ".")})
		}
	}}
	w.query(q, true)
	return refs, wrong
}

// jqKey is the field an index names: .name, ."name" or .["name"].
func jqKey(i *gojq.Index) (string, bool) {
	switch {
	case i == nil || i.IsSlice:
		return "", false
	case i.Name != "":
		return i.Name, true
	case i.Str != nil && i.Str.Queries == nil:
		return i.Str.Str, true
	case i.Start != nil && i.Start.Term != nil && i.Start.Term.Str != nil && i.Start.Term.Str.Queries == nil && len(i.Start.Term.SuffixList) == 0:
		return i.Start.Term.Str.Str, true
	}
	return "", false
}

// renameInJQ is a program with .answers.from as .answers.to.
func renameInJQ(src, from, to string) string {
	key := "." + to
	if !validVar(to) || to[0] >= '0' && to[0] <= '9' {
		key = `["` + to + `"]`
	}
	f := regexp.QuoteMeta(from)
	re := regexp.MustCompile(`\.answers(\.` + f + `\b|\."` + f + `"|\.?\["` + f + `"\])`)
	return re.ReplaceAllLiteralString(src, ".answers"+key)
}
