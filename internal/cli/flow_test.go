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

// TestFlowRunEach runs a flow over several files, each on its own.
func TestFlowRunEach(t *testing.T) {
	t.Setenv("DCIDE_HISTORY", t.TempDir())
	dir := t.TempDir()
	if r := runT(t, "", "flow", "examples", dir); r.code != 0 {
		t.Fatal(r.stderr)
	}
	triage := filepath.Join(dir, "support-triage", "support-triage.flow.json")
	outage := filepath.Join(dir, "support-triage", "emails", "outage.txt")
	refund := filepath.Join(dir, "support-triage", "emails", "refund.txt")
	empty := filepath.Join(dir, "empty.txt")
	writeFile(t, empty, "")

	// Together, the two emails are two texts in one question.
	if r := runT(t, "", "flow", "run", triage, outage, refund, "--no-daemon"); r.code != ExitError || !strings.Contains(r.stderr, "both text") {
		t.Fatalf("together: %d %s", r.code, r.stderr)
	}
	r := runT(t, "", "flow", "run", triage, "--each", outage, refund, "--no-daemon")
	if r.code != 0 || !strings.Contains(r.stdout, "outage.txt\n") || !strings.Contains(r.stdout, "2 files: ignore 2") {
		t.Fatalf("each: %d %s %s", r.code, r.stdout, r.stderr)
	}
	// One that fails does not stop the next; the runs share a batch.
	r = runT(t, "", "flow", "run", triage, "--each", "--json", empty, refund, "--no-daemon")
	if r.code != ExitError || !strings.Contains(r.stderr, "1 of 2 files failed") {
		t.Fatalf("each with a failure: %d %s", r.code, r.stderr)
	}
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if len(lines) != 2 {
		t.Fatalf("%d lines, not a run a line: %s", len(lines), r.stdout)
	}
	var runs [2]struct {
		Batch  string `json:"batch"`
		Ending string `json:"ending"`
		Error  string `json:"error"`
	}
	for i, l := range lines {
		if err := json.Unmarshal([]byte(l), &runs[i]); err != nil {
			t.Fatal(err)
		}
	}
	if runs[0].Error == "" || runs[1].Ending != "ignore" || runs[0].Batch == "" || runs[0].Batch != runs[1].Batch {
		t.Errorf("runs: %+v", runs)
	}
	if r = runT(t, "", "flow", "run", triage, "--each", "--expect", "queue", outage, "--no-daemon"); r.code != ExitNo {
		t.Errorf("expect: %d", r.code)
	}
	if r = runT(t, "", "flow", "run", triage, "--each", "--state", "hi", "--no-daemon"); r.code != ExitError || !strings.Contains(r.stderr, "name some") {
		t.Errorf("no files: %d %s", r.code, r.stderr)
	}
}

// TestFlowFolder reviews a folder, as the flow and then the flags say.
func TestFlowFolder(t *testing.T) {
	t.Setenv("DCIDE_HISTORY", t.TempDir())
	dir := t.TempDir()
	if r := runT(t, "", "flow", "examples", dir); r.code != 0 {
		t.Fatal(r.stderr)
	}
	ex := filepath.Join(dir, "review-repo")
	fp, repo := filepath.Join(ex, "review-repo.flow.json"), filepath.Join(ex, "repo")
	r := runT(t, "", "flow", "run", fp, repo, "--no-daemon")
	if r.code != 0 || !strings.Contains(r.stderr, "4 files from "+repo+"; left out 2 the patterns do not take") || !strings.Contains(r.stdout, "suspects = ") {
		t.Fatalf("a folder: %d %s %s", r.code, r.stdout, r.stderr)
	}
	r = runT(t, "", "flow", "run", fp, repo, "--no-daemon", "--include", "src/**/*.py", "--exclude", "ping.py")
	if r.code != 0 || !strings.Contains(r.stderr, "2 files from ") || strings.Contains(r.stdout, "greet.c") {
		t.Fatalf("patterns: %d %s %s", r.code, r.stdout, r.stderr)
	}
	r = runT(t, "", "flow", "run", fp, repo, "--no-daemon", "--include", "*.rs")
	if r.code != ExitError || !strings.Contains(r.stderr, "no file to read") || r.model.opened.Model != "" {
		t.Fatalf("nothing to read: %d %s", r.code, r.stderr)
	}
	r = runT(t, "", "flow", "test", filepath.Join(ex, "review-repo.tests.json"), "--tag", "logic", "--no-daemon")
	if r.code != 0 || !strings.Contains(r.stdout, "1 passed, 0 failed") {
		t.Fatalf("test: %d %s %s", r.code, r.stdout, r.stderr)
	}
}

// TestFlowWarns shows how many items failed beside the ending, and refuses
// a model that does not answer what a sub-flow asks.
func TestFlowWarns(t *testing.T) {
	t.Setenv("DCIDE_HISTORY", t.TempDir())
	dir := t.TempDir()
	one, many := filepath.Join(dir, "one.flow.json"), filepath.Join(dir, "many.flow.json")
	writeFile(t, one, `{"name": "one", "start": "s", "params": ["n"], "nodes": [{"id": "s", "kind": "start", "next": "a"}, {"id": "a", "kind": "set", "let": {"x": "10 / vars.n"}, "next": "e"}, {"id": "e", "kind": "end"}]}`)
	writeFile(t, many, `{"name": "many", "start": "s", "params": ["ns"], "nodes": [{"id": "s", "kind": "start", "next": "scan"},
		{"id": "scan", "kind": "each", "over": "vars.ns", "as": "n", "flow": "one.flow.json", "on_error": "skip", "next": "clean"}, {"id": "clean", "kind": "end"}]}`)
	if r := runT(t, "", "flow", "check", many); r.code != 0 || !strings.Contains(r.stdout+r.stderr, "answers.scan.failed") {
		t.Errorf("check: %d %s %s", r.code, r.stdout, r.stderr)
	}
	r := runT(t, "", "flow", "run", many, "--state", "x", "--no-daemon", "--var", "ns=[1, 0, 2]")
	if r.code != 0 || !strings.Contains(r.stderr, "warning: scan: 1 of 3 items failed") || !strings.Contains(r.stdout, "ending: clean ⚠") {
		t.Errorf("some failed: %d %s %s", r.code, r.stdout, r.stderr)
	}
	if r = runT(t, "", "flow", "history"); !strings.Contains(r.stdout, "clean ⚠") {
		t.Errorf("history: %s", r.stdout)
	}
	r = runT(t, "", "flow", "run", many, "--state", "x", "--no-daemon", "--var", "ns=[0, 0]")
	if r.code != ExitError || !strings.Contains(r.stderr+r.stdout, "every item failed, 2 of 2") {
		t.Errorf("all failed: %d %s %s", r.code, r.stdout, r.stderr)
	}

	writeFile(t, one, `{"name": "one", "start": "s", "params": ["n"], "nodes": [{"id": "s", "kind": "start", "next": "a"}, {"id": "a", "kind": "ask", "questions": {"line": {"type": "text", "instructions": "The line"}}, "next": "e"}, {"id": "e", "kind": "end"}]}`)
	r = runT(t, "", "flow", "run", many, "--state", "x", "--no-daemon", "--model", "clef-flash", "--var", "ns=[1]")
	if r.code != ExitError || !strings.Contains(r.stderr+r.stdout, "clef-flash does not answer text questions") {
		t.Errorf("a model that cannot: %d %s %s", r.code, r.stdout, r.stderr)
	}
}

// TestFlowEachNode reviews a folder with the example, without the model
// where a test fixes the answers.
func TestFlowEachNode(t *testing.T) {
	t.Setenv("DCIDE_HISTORY", t.TempDir())
	dir := t.TempDir()
	if r := runT(t, "", "flow", "examples", dir); r.code != 0 {
		t.Fatal(r.stderr)
	}
	ex := filepath.Join(dir, "review-code")
	fp := filepath.Join(ex, "review-code.flow.json")
	out := filepath.Join(dir, "out")
	r := runT(t, "", "flow", "run", fp, filepath.Join(ex, "src", "net", "greet.c"), "--no-daemon", "--out", out, "--why")
	if r.code != 0 || !strings.Contains(r.stdout, "1. ") || !strings.Contains(r.stdout, "greet.c ⇒ ") || !strings.Contains(r.stdout, "raw = [") || !strings.Contains(r.stderr, "report.md") {
		t.Fatalf("run: %d %s %s", r.code, r.stdout, r.stderr)
	}
	if b, err := os.ReadFile(filepath.Join(out, "report.md")); err != nil || !strings.Contains(string(b), "# Code review") {
		t.Fatalf("%s %v", b, err)
	}
	tests := filepath.Join(ex, "review-code.tests.json")
	r = runT(t, "", "flow", "test", tests, "--tag", "logic", "--no-daemon")
	if r.code != 0 || !strings.Contains(r.stdout, "1 passed, 0 failed") || r.model.opened.Model != "" {
		t.Fatalf("test: %d %s %s", r.code, r.stdout, r.stderr)
	}
	r = runT(t, "", "flow", "test", tests, "--name", "samples", "--no-daemon")
	if r.code != ExitNo || !strings.Contains(r.stdout, "the samples: not so: ") {
		t.Fatalf("test: %d %s %s", r.code, r.stdout, r.stderr)
	}
	if r = runT(t, "", "flow", "test", tests, "--tag", "nope"); r.code != ExitError {
		t.Fatalf("no such tag: %d", r.code)
	}
	if r = runT(t, "", "flow", "guide", "tests"); r.code != 0 || !strings.HasPrefix(r.stdout, "# Test sets") {
		t.Fatalf("guide: %s", r.stdout)
	}
	if r = runT(t, "", "flow", "guide", "nope"); r.code != ExitError {
		t.Fatalf("no such section: %d", r.code)
	}

	// A params file; a run that fails is kept, and goes on.
	one := filepath.Join(dir, "one.flow.json")
	writeFile(t, one, `{"name": "one", "start": "s", "params": ["n"], "nodes": [{"id": "s", "kind": "start", "next": "e"}, {"id": "e", "kind": "end"}]}`)
	many := filepath.Join(dir, "many.flow.json")
	flowOf := func(result string) string {
		return `{"name": "many", "start": "s", "params": ["ns"], "nodes": [{"id": "s", "kind": "start", "next": "a"},
			{"id": "a", "kind": "each", "over": "vars.ns", "as": "n", "flow": "one.flow.json", "next": "b"},
			{"id": "b", "kind": "set", "let": {"x": "` + result + `"}, "next": "e"}, {"id": "e", "kind": "end"}]}`
	}
	writeFile(t, many, flowOf("len(vars.ns)"))
	r = runT(t, "", "flow", "run", many, "--state", "x", "--no-daemon", "--var", "ns=[1, 2, 3]")
	if r.code != 0 || !strings.Contains(r.stdout, "x = 3") {
		t.Fatalf("params: %d %s %s", r.code, r.stdout, r.stderr)
	}
	if r = runT(t, "", "flow", "run", many, "--state", "x", "--no-daemon", "--var", "ns"); r.code != ExitError {
		t.Fatalf("--var without a value: %d", r.code)
	}
	writeFile(t, one, `{"name": "one", "start": "s", "params": ["n"], "max_steps": 1, "nodes": [{"id": "s", "kind": "start", "next": "e"}, {"id": "e", "kind": "end"}]}`)
	r = runT(t, "", "flow", "run", many, "--state", "x", "--no-daemon", "--var", "ns=[1, 2, 3]")
	_, id, ok := strings.Cut(r.stderr, "dcide flow replay ")
	id, _, _ = strings.Cut(id, " ")
	if r.code == 0 || !ok {
		t.Fatalf("a run that fails: %d %s %s", r.code, r.stdout, r.stderr)
	}
	writeFile(t, one, `{"name": "one", "start": "s", "params": ["n"], "nodes": [{"id": "s", "kind": "start", "next": "e"}, {"id": "e", "kind": "end"}]}`)
	if r = runT(t, "", "flow", "replay", id); r.code != 0 || !strings.Contains(r.stdout, "x = 3") {
		t.Fatalf("going on: %d %s %s", r.code, r.stdout, r.stderr)
	}
}

// TestFlowBundle runs and tests the review-repo example as one file.
func TestFlowBundle(t *testing.T) {
	t.Setenv("DCIDE_HISTORY", t.TempDir())
	dir := t.TempDir()
	if r := runT(t, "", "flow", "examples", dir); r.code != 0 {
		t.Fatal(r.stderr)
	}
	ex := filepath.Join(dir, "review-repo")
	fp, one := filepath.Join(ex, "review-repo.flow.json"), filepath.Join(dir, "one.flow.json")
	for _, bad := range [][]string{{"--tests"}, {"--bundle", "--format", "svg"}, {"--bundle", "-o", fp}} {
		if r := runT(t, "", append([]string{"flow", "export", fp}, bad...)...); r.code != ExitError {
			t.Errorf("%v: %d", bad, r.code)
		}
	}
	if r := runT(t, "", "flow", "export", fp, "--bundle", "--tests", "-o", one); r.code != 0 {
		t.Fatal(r.stderr)
	}
	b, err := os.ReadFile(one)
	if err != nil {
		t.Fatal(err)
	}
	if r := runT(t, "", "flow", "export", fp, "--bundle", "--tests"); r.stdout != string(b) {
		t.Error("stdout has another bundle than the file")
	}
	if err := os.RemoveAll(ex); err != nil {
		t.Fatal(err)
	}
	if r := runT(t, "", "flow", "check", one); r.code != 0 || !strings.Contains(r.stdout, ": ok, ") {
		t.Errorf("check: %d %s", r.code, r.stdout)
	}
	if r := runT(t, "", "flow", "run", one, "--no-daemon"); r.code != 0 || !strings.Contains(r.stdout, "greet.c") {
		t.Errorf("run: %d %s %s", r.code, r.stdout, r.stderr)
	}
	if r := runT(t, "", "flow", "test", one, "--tag", "logic", "--no-daemon"); r.code != 0 || !strings.Contains(r.stdout, "1 passed, 0 failed") {
		t.Errorf("test: %d %s %s", r.code, r.stdout, r.stderr)
	}
}
