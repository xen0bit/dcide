package flow

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestFolderInput(t *testing.T) {
	dir, f, path := review(t)
	var asked []string
	r := Runner{Ask: badAsk(t, &asked), Base: dir}
	run := r.Run(context.Background(), f, path, []Input{{Path: filepath.Join(dir, "src")}})
	if run.Ending != "issues" || len(run.Inputs) != 3 || !strings.Contains(run.Outputs["report.md"], "- src/a/util.c:5") {
		t.Fatalf("ended %q over %v: %s", run.Ending, run.Inputs, run.Error)
	}
	c := Case{Assert: []string{`map(inputs, .file) == ["src/a/util.c", "src/b/util.c", "src/ok.c"]`}}
	if why := c.judge(context.Background(), run); len(why) != 0 {
		t.Errorf("a test case does not see the files read: %q", why)
	}
	f.Files = []string{"*.c", "!a"}
	if is := f.Check(); len(is) > 0 {
		t.Errorf("check: %v", is)
	}
	in := []Input{{Path: filepath.Join(dir, "src", "ok.c")}, {Path: filepath.Join(dir, "src")}, {Text: "note"}}
	got, notes, err := f.TakeFolders(in, nil, nil)
	if err != nil || len(got) != 3 || filepath.Base(got[1].Path) != "util.c" || len(notes) != 1 || !strings.HasPrefix(notes[0], "2 files from ") {
		t.Errorf("%v %q %v", got, notes, err)
	}
	// Given patterns stand in for the flow's, each kind for its own.
	if got, _, err = f.TakeFolders(in[1:2], []string{"ok.*"}, nil); err != nil || len(got) != 1 {
		t.Errorf("include: %v %v", got, err)
	}
	if got, _, err = f.TakeFolders(in[1:2], nil, []string{"b"}); err != nil || len(got) != 2 {
		t.Errorf("exclude: %v %v", got, err)
	}
	f.Files = []string{"*.rs"}
	if run = r.Run(context.Background(), f, path, in[1:2]); !strings.Contains(run.Error, "no file to read; left out 3 the patterns do not take") {
		t.Errorf("none: %s", run.Error)
	}
	f.Files = []string{"[a"}
	if f.Err() == nil {
		t.Error("a pattern that is none: no error")
	}
}
