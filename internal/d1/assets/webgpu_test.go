package assets

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLockPinsWebGPU(t *testing.T) {
	l, err := Locked()
	if err != nil {
		t.Fatal(err)
	}
	for _, plat := range []string{"linux/amd64", "linux/arm64", "darwin/arm64", "windows/amd64", "windows/arm64"} {
		w, ok := l.ONNXRuntime.WebGPU[plat]
		if !ok || len(w.SHA256) != 64 || len(w.Libs) != 1 || w.Version == "" || !strings.HasPrefix(w.URL, "https://files.pythonhosted.org/") {
			t.Errorf("no WebGPU plugin pinned for %s: %+v", plat, w)
		}
		if _, ok := l.ONNXRuntime.CPU[plat]; !ok {
			t.Errorf("%s: no CPU build to load the plugin into", plat)
		}
	}
}

func TestRuntimeWheelVersions(t *testing.T) {
	l, _ := Locked()
	if _, v, ok := RuntimeWheel(FlavourCPU); ok && v != l.ONNXRuntime.Version {
		t.Errorf("the CPU build's version %s, want the lock's %s", v, l.ONNXRuntime.Version)
	}
	if w, v, ok := RuntimeWheel(FlavourWebGPU); ok && v != w.Version {
		t.Errorf("the WebGPU plugin's version %s, want its own %s", v, w.Version)
	}
	if _, _, ok := RuntimeWheel("tpu"); ok {
		t.Error("a build nobody pins")
	}
}

func TestFlavourOf(t *testing.T) {
	for lib, want := range map[string]string{
		"/opt/ort/libonnxruntime.so.1.32.0":                                      FlavourCPU,
		"/cache/runtime/onnxruntime-1.32.0-linux-amd64-cuda/libonnxruntime.so":   FlavourCUDA,
		"/site-packages/onnxruntime_gpu/libonnxruntime.so":                       FlavourCUDA,
		"/cache/runtime/onnxruntime-1.27.0-linux-amd64-webgpu/libonnxruntime.so": FlavourWebGPU,
		`C:\ort-webgpu\onnxruntime.dll`:                                          FlavourWebGPU,
	} {
		if got := flavourOf(filepath.FromSlash(lib)); got != want {
			t.Errorf("%s: %s, want %s", lib, got, want)
		}
	}
}

func TestCompanionsOnlyForWebGPUOnWindows(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"onnxruntime.dll", "dxil.dll", "dxcompiler.dll"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rt := &Runtime{Path: filepath.Join(dir, "onnxruntime.dll"), Flavour: FlavourWebGPU}
	got := rt.Companions()
	if runtime.GOOS != "windows" {
		if len(got) != 0 {
			t.Errorf("companions outside Windows: %v", got)
		}
		return
	}
	if len(got) != 2 || filepath.Base(got[0]) != "dxil.dll" || filepath.Base(got[1]) != "dxcompiler.dll" {
		t.Errorf("companions %v, want dxil.dll then dxcompiler.dll", got)
	}
	rt.Flavour = FlavourCUDA
	if len(rt.Companions()) != 0 {
		t.Error("companions for the CUDA build")
	}
}

// TestWebGPURuntimeIsTheCPUBuildAndThePlugin resolves both from a cache, and
// neither when one is missing.
func TestWebGPURuntimeIsTheCPUBuildAndThePlugin(t *testing.T) {
	if !WebGPUPlatform() {
		t.Skip("no WebGPU plugin for this platform")
	}
	userCache(t)
	o := Options{CacheDir: t.TempDir(), Offline: true}
	put := func(flavour string) string {
		w, v, _ := RuntimeWheel(flavour)
		dir, lib := runtimeDir(&o, v, flavour), path.Base(w.Libs[0])
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{lib: "", ".complete": lib + "\n"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return filepath.Join(dir, lib)
	}
	ro := RuntimeOptions{Options: o, Flavour: FlavourWebGPU}
	plugin := put(FlavourWebGPU)
	if _, err := ResolveRuntime(context.Background(), ro); !errors.Is(err, ErrNotFetched) {
		t.Errorf("without the CPU build: %v, want ErrNotFetched", err)
	}
	cpu := put(FlavourCPU)
	rt, err := ResolveRuntime(context.Background(), ro)
	if err != nil {
		t.Fatal(err)
	}
	if rt.Path != cpu || rt.Plugin != plugin || rt.Flavour != FlavourWebGPU {
		t.Errorf("got %+v, want %s with %s", rt, cpu, plugin)
	}
	if rt, err := ResolveRuntime(context.Background(), RuntimeOptions{Options: o}); err != nil || rt.Plugin != "" {
		t.Errorf("the CPU build: %+v, %v", rt, err)
	}
}

func TestCompanionsRegexp(t *testing.T) {
	for name, want := range map[string]bool{
		"libonnxruntime_providers_shared.so": true,
		"onnxruntime_providers_cuda.dll":     true,
		"dxcompiler.dll":                     true,
		"dxil.dll":                           true,
		"onnxruntime_pybind11_state.pyd":     false,
		"dxcompiler.dll.bak":                 false,
	} {
		if got := companions.MatchString(name); got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}

func TestFindWebGPUOnLinux(t *testing.T) {
	if runtime.GOOS != "linux" || !WebGPUPlatform() {
		t.Skip("the render-node and Vulkan checks are Linux's")
	}
	userCache(t)
	dri, libs := t.TempDir(), t.TempDir()
	oldNodes, oldDirs := renderNodes, vulkanDirs
	t.Cleanup(func() { renderNodes, vulkanDirs = oldNodes, oldDirs })
	renderNodes = filepath.Join(dri, "renderD*")
	vulkanDirs = func() []string { return []string{libs} }
	o := &Options{CacheDir: t.TempDir()}

	if w := FindWebGPU(o); w.Candidate || !strings.Contains(w.Why(), "render node") {
		t.Errorf("no render node: %+v %q", w, w.Why())
	}
	if err := os.WriteFile(filepath.Join(dri, "renderD128"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if w := FindWebGPU(o); w.Candidate || !strings.Contains(w.Why(), "Vulkan") {
		t.Errorf("no Vulkan loader: %+v %q", w, w.Why())
	}
	if err := os.WriteFile(filepath.Join(libs, "libvulkan.so.1"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	w := FindWebGPU(o)
	if !w.Candidate || w.Why() != "" {
		t.Errorf("a GPU and a loader: %+v %q", w, w.Why())
	}
	if w.Cached {
		t.Error("cached in an empty cache")
	}
}
