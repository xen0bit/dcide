package assets

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
)

// WebGPU is what was found of a GPU the WebGPU build of ONNX Runtime can
// run on: any vendor's (AMD, Intel, NVIDIA, Apple, integrated or not),
// through Vulkan on Linux, Direct3D 12 on Windows and Metal on macOS.
type WebGPU struct {
	// Candidate: the platform has the build and the machine seems to have
	// a GPU for it. Whether a session opens is known only by trying.
	Candidate bool
	// Cached: the runtime and the decoder it runs (q4, the CPU's) are
	// downloaded.
	Cached bool
	why    string
}

// Why is a one-line reason WebGPU is not a candidate, "" when it is.
func (w WebGPU) Why() string { return w.why }

// WebGPUPlatform reports whether this platform has a WebGPU build of ONNX
// Runtime.
func WebGPUPlatform() bool {
	_, _, ok := RuntimeWheel(FlavourWebGPU)
	return ok
}

// FindWebGPU looks for what the WebGPU build needs. It never loads anything:
// on Linux a GPU is a DRM render node and a Vulkan loader, so a container
// with neither, or a machine whose only Vulkan device is the lavapipe
// software rasteriser, is not a candidate.
func FindWebGPU(o *Options) WebGPU {
	var w WebGPU
	if !WebGPUPlatform() {
		w.why = fmt.Sprintf("ONNX Runtime has no WebGPU build for %s", Platform())
		return w
	}
	if runtime.GOOS == "linux" {
		if nodes, _ := filepath.Glob(renderNodes); len(nodes) == 0 {
			w.why = "no GPU found (no render node in /dev/dri)"
			return w
		}
		if vulkanLoader() == "" {
			w.why = "the Vulkan loader (libvulkan.so.1) is not installed"
			return w
		}
	}
	w.Candidate = true
	var off Options
	if o != nil {
		off = *o
	}
	off.Offline, off.Progress, off.Log = true, nil, nil
	_, err := ResolveRuntime(context.Background(), RuntimeOptions{Options: off, Flavour: FlavourWebGPU})
	if err == nil {
		_, err = ResolveModel(context.Background(), ModelOptions{Options: off})
	}
	w.Cached = err == nil
	return w
}

// renderNodes are the GPUs Linux exposes for compute; a variable so tests
// can point it elsewhere.
var renderNodes = "/dev/dri/renderD*"

// vulkanDirs are searched for the Vulkan loader, the dynamic linker's own
// path first; a variable so tests can point it elsewhere.
var vulkanDirs = func() []string {
	var dirs []string
	add := func(ds ...string) {
		for _, d := range ds {
			if d != "" && !slices.Contains(dirs, d) {
				dirs = append(dirs, d)
			}
		}
	}
	add(filepath.SplitList(os.Getenv("LD_LIBRARY_PATH"))...)
	m, _ := filepath.Glob("/usr/lib/*-linux-gnu")
	add(m...)
	m, _ = filepath.Glob("/lib/*-linux-gnu")
	add(m...)
	add("/usr/lib64", "/lib64", "/usr/lib", "/lib", "/usr/local/lib", "/run/opengl-driver/lib")
	return dirs
}

func vulkanLoader() string {
	for _, d := range vulkanDirs() {
		p := filepath.Join(d, "libvulkan.so.1")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// FetchWebGPU downloads the WebGPU build of ONNX Runtime and the decoder it
// runs, the q4 one the CPU runs too.
func FetchWebGPU(ctx context.Context, o *Options) error {
	if _, err := ResolveRuntime(ctx, RuntimeOptions{Options: *o, Flavour: FlavourWebGPU, Fetch: true}); err != nil {
		return err
	}
	_, err := ResolveModel(ctx, ModelOptions{Options: *o, Fetch: true})
	return err
}
