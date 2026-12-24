package flow

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// runs is a flow whose nodes run others, by name, each on the way to the
// end, and which results in what they gave, after its own mark.
func runs(mark string, names ...string) *Flow {
	f := &Flow{Name: mark, Start: "start", Result: `"` + mark + `"`, Nodes: []Node{{ID: "start", Kind: KindStart, Next: "end"}, {ID: "end", Kind: KindEnd}}}
	at := &f.Nodes[0]
	for i, name := range names {
		id := string(rune('a' + i))
		at.Next = id
		f.Nodes = append(f.Nodes, Node{ID: id, Kind: KindFlow, Flow: name, Next: "end"})
		at = &f.Nodes[len(f.Nodes)-1]
		f.Result += " + answers." + id + ".result"
	}
	return f
}

func write(t *testing.T, dir string, files map[string]*Flow) {
	t.Helper()
	for name, f := range files {
		if err := f.Save(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
}

// alone is f, which it checks is whole, read again with no file near it.
func alone(t *testing.T, f *Flow) *Flow {
	t.Helper()
	b, err := f.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if f, err = Parse(b); err != nil {
		t.Fatal(err)
	}
	for _, i := range f.CheckFiles("", NotGiven) {
		t.Errorf("bundle: %s", i)
	}
	return f
}

func TestBundleRunsAsItsFiles(t *testing.T) {
	outside := t.TempDir()
	for name, c := range map[string]struct {
		files map[string]*Flow
		want  string
	}{
		"one deep":       {map[string]*Flow{"top.flow.json": runs("t", "s.flow.json", "v.flow.json"), "s.flow.json": runs("s"), "v.flow.json": runs("v")}, "tsv"},
		"shared, nested": {map[string]*Flow{"top.flow.json": runs("t", "s.flow.json", "v.flow.json"), "s.flow.json": runs("s", "h.flow.json"), "v.flow.json": runs("v", "h.flow.json"), "h.flow.json": runs("h")}, "tshvh"},
		// Two files called x, and one that is met deeper before the top's own.
		"namesakes": {map[string]*Flow{"top.flow.json": runs("t", "lib/s.flow.json", "x.flow.json"), "x.flow.json": runs("x"), "lib/s.flow.json": runs("s", "x.flow.json"), "lib/x.flow.json": runs("y")}, "tsyx"},
		"folders":   {map[string]*Flow{"top.flow.json": runs("t", "lib/s.flow.json"), "lib/s.flow.json": runs("s", "../x.flow.json"), "x.flow.json": runs("x")}, "tsx"},
		// A file of its own does not see what the flow that runs it holds.
		"embedded namesake": {map[string]*Flow{"top.flow.json": func() *Flow {
			f := runs("t", "s.flow.json", "x.flow.json")
			f.Subflows = map[string]*Flow{"x.flow.json": runs("e")}
			return f
		}(), "s.flow.json": runs("s", "x.flow.json"), "x.flow.json": runs("x")}, "tsxe"},
		"absolute": {map[string]*Flow{"top.flow.json": runs("t", filepath.Join(outside, "x.flow.json"), "x.flow.json"), "x.flow.json": runs("x")}, "tax"},
	} {
		t.Run(name, func(t *testing.T) {
			write(t, outside, map[string]*Flow{"x.flow.json": runs("a")})
			dir := t.TempDir()
			write(t, dir, c.files)
			p := filepath.Join(dir, "top.flow.json")
			f, err := Load(p)
			if err != nil {
				t.Fatal(err)
			}
			if run := (&Runner{}).Run(context.Background(), f, p, nil); run.Result != c.want {
				t.Errorf("files gave %v (%s), not %s", run.Result, run.Error, c.want)
			}
			b, _, err := f.Bundle(p, nil, nil, "")
			if err != nil {
				t.Fatal(err)
			}
			b = alone(t, b)
			if run := (&Runner{Load: NotGiven}).Run(context.Background(), b, "", nil); run.Result != c.want {
				t.Errorf("bundled gave %v (%s), not %s", run.Result, run.Error, c.want)
			}
			if text, _ := b.Marshal(); strings.Contains(string(text), outside) {
				t.Errorf("the bundle says where it was made: %s", text)
			}
			again, _, err := b.Bundle("", NotGiven, nil, "")
			if err != nil {
				t.Fatal(err)
			}
			if x, y := must(b.Marshal()), must(again.Marshal()); x != y {
				t.Errorf("bundling a bundle changed it:\n%s\n%s", x, y)
			}
		})
	}
}

func must(b []byte, err error) string {
	if err != nil {
		panic(err)
	}
	return string(b)
}

func TestBundleCycle(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]*Flow{"a.flow.json": runs("a", "b.flow.json"), "b.flow.json": runs("b", "a.flow.json")})
	p := filepath.Join(dir, "a.flow.json")
	f, _ := Load(p)
	b, _, err := f.Bundle(p, nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	b = alone(t, b)
	if run := (&Runner{Load: NotGiven}).Run(context.Background(), b, "", nil); !strings.Contains(run.Error, "nest more than") {
		t.Errorf("a flow that runs itself: %q %s", run.Ending, run.Error)
	}
}

// TestMissingSubflows names every flow that is not there before anything
// is asked, and finds those given with the flow.
func TestMissingSubflows(t *testing.T) {
	f := runs("t", "s.flow.json", "v.flow.json")
	f.Subflows = map[string]*Flow{"s.flow.json": runs("s", "lib/h.flow.json")}
	if got := f.Missing("", NotGiven); !slices.Equal(got, []string{"lib/h.flow.json", "v.flow.json"}) {
		t.Errorf("missing %v", got)
	}
	run := (&Runner{Load: NotGiven}).Run(context.Background(), f, "", nil)
	for _, want := range []string{"a/a: missing sub-flow lib/h.flow.json", "b: missing sub-flow v.flow.json"} {
		if !strings.Contains(run.Error, want) || len(run.Steps) != 0 {
			t.Errorf("no %q in %q, after %d steps", want, run.Error, len(run.Steps))
		}
	}
	p := filepath.Join(t.TempDir(), "t.flow.json")
	if run = (&Runner{}).Run(context.Background(), f, p, nil); !strings.Contains(run.Error, "there is no file "+filepath.Join(filepath.Dir(p), "v.flow.json")) {
		t.Errorf("by file: %s", run.Error)
	}
	if _, _, err := f.Bundle(p, nil, nil, ""); err == nil || !strings.Contains(err.Error(), "missing sub-flow") {
		t.Errorf("bundled without them: %v", err)
	}
	// Given by their files' names; what is embedded comes first.
	subs := map[string]*Flow{"h.flow.json": runs("h"), "v.flow.json": runs("v", "w.flow.json"), "w.flow.json": runs("w"), "s.flow.json": runs("no"), "unused.flow.json": runs("u")}
	g := alone(t, f.With(subs))
	if run = (&Runner{Load: NotGiven}).Run(context.Background(), g, "", nil); run.Result != "tshvw" {
		t.Errorf("with them: %v %s", run.Result, run.Error)
	}
	if len(f.Subflows) != 1 {
		t.Error("With changed the flow it was called on")
	}
	// The run's record is whole: it goes on, or again, by itself.
	if run = (&Runner{Load: NotGiven, Script: run.Steps}).Run(context.Background(), run.Flow, "", nil); run.Result != "tshvw" {
		t.Errorf("again: %v %s", run.Result, run.Error)
	}
}

func TestCheckEmbedded(t *testing.T) {
	bad := runs("s")
	bad.Nodes[0].Next = "nowhere"
	f := runs("t", "s.flow.json")
	f.Subflows = map[string]*Flow{"s.flow.json": bad, "extra.flow.json": runs("x"), "none.flow.json": nil}
	got := ""
	for _, i := range f.Check() {
		got += i.String() + "\n"
	}
	for _, want := range []string{"a: s.flow.json: start:", "warning: subflows: no node runs extra.flow.json", "none.flow.json is empty"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in %s", want, got)
		}
	}
	if f.Err() == nil {
		t.Error("a flow whose sub-flow does not run has no error")
	}
}

// TestBundleExample shares the review-repo example as one file, tests and
// all: its test set holds with nothing beside it, fixed answers in the
// flows it runs included, and the built-in bundle is what this makes.
func TestBundleExample(t *testing.T) {
	dir := t.TempDir()
	p, err := CopyExample("review-repo", dir, false)
	if err != nil {
		t.Fatal(err)
	}
	f, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	sp := filepath.Join(filepath.Dir(p), "review-repo.tests.json")
	suite, err := LoadSuite(sp)
	if err != nil {
		t.Fatal(err)
	}
	b, notes, err := f.Bundle(p, nil, suite, sp)
	if err != nil || len(notes) > 0 {
		t.Fatal(notes, err)
	}
	if got := slices.Sorted(maps.Keys(b.Subflows)); !slices.Equal(got, []string{"recheck.flow.json", "scan.flow.json"}) {
		t.Errorf("holds %v", got)
	}
	if len(b.Inputs) != 4 || b.Inputs[0].Name != "repo/src/net/greet.c" || b.Inputs[0].Path != "" {
		t.Errorf("inputs %+v", b.Inputs)
	}
	// The built-in bundle is this one, by another name.
	shipped := b.Clone()
	shipped.Name = "review-repo-bundle"
	shipped.Summary = "The review-repo example as one file, as dcide flow export --bundle --tests makes it: the flows it runs, its sample files and its tests are all in it."
	const built = "examples/review-repo-bundle/review-repo-bundle.flow.json"
	if os.Getenv("DCIDE_UPDATE_EXAMPLES") != "" {
		if err := shipped.Save(built); err != nil {
			t.Fatal(err)
		}
	}
	if was, err := os.ReadFile(built); err != nil || strings.ReplaceAll(string(was), "\r\n", "\n") != must(shipped.Marshal()) {
		t.Errorf("%s is not review-repo as it is now (%v): run this test with DCIDE_UPDATE_EXAMPLES=1", built, err)
	}
	at := filepath.Join(t.TempDir(), "review-repo.flow.json")
	if err := alone(t, b).Save(at); err != nil {
		t.Fatal(err)
	}
	if suite, err = LoadSuite(at); err != nil {
		t.Fatal(err)
	}
	if b, err = LoadChecked(suite.FlowPath(at)); err != nil {
		t.Fatal(err)
	}
	_, flowR := schemaOf(t, "flow")
	raw, _ := os.ReadFile(at)
	var v any
	if err := errors.Join(json.Unmarshal(raw, &v), flowR.Validate(v)); err != nil {
		t.Errorf("schema: %v", err)
	}
	ask, _ := fakeAsk(t)
	var last *Run
	rep := RunSuite(context.Background(), suite.Pick([]string{"logic"}, ""), at, b, at, Runner{Ask: ask}, 1, func(_ Result, r *Run) { last = r })
	if rep.Failed > 0 || rep.Passed != 1 {
		t.Errorf("%+v", rep.Results)
	}
	if len(last.Flow.Tests) > 0 || len(last.Flow.Inputs) > 0 || len(last.Flow.Subflows) != 2 || !b.Recorded(last.Flow) {
		t.Error("the run's record of its flow has its samples and tests, or lacks its sub-flows")
	}
}
