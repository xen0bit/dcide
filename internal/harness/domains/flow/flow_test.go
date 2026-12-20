package flow

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/harness/deciders"
)

func triage(t *testing.T) (*File, json.RawMessage) {
	t.Helper()
	f, raw, err := Open("triage")
	if err != nil {
		t.Fatal(err)
	}
	return f, raw
}

func TestTriageCheck(t *testing.T) {
	f, _ := triage(t)
	if issues := f.Check(); len(issues) != 0 {
		t.Fatalf("issues %v", issues)
	}
	if err := New("x").Err(); err != nil {
		t.Fatal(err)
	}
}

func TestCheckFindsProblems(t *testing.T) {
	f := New("x")
	f.Nodes[1].Next = "nowhere"
	f.Nodes = append(f.Nodes, Node{ID: "lost", Kind: KindEnd}, Node{ID: "odd", Kind: "teleport"})
	var msgs []string
	for _, i := range f.Check() {
		msgs = append(msgs, i.String())
	}
	all := strings.Join(msgs, "\n")
	for _, want := range []string{`ask: its next port goes to "nowhere"`, "warning: lost: no path", `odd: no node kind "teleport"`} {
		if !strings.Contains(all, want) {
			t.Errorf("issues lack %q:\n%s", want, all)
		}
	}
}

func run(t *testing.T, pick func([]string) string, p float64, id string) (Outcome, *deciders.Fake) {
	t.Helper()
	f, raw := triage(t)
	d, err := Domain(f, raw)
	if err != nil {
		t.Fatal(err)
	}
	fake := &deciders.Fake{Policy: deciders.Answering(p, pick)}
	r, err := harness.RunnerOf(d).Run(context.Background(), filepath.Join("examples", "cases", id), fake, harness.CaseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Result.Ended != harness.Done {
		t.Fatalf("ended %s: %s", r.Result.Ended, r.Result.Error)
	}
	var o Outcome
	if err := json.Unmarshal(r.Outcome, &o); err != nil {
		t.Fatal(err)
	}
	return o, fake
}

func TestTriageRuns(t *testing.T) {
	o, fake := run(t, func(ls []string) string { return ls[0] }, 0.9, "billing-angry")
	if o.Result != "sorted" || o.Vars["team"] != "billing" || o.Vars["escalate"] != true {
		t.Fatalf("outcome %+v", o)
	}
	review, _ := o.Vars["review"].(map[string]any)
	if review["result"] != "checked" {
		t.Fatalf("review %v", o.Vars["review"])
	}
	// read, route, and the child's tone question.
	if n := len(fake.Requests()); n != 3 {
		t.Fatalf("%d requests", n)
	}
	o, _ = run(t, func(ls []string) string { return ls[len(ls)-1] }, 0.1, "feature-idea")
	if o.Vars["team"] != "product" || o.Vars["escalate"] != nil {
		t.Fatalf("outcome %+v", o)
	}
}

func TestViewShowsPaths(t *testing.T) {
	f, _ := triage(t)
	m := NewMachine(f, f.Start, map[string]any{"ticket": "hi", "secret": "x"})
	s, err := m.Initial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	v, err := m.View(context.Background(), s, 1000, 3)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(v.State)
	if !strings.Contains(string(b), `"input.ticket":"hi"`) || strings.Contains(string(b), "secret") {
		t.Fatalf("view %s", b)
	}
}

func TestSetLoopIsBounded(t *testing.T) {
	f := &File{Name: "loop", Start: "s", Limits: harness.Limits{WindowShare: 0.9}, Nodes: []Node{
		{ID: "s", Kind: KindStart, Next: "a"},
		{ID: "a", Kind: KindSet, Add: map[string]float64{"n": 1}, Next: "a"},
	}}
	if _, err := NewMachine(f, "s", nil).Initial(context.Background()); err == nil || !strings.Contains(err.Error(), "loops") {
		t.Fatalf("err %v", err)
	}
}

func TestRuleLeaves(t *testing.T) {
	f := &File{Name: "r", Start: "s", Limits: harness.Limits{WindowShare: 0.9}, Nodes: []Node{
		{ID: "s", Kind: KindStart, Next: "r"},
		{ID: "r", Kind: KindRule, Rule: &harness.Rule{Kind: harness.RuleAll, Of: []harness.Rule{{Kind: harness.RuleLeaf, Leaf: "input.color=red"}, {Kind: harness.RuleLeaf, Leaf: "input.n"}}}, Yes: "y", No: "n"},
		{ID: "y", Kind: KindEnd},
		{ID: "n", Kind: KindEnd},
	}}
	if err := f.Err(); err != nil {
		t.Fatal(err)
	}
	s, err := NewMachine(f, "s", map[string]any{"color": "red", "n": 0.7}).Initial(context.Background())
	if err != nil || !s.Done || s.Result != "y" {
		t.Fatalf("state %+v %v", s, err)
	}
	s, _ = NewMachine(f, "s", map[string]any{"color": "red", "n": 0.2}).Initial(context.Background())
	if s.Result != "n" {
		t.Fatalf("state %+v", s)
	}
}
