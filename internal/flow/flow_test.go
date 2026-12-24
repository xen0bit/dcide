package flow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/fakemodel"
)

// fakeAsk answers with the fake model: yes (0.9) when the text has "yes".
func fakeAsk(t *testing.T) (AskFunc, *atomic.Int64) {
	t.Helper()
	m, err := fakemodel.Open(context.Background(), d1.Options{})
	if err != nil {
		t.Fatal(err)
	}
	calls := new(atomic.Int64)
	return func(ctx context.Context, r Request) (*engine.Result, error) {
		calls.Add(1)
		return engine.Run(ctx, m, engine.Job{Questions: r.Questions, Sources: r.Sources})
	}, calls
}

func text(s string) []Input { return []Input{{Name: "text", Text: s}} }

func f64(v float64) *float64 { return &v }

func triage() *Flow {
	return &Flow{
		Name: "triage", Start: "start",
		Nodes: []Node{
			{ID: "start", Kind: KindStart, Next: "ask"},
			{ID: "ask", Kind: KindAsk, Questions: json.RawMessage(`{"urgent": {"type": "noul", "instructions": "Is it urgent?"}, "topic": {"type": "choice", "instructions": "What about?", "criteria": {"billing": null, "bug": null}}}`),
				Branches: []Branch{{When: []Cond{{Ref: "urgent", Is: "yes"}}, To: "bump"}}, Next: "route"},
			{ID: "bump", Kind: KindSet, Set: map[string]any{"priority": "high"}, Add: map[string]float64{"bumps": 1}, Next: "route"},
			{ID: "route", Kind: KindRule, Branches: []Branch{
				{When: []Cond{{Ref: "vars.priority", Is: "high"}, {Ref: "ask.topic", Is: "billing"}}, To: "escalate"},
			}, Next: "queue"},
			{ID: "escalate", Kind: KindEnd, Ending: "escalate"},
			{ID: "queue", Kind: KindEnd},
		},
	}
}

func TestRunBranches(t *testing.T) {
	ask, calls := fakeAsk(t)
	r := Runner{Ask: ask, Model: "fake"}
	run := r.Run(context.Background(), triage(), "", text("yes, now"))
	if run.Error != "" {
		t.Fatal(run.Error)
	}
	if run.Ending != "escalate" || strings.Join(run.PathIDs(), " ") != "start ask bump route escalate" {
		t.Fatalf("ending %q path %v", run.Ending, run.PathIDs())
	}
	if run.Vars["priority"] != "high" || run.Vars["bumps"] != 1.0 {
		t.Fatalf("vars %v", run.Vars)
	}
	if s := run.Steps[1]; s.Prob == nil || *s.Prob != 0.9 || s.Took != "urgent is yes" || s.Next != "bump" {
		t.Fatalf("ask step %+v", s)
	}
	if names := run.Steps[1].AnswerNames(); strings.Join(names, ",") != "urgent,topic" {
		t.Fatalf("answer order %v", names)
	}
	run = r.Run(context.Background(), triage(), "", text("not at all"))
	if run.Ending != "queue" || run.Steps[1].Took != "otherwise" {
		t.Fatalf("ending %q, took %q", run.Ending, run.Steps[1].Took)
	}
	if calls.Load() != 2 {
		t.Fatalf("%d asks, want 2", calls.Load())
	}
}

func TestForkAndReplay(t *testing.T) {
	ask, calls := fakeAsk(t)
	r := Runner{Ask: ask}
	first := r.Run(context.Background(), triage(), "", text("not urgent"))
	if first.Ending != "queue" {
		t.Fatal(first.Ending, first.Error)
	}
	// Replayed whole, nothing is asked.
	r.Script = first.Steps
	again := r.Run(context.Background(), triage(), "", text("not urgent"))
	if again.Ending != "queue" || calls.Load() != 1 || !again.Steps[1].Replayed {
		t.Fatalf("replay: %q after %d asks", again.Ending, calls.Load())
	}
	// The urgent answer edited to yes takes the other way.
	edited := json.RawMessage(`{"urgent": {"type": "noul", "noul": 0.95}, "topic": {"type": "choice", "choice": "billing", "confidence": 0.8, "probabilities": {"billing": 0.8, "bug": 0.2}}}`)
	script, err := Fork(first, 2, edited)
	if err != nil {
		t.Fatal(err)
	}
	r.Script = script
	forked := r.Run(context.Background(), triage(), "", text("not urgent"))
	if forked.Ending != "escalate" || !forked.Steps[1].Edited || calls.Load() != 1 {
		t.Fatalf("fork: %q %+v after %d asks", forked.Ending, forked.Steps[1], calls.Load())
	}
	if _, err := Fork(first, 1, edited); err == nil {
		t.Fatal("a start step's answers were edited")
	}
}

func TestCheck(t *testing.T) {
	if issues := triage().Check(); len(issues) != 0 {
		t.Fatalf("issues %v", issues)
	}
	f := triage()
	f.Node("ask").Branches[0].When[0].Is = "maybe"
	f.Node("route").Branches[0].When[1].Ref = "ask.nothing"
	f.Node("queue").Next = "start"
	f.Nodes = append(f.Nodes, Node{ID: "lost", Kind: KindSet, Next: "queue"})
	err := f.Err()
	for _, want := range []string{`never "maybe"`, `asks no question "nothing"`, "an end node goes nowhere"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q in %v", want, err)
		}
	}
	warned := false
	for _, is := range f.Check() {
		warned = warned || is.Node == "lost" && is.Warning
	}
	if !warned {
		t.Error("the unreached node was not warned of")
	}
}

func TestConditions(t *testing.T) {
	k := facts{answers: map[string]map[string]any{"n": {
		"spam":   map[string]any{"type": "noul", "noul": 0.2},
		"total":  map[string]any{"type": "number", "number": 120.0, "found": 0.9},
		"none":   map[string]any{"type": "number", "number": nil, "found": 0.1},
		"tone":   map[string]any{"type": "score", "score": 2.0, "confidence": 0.7, "legend": map[string]any{"0": "calm", "1": "terse", "2": "angry"}, "probabilities": map[string]any{"0": 0.1, "1": 0.2, "2": 0.7}},
		"tags":   map[string]any{"type": "choice", "choices": []any{"a"}, "probabilities": map[string]any{"a": 0.8, "b": 0.3}},
		"when":   map[string]any{"type": "date", "date": "2026-01-02", "found": 0.9},
		"logo":   map[string]any{"type": "box", "box": nil, "found": 0.2},
		"people": map[string]any{"type": "boxes", "boxes": []any{map[string]any{}, map[string]any{}}},
	}}, vars: map[string]any{"risk": 3.0, "flag": true}}
	yes, no := true, false
	cases := []struct {
		c    Cond
		want bool
	}{
		{Cond{Ref: "spam"}, false},
		{Cond{Ref: "spam", Is: "no"}, true},
		{Cond{Ref: "spam", Above: f64(0.1)}, true},
		{Cond{Ref: "spam", Not: true}, true},
		{Cond{Ref: "total", Above: f64(100)}, true},
		{Cond{Ref: "total", Below: f64(100)}, false},
		{Cond{Ref: "none", Found: &no}, true},
		{Cond{Ref: "none", Above: f64(0)}, false},
		{Cond{Ref: "tone", Is: "angry"}, true},
		{Cond{Ref: "tone", Above: f64(1.5)}, true},
		{Cond{Ref: "tags", Is: "a"}, true},
		{Cond{Ref: "tags", Is: "b"}, false},
		{Cond{Ref: "tags", Is: "b", Above: f64(0.25)}, false},
		{Cond{Ref: "when", Is: "2026-01-02"}, true},
		{Cond{Ref: "logo", Found: &yes}, false},
		{Cond{Ref: "people", Above: f64(1)}, true},
		{Cond{Ref: "vars.risk", Above: f64(2)}, true},
		{Cond{Ref: "vars.flag"}, true},
		{Cond{Ref: "vars.unset"}, false},
		{Cond{Ref: "vars.unset", Found: &no}, true},
		{Cond{Ref: "n.spam", Is: "yes"}, false},
	}
	for _, c := range cases {
		if got, _ := c.c.holds(k, "n"); got != c.want {
			t.Errorf("%s: %v, want %v", c.c, got, c.want)
		}
	}
}

func TestSubFlowAndSuite(t *testing.T) {
	dir := t.TempDir()
	child := New("child")
	if err := child.Save(filepath.Join(dir, "child.flow.json")); err != nil {
		t.Fatal(err)
	}
	parent := &Flow{Name: "parent", Start: "s", Nodes: []Node{
		{ID: "s", Kind: KindStart, Next: "c"},
		{ID: "c", Kind: KindFlow, Flow: "child.flow.json", Branches: []Branch{{When: []Cond{{Ref: "ending", Is: "yes"}}, To: "ok"}}, Next: "bad"},
		{ID: "ok", Kind: KindEnd},
		{ID: "bad", Kind: KindEnd},
	}}
	path := filepath.Join(dir, "parent.flow.json")
	if err := parent.Save(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("yes it is"), 0o644); err != nil {
		t.Fatal(err)
	}
	ask, _ := fakeAsk(t)
	r := Runner{Ask: ask, Model: "fake"}
	suite := &Suite{Flow: "parent.flow.json", Cases: []Case{
		{Name: "a", Inputs: []Input{{Path: "a.txt"}}, Expect: "ok"},
		{Name: "b", Inputs: []Input{{Text: "no"}}, Expect: "ok"},
	}}
	sp := filepath.Join(dir, "parent.tests.json")
	if err := suite.Save(sp); err != nil {
		t.Fatal(err)
	}
	s, err := LoadSuite(sp)
	if err != nil {
		t.Fatal(err)
	}
	f, err := LoadChecked(s.FlowPath(sp))
	if err != nil {
		t.Fatal(err)
	}
	var runs []*Run
	rep := RunSuite(context.Background(), s, sp, f, s.FlowPath(sp), r, 2, func(_ Result, run *Run) { runs = append(runs, run) })
	if rep.Passed != 1 || rep.Failed != 1 || !rep.Results[0].Pass || rep.Results[1].Got != "bad" {
		t.Fatalf("report %+v", rep)
	}
	if len(runs) != 2 || runs[0].Steps[1].Sub == nil {
		t.Fatalf("runs %v", runs)
	}
	h := History{Dir: t.TempDir()}
	for _, run := range runs {
		if err := h.Save(run); err != nil {
			t.Fatal(err)
		}
	}
	list, err := h.List(OfFlow(path, ""), 0)
	if err != nil || len(list) != 2 {
		t.Fatalf("list %v %v", list, err)
	}
	back, err := h.Load(list[0].ID)
	if err != nil || back.Flow == nil || len(back.Steps) != 3 {
		t.Fatalf("load %+v %v", back, err)
	}
	if err := h.SaveReport(sp, rep); err != nil {
		t.Fatal(err)
	}
	last, err := h.LastReport(sp)
	if err != nil || last.Passed != 1 {
		t.Fatal(last, err)
	}
	rep2 := *rep
	rep2.Results = append([]Result(nil), rep.Results...)
	rep2.Results[1] = Result{Case: "b", Expect: "ok", Got: "ok", Pass: true}
	ch := Changes(last, &rep2)
	if len(ch) != 1 || !ch[0].Fixed {
		t.Fatalf("changes %+v", ch)
	}
}

func TestRunErrors(t *testing.T) {
	r := Runner{Ask: func(context.Context, Request) (*engine.Result, error) { return nil, errors.New("boom") }}
	run := r.Run(context.Background(), triage(), "", text("x"))
	if !strings.Contains(run.Error, "boom") || run.Outcome() != "error" {
		t.Fatalf("%+v", run)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	run = r.Run(ctx, triage(), "", text("x"))
	if !run.Stopped || run.Outcome() != "stopped" {
		t.Fatalf("%+v", run)
	}
	loop := &Flow{Name: "loop", Start: "s", MaxSteps: 5, Nodes: []Node{
		{ID: "s", Kind: KindStart, Next: "a"}, {ID: "a", Kind: KindSet, Add: map[string]float64{"n": 1}, Next: "a"}, {ID: "e", Kind: KindEnd},
	}}
	run = r.Run(context.Background(), loop, "", text("x"))
	if !strings.Contains(run.Error, "max_steps") {
		t.Fatal(run.Error)
	}
	ask, _ := fakeAsk(t)
	f := triage()
	f.Node("ask").Inputs = []string{"other"}
	run = (&Runner{Ask: ask}).Run(context.Background(), f, "", text("x"))
	if !strings.Contains(run.Error, "no such input") {
		t.Fatal(run.Error)
	}
}

func TestExportsAndRename(t *testing.T) {
	f := triage()
	f.Layout(true)
	svg := f.SVG([]string{"start", "ask"})
	if !strings.Contains(svg, "urgent is yes") || !strings.Contains(f.DOT(), `"ask" -> "bump"`) {
		t.Fatal(svg)
	}
	if err := f.Rename("ask", "intake"); err != nil {
		t.Fatal(err)
	}
	if f.Node("start").Next != "intake" || f.Node("route").Branches[0].When[1].Ref != "intake.topic" {
		t.Fatalf("%+v", f.Nodes)
	}
	if err := f.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.Text(), "? urgent (noul): Is it urgent?") {
		t.Fatal(f.Text())
	}
}

// TestExamples checks every example flow and test set, and runs each set
// with the fake model, which reaches an ending for every case.
func TestExamples(t *testing.T) {
	exs := Examples()
	if len(exs) != 6 {
		t.Fatalf("%d examples", len(exs))
	}
	dir := t.TempDir()
	ask, _ := fakeAsk(t)
	for _, ex := range exs {
		p, err := CopyExample(ex.Name, dir, false)
		if err != nil {
			t.Fatal(err)
		}
		f, err := LoadChecked(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, is := range f.CheckFiles(p, nil) {
			t.Errorf("%s: %s", ex.Name, is)
		}
		sp := filepath.Join(filepath.Dir(p), ex.Tests)
		s, err := LoadSuite(sp)
		if err != nil {
			t.Fatal(err)
		}
		if s.FlowPath(sp) != p {
			t.Fatalf("%s tests %s", sp, s.FlowPath(sp))
		}
		endings := f.Endings()
		for _, c := range s.Cases {
			if !containsFold(endings, c.Expect) {
				t.Errorf("%s: case %s expects %q, which the flow never ends with (%v)", ex.Name, c.Name, c.Expect, endings)
			}
			for _, in := range ResolveInputs(c.Inputs, filepath.Dir(sp)) {
				if _, err := os.Stat(in.Path); err != nil && in.Data == nil {
					t.Error(err)
				}
			}
		}
		rep := RunSuite(context.Background(), s, sp, f, p, Runner{Ask: ask}, 2, nil)
		for _, r := range rep.Results {
			if r.Error != "" {
				t.Errorf("%s/%s: %s", ex.Name, r.Case, r.Error)
			}
		}
	}
	if _, err := CopyExample("nope", dir, false); err == nil {
		t.Fatal("a missing example was copied")
	}
}
