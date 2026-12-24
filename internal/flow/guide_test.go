package flow

import (
	"encoding/json"
	"io/fs"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func schemaOf(t *testing.T, of string) (*jsonschema.Schema, *jsonschema.Resolved) {
	t.Helper()
	s, err := Schema(of)
	if err != nil {
		t.Fatal(err)
	}
	var js jsonschema.Schema
	if err := json.Unmarshal([]byte(s), &js); err != nil {
		t.Fatal(err)
	}
	r, err := js.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &js, r
}

// TestSchemas checks that the schemas name exactly the fields the files
// have, and take the examples.
func TestSchemas(t *testing.T) {
	fields := func(v any) []string {
		var out []string
		for i := range reflect.TypeOf(v).NumField() {
			name, _, _ := strings.Cut(reflect.TypeOf(v).Field(i).Tag.Get("json"), ",")
			out = append(out, name)
		}
		slices.Sort(out)
		return out
	}
	fl, flowR := schemaOf(t, "flow")
	ts, testsR := schemaOf(t, "tests")
	for name, c := range map[string]struct {
		s *jsonschema.Schema
		v any
	}{
		"flow": {fl, Flow{}}, "node": {fl.Defs["node"], Node{}}, "condition": {fl.Defs["condition"], Cond{}}, "branch": {fl.Defs["branch"], Branch{}},
		"input": {fl.Defs["input"], Input{}}, "output": {fl.Defs["output"], Output{}}, "bundled case": {fl.Defs["case"], Case{}},
		"suite": {ts, Suite{}}, "case": {ts.Properties["cases"].Items, Case{}}, "case input": {ts.Properties["cases"].Items.Properties["inputs"].Items, Input{}},
	} {
		if got, want := sortedKeys(c.s.Properties), fields(c.v); !slices.Equal(got, want) {
			t.Errorf("%s: the schema has %v, the files %v", name, got, want)
		}
	}
	kinds := fl.Defs["node"].Properties["kind"].Enum
	if len(kinds) != len(Kinds) {
		t.Errorf("kinds %v, want %v", kinds, Kinds)
	}
	err := fs.WalkDir(ExamplesFS(), ".", func(p string, _ fs.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(p, ".json") {
			return err
		}
		b, err := fs.ReadFile(ExamplesFS(), p)
		if err != nil {
			return err
		}
		var v any
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		switch {
		case strings.HasSuffix(p, ".flow.json"):
			err = flowR.Validate(v)
		case strings.HasSuffix(p, ".tests.json"):
			err = testsR.Validate(v)
		}
		if err != nil {
			t.Errorf("%s: %v", path.Base(p), err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestGuide(t *testing.T) {
	all, err := Guide("")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range functions {
		if !strings.Contains(all, f.use+": ") {
			t.Errorf("the guide does not say what %s does", f.name)
		}
	}
	for _, k := range Kinds {
		if !strings.Contains(all, `"kind": "`+k+`"`) {
			t.Errorf("the guide has no %s node", k)
		}
	}
	for _, s := range GuideSections {
		if g, err := Guide(s); err != nil || !strings.HasPrefix(g, "# ") {
			t.Errorf("%s: %v", s, err)
		}
	}
	if _, err := Guide("nope"); err == nil || !strings.Contains(err.Error(), "collections") {
		t.Errorf("a missing section: %v", err)
	}
	// Every expression the guide shows compiles.
	e := newEvaluator(t.Context())
	for _, src := range []string{
		`filter(vars.findings, .severity == "high" and .confidence > 0.6)`, `map(vars.findings, { {"file": .file} })`,
		`ending == "found" ? {"file": vars.item.file, "lines": answers.look.line.lines, "kind": value(answers.look.kind)} : nil`,
		`dedupe(vars.raw, "file", "kind", "lines")`, `merge(vars.item, {"verdict": 1})`, `windows(inputs)`, `windows(inputs, 8000, 500)`, `filter(vars.findings, .severity != "low")`,
	} {
		if _, err := e.compile(src); err != nil {
			t.Error(err)
		}
		if !strings.Contains(all, src) && !strings.Contains(all, strings.Replace(src, "1}", "...}", 1)) {
			t.Errorf("the guide no longer shows %s", src)
		}
	}
}
