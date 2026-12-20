package all

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/xen0bit/dcide/internal/harness/domains"
	"github.com/xen0bit/dcide/internal/harness/runs"
)

func TestEveryDomainsExamples(t *testing.T) {
	names := domains.Names()
	if len(names) != 5 {
		t.Fatalf("domains %v", names)
	}
	for _, s := range domains.All() {
		dir := t.TempDir()
		if _, err := s.CopyExamples(dir); err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
		ids := s.ExampleCases()
		if len(ids) == 0 {
			t.Fatalf("%s has no example cases", s.Name)
		}
		for _, id := range ids {
			raw, err := domains.ReadCaseJSON(filepath.Join(dir, "cases", id))
			if err != nil {
				t.Fatal(err)
			}
			if err := s.CheckCase(raw); err != nil {
				t.Errorf("%s/%s: %v", s.Name, id, err)
			}
			if got := domains.DomainOfCase(filepath.Join(dir, "cases", id)); got != s.Name {
				t.Errorf("%s/%s says it is of %q", s.Name, id, got)
			}
		}
		if err := s.CheckCase(s.NewCase("new")); err != nil {
			t.Errorf("%s: its new case: %v", s.Name, err)
		}
		sets, _ := filepath.Glob(filepath.Join(dir, "sets", "*.json"))
		for _, f := range sets {
			set, err := runs.LoadSet(f)
			if err != nil {
				t.Fatal(err)
			}
			if m := set.Missing(); len(m) > 0 {
				t.Errorf("%s: set %s misses %v", s.Name, f, m)
			}
		}
		// A second copy keeps what is there.
		w, err := s.CopyExamples(dir)
		if err != nil || len(w) != 0 {
			t.Fatalf("%s: copied again %v %v", s.Name, w, err)
		}
		_ = os.RemoveAll(dir)
	}
}
