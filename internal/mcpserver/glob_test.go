package mcpserver

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestMatchSegs(t *testing.T) {
	for _, c := range []struct {
		pat, path string
		want      bool
	}{
		{"**/*.jpg", "a.jpg", true},
		{"**/*.jpg", "x/y/a.jpg", true},
		{"**/*.jpg", "x/y/a.png", false},
		{"x/**/a.jpg", "x/a.jpg", true},
		{"x/**/a.jpg", "x/1/2/a.jpg", true},
		{"x/**/a.jpg", "y/a.jpg", false},
		{"**", "anything/at/all", true},
		{"*/a.jpg", "x/y/a.jpg", false},
		{"[ab].txt", "a.txt", true},
	} {
		if got := matchSegs(strings.Split(c.pat, "/"), strings.Split(c.path, "/")); got != c.want {
			t.Errorf("%s ~ %s: %v, want %v", c.pat, c.path, got, c.want)
		}
	}
}

func TestExpandGlobs(t *testing.T) {
	base := t.TempDir()
	for _, name := range []string{"a.txt", "d/b.txt", "d/e/c.txt", "d/e/c.md", ".git/x.txt", "d/.cache/y.txt"} {
		p := filepath.Join(base, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rel := func(ps []string) []string {
		out := make([]string, len(ps))
		for i, p := range ps {
			out[i] = shown(p, base)
		}
		return out
	}
	for _, c := range []struct {
		pats []string
		want []string
	}{
		{[]string{"**/*.txt"}, []string{"a.txt", "d/b.txt", "d/e/c.txt"}},
		{[]string{"d/**/*"}, []string{"d/b.txt", "d/e/c.md", "d/e/c.txt"}},
		{[]string{"*.txt", "a.txt", "d/*.txt"}, []string{"a.txt", "d/b.txt"}},
		{[]string{".git/*.txt"}, []string{".git/x.txt"}},
		{[]string{"d/.cache/**/*.txt"}, []string{"d/.cache/y.txt"}},
		{[]string{filepath.Join(base, "d", "e", "*.md")}, []string{"d/e/c.md"}},
	} {
		got, err := expandGlobs(c.pats, base)
		if err != nil {
			t.Errorf("%v: %v", c.pats, err)
			continue
		}
		if r := rel(got); !slices.Equal(r, c.want) {
			t.Errorf("%v: %v, want %v", c.pats, r, c.want)
		}
		for _, p := range got {
			if !filepath.IsAbs(p) {
				t.Errorf("%v: %s is not absolute", c.pats, p)
			}
		}
	}
	for _, bad := range []string{"missing.txt", "*.png", "**/*.png", "d", "nowhere/**/*.txt"} {
		if _, err := expandGlobs([]string{bad}, base); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}
