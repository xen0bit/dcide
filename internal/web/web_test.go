//go:build !embed_web

package web

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestFilesFromDir(t *testing.T) {
	t.Setenv("DCIDE_WEB_DIR", "")
	if Files() != nil {
		t.Error("a dcide built without the page has one")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<p>dev</p>"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DCIDE_WEB_DIR", dir)
	b, err := fs.ReadFile(Files(), "index.html")
	if err != nil || string(b) != "<p>dev</p>" {
		t.Errorf("%q, %v", b, err)
	}
}
