package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func examplesIn(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if r := runT(t, "", "domains", "examples", "all", dir); r.code != 0 {
		t.Fatalf("examples: %s", r.stderr)
	}
	return dir
}

func TestHarnessRunReplayScore(t *testing.T) {
	dir := examplesIn(t)
	set := filepath.Join(dir, "flow", "sets", "flow-triage.json")
	out := filepath.Join(dir, "run")
	r := runT(t, "", "run", "--set", set, "--flow", "triage", "-m", "fake/yes", "-o", out)
	if r.code != 0 || !strings.Contains(r.stdout, "Expected outcomes: 1 of 2 right") {
		t.Fatalf("run %d\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	if r := runT(t, "", "replay", out, "billing-angry"); r.code != 0 || !strings.Contains(r.stdout, `"result": "sorted"`) {
		t.Fatalf("replay %d\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	if r := runT(t, "", "replay", out, "billing-angry", "--fork", "1", "-m", "fake/last"); r.code != 0 || !strings.Contains(r.stdout, `"team": "product"`) {
		t.Fatalf("fork %d\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	if r := runT(t, "", "runs", "score", out, "--json"); r.code != 0 || !strings.Contains(r.stdout, `"matched": 1`) {
		t.Fatalf("score %d\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	md := filepath.Join(dir, "report.md")
	if r := runT(t, "", "runs", "report", out, "-o", md); r.code != 0 {
		t.Fatalf("report %s", r.stderr)
	}
	if b, _ := os.ReadFile(md); !strings.Contains(string(b), "## Cases") {
		t.Fatalf("report %s", b)
	}
	if r := runT(t, "", "runs", "list", dir); r.code != 0 || !strings.Contains(r.stdout, "triage") {
		t.Fatalf("list %s %s", r.stdout, r.stderr)
	}
	if r := runT(t, "", "runs", "show", out, "feature-idea"); r.code != 0 || !strings.Contains(r.stdout, "step 1 asks urgent, angry") {
		t.Fatalf("show %s %s", r.stdout, r.stderr)
	}
}

func TestHarnessLocalModel(t *testing.T) {
	dir := examplesIn(t)
	r := runT(t, "", "run", filepath.Join(dir, "duplicates", "cases", "rubric-toy"), "-m", "local", "--daemon", "never", "-o", filepath.Join(dir, "run"))
	if r.code != 0 || !strings.Contains(r.stdout, "rubric-toy: done") {
		t.Fatalf("run %d\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	if len(r.model.req.Questions) == 0 {
		t.Fatal("the local model was not asked")
	}
}

func TestHarnessUsageErrors(t *testing.T) {
	dir := examplesIn(t)
	cases := filepath.Join(dir, "flow", "cases")
	for _, args := range [][]string{
		{"run"},
		{"run", cases, "--judge", "general", "-m", "fake/yes"},
		{"run", cases, "-m", "nobody/x"},
		{"runs", "compare", "one"},
	} {
		if r := runT(t, "", args...); r.code != 2 {
			t.Errorf("%v: exit %d %s", args, r.code, r.stderr)
		}
	}
}

func TestEstimateAndFlowCommands(t *testing.T) {
	dir := examplesIn(t)
	r := runT(t, "", "run", filepath.Join(dir, "rubric-judge"), "--estimate", "-m", "fake/yes", "--price", "1")
	if r.code != 0 || !strings.Contains(r.stdout, "fake/yes") {
		t.Fatalf("estimate %d %s %s", r.code, r.stdout, r.stderr)
	}
	f := filepath.Join(dir, "mine.json")
	if r := runT(t, "", "flow", "new", f); r.code != 0 {
		t.Fatal(r.stderr)
	}
	if r := runT(t, "", "flow", "check", f); r.code != 0 || !strings.Contains(r.stdout, "5 nodes, runs") {
		t.Fatalf("%s %s", r.stdout, r.stderr)
	}
	if r := runT(t, "", "flow", "dot", f); r.code != 0 || !strings.Contains(r.stdout, "digraph") {
		t.Fatalf("%s %s", r.stdout, r.stderr)
	}
	if r := runT(t, "", "judge", "ingest", filepath.Join(dir, "rubric-judge", "inputs", "memo-summary"), filepath.Join(dir, "case")); r.code != 0 {
		t.Fatal(r.stderr)
	}
}
