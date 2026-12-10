// Package cuda brings up the GPU build of ONNX Runtime: the NVIDIA driver
// and CUDA libraries found (or fetched), the runtime resolved and loaded,
// and the CUDA libraries it links against preloaded. d1 and the speech
// model share it, and so share the one runtime a process loads.
package cuda

import (
	"context"
	"errors"
	"fmt"

	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/ort"
)

// Provider is ONNX Runtime's name for its CUDA execution provider.
const Provider = "CUDAExecutionProvider"

// Load returns the GPU build of ONNX Runtime, ready for CUDA sessions. lib
// names a runtime to use instead of the cached one; fetch lets the CUDA
// stack and the runtime be downloaded when they are missing.
func Load(ctx context.Context, ao assets.Options, lib string, fetch bool) (*assets.Runtime, *ort.Library, error) {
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
	rt, err := assets.ResolveRuntime(ctx, assets.RuntimeOptions{Options: ao, Lib: lib, CUDA: true, Fetch: fetch})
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
	if !l.HasProvider(Provider) {
		return nil, nil, fmt.Errorf("%s is not a GPU build of ONNX Runtime", rt.Path)
	}
	if err := ort.Preload(g.Libs); err != nil {
		return nil, nil, fmt.Errorf("loading the CUDA libraries: %w", err)
	}
	return rt, l, nil
}
