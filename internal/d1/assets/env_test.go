package assets

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// userCache points os.UserCacheDir at a temporary folder.
func userCache(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	switch runtime.GOOS {
	case "windows":
		t.Setenv("LocalAppData", d)
	case "darwin", "ios":
		t.Setenv("HOME", d)
		d = filepath.Join(d, "Library", "Caches")
	default:
		t.Setenv("XDG_CACHE_HOME", d)
	}
	t.Setenv("DCIDE_CACHE_DIR", "")
	t.Setenv("PWRQ_D1_CACHE_DIR", "")
	return d
}

func TestEnvPrefersDcide(t *testing.T) {
	t.Setenv("DCIDE_DEVICE", "")
	t.Setenv("PWRQ_D1_DEVICE", "cpu")
	if got := Env("DEVICE"); got != "cpu" {
		t.Errorf("pwrq fallback: %q", got)
	}
	t.Setenv("DCIDE_DEVICE", "gpu")
	if got := Env("DEVICE"); got != "gpu" {
		t.Errorf("dcide first: %q", got)
	}
}

func TestCacheDirIsDcides(t *testing.T) {
	root := userCache(t)
	if got, want := CacheDir(), filepath.Join(root, "dcide", "d1"); got != want {
		t.Errorf("CacheDir = %s, want %s", got, want)
	}
}

// A runtime pwrq unpacked is used, read-only, when dcide has none.
func TestRuntimeFromPwrqCache(t *testing.T) {
	root := userCache(t)
	l, err := Locked()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := l.ONNXRuntime.CPU[Platform()]; !ok {
		t.Skip("no ONNX Runtime pinned for", Platform())
	}
	pw := &Options{CacheDir: filepath.Join(root, "pwrq", "d1")}
	dir := runtimeDir(pw, l.ONNXRuntime.Version, "cpu")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "libonnxruntime.so"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".complete"), []byte("libonnxruntime.so\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rt, err := ResolveRuntime(context.Background(), RuntimeOptions{Options: Options{Offline: true}})
	if err != nil {
		t.Fatal(err)
	}
	if rt.Source != "pwrq-cache" || filepath.Dir(rt.Path) != dir {
		t.Errorf("runtime %+v, want pwrq's in %s", rt, dir)
	}
	if _, err := os.Stat(filepath.Join(root, "dcide")); !os.IsNotExist(err) {
		t.Errorf("reading pwrq's cache wrote to dcide's: %v", err)
	}

	// A cache the user chose is the only one looked in.
	_, err = ResolveRuntime(context.Background(), RuntimeOptions{Options: Options{CacheDir: t.TempDir(), Offline: true}})
	if err == nil {
		t.Error("an explicit cache dir still fell back to pwrq's")
	}
}
