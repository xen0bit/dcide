package runs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/xen0bit/dcide/internal/harness/deciders"
	"github.com/xen0bit/dcide/internal/harness/domains"
	_ "github.com/xen0bit/dcide/internal/harness/domains/all"
	"github.com/xen0bit/dcide/internal/harness/runs"
)

func TestRunResumeReplayFork(t *testing.T) {
	dir := t.TempDir()
	s, _ := domains.Get("flow")
	if _, err := s.CopyExamples(dir); err != nil {
		t.Fatal(err)
	}
	r, err := domains.Runner("flow", map[string]string{"flow": "triage"})
	if err != nil {
		t.Fatal(err)
	}
	folders := runs.CaseFolders(filepath.Join(dir, "cases"))
	out := filepath.Join(dir, "run")
	fake, _ := deciders.FakeNamed("yes")
	var events []string
	o := runs.Options{Out: out, Concurrency: 2, Progress: func(e runs.Event) { events = append(events, e.Kind) }, Flags: map[string]string{"flow": "triage"}}
	if err := runs.RunCases(context.Background(), r, folders, fake, o); err != nil {
		t.Fatal(err)
	}
	rec, err := runs.ReadRecord(out)
	if err != nil || rec.Finished == nil || rec.Totals == nil || rec.Totals.Cases != 2 || rec.Flags["flow"] != "triage" {
		t.Fatalf("record %+v %v", rec, err)
	}
	// The child flow's session has its own files.
	if ss := runs.Sessions(runs.CaseFiles(out, "billing-angry").Folder); len(ss) != 1 || ss[0].Path[0] != "review" {
		t.Fatalf("sessions %+v", ss)
	}
	// A second run skips both cases.
	events = nil
	if err := runs.RunCases(context.Background(), r, folders, fake, o); err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0] != runs.EventSkipped {
		t.Fatalf("events %v", events)
	}
	// Another model in the same folder is refused.
	other, _ := deciders.FakeNamed("no")
	if err := runs.RunCases(context.Background(), r, folders, other, o); err == nil {
		t.Fatal("a run of another model went into the same folder")
	}
	// A replay repeats the outcome without a model.
	trace := runs.CaseFiles(out, "billing-angry").Trace
	first, _ := runs.ReadResult(out, "billing-angry")
	res, err := runs.ReplayCase(context.Background(), r, filepath.Join(dir, "cases", "billing-angry"), trace, runs.ReplayOptions{})
	if err != nil || compact(res.Outcome) != compact(first.Outcome) {
		t.Fatalf("replay %s, run %s, %v", res.Outcome, first.Outcome, err)
	}
	// A fork after the first step lets another model go on.
	forked := filepath.Join(dir, "fork")
	res, err = runs.ReplayCase(context.Background(), r, filepath.Join(dir, "cases", "billing-angry"), trace, runs.ReplayOptions{Fork: 1, IsFork: true, Decider: other, Out: forked})
	if err != nil || res.Thrown != nil {
		t.Fatalf("fork %+v %v", res, err)
	}
	if compact(res.Outcome) == compact(first.Outcome) {
		t.Fatal("the fork ended as the run did")
	}
	if _, err := os.Stat(runs.RunFile(forked)); err != nil {
		t.Fatal(err)
	}
	if found := runs.FindRuns(dir, 2); len(found) != 2 {
		t.Fatalf("found %d runs", len(found))
	}
}

func compact(b []byte) string {
	var out bytes.Buffer
	_ = json.Compact(&out, b)
	return out.String()
}
