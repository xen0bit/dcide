package gui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/xen0bit/dcide/internal/activity"
	"github.com/xen0bit/dcide/internal/flow"
)

func TestAgentGroups(t *testing.T) {
	a, b, c := activity.Session{ID: "a", Agent: "A", Connected: true}, activity.Session{ID: "b", Agent: "B"}, activity.Session{ID: "c", Agent: "C", Connected: true}
	call := func(id string, s activity.Session) *activity.Call { return &activity.Call{ID: id, Session: s} }
	gs := agentGroups(activity.Snapshot{Sessions: []activity.Session{a, b, c}, Calls: []*activity.Call{call("1", a), call("2", b), call("3", a)}})
	got := ""
	for _, g := range gs {
		got += g.session.Agent
		for _, c := range g.calls {
			got += c.ID
		}
	}
	if got != "CA31B2" {
		t.Errorf("groups = %s, want the quiet one, then the last to ask, each newest first", got)
	}
}

func TestRowFilters(t *testing.T) {
	c := &activity.Call{Questions: json.RawMessage(`{"ok": {"type": "noul", "instructions": "OK?"}, "kind": {"type": "choice", "instructions": "Which?", "criteria": {"a": null, "b": null}}}`)}
	items := []activity.Item{
		{State: activity.Done, Answers: json.RawMessage(`{"ok": {"type": "noul", "noul": 0.9}, "kind": {"type": "choice", "choice": "a"}}`)},
		{State: activity.Done, Answers: json.RawMessage(`{"ok": {"type": "noul", "noul": 0.2}, "kind": {"type": "choice", "choices": ["a", "b"]}}`)},
		{State: activity.Failed},
		{State: activity.Waiting},
	}
	want := map[string]string{everyAnswer: "0123", failedAnswer: "2", "ok: yes": "0", "ok: no": "1", "kind: a": "01", "kind: b": "1"}
	fs := rowFilters(c)
	if len(fs) != len(want) {
		t.Fatalf("filters = %v", fs)
	}
	for _, f := range fs {
		got := ""
		for i, it := range items {
			if f.fits(it, 0.5) {
				got += string(rune('0' + i))
			}
		}
		if got != want[f.label] {
			t.Errorf("%s picks %q, want %q", f.label, got, want[f.label])
		}
	}
	if got := answerCells(items[1], []string{"kind", "ok", "none"}); got[0] != "a,b" || got[1] != "0.2" || got[2] != "" {
		t.Errorf("cells = %q", got)
	}
}

func TestAgentInputs(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("TMP", t.TempDir())
	file := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(file, []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newAgentFeed(func() {})
	c := &activity.Call{ID: "c", Inputs: []activity.Input{
		{Name: "a.txt", Path: file}, {Name: "gone.txt", Path: file + ".not"}, {Name: "text", Text: "one"},
		{Name: "../ticket", Text: "two"}, {Name: "big.png", Lost: "too large to keep"},
	}}
	all := []int{0, 1, 2, 3, 4}
	ins, gone := f.inputs(c, all, false)
	if len(ins) != 3 || ins[0].Path != file || ins[1].Text != "one" || ins[2].Name != "../ticket" {
		t.Fatalf("inputs = %+v", ins)
	}
	if len(gone) != 2 {
		t.Errorf("gone = %v", gone)
	}
	made := ins[2].Path
	if b, err := os.ReadFile(made); err != nil || string(b) != "two" || filepath.Base(made) != ".._ticket" && filepath.Base(made) != "_ticket" {
		t.Errorf("%s = %q, %v", made, b, err)
	}
	if ins, _ := f.inputs(c, all, true); ins[1].Path == "" {
		t.Error("a text was not made a file")
	}
	f.stop()
	if fileExists(made) || !fileExists(file) {
		t.Error("stop removes its own files, and only those")
	}
}

func TestSameFlow(t *testing.T) {
	f := flow.New("x")
	f.Layout(false)
	text := flowText(f)
	g, err := flow.Parse([]byte(text))
	if err != nil || !sameFlow(g, text) {
		t.Errorf("a flow read back is not the same: %v", err)
	}
	g.Summary = "other"
	if sameFlow(g, text) {
		t.Error("a changed flow is the same")
	}
}
