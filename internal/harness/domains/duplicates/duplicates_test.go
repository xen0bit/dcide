package duplicates

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/harness/deciders"
)

func TestRubricToy(t *testing.T) {
	folder := filepath.Join("examples", "cases", "rubric-toy")
	// The fake picks the first item offered and says yes to every cover.
	f := &deciders.Fake{Policy: deciders.Answering(0.9, func(ls []string) string { return ls[0] })}
	r, err := harness.RunnerOf(Domain(DefaultTexts)).Run(context.Background(), folder, f, harness.CaseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Result.Ended != harness.Done || r.Case != "rubric-toy" {
		t.Fatalf("ended %v (%s)", r.Result.Ended, r.Result.Error)
	}
	var o Outcome
	if err := json.Unmarshal(r.Outcome, &o); err != nil {
		t.Fatal(err)
	}
	if o.Duplicates == 0 {
		t.Fatalf("outcome %s", r.Outcome)
	}
	if len(f.Requests()) != 2 {
		t.Fatalf("a find step and a check step, not %d requests", len(f.Requests()))
	}
}
