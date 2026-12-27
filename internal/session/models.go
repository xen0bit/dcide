package session

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/daemon"
)

// FetchSpec says what to download besides d1-2B and ONNX Runtime.
type FetchSpec struct {
	// GPU fetches what this machine's GPU runs on: on an NVIDIA GPU the
	// CUDA 13 / cuDNN 9 libraries and the q4f16 decoder, else the WebGPU
	// build of ONNX Runtime (which runs the q4 decoder the CPU does).
	GPU bool
	// Backend picks the GPU build instead: GPUCUDA or GPUWebGPU.
	Backend string
	Audio   bool // the speech model
}

// GPU builds FetchSpec.Backend names.
const (
	GPUCUDA   = assets.FlavourCUDA
	GPUWebGPU = assets.FlavourWebGPU
)

// Fetch stages, reported as each is ready.
const (
	FetchedModel  = "model"  // d1-2B and ONNX Runtime
	FetchedSpeech = "speech" // the speech model
	FetchedGPU    = "gpu"    // the CUDA stack and the q4f16 decoder
	FetchedWebGPU = "webgpu" // the WebGPU plugin of ONNX Runtime
)

// GPUBackend is the GPU build this machine runs on: CUDA where there is an
// NVIDIA driver and a CUDA build, else WebGPU.
func GPUBackend(ao assets.Options) string {
	if assets.CUDAPlatform() && assets.FindGPU(&ao).Driver != "" {
		return GPUCUDA
	}
	return GPUWebGPU
}

// Fetch downloads what spec asks for into ao's cache, reporting each file
// through ao.Progress and each stage, once ready, through ready. a says
// which speech model spec.Audio fetches.
func Fetch(ctx context.Context, o d1.Options, a asr.Options, ao assets.Options, spec FetchSpec, ready func(stage string)) error {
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
		if _, err := assets.ResolveASR(ctx, assets.ASROptions{Options: ao, Dir: a.Dir, Variant: a.Model, Fetch: true}); err != nil {
			return err
		}
		done(FetchedSpeech)
	}
	if !spec.GPU && spec.Backend == "" {
		return nil
	}
	backend := spec.Backend
	if backend == "" {
		backend = GPUBackend(ao)
	}
	switch backend {
	case GPUCUDA:
	case GPUWebGPU:
		if !assets.WebGPUPlatform() {
			return errors.New(assets.FindWebGPU(&ao).Why())
		}
		if err := assets.FetchWebGPU(ctx, &ao); err != nil {
			return err
		}
		done(FetchedWebGPU)
		return nil
	default:
		return fmt.Errorf("GPU build %q: want %s or %s", backend, GPUCUDA, GPUWebGPU)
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
	Version string
	Model   Pin
	// Models is every pinned decision model; Model is the selected one's pin.
	Models []DecisionModelReport
	// ASR is the speech model selected; ASRModels is every pinned one.
	ASR         Pin
	ASRModels   []ASRModelReport
	ONNXRuntime string
	Platform    string
	Cache       string
	PwrqCache   string // "" when there is none
	Cached      Cached
	GPU         GPUReport
	WebGPU      WebGPUReport
	// Daemon is the loaded model, nil when none is running; DaemonError is
	// why it could not be asked.
	Daemon      *daemon.Status
	DaemonError string
	// Local is what this process would load: Skipped beside a ready
	// daemon, else its Info or why it failed.
	Local LocalReport
}

// Pin is a pinned Hugging Face repository; Name is its variant's.
type Pin struct{ Name, Repo, Revision string }

// ASRModelReport is a pinned speech model: whether it is downloaded, the
// lock's default, or the one selected.
type ASRModelReport struct {
	Name, Label       string
	Size              int64
	Cached            bool
	Default, Selected bool
}

// ASRModels reports every pinned speech model, selected naming the one in
// use ("" is the default).
func ASRModels(ao assets.Options, selected string) []ASRModelReport {
	ao.Offline = true
	sel, _, _ := assets.ASRVariantOf(selected)
	var out []ASRModelReport
	for i, name := range assets.ASRVariants() {
		_, v, _ := assets.ASRVariantOf(name)
		_, err := assets.ResolveASR(context.Background(), assets.ASROptions{Options: ao, Variant: name})
		out = append(out, ASRModelReport{Name: name, Label: v.Label, Size: v.Size(), Cached: err == nil, Default: i == 0, Selected: name == sel})
	}
	return out
}

// DecisionModelReport is a pinned decision model: what it reads, whether it
// is downloaded, the lock's default, or the one selected.
type DecisionModelReport struct {
	Name, Label, Family, Repo, License string
	Modalities, Questions              []string
	Size                               int64
	Cached                             bool
	Default, Selected                  bool
}

// DecisionModels reports every pinned decision model, selected naming the
// one in use ("" is the default).
func DecisionModels(ao assets.Options, selected string) []DecisionModelReport {
	ao.Offline = true
	sel, _, _ := assets.DecisionVariantOf(selected)
	var out []DecisionModelReport
	for i, name := range assets.DecisionVariants() {
		_, v, _ := assets.DecisionVariantOf(name)
		_, err := assets.ResolveModel(context.Background(), assets.ModelOptions{Options: ao, Name: name})
		out = append(out, DecisionModelReport{
			Name: name, Label: v.Label, Family: v.Family, Repo: v.Repo, License: v.License,
			Modalities: v.Modalities, Questions: v.Questions, Size: v.Size(),
			Cached: err == nil, Default: i == 0, Selected: name == sel,
		})
	}
	return out
}

// JSON is the report as `dcide models --json` and the HTTP API print it.
func (r DecisionModelReport) JSON() map[string]any {
	qs := r.Questions
	if qs == nil {
		qs = []string{}
	}
	return map[string]any{
		"name": r.Name, "label": r.Label, "family": r.Family, "repo": r.Repo, "license": r.License,
		"modalities": r.Modalities, "questions": qs, "size": r.Size,
		"cached": r.Cached, "default": r.Default, "selected": r.Selected,
	}
}

// Cached says which downloads are present.
type Cached struct{ CPU, GPU, ASR bool }

// GPUReport is the NVIDIA driver and CUDA libraries found.
type GPUReport struct {
	Driver  string
	Usable  bool
	Why     string
	Missing []string
}

// WebGPUReport is what was found for the WebGPU plugin: whether this
// machine seems to have a GPU it runs on, and whether it is downloaded.
type WebGPUReport struct {
	Candidate bool
	Cached    bool
	Why       string
}

// LocalReport is a trial load's outcome.
type LocalReport struct {
	Skipped string
	Info    *d1.Info
	Error   string
}

// Status gathers the report. a is the speech model selected. probeLocal
// loads the model to see where it would run (skipped while a daemon holds
// it: on a GPU the trial could run out of memory the daemon holds);
// without it, Local is left empty.
func Status(ctx context.Context, o d1.Options, a asr.Options, socket, version string, open Opener, probeLocal bool) (*StatusReport, error) {
	o.Offline = true
	ao := assets.Options{Model: o.Model, CacheDir: o.CacheDir, Offline: true}
	l, err := assets.Locked()
	if err != nil {
		return nil, err
	}
	g := assets.FindGPU(&ao)
	cached := func(gpu bool) bool {
		_, err := assets.ResolveModel(ctx, assets.ModelOptions{Options: ao, GPU: gpu})
		return err == nil
	}
	modelName, modelPin, err := assets.DecisionVariantOf(o.Model)
	if err != nil {
		return nil, err
	}
	asrName, asrPin, err := assets.ASRVariantOf(a.Model)
	if err != nil {
		return nil, err
	}
	_, asrErr := assets.ResolveASR(ctx, assets.ASROptions{Options: ao, Dir: a.Dir, Variant: asrName})
	missing := slices.Clone(g.Missing)
	slices.Sort(missing)
	r := &StatusReport{
		Version:     version,
		Model:       Pin{modelName, modelPin.Repo, modelPin.Revision},
		ASR:         Pin{asrName, asrPin.Repo, asrPin.Revision},
		Models:      DecisionModels(ao, modelName),
		ASRModels:   ASRModels(ao, asrName),
		ONNXRuntime: l.ONNXRuntime.Version,
		Platform:    assets.Platform(),
		Cache:       ao.Cache(),
		PwrqCache:   ao.LegacyCache(),
		Cached:      Cached{CPU: cached(false), GPU: cached(true), ASR: asrErr == nil},
		GPU:         GPUReport{Driver: g.Driver, Usable: g.Usable(), Why: g.Why(), Missing: missing},
	}
	w := assets.FindWebGPU(&ao)
	r.WebGPU = WebGPUReport{Candidate: w.Candidate, Cached: w.Cached, Why: w.Why()}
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
		"model":       map[string]any{"name": r.Model.Name, "repo": r.Model.Repo, "revision": r.Model.Revision},
		"models":      decisionModelsJSON(r.Models),
		"asr":         map[string]any{"model": r.ASR.Name, "repo": r.ASR.Repo, "revision": r.ASR.Revision},
		"asr_models":  asrModelsJSON(r.ASRModels),
		"onnxruntime": r.ONNXRuntime,
		"platform":    r.Platform,
		"cache":       r.Cache,
		"cached":      map[string]any{"cpu": r.Cached.CPU, "gpu": r.Cached.GPU, "asr": r.Cached.ASR},
		"gpu":         map[string]any{"driver": r.GPU.Driver, "usable": r.GPU.Usable, "why": r.GPU.Why, "missing": r.GPU.Missing},
		"webgpu":      map[string]any{"candidate": r.WebGPU.Candidate, "cached": r.WebGPU.Cached, "why": r.WebGPU.Why},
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

func asrModelsJSON(ms []ASRModelReport) []map[string]any {
	out := []map[string]any{}
	for _, m := range ms {
		out = append(out, map[string]any{"name": m.Name, "label": m.Label, "size": m.Size, "cached": m.Cached, "default": m.Default, "selected": m.Selected})
	}
	return out
}

func decisionModelsJSON(ms []DecisionModelReport) []map[string]any {
	out := []map[string]any{}
	for _, m := range ms {
		out = append(out, m.JSON())
	}
	return out
}
