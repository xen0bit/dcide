package gui

import (
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/session"
)

// These test the window's plain logic; Tk itself is tried by
// `dcide gui --smoke`, which needs a display and the main thread.

func TestTclList(t *testing.T) {
	got := tclList([]string{"ok", "", "a b", "x{y}", `back\slash`, "line\nbreak"})
	want := `ok {} a\ b x\{y\} back\\slash line\nbreak`
	if got != want {
		t.Errorf("tclList = %q, want %q", got, want)
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"a.png":          "a.png",
		"/tmp/x y.png":   "'/tmp/x y.png'",
		"it's":           `'it'\''s'`,
		"":               "''",
		`{"a": "b"}`:     `'{"a": "b"}'`,
		"--threshold=.5": "--threshold=.5",
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

// fileURI is the URI a file manager copies for path: file:///C:/… on
// Windows.
func fileURI(path string) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

func TestURIPath(t *testing.T) {
	for in, want := range map[string]string{
		"file:///home/r/a%20b.png": "/home/r/a b.png",
		"file:///C:/Users/r/a.png": "C:/Users/r/a.png",
		"file://localhost/tmp/x":   "/tmp/x",
	} {
		got, ok := uriPath(in)
		if !ok || got != filepath.FromSlash(want) {
			t.Errorf("uriPath(%q) = %q, %v; want %q", in, got, ok, filepath.FromSlash(want))
		}
	}
	if _, ok := uriPath("https://example.com/a.png"); ok {
		t.Error("uriPath took an https URI")
	}
}

func TestParsePaths(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a b.png")
	if err := os.WriteFile(a, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	clip := "copy\n" + fileURI(a) + "\n" + a + "\n/does/not/exist\n" + dir + "\n"
	got := parsePaths(clip)
	if len(got) != 2 || got[0] != a || got[1] != a {
		t.Errorf("parsePaths = %q, want the file twice", got)
	}
}

func TestWalk(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"a.png", "b.txt", "sub/c.png", ".hidden/d.png"} {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := walk(dir, "*.png", true)
	if err != nil || len(got) != 2 {
		t.Errorf("walk recursive = %q, %v; want a.png and sub/c.png", got, err)
	}
	got, _ = walk(dir, "*.png *.txt", false)
	if len(got) != 2 {
		t.Errorf("walk flat = %q, want a.png and b.txt", got)
	}
	if _, err := walk("", "*", true); err == nil {
		t.Error("walk with no folder: want an error")
	}
}

func TestPrefsSettings(t *testing.T) {
	t.Setenv("DCIDE_DEVICE", "cpu")
	t.Setenv("DCIDE_DAEMON", "")
	s := Prefs{}.settings()
	if s.D1.Device != "cpu" || s.Set("device") || s.Daemon != session.DaemonAuto {
		t.Errorf("empty prefs: device %q (explicit %v), daemon %q; want the environment's", s.D1.Device, s.Set("device"), s.Daemon)
	}
	s = Prefs{Device: "gpu", Threads: 3, Daemon: "never"}.settings()
	if s.D1.Device != "gpu" || !s.Set("device") || s.D1.Threads != 3 || s.ASR.Threads != 3 || s.Daemon != "never" {
		t.Errorf("prefs not laid over the environment: %+v", s)
	}
	// The speech model follows the default `dcide models use` and "Set as
	// default" save.
	cfg := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("DCIDE_CONFIG", cfg)
	t.Setenv("DCIDE_ASR_MODEL", "")
	if err := os.WriteFile(cfg, []byte(`{"asr_model": "cohere-transcribe-2-nano"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if s := (Prefs{}).settings(); s.ASR.Model != "cohere-transcribe-2-nano" {
		t.Errorf("the saved speech model is not used: %q", s.ASR.Model)
	}
}

func TestPrefsRoundTrip(t *testing.T) {
	t.Setenv("DCIDE_GUI_CONFIG", filepath.Join(t.TempDir(), "d", "gui.json"))
	p := Prefs{Device: "cpu", MaxTokens: 512, Verbose: true, Theme: "dark", RecentFlows: []string{"/a/b.flow.json"}}
	if err := p.save(); err != nil {
		t.Fatal(err)
	}
	got, err := loadPrefs()
	if err != nil || !reflect.DeepEqual(got, p) {
		t.Errorf("loadPrefs = %+v, %v; want %+v", got, err, p)
	}
}

func TestNumber(t *testing.T) {
	if v, ok := number(" 8 ").(int); !ok || v != 8 {
		t.Errorf("number(8) = %#v, want int 8", number(" 8 "))
	}
	if v, ok := number("2.5").(float64); !ok || v != 2.5 {
		t.Errorf("number(2.5) = %#v", number("2.5"))
	}
	if v, ok := number("lots").(string); !ok || v != "lots" {
		t.Errorf("number(lots) = %#v, want the text back for the check to name", number("lots"))
	}
}
