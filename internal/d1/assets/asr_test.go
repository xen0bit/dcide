package assets

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLockPinsTheSpeechModel(t *testing.T) {
	l, err := Locked()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(l.ASR.Repo, "cohere-transcribe") || len(l.ASR.Revision) != 40 {
		t.Fatalf("speech model %s@%s", l.ASR.Repo, l.ASR.Revision)
	}
	for _, name := range asrDirFiles {
		f, ok := l.ASR.Files[name]
		if !ok || len(f.SHA256) != 64 || f.Size <= 0 {
			t.Errorf("%s is not pinned: %+v", name, f)
		}
	}
	for _, name := range l.ASR.Use {
		if _, ok := l.ASR.Files[name]; !ok {
			t.Errorf("%s is used but not pinned", name)
		}
	}
	if n := ASRSize(); n < 2<<30 || n > 3<<30 {
		t.Errorf("the speech model is %s", HumanBytes(n))
	}
}

func TestResolveASR(t *testing.T) {
	ctx := context.Background()
	cache := t.TempDir()
	// Not cached, not to be fetched.
	_, err := ResolveASR(ctx, ASROptions{Options: Options{CacheDir: cache}})
	if !errors.Is(err, ErrNotFetched) {
		t.Errorf("an empty cache: %v", err)
	}
	// Offline, a fetch fails without the network.
	_, err = ResolveASR(ctx, ASROptions{Options: Options{CacheDir: cache, Offline: true}, Fetch: true})
	if !errors.Is(err, ErrOffline) {
		t.Errorf("offline: %v", err)
	}
	// A folder the user named is used as is, when it has the files.
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "onnx"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range asrDirFiles {
		if name == ASRTokenizer {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ResolveASR(ctx, ASROptions{Dir: dir}); err == nil {
		t.Error("a folder without tokenizer.json resolved")
	}
	if err := os.WriteFile(filepath.Join(dir, ASRTokenizer), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := ResolveASR(ctx, ASROptions{Dir: dir})
	if err != nil || a.Source != "dir" || a.Path(ASREncoder) != filepath.Join(dir, "onnx", "encoder_model_q4.onnx") {
		t.Errorf("a folder: %+v, %v", a, err)
	}
}
