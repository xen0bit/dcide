package eval

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/harness/deciders"
	"github.com/xen0bit/dcide/internal/harness/domains"
	_ "github.com/xen0bit/dcide/internal/harness/domains/all"
	"github.com/xen0bit/dcide/internal/harness/runs"
)

func flowRun(t *testing.T, policy string) (string, *runs.Set) {
	t.Helper()
	dir := t.TempDir()
	s, err := domains.Get("flow")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CopyExamples(dir); err != nil {
		t.Fatal(err)
	}
	set, err := runs.LoadSet(filepath.Join(dir, "sets", "flow-triage.json"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := domains.Runner("flow", map[string]string{"flow": "triage"})
	if err != nil {
		t.Fatal(err)
	}
	fake, err := deciders.FakeNamed(policy)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "runs", policy)
	if err := runs.RunCases(context.Background(), r, set.Folders, fake, runs.Options{Out: out, Concurrency: 2}); err != nil {
		t.Fatal(err)
	}
	return out, set
}

func TestEvaluate(t *testing.T) {
	out, set := flowRun(t, "yes")
	r, err := Evaluate(out, set)
	if err != nil {
		t.Fatal(err)
	}
	// fake/yes picks the first team and says yes: billing-angry is right,
	// feature-idea gets billing and an escalation it should not.
	if r.Scored != 2 || r.Matched != 1 || r.Totals.Requests != 6 {
		t.Fatalf("report %+v", r)
	}
	if f := r.Fields["vars.team"]; f == nil || f.Right != 1 || f.Confusion["product"]["billing"] != 1 {
		t.Fatalf("fields %+v", r.Fields)
	}
	text := r.Text()
	if !strings.Contains(text, "1 of 2 right") {
		t.Fatal(text)
	}
	md := r.Markdown()
	if !strings.Contains(md, "## Cases") || !strings.Contains(md, "wrong: vars.team") {
		t.Fatal(md)
	}
	h, err := r.HTML()
	if err != nil || !strings.Contains(h, "<h2>Cases</h2>") || !strings.Contains(h, "50.0%") {
		t.Fatalf("%v\n%s", err, h)
	}
}

func TestCompareAndExport(t *testing.T) {
	a, set := flowRun(t, "yes")
	b, _ := flowRun(t, "last")
	c, err := Compare([]string{a, b}, set)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Reports) != 2 || len(c.Differ) == 0 || !strings.Contains(c.Text(), "Outcomes differ") {
		t.Fatalf("%+v\n%s", c, c.Text())
	}
	var buf bytes.Buffer
	n, err := Export(&buf, []string{a}, ExportOptions{Set: set, OnlyMatched: true})
	if err != nil || n != 3 || strings.Count(buf.String(), "\n") != 3 {
		t.Fatalf("%d %v\n%s", n, err, buf.String())
	}
}

func TestEstimate(t *testing.T) {
	r, err := domains.Runner("flow", map[string]string{"flow": "triage"})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	s, _ := domains.Get("flow")
	if _, err := s.CopyExamples(dir); err != nil {
		t.Fatal(err)
	}
	e, err := EstimateRun(context.Background(), r, runs.CaseFolders(filepath.Join(dir, "cases")), 32000, 3, 1)
	if err != nil || e.Cases != 2 || e.Requests < 4 || e.InputTokens == 0 || e.USD == 0 {
		t.Fatalf("%+v %v", e, err)
	}
}

func TestCalibrate(t *testing.T) {
	c := Calibrate([]Point{{0.9, true}, {0.8, true}, {0.2, false}, {0.6, false}}, 10)
	if c.N != 4 || c.Brier <= 0 || c.Best.Accuracy != 1 {
		t.Fatalf("%+v", c)
	}
}
