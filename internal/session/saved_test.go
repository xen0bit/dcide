package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/engine"
)

const savedQuestions = `{"urgent": {"type": "noul", "instructions": "Is it urgent?"}}`

func TestSavedRoundTrip(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	path := filepath.Join(dir, "work"+SavedExt)
	abstain := 0.3
	threshold := 0.7
	in := Saved{
		Kind:      SavedBatch,
		Questions: json.RawMessage(savedQuestions),
		Options:   SavedOptions{Options: engine.Options{SetSize: 8, AbstainBelow: &abstain}, Threshold: &threshold},
		Inputs:    SavedInputs{Files: []string{filepath.Join(dir, "ref", "a.png"), filepath.Join(outside, "b.wav")}, Text: "context", ReadAs: "text", Start: 1.5},
		Batch: &BatchSetup{
			Source: SourceFiles, Items: []string{filepath.Join(dir, "x.txt"), filepath.Join(outside, "y.txt")},
			Jobs: 3, FailFast: true, Mark: "yes", SharedInputs: true,
		},
	}
	want := in
	want.Dcide = SavedVersion
	want.Inputs.Files = append([]string(nil), in.Inputs.Files...)
	wb := *in.Batch
	wb.Items = append([]string(nil), in.Batch.Items...)
	want.Batch = &wb

	if err := WriteSaved(path, in); err != nil {
		t.Fatal(err)
	}
	if in.Inputs.Files[0] != want.Inputs.Files[0] || in.Batch.Items[0] != want.Batch.Items[0] {
		t.Error("WriteSaved changed its argument's paths")
	}
	raw, _ := os.ReadFile(path)
	text := string(raw)
	for _, s := range []string{`"ref/a.png"`, `"x.txt"`, `"dcide": 1`, `"kind": "batch"`, `"set_size": 8`} {
		if !strings.Contains(text, s) {
			t.Errorf("the file lacks %s:\n%s", s, text)
		}
	}
	if !strings.Contains(text, filepath.ToSlash(filepath.Join(outside, "b.wav"))) && !strings.Contains(text, strings.ReplaceAll(filepath.Join(outside, "b.wav"), `\`, `\\`)) {
		t.Errorf("a path outside the folder is not kept whole:\n%s", text)
	}
	got, err := ReadSaved(path)
	if err != nil {
		t.Fatal(err)
	}
	got.Questions = want.Questions // compared as JSON below
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("read back\n%+v\n%+v\nwant\n%+v\n%+v", *got, *got.Batch, want, *want.Batch)
	}
	// The questions, as -s reads them.
	sc, err := ReadSchema(path, nil)
	if err != nil || len(sc.Named) != 1 || sc.Named[0].Name != "urgent" {
		t.Errorf("-s of a saved file: %+v, %v", sc, err)
	}
	// Moved with its folder, its relative paths follow it.
	moved := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	got, err = ReadSaved(filepath.Join(moved, "work"+SavedExt))
	if err != nil || got.Inputs.Files[0] != filepath.Join(moved, "ref", "a.png") || got.Batch.Items[0] != filepath.Join(moved, "x.txt") {
		t.Errorf("after a move: %+v, %v", got, err)
	}
}

func TestSavedLinesAreNotPaths(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lines"+SavedExt)
	s := Saved{Kind: SavedBatch, Questions: json.RawMessage(savedQuestions), Batch: &BatchSetup{Source: SourceLines, Items: []string{"a/b", "hello"}}}
	if err := WriteSaved(path, s); err != nil {
		t.Fatal(err)
	}
	got, err := ReadSaved(path)
	if err != nil || !reflect.DeepEqual(got.Batch.Items, []string{"a/b", "hello"}) {
		t.Errorf("lines read back as %v, %v", got.Batch.Items, err)
	}
}

func TestSavedRefused(t *testing.T) {
	q := savedQuestions
	for name, body := range map[string]string{
		"not JSON":       `{`,
		"no version":     `{"kind": "ask", "questions": ` + q + `}`,
		"newer":          `{"dcide": 99, "kind": "ask", "questions": ` + q + `}`,
		"another kind":   `{"dcide": 1, "kind": "poem", "questions": ` + q + `}`,
		"bad questions":  `{"dcide": 1, "kind": "ask", "questions": {"q": {"type": "sing"}}}`,
		"batch without":  `{"dcide": 1, "kind": "batch", "questions": ` + q + `}`,
		"bad source":     `{"dcide": 1, "kind": "batch", "questions": ` + q + `, "batch": {"source": "web"}}`,
		"bad mark":       `{"dcide": 1, "kind": "batch", "questions": ` + q + `, "batch": {"source": "lines", "mark": "maybe"}}`,
		"bad read_as":    `{"dcide": 1, "kind": "ask", "questions": ` + q + `, "inputs": {"read_as": "xml"}}`,
		"just questions": q,
	} {
		path := filepath.Join(t.TempDir(), "x"+SavedExt)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadSaved(path); err == nil {
			t.Errorf("%s: read", name)
		}
	}
	if err := WriteSaved(filepath.Join(t.TempDir(), "x"+SavedExt), Saved{Kind: SavedAsk, Questions: json.RawMessage(`{}`)}); err == nil {
		t.Error("saved an ask without questions")
	}
}

func TestSavedRun(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run.dcide")
	s := Saved{Kind: SavedRun, Run: &RunSetup{Domain: "flow", Flags: map[string]string{"flow": "triage"},
		Cases: []string{filepath.Join(dir, "cases")}, Set: filepath.Join(dir, "sets", "a.json"), Model: "fake/yes", Jobs: 2}}
	if err := WriteSaved(path, s); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), `"cases"`) || strings.Contains(string(raw), dir) {
		t.Errorf("paths are not relative:\n%s", raw)
	}
	got, err := ReadSaved(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Run.Cases[0] != filepath.Join(dir, "cases") || got.Run.Set != filepath.Join(dir, "sets", "a.json") || got.Run.Flags["flow"] != "triage" {
		t.Errorf("read back: %+v", got.Run)
	}
	if err := (&Saved{Dcide: 1, Kind: SavedRun}).Check(); err == nil {
		t.Error("a run without its setup checked out")
	}
}
