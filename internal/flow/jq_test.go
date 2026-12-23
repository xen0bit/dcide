package flow

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestJQ(t *testing.T) {
	k := findingFacts()
	k.inputs = []any{map[string]any{"file": "a.c"}}
	e := newEvaluator(context.Background())
	for src, want := range map[string]any{
		`[.vars.fs | group_by(.file)[] | {file: .[0].file, n: length}]`:                      []any{map[string]any{"file": "a.c", "n": 2.0}, map[string]any{"file": "b.c", "n": 2.0}},
		`[.vars.fs | range(length) as $i | range($i + 1; length) as $j | [$i, $j]] | length`: 6.0,
		`.answers["hunt-mem"].kind.choice + .inputs[0].file + .path[-1]`:                     "aa.cend",
		`.answers.never.q.noul`: nil,
		`100000000000000000000`: 1e20,
	} {
		got, err := e.jq(src, k)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, %v; want %#v", src, got, err, want)
		}
	}
	// It changes nothing it reads.
	if _, err := e.jq(`.vars.fs[0].file = "z"`, k); err != nil || k.vars["fs"].([]any)[0].(map[string]any)["file"] != "a.c" {
		t.Errorf("a program changed the variable it read: %v", err)
	}
	for src, want := range map[string]string{
		"":                   "write the jq program",
		".vars |":            "line 1",
		".vars.fs[]":         "more than one value",
		"empty":              "gave nothing",
		"now":                "no clock",
		"[inputs]":           ".inputs",
		"$ENV.HOME":          "environment",
		"env":                "environment",
		`def f: input; f`:    "one input",
		`import "a" as a; 1`: "no modules",
		`error("no good")`:   "no good",
		`.vars.fs | nope`:    "nope",
		`[1] | map(halt)`:    "end node",
		`{"a": debug}`:       "terminal",
	} {
		if _, err := e.jq(src, k); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", src, err, want)
		}
	}
}

func TestJQStops(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := newEvaluator(ctx).jq(`last(repeat(1))`, facts{}); err != context.DeadlineExceeded {
		t.Errorf("a program that loops, its run stopped: %v", err)
	}
	full := make(chan struct{})
	stop := watchHeap(1<<20, func() { close(full) })
	defer stop()
	keep := make([]byte, 64<<20)
	select {
	case <-full:
	case <-time.After(5 * time.Second):
		t.Error("the heap grew, and nothing said so")
	}
	keep[0] = 1
}

func jqFlow(program string) *Flow {
	return &Flow{Name: "f", Start: "s", Nodes: []Node{
		{ID: "s", Kind: KindStart, Next: "count"},
		{ID: "count", Kind: KindSet, Set: map[string]any{"n": 2.0}, Next: "ask"},
		{ID: "ask", Kind: KindAsk, Questions: []byte(`{"q": {"type": "noul", "instructions": "?"}}`), Next: "shape"},
		{ID: "shape", Kind: KindJQ, JQ: Lines(program), Into: "out", Let: map[string]string{"twice": "vars.n * 2"}, Next: "route"},
		{ID: "route", Kind: KindRule, Branches: []Branch{{When: []Cond{{Expr: "vars.out.p > 0.5"}}, To: "yes"}}, Next: "no"},
		{ID: "yes", Kind: KindEnd}, {ID: "no", Kind: KindEnd}}}
}

func TestJQNode(t *testing.T) {
	f := jqFlow("# what to route on\n{p: .answers.ask.q.noul,\n n: .vars.n}")
	if is := f.Check(); len(is) != 0 {
		t.Fatalf("check: %v", is)
	}
	b, err := f.Marshal()
	if err != nil || !strings.Contains(string(b), `"jq": [`) {
		t.Errorf("a program of lines is kept as lines: %s %v", b, err)
	}
	if f, err = Parse(b); err != nil {
		t.Fatal(err)
	}
	r := Runner{Fixed: map[string]any{"ask": map[string]any{"q": 0.9}}}
	run := r.Run(context.Background(), f, "", text("x"))
	if run.Ending != "yes" || !reflect.DeepEqual(run.Vars["out"], map[string]any{"p": 0.9, "n": 2.0}) {
		t.Errorf("ended %q with %v: %s", run.Ending, run.Vars, run.Error)
	}
	if s := run.Steps[3]; s.Set["out"] == nil || s.Set["twice"] != 4.0 {
		t.Errorf("the step says it set %v", s.Set)
	}
	if err := f.Rename("ask", "ask-it"); err != nil || !strings.Contains(string(f.Node("shape").JQ), `.answers["ask-it"].q.noul`) {
		t.Errorf("renamed: %s %v", f.Node("shape").JQ, err)
	}
	if is := f.Check(); len(is) != 0 {
		t.Errorf("check after renaming: %v", is)
	}
	if !strings.Contains(f.Text(), "out = jq:") {
		t.Errorf("text: %s", f.Text())
	}

	for program, want := range map[string]string{
		`.vars.typo`:               "nothing gives the variable typo a value",
		`{a: [.vars.typo]}`:        "variable typo",
		`.vars as $v | .vars.typo`: "variable typo",
		`.answers.ask.r`:           `asks no question "r"`,
		`.answers.nobody.q`:        `no node "nobody"`,
		`.findings`:                "has no .findings",
		`.vars.n | {a: .typo}`:     "",
		`{vars: {x: 1}} | .vars.x`: "",
		`[.vars.n] | map({findings: .}) | .[0].findings`: "",
		`. | .vars.typo`:                  "variable typo",
		`reduce .vars.typo as $x (0; .a)`: "variable typo",
	} {
		is := jqFlow(program).Check()
		switch {
		case want == "" && len(is) > 0:
			t.Errorf("%s: %v", program, is)
		case want != "" && (len(is) != 1 || !strings.Contains(is[0].Message, want)):
			t.Errorf("%s: %v, want %q", program, is, want)
		}
	}
}
