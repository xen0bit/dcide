// Package accel brings up a GPU build of ONNX Runtime: the CUDA build, for
// NVIDIA GPUs, with the driver and CUDA libraries found (or fetched) and
// preloaded; or the WebGPU build, for any GPU. d1 and the speech model share
// it, and so share the one runtime a process loads.
package accel

import (
	"context"
	"errors"
	"fmt"

	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/ort"
)

// ONNX Runtime's names for the execution providers.
const (
	CUDAProvider   = "CUDAExecutionProvider"
	WebGPUProvider = "WebGpuExecutionProvider"
)

// Of is the GPU provider a loaded runtime offers, ort.CPU when it has none.
func Of(l *ort.Library) ort.Provider {
	switch {
	case l == nil:
		return ort.CPU
	case l.HasProvider(CUDAProvider):
		return ort.CUDA
	case l.HasProvider(WebGPUProvider):
		return ort.WebGPU
	}
	return ort.CPU
}

// LoadCUDA returns the GPU build of ONNX Runtime, ready for CUDA sessions.
// lib names a runtime to use instead of the cached one; fetch lets the CUDA
// stack and the runtime be downloaded when they are missing.
func LoadCUDA(ctx context.Context, ao assets.Options, lib string, fetch bool) (*assets.Runtime, *ort.Library, error) {
	g := assets.FindGPU(&ao)
	if !g.Usable() && fetch && g.Driver != "" {
		if err := assets.FetchGPU(ctx, &ao); err != nil {
			return nil, nil, err
		}
		g = assets.FindGPU(&ao)
	}
	if !g.Usable() {
		return nil, nil, errors.New(g.Why())
	}
	rt, err := assets.ResolveRuntime(ctx, assets.RuntimeOptions{Options: ao, Lib: lib, Flavour: assets.FlavourCUDA, Fetch: fetch})
	if err != nil {
		if errors.Is(err, assets.ErrNotFetched) {
			return nil, nil, errors.New("the GPU build of ONNX Runtime is not in the cache; `dcide fetch --gpu` installs it")
		}
		return nil, nil, err
	}
	l, err := ort.Load(rt.Path)
	if err != nil {
		return nil, nil, err
	}
	if !l.HasProvider(CUDAProvider) {
		return nil, nil, fmt.Errorf("%s is not a CUDA build of ONNX Runtime", rt.Path)
	}
	if err := ort.Preload(g.Libs); err != nil {
		return nil, nil, fmt.Errorf("loading the CUDA libraries: %w", err)
	}
	return rt, l, nil
}

// LoadWebGPU returns the WebGPU build of ONNX Runtime. Unless force, it
// refuses a machine FindWebGPU sees no GPU on, so that auto never settles
// for a software rasteriser slower than the CPU build; fetch lets the
// runtime be downloaded when it is missing.
func LoadWebGPU(ctx context.Context, ao assets.Options, lib string, fetch, force bool) (*assets.Runtime, *ort.Library, error) {
	if w := assets.FindWebGPU(&ao); !w.Candidate && (!force || !assets.WebGPUPlatform()) {
		return nil, nil, errors.New(w.Why())
	}
	rt, err := assets.ResolveRuntime(ctx, assets.RuntimeOptions{Options: ao, Lib: lib, Flavour: assets.FlavourWebGPU, Fetch: fetch})
	if err != nil {
		if errors.Is(err, assets.ErrNotFetched) {
			return nil, nil, errors.New("the WebGPU build of ONNX Runtime is not in the cache; `dcide fetch --gpu` installs it")
		}
		return nil, nil, err
	}
	if err := ort.Preload(rt.Companions()); err != nil {
		return nil, nil, fmt.Errorf("loading the shader compiler: %w", err)
	}
	l, err := ort.Load(rt.Path)
	if err != nil {
		return nil, nil, err
	}
	if !l.HasProvider(WebGPUProvider) {
		return nil, nil, fmt.Errorf("%s is not a WebGPU build of ONNX Runtime", rt.Path)
	}
	return rt, l, nil
}
