package assets

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLockPinsTheSpeechModels(t *testing.T) {
	l, err := Locked()
	if err != nil {
		t.Fatal(err)
	}
	names := ASRVariants()
	if len(names) < 2 || names[0] != "cohere-transcribe-2" || l.ASR.Default != names[0] {
		t.Fatalf("speech models %v, default %q", names, l.ASR.Default)
	}
	for _, name := range names {
		v := l.ASR.Variants[name]
		if !strings.Contains(v.Repo, "cohere-transcribe") || len(v.Revision) != 40 || v.Label == "" {
			t.Errorf("%s: %s@%s %q", name, v.Repo, v.Revision, v.Label)
		}
		for _, f := range asrDirFiles {
			if p, ok := v.Files[f]; !ok || len(p.SHA256) != 64 || p.Size <= 0 {
				t.Errorf("%s: %s is not pinned: %+v", name, f, p)
			}
		}
		for _, f := range v.Use {
			if _, ok := v.Files[f]; !ok {
				t.Errorf("%s: %s is used but not pinned", name, f)
			}
		}
	}
}

func TestASRVariantSizes(t *testing.T) {
	for name, want := range map[string][2]int64{"": {2 << 30, 3 << 30}, "cohere-transcribe-2": {2 << 30, 3 << 30}, "cohere-transcribe-2-nano": {400 << 20, 600 << 20}} {
		if n := ASRSize(name); n < want[0] || n > want[1] {
			t.Errorf("%q is %s", name, HumanBytes(n))
		}
	}
	if _, _, err := ASRVariantOf("whisper"); err == nil || !strings.Contains(err.Error(), "cohere-transcribe-2-nano") {
		t.Errorf("an unknown name: %v", err)
	}
	if name, _, err := ASRVariantOf(""); err != nil || name != "cohere-transcribe-2" {
		t.Errorf("the default: %q, %v", name, err)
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

func TestResolveASRVariantCache(t *testing.T) {
	cache := t.TempDir()
	o := Options{CacheDir: cache}
	two, _ := ASRCacheDir(&o, "")
	nano, _ := ASRCacheDir(&o, "cohere-transcribe-2-nano")
	if two == nano || !strings.Contains(nano, "nano") {
		t.Errorf("the variants share a folder: %s, %s", two, nano)
	}
	_, err := ResolveASR(context.Background(), ASROptions{Options: o, Variant: "cohere-transcribe-2-nano"})
	if !errors.Is(err, ErrNotFetched) || !strings.Contains(err.Error(), "cohere-transcribe-2-nano") {
		t.Errorf("an empty cache: %v", err)
	}
	if _, err := ResolveASR(context.Background(), ASROptions{Options: o, Variant: "nope"}); err == nil || errors.Is(err, ErrNotFetched) {
		t.Errorf("an unknown variant: %v", err)
	}
}
