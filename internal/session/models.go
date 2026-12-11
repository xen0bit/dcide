package session

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/daemon"
)

// FetchSpec says what to download besides d1-2B and ONNX Runtime.
type FetchSpec struct {
	GPU   bool // the CUDA 13 / cuDNN 9 libraries and the GPU decoder
	Audio bool // the speech model
}

// Fetch stages, reported as each is ready.
const (
	FetchedModel  = "model"  // d1-2B and ONNX Runtime
	FetchedSpeech = "speech" // the speech model
	FetchedGPU    = "gpu"    // the CUDA stack and the q4f16 decoder
)

// Fetch downloads what spec asks for into ao's cache, reporting each file
// through ao.Progress and each stage, once ready, through ready.
func Fetch(ctx context.Context, o d1.Options, asrDir string, ao assets.Options, spec FetchSpec, ready func(stage string)) error {
	if o.Offline {
		return errors.New("fetch downloads; it cannot run offline")
	}
	done := func(stage string) {
		if ready != nil {
			ready(stage)
		}
	}
	if _, err := assets.ResolveRuntime(ctx, assets.RuntimeOptions{Options: ao, Lib: o.ORTLib, Fetch: true}); err != nil {
		return err
	}
	if _, err := assets.ResolveModel(ctx, assets.ModelOptions{Options: ao, Dir: o.ModelDir, Fetch: true}); err != nil {
		return err
	}
	done(FetchedModel)
	if spec.Audio {
		if _, err := assets.ResolveASR(ctx, assets.ASROptions{Options: ao, Dir: asrDir, Fetch: true}); err != nil {
			return err
		}
		done(FetchedSpeech)
	}
	if !spec.GPU {
		return nil
	}
	g := assets.FindGPU(&ao)
	if g.Driver == "" || !assets.CUDAPlatform() {
		return errors.New(g.Why())
	}
	if err := assets.FetchGPU(ctx, &ao); err != nil {
		return err
	}
	if g = assets.FindGPU(&ao); !g.Usable() {
		return fmt.Errorf("fetched, but the GPU is still unusable: %s", g.Why())
	}
	done(FetchedGPU)
	return nil
}

// StatusReport is what `dcide status` reports: the pins, what is cached,
// the GPU, the loaded model, and what this process would load. It never
// downloads.
type StatusReport struct {
	Version     string
	Model       Pin
	ASR         Pin
	ONNXRuntime string
	Platform    string
	Cache       string
	PwrqCache   string // "" when there is none
	Cached      Cached
	GPU         GPUReport
	// Daemon is the loaded model, nil when none is running; DaemonError is
	// why it could not be asked.
	Daemon      *daemon.Status
	DaemonError string
	// Local is what this process would load: Skipped beside a ready
	// daemon, else its Info or why it failed.
	Local LocalReport
}

// Pin is a pinned Hugging Face repository.
type Pin struct{ Repo, Revision string }

// Cached says which downloads are present.
type Cached struct{ CPU, GPU, ASR bool }

// GPUReport is the NVIDIA driver and CUDA libraries found.
type GPUReport struct {
	Driver  string
	Usable  bool
	Why     string
	Missing []string
}

// LocalReport is a trial load's outcome.
type LocalReport struct {
	Skipped string
	Info    *d1.Info
	Error   string
}

// Status gathers the report. probeLocal loads the model to see where it
// would run (skipped while a daemon holds it: on a GPU the trial could run
// out of memory the daemon holds); without it, Local is left empty.
func Status(ctx context.Context, o d1.Options, socket, version string, open Opener, probeLocal bool) (*StatusReport, error) {
	o.Offline = true
	ao := assets.Options{CacheDir: o.CacheDir, Offline: true}
	l, err := assets.Locked()
	if err != nil {
		return nil, err
	}
	g := assets.FindGPU(&ao)
	cached := func(gpu bool) bool {
		_, err := assets.ResolveModel(ctx, assets.ModelOptions{Options: ao, GPU: gpu})
		return err == nil
	}
	_, asrErr := assets.ResolveASR(ctx, assets.ASROptions{Options: ao})
	missing := slices.Clone(g.Missing)
	slices.Sort(missing)
	r := &StatusReport{
		Version:     version,
		Model:       Pin{l.Model.Repo, l.Model.Revision},
		ASR:         Pin{l.ASR.Repo, l.ASR.Revision},
		ONNXRuntime: l.ONNXRuntime.Version,
		Platform:    assets.Platform(),
		Cache:       ao.Cache(),
		PwrqCache:   ao.LegacyCache(),
		Cached:      Cached{CPU: cached(false), GPU: cached(true), ASR: asrErr == nil},
		GPU:         GPUReport{Driver: g.Driver, Usable: g.Usable(), Why: g.Why(), Missing: missing},
	}
	daemonReady := false
	if paths, err := daemon.Resolve(socket); err != nil {
		r.DaemonError = err.Error()
	} else {
		c := daemon.NewClient(paths)
		st, err := c.Status(ctx)
		c.Close()
		switch {
		case err == nil:
			r.Daemon = st
			daemonReady = st.State == daemon.StateReady
		case !errors.Is(err, daemon.ErrNotRunning):
			r.DaemonError = err.Error()
		}
	}
	switch {
	case !probeLocal:
	case daemonReady:
		r.Local.Skipped = "a model is loaded; calls use it"
	default:
		if mdl, err := open(ctx, o); err == nil {
			info := mdl.Info()
			r.Local.Info = &info
			mdl.Close()
		} else {
			r.Local.Error = err.Error()
		}
	}
	return r, nil
}

// JSON is the report as `dcide status` prints it.
func (r *StatusReport) JSON() map[string]any {
	out := map[string]any{
		"version":     r.Version,
		"model":       map[string]any{"repo": r.Model.Repo, "revision": r.Model.Revision},
		"asr":         map[string]any{"repo": r.ASR.Repo, "revision": r.ASR.Revision},
		"onnxruntime": r.ONNXRuntime,
		"platform":    r.Platform,
		"cache":       r.Cache,
		"cached":      map[string]any{"cpu": r.Cached.CPU, "gpu": r.Cached.GPU, "asr": r.Cached.ASR},
		"gpu":         map[string]any{"driver": r.GPU.Driver, "usable": r.GPU.Usable, "why": r.GPU.Why, "missing": r.GPU.Missing},
	}
	if r.PwrqCache != "" {
		out["pwrq_cache"] = r.PwrqCache
	}
	out["daemon"] = nil
	if r.Daemon != nil {
		out["daemon"] = r.Daemon
	}
	if r.DaemonError != "" {
		out["daemon_error"] = r.DaemonError
	}
	switch {
	case r.Local.Skipped != "":
		out["local"] = map[string]any{"skipped": r.Local.Skipped}
	case r.Local.Info != nil:
		out["local"] = map[string]any{"info": *r.Local.Info}
	case r.Local.Error != "":
		out["local"] = map[string]any{"error": r.Local.Error}
	}
	return out
}
