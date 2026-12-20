package gui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/harness/deciders"
	"github.com/xen0bit/dcide/internal/harness/domains"
)

func TestJSONNodeKeepsOrderAndEdits(t *testing.T) {
	in := `{"z": 1, "a": {"y": [1, 2.50, "x"], "b": null}, "t": true}`
	n, err := parseJSON([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"z\": 1,\n  \"a\": {\n    \"y\": [\n      1,\n      2.50,\n      \"x\"\n    ],\n    \"b\": null\n  },\n  \"t\": true\n}\n"
	if got := string(n.encode()); got != want {
		t.Fatalf("encode:\n%s\nwant\n%s", got, want)
	}
	y := n.at(keyPath(pathKey([]int{1, 0})))
	if y == nil || y.key != "y" || y.kind != "array" {
		t.Fatalf("at: %+v", y)
	}
	if err := y.kids[2].setText("string", `quo"te`); err != nil {
		t.Fatal(err)
	}
	if err := n.get("z").setText("number", "nope"); err == nil {
		t.Error("a number field took text")
	}
	if err := n.get("t").setText("json", `{"k": [1]}`); err != nil || n.get("t").kind != "object" || n.get("t").key != "t" {
		t.Errorf("json: %v %+v", err, n.get("t"))
	}
	if !strings.Contains(string(n.encode()), `"quo\"te"`) {
		t.Errorf("string escape: %s", n.encode())
	}
	if _, err := parseJSON([]byte(`{"a": 1} 2`)); err == nil {
		t.Error("took trailing data")
	}
}

func TestDiffLines(t *testing.T) {
	a := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	b := []string{"a", "b", "c", "D", "e", "f", "g", "h", "i"}
	got := strings.Join(diffLines(a, b), "|")
	want := "  …|  b|  c|- d|+ D|  e|  f|  g|  h|+ i"
	if got != want {
		t.Errorf("diff = %s\nwant   %s", got, want)
	}
	if d := diffLines(a, a); len(d) != 1 || !strings.Contains(d[0], "nothing") {
		t.Errorf("same: %v", d)
	}
}

func TestFENBoard(t *testing.T) {
	b := fenBoard("rnbqkbnr/pppppppp/8/8/4P3/8/PPPP1PPP/RNBQKBNR b KQkq e3 0 1")
	if b[0][4] != 'k' || b[7][4] != 'K' || b[4][4] != 'P' || b[6][4] != 0 {
		t.Errorf("board: %q", b)
	}
	if f, r, ok := square("e4"); !ok || f != 4 || r != 4 {
		t.Errorf("square e4: %d %d %v", f, r, ok)
	}
}

func TestKindsAndChecks(t *testing.T) {
	dir := t.TempDir()
	for _, s := range domains.All() {
		if _, err := s.CopyExamples(filepath.Join(dir, s.Name)); err != nil {
			t.Fatal(err)
		}
	}
	for path, kind := range map[string]string{
		"flow/flows/triage.json":                       kindFlow,
		"flow/sets/flow-triage.json":                   kindSet,
		"flow/cases/billing-angry/case.json":           kindCase,
		"rubric-judge/inputs/memo-summary/rubric.json": kindRubric,
	} {
		p := filepath.Join(dir, path)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := fileKindOf(p, b); got != kind {
			t.Errorf("%s: kind %s, want %s", path, got, kind)
		}
		if is := checkKind(kind, p, b); len(is) > 0 {
			t.Errorf("%s: %v", path, is)
		}
	}
	set := filepath.Join(dir, "flow/sets/flow-triage.json")
	is := checkKind(kindSet, set, []byte(`{"name": "x", "cases": "../cases", "ids": ["billing-angry", "nope"]}`))
	if len(is) != 1 || !strings.Contains(is[0].text, "nope") {
		t.Errorf("missing case: %v", is)
	}
	is = checkKind(kindFlow, "f.json", []byte(`{"domain": "flow", "name": "x", "start": "s", "nodes": [{"id": "s", "kind": "start", "next": "gone"}]}`))
	if len(is) == 0 {
		t.Error("a flow wired to no node checked out")
	}
	if is := checkKind(kindCase, filepath.Join(dir, "x/case.json"), []byte(`{"domain": "flow", "id": 3}`)); len(is) == 0 {
		t.Error("a bad case checked out")
	}
	if is := checkKind(kindJSON, "x.json", []byte(`{`)); len(is) != 1 {
		t.Errorf("bad JSON: %v", is)
	}
}

func TestFirstAnswersAnswersOnce(t *testing.T) {
	fake, err := deciders.FakeNamed("no")
	if err != nil {
		t.Fatal(err)
	}
	qs := harness.Q("ok", harness.BoolQuestion("ok?", "yes", "no"))
	d := &firstAnswers{Decider: fake, answers: harness.Answers{"ok": harness.BoolAnswer(1)}}
	for i, want := range []float64{1, 0} {
		res, err := d.Decide(context.Background(), harness.Request{Questions: qs})
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Answers["ok"].Probability; (got > 0.5) != (want > 0.5) {
			t.Errorf("call %d: P(yes) %v", i, got)
		}
	}
}
