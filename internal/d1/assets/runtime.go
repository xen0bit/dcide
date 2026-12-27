package assets

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

// The builds of ONNX Runtime dcide runs on. Each also runs on the CPU.
const (
	FlavourCPU    = "cpu"
	FlavourCUDA   = "cuda"   // onnxruntime-gpu: NVIDIA's CUDA
	FlavourWebGPU = "webgpu" // the CPU build and the onnxruntime-ep-webgpu plugin: any GPU, through Dawn
)

// Runtime is a resolved ONNX Runtime library.
type Runtime struct {
	Path    string // the library to load
	Plugin  string // FlavourWebGPU: the execution provider's library, "" for a library the user named
	Flavour string // FlavourCPU, FlavourCUDA or FlavourWebGPU
	Source  string // "flag", "cache", "download"
}

// RuntimeOptions say which ONNX Runtime to use.
type RuntimeOptions struct {
	Options
	Lib     string // a library the user named: used as is
	Flavour string // "" is FlavourCPU
	Fetch   bool   // download it when missing
}

// companions are the libraries ONNX Runtime loads from its own folder: its
// providers, and on Windows the shader compiler WebGPU's Dawn loads from the
// plugin's.
var companions = regexp.MustCompile(`^((lib)?onnxruntime_providers_(shared|cuda)\.(so|dll|dylib)|dxcompiler\.dll|dxil\.dll)$`)

// Companions are the libraries beside a runtime that must be loaded before
// its first session, because it opens them by name later, after the loader
// has forgotten its folder: Dawn's DirectX shader compiler, on Windows,
// beside the WebGPU plugin (or a library with WebGPU in it).
func (r *Runtime) Companions() []string {
	if r.Flavour != FlavourWebGPU || runtime.GOOS != "windows" {
		return nil
	}
	lib := r.Plugin
	if lib == "" {
		lib = r.Path
	}
	var out []string
	for _, name := range []string{"dxil.dll", "dxcompiler.dll"} {
		p := filepath.Join(filepath.Dir(lib), name)
		if _, err := os.Stat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// flavourOf guesses the build of a library the user named.
func flavourOf(lib string) string {
	switch l := strings.ToLower(filepath.Base(filepath.Dir(lib)) + "/" + filepath.Base(lib)); {
	case strings.Contains(l, "webgpu"):
		return FlavourWebGPU
	case strings.Contains(l, "gpu"), strings.Contains(l, "cuda"):
		return FlavourCUDA
	}
	return FlavourCPU
}

// RuntimeWheel is the pinned wheel of a build for this platform, and its
// version; for FlavourWebGPU, the plugin's.
func RuntimeWheel(flavour string) (Wheel, string, bool) {
	l, err := Locked()
	if err != nil {
		return Wheel{}, "", false
	}
	var pins map[string]Wheel
	switch flavour {
	case "", FlavourCPU:
		pins = l.ONNXRuntime.CPU
	case FlavourCUDA:
		pins = l.ONNXRuntime.CUDA
	case FlavourWebGPU:
		pins = l.ONNXRuntime.WebGPU
	}
	w, ok := pins[Platform()]
	v := w.Version
	if v == "" {
		v = l.ONNXRuntime.Version
	}
	return w, v, ok
}

func runtimeDir(o *Options, version, flavour string) string {
	return filepath.Join(o.Cache(), "runtime", fmt.Sprintf("onnxruntime-%s-%s-%s-%s", version, runtime.GOOS, runtime.GOARCH, flavour))
}

// complete returns the library in a runtime folder whose unpacking finished.
func complete(dir string) (string, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, ".complete"))
	if err != nil {
		return "", false
	}
	p := filepath.Join(dir, strings.TrimSpace(string(raw)))
	if _, err := os.Stat(p); err != nil {
		return "", false
	}
	return p, true
}

// LibFromEnv is the library DCIDE_ORT_LIB (or PWRQ_D1_ORT_LIB) or
// ONNXRUNTIME_LIB names.
func LibFromEnv() string {
	if v := Env("ORT_LIB"); v != "" {
		return v
	}
	return os.Getenv("ONNXRUNTIME_LIB")
}

// ResolveRuntime finds the ONNX Runtime library.
func ResolveRuntime(ctx context.Context, opt RuntimeOptions) (*Runtime, error) {
	if opt.Lib != "" {
		if _, err := os.Stat(opt.Lib); err != nil {
			return nil, fmt.Errorf("onnxruntime library: %w", err)
		}
		return &Runtime{Path: opt.Lib, Source: "flag", Flavour: flavourOf(opt.Lib)}, nil
	}
	flavour := opt.Flavour
	if flavour == "" {
		flavour = FlavourCPU
	}
	if flavour != FlavourWebGPU {
		return resolveWheel(ctx, opt, flavour)
	}
	plugin, err := resolveWheel(ctx, opt, FlavourWebGPU)
	if err != nil {
		return nil, err
	}
	rt, err := resolveWheel(ctx, opt, FlavourCPU)
	if err != nil {
		return nil, err
	}
	rt.Plugin, rt.Flavour = plugin.Path, FlavourWebGPU
	return rt, nil
}

// ResolveWebGPUPlugin finds the WebGPU plugin alone, for a runtime the user
// named that has no WebGPU in it.
func ResolveWebGPUPlugin(ctx context.Context, opt RuntimeOptions) (string, error) {
	rt, err := resolveWheel(ctx, opt, FlavourWebGPU)
	if err != nil {
		return "", err
	}
	return rt.Path, nil
}

// resolveWheel finds the library of one pinned wheel.
func resolveWheel(ctx context.Context, opt RuntimeOptions, flavour string) (*Runtime, error) {
	plat := Platform()
	wheel, version, ok := RuntimeWheel(flavour)
	if !ok {
		switch flavour {
		case FlavourCUDA:
			return nil, fmt.Errorf("ONNX Runtime has no CUDA build for %s", plat)
		case FlavourWebGPU:
			return nil, fmt.Errorf("ONNX Runtime has no WebGPU build for %s", plat)
		}
		return nil, fmt.Errorf("ONNX Runtime has no build for %s", plat)
	}
	dir := runtimeDir(&opt.Options, version, flavour)
	if p, ok := complete(dir); ok {
		return &Runtime{Path: p, Flavour: flavour, Source: "cache"}, nil
	}
	if lo := opt.legacy(); lo != nil {
		if p, ok := complete(runtimeDir(lo, version, flavour)); ok {
			return &Runtime{Path: p, Flavour: flavour, Source: "pwrq-cache"}, nil
		}
	}
	if !opt.Fetch {
		return nil, fmt.Errorf("ONNX Runtime (%s) is not in the cache: %w", flavour, ErrNotFetched)
	}
	p, err := fetchWheel(ctx, &opt.Options, wheel, dir, func(name string) bool {
		folder := path.Dir(wheel.Libs[0])
		return slices.Contains(wheel.Libs, name) || companions.MatchString(path.Base(name)) && path.Dir(name) == folder ||
			path.Dir(name) == path.Join(folder, d3d12Dir)
	}, path.Base(wheel.Libs[0]))
	if err != nil {
		return nil, err
	}
	return &Runtime{Path: p, Flavour: flavour, Source: "download"}, nil
}

// d3d12Dir is the folder the WebGPU plugin looks for its Direct3D 12 runtime
// in, beside itself, on Windows.
const d3d12Dir = "D3D12"

// fetchWheel downloads a wheel and unpacks the files keep picks, flat (but
// for d3d12Dir), into dir; it returns the path of main inside dir.
func fetchWheel(ctx context.Context, o *Options, w Wheel, dir string, keep func(string) bool, main string) (string, error) {
	tmp := filepath.Join(o.Cache(), "downloads", w.File)
	o.logf("downloading %s (%s)", w.File, HumanBytes(w.Size))
	if err := fetch(ctx, o, w.URL, tmp, w.SHA256, w.Size, nil); err != nil {
		return "", err
	}
	o.progress(Event{Step: "unpacking", Name: w.File})
	if err := unzip(tmp, dir, keep); err != nil {
		return "", fmt.Errorf("unpacking %s: %w", w.File, err)
	}
	for _, f := range []string{tmp, tmp + ".sha256", tmp + ".lock"} {
		_ = os.Remove(f)
	}
	if main == "" {
		return dir, nil
	}
	p := filepath.Join(dir, main)
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("%s has no %s", w.File, main)
	}
	if err := os.WriteFile(filepath.Join(dir, ".complete"), []byte(main+"\n"), 0o644); err != nil {
		return "", err
	}
	return p, nil
}

func unzip(archive, dir string, keep func(string) bool) error {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer func() { _ = zr.Close() }()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !keep(f.Name) {
			continue
		}
		dst := filepath.Join(dir, path.Base(f.Name))
		if path.Base(path.Dir(f.Name)) == d3d12Dir {
			dst = filepath.Join(dir, d3d12Dir, path.Base(f.Name))
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		err = writeFileFrom(dst, rc, 0o755)
		_ = rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func writeFileFrom(dst string, r io.Reader, perm os.FileMode) error {
	tmp := dst + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}
