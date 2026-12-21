package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFlowCommands(t *testing.T) {
	t.Setenv("DCIDE_HISTORY", t.TempDir())
	dir := t.TempDir()
	r := runT(t, "", "flow", "examples", dir)
	if r.code != 0 || !strings.Contains(r.stdout, "support-triage.flow.json") {
		t.Fatalf("examples: %d %s %s", r.code, r.stdout, r.stderr)
	}
	triage := filepath.Join(dir, "support-triage", "support-triage.flow.json")
	email := filepath.Join(dir, "support-triage", "emails", "outage.txt")

	// The fake says yes (0.8) to every yes-or-no question: spam.
	r = runT(t, "", "flow", "run", triage, email, "--no-daemon")
	if r.code != 0 || !strings.Contains(r.stdout, "ending: ignore") || !strings.Contains(r.stdout, "[spam is yes, p=0.80]") {
		t.Fatalf("run: %d %s %s", r.code, r.stdout, r.stderr)
	}
	r = runT(t, "", "flow", "run", triage, "--state", "hello", "--expect", "queue", "--no-daemon")
	if r.code != ExitNo {
		t.Fatalf("expect: %d %s %s", r.code, r.stdout, r.stderr)
	}
	r = runT(t, "", "flow", "run", triage, "--json", "--no-daemon", "-f", email)
	var run struct {
		ID     string `json:"id"`
		Ending string `json:"ending"`
		Steps  []any  `json:"steps"`
	}
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &run) != nil || run.Ending != "ignore" || len(run.Steps) != 3 {
		t.Fatalf("json: %d %s %s", r.code, r.stdout, r.stderr)
	}

	// The history has the runs, and replays one without the model.
	r = runT(t, "", "flow", "history")
	if r.code != 0 || !strings.Contains(r.stdout, run.ID) || !strings.Contains(r.stdout, "support-triage") {
		t.Fatalf("history: %d %s %s", r.code, r.stdout, r.stderr)
	}
	r = runT(t, "", "flow", "history", "show", run.ID)
	if r.code != 0 || !strings.Contains(r.stdout, "spam: 0.8") || !strings.Contains(r.stdout, "outcome: ignore") {
		t.Fatalf("show: %d %s %s", r.code, r.stdout, r.stderr)
	}
	r = runT(t, "", "flow", "replay", run.ID)
	if r.code != 0 || !strings.Contains(r.stdout, "(replayed)") || r.model.opened.Model != "" {
		t.Fatalf("replay: %d %s %s", r.code, r.stdout, r.stderr)
	}
	edited := `{"spam": {"type": "noul", "noul": 0.1}, "urgent": {"type": "noul", "noul": 0.9}, "topic": {"type": "choice", "choice": "bug", "confidence": 0.9}}`
	r = runT(t, "", "flow", "replay", run.ID, "--fork", "2", "--answers", edited, "--no-daemon")
	if r.code != 0 || !strings.Contains(r.stdout, "ending: escalate") || !strings.Contains(r.stdout, "(edited)") {
		t.Fatalf("fork: %d %s %s", r.code, r.stdout, r.stderr)
	}

	// A test set: with the fake, only the spam case passes.
	r = runT(t, "", "flow", "test", filepath.Join(dir, "support-triage", "support-triage.tests.json"), "--no-daemon")
	if r.code != ExitNo || !strings.Contains(r.stdout, "1 passed, 4 failed") || !strings.Contains(r.stdout, "✓  spam") {
		t.Fatalf("test: %d %s %s", r.code, r.stdout, r.stderr)
	}
	r = runT(t, "", "flow", "test", filepath.Join(dir, "support-triage", "support-triage.tests.json"), "--no-daemon", "--json")
	if r.code != ExitNo || !strings.Contains(r.stdout, `"passed": 1`) {
		t.Fatalf("test json: %d %s %s", r.code, r.stdout, r.stderr)
	}

	// A picture through the receipt flow: the fake says yes, over $100, so it needs approval.
	receipt := filepath.Join(dir, "check-receipt", "check-receipt.flow.json")
	r = runT(t, "", "flow", "run", receipt, "--no-daemon")
	if r.code != 0 || !strings.Contains(r.stdout, "ending: needs-approval") || !strings.Contains(r.stderr, "sample inputs") {
		t.Fatalf("receipt: %d %s %s", r.code, r.stdout, r.stderr)
	}

	// Check, show, new, export.
	r = runT(t, "", "flow", "check", triage)
	if r.code != 0 || !strings.Contains(r.stdout, "ok, 8 nodes") {
		t.Fatalf("check: %d %s", r.code, r.stdout)
	}
	r = runT(t, "", "flow", "show", triage)
	if r.code != 0 || !strings.Contains(r.stdout, "? topic (choice)") {
		t.Fatalf("show: %d %s", r.code, r.stdout)
	}
	fresh := filepath.Join(dir, "mine.flow.json")
	if r = runT(t, "", "flow", "new", fresh); r.code != 0 {
		t.Fatalf("new: %d %s", r.code, r.stderr)
	}
	if r = runT(t, "", "flow", "new", fresh); r.code == 0 {
		t.Fatal("new overwrote a file")
	}
	svg := filepath.Join(dir, "mine.svg")
	if r = runT(t, "", "flow", "export", fresh, "-o", svg); r.code != 0 {
		t.Fatalf("export: %d %s", r.code, r.stderr)
	}
	if b, err := os.ReadFile(svg); err != nil || !strings.Contains(string(b), "<svg") {
		t.Fatal(err)
	}
	if r = runT(t, "", "flow", "export", fresh, "--format", "dot"); r.code != 0 || !strings.Contains(r.stdout, "digraph") {
		t.Fatalf("dot: %d %s", r.code, r.stdout)
	}
	bad := filepath.Join(dir, "bad.flow.json")
	writeFile(t, bad, `{"name": "bad", "start": "nope", "nodes": []}`)
	if r = runT(t, "", "flow", "check", bad); r.code != ExitNo || !strings.Contains(r.stdout, "add a start node") {
		t.Fatalf("check bad: %d %s", r.code, r.stdout)
	}

	for _, args := range [][]string{{"flow", "nope"}, {"flow", "run"}, {"flow", "replay"}, {"flow", "replay", "missing-id"}, {"flow", "test"}} {
		if r := runT(t, "", args...); r.code != ExitError {
			t.Errorf("%v: %d", args, r.code)
		}
	}
	if r := runT(t, "", "help", "flow"); r.code != 0 || !strings.Contains(r.stdout, "dcide flow test TESTS") {
		t.Fatalf("help flow: %s", r.stdout)
	}
}
