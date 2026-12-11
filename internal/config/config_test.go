package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "config.json")
	t.Setenv("DCIDE_CONFIG", p)
	if c, err := Load(); err != nil || c != (Config{}) {
		t.Fatalf("no file: %+v, %v", c, err)
	}
	if err := Save(Config{ASRModel: "cohere-transcribe-2-nano"}); err != nil {
		t.Fatal(err)
	}
	if c := Get(); c.ASRModel != "cohere-transcribe-2-nano" {
		t.Errorf("read back %+v", c)
	}
	if _, err := os.Stat(p + ".tmp"); !os.IsNotExist(err) {
		t.Error("the temporary copy is left behind")
	}
	if err := Save(Config{}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(p)
	if string(raw) != "{}\n" {
		t.Errorf("a cleared file holds %q", raw)
	}
}

func TestBadFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("DCIDE_CONFIG", p)
	if err := os.WriteFile(p, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil {
		t.Error("a broken file loaded")
	}
	if c := Get(); c != (Config{}) {
		t.Errorf("Get of a broken file: %+v", c)
	}
}
