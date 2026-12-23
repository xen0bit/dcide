package files

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		pat, rel string
		want     bool
	}{
		{"*.c", "a.c", true},
		{"*.c", "src/net/a.c", true},
		{"*.c", "src/a.h", false},
		{"**/*.c", "a.c", true},
		{"src/*.c", "src/a.c", true},
		{"src/*.c", "src/net/a.c", false},
		{"src/*.c", "lib/src/a.c", false},
		{"./src/**/*.c", "src/net/a.c", true},
		{"test", "src/test/a.c", true},
		{"test", "src/testing/a.c", false},
		{"test/", "a/test/b/c.c", true},
		{"test/", "test", false},
		{"src/net", "src/net/a/b.c", true},
		{"src/net", "src/network.c", false},
		{"**/test/**", "x/test/y.c", true},
		{"**/test/**", "x/y.c", false},
		{"Makefile", "sub/Makefile", true},
		{"**", "a/b", true},
	} {
		if got := Match(c.pat, c.rel); got != c.want {
			t.Errorf("%s ~ %s: %v, want %v", c.pat, c.rel, got, c.want)
		}
	}
	for _, bad := range []string{"", "/", "src/[a.c"} {
		if CheckPattern(bad) == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

var png = "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"

func tree(t *testing.T, all map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range all {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func repo(t *testing.T) string {
	return tree(t, map[string]string{
		"main.c": "int main;", "src/a.c": "é", "src/test/t.c": "t", "logo.png": png, "tool": "\x7fELF\x00\x01\xff", "empty.c": "", "blank.c": " \n",
		"node_modules/x/i.js": "x", "src/vendor/v.go": "v", ".github/w.yml": "w", ".hidden.c": "h", "out/gen.c": "g", ".gitignore": "out/\n",
	})
}

func find(t *testing.T, dir string, o Options) (string, string) {
	t.Helper()
	f, err := Folder(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	var rels []string
	for _, p := range f.Files {
		rel, err := filepath.Rel(dir, p)
		if err != nil || !filepath.IsAbs(p) {
			t.Errorf("%s: %v", p, err)
		}
		rels = append(rels, filepath.ToSlash(rel))
	}
	return strings.Join(rels, " "), f.Note()
}

func TestFolder(t *testing.T) {
	dir := repo(t)
	got, note := find(t, dir, Options{})
	if got != ".gitignore .hidden.c main.c out/gen.c src/a.c src/test/t.c" || note != "1 of pictures, sound, video or documents, 1 not text, 2 empty" {
		t.Errorf("no repository: %s (left out %s)", got, note)
	}
	if got, _ := find(t, dir, Options{Include: []string{"*.c", "*.png"}, Exclude: []string{"test", ".*"}}); got != "logo.png main.c out/gen.c src/a.c" {
		t.Errorf("patterns: %s", got)
	}
	if got, _ := find(t, dir, Options{Plain: true, Flat: true, Include: []string{"*.c"}}); got != ".hidden.c blank.c empty.c main.c" {
		t.Errorf("as it is: %s", got)
	}
	if got, _ := find(t, tree(t, map[string]string{"a.png": png, "b.png": png}), Options{}); got != "a.png b.png" {
		t.Errorf("a folder of pictures: %s", got)
	}
	if _, err := Folder(filepath.Join(dir, "nowhere"), Options{}); err == nil {
		t.Error("a folder that is not there: no error")
	}
	paths, err := Expand([]string{"src", "main.c"}, dir, &Options{})
	if err != nil || len(paths) != 3 {
		t.Errorf("expanded to %v, %v", paths, err)
	}
	if _, err := Expand([]string{"src"}, dir, &Options{Include: []string{"*.rs"}}); err == nil || !strings.Contains(err.Error(), "2 the patterns do not take") {
		t.Errorf("a folder with none: %v", err)
	}
}

func TestFolderInGit(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	dir := repo(t)
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(git, args...)
		cmd.Dir = dir
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, b)
		}
	}
	run("init", "-q")
	run("add", "main.c", ".github/w.yml")
	// A stranger's repository may name a program for git to run.
	ran := filepath.Join(dir, "ran")
	run("config", "core.fsmonitor", "touch "+filepath.ToSlash(ran))
	if got, _ := find(t, dir, Options{}); got != ".gitignore .hidden.c main.c src/a.c src/test/t.c" {
		t.Errorf("tracked and new, not ignored: %s", got)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the repository's own program was run")
	}
	if got, _ := find(t, filepath.Join(dir, "src"), Options{}); got != "a.c test/t.c" {
		t.Errorf("a folder of it: %s", got)
	}
	if got, _ := find(t, filepath.Join(dir, "out"), Options{}); got != "gen.c" {
		t.Errorf("an ignored folder, asked for: %s", got)
	}
}

func TestFolderLinks(t *testing.T) {
	out := tree(t, map[string]string{"secret": "s"})
	dir := tree(t, map[string]string{"a.c": "a"})
	if err := os.Symlink(filepath.Join(out, "secret"), filepath.Join(dir, "s.c")); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink("a.c", filepath.Join(dir, "b.c")); err != nil {
		t.Skip(err)
	}
	if got, note := find(t, dir, Options{}); got != "a.c b.c" || note != "1 links out of the folder" {
		t.Errorf("%s (left out %s)", got, note)
	}
}

func TestSplit(t *testing.T) {
	in, ex := Split([]string{"*.c", "!test", "*.h"})
	if !slices.Equal(in, []string{"*.c", "*.h"}) || !slices.Equal(ex, []string{"test"}) {
		t.Errorf("%v %v", in, ex)
	}
}
