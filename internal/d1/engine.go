// Package d1 runs LiquidAI's d1-2B decision model inside dcide: a 2B
// vision-language model that answers typed questions about a state - text,
// a JSON document, pictures, a video - in one forward pass, with calibrated
// probabilities and no generated tokens.
//
// The model is ONNX (decoder q4 for the CPU and WebGPU, q4f16 for CUDA;
// vision encoder q8), run by ONNX Runtime loaded at run time without cgo. Device auto tries
// CUDA when an NVIDIA GPU and its libraries are present, then WebGPU (any
// GPU: AMD, Intel, integrated) when its build is downloaded, and falls back
// to the CPU, saying why in Info.Fallback. The pinned files are downloaded
// on first use and cached (see package assets); `dcide fetch` does it
// ahead of time.
//
// The prompt and the readout are internal/d1/prompt, a port of the checkpoint's
// own Python, checked in CI against what that code produced.
package d1

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xen0bit/dcide/internal/d1/accel"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/ort"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/d1/tokenizer"
)

// Devices a model may run on. GPU is the best GPU there is: CUDA on an
// NVIDIA GPU whose stack works, else WebGPU; CUDA and WebGPU ask for one.
// Info.Device says "gpu" for CUDA, as it always has, and "webgpu".
const (
	Auto   = "auto"
	CPU    = "cpu"
	GPU    = "gpu"
	CUDA   = "cuda"
	WebGPU = "webgpu"
	CoreML = "coreml"
)

// Options say where the model comes from and what it runs on. The zero
// value plus OptionsFromEnv is what dcide starts from.
type Options struct {
	Device   string // auto (default), cpu, gpu, cuda, webgpu, coreml
	ModelDir string // a folder with onnx/, tokenizer.json, calibration.json: used as is
	CacheDir string
	ORTLib   string // an onnxruntime library to load instead of the pinned one
	Offline  bool   // never download
	// FetchGPU lets device auto download what a GPU needs: the CUDA stack
	// (several gigabytes) or the WebGPU build and the fp16 decoder. Off, auto
	// uses a GPU only when it is already there; the GPU devices always fetch
	// what they need.
	FetchGPU bool
	Threads  int // intra-op threads; 0: ONNX Runtime's default
	GPUID    int
	// MaxTokens lowers the ceiling on one packed row below MaxRowTokens
	// (0: MaxRowTokens). On a GPU, memory runs out long before 64k tokens
	// (dbox, 2026-12-02: a 2.4 GB attention buffer over a long transcript),
	// and a ceiling refuses such a request before the forward pass rather
	// than after ONNX Runtime has failed to allocate.
	MaxTokens int
	Verbose   bool
	Log       func(format string, args ...any)
}

// OptionsFromEnv reads DCIDE_DEVICE, DCIDE_MODEL_DIR, DCIDE_CACHE_DIR,
// DCIDE_ORT_LIB (or ONNXRUNTIME_LIB), DCIDE_OFFLINE, DCIDE_THREADS,
// DCIDE_GPU_ID and DCIDE_MAX_TOKENS, each falling back to pwrq's PWRQ_D1_
// name (see assets.Env).
func OptionsFromEnv() Options {
	o := Options{
		Device:   assets.Env("DEVICE"),
		ModelDir: assets.Env("MODEL_DIR"),
		CacheDir: assets.Env("CACHE_DIR"),
		ORTLib:   assets.LibFromEnv(),
	}
	switch strings.ToLower(assets.Env("OFFLINE")) {
	case "1", "true", "yes", "on":
		o.Offline = true
	}
	o.Threads, _ = strconv.Atoi(assets.Env("THREADS"))
	o.GPUID, _ = strconv.Atoi(assets.Env("GPU_ID"))
	o.MaxTokens, _ = strconv.Atoi(assets.Env("MAX_TOKENS"))
	return o
}

func (o Options) device() (string, error) {
	switch d := strings.ToLower(strings.TrimSpace(o.Device)); d {
	case "", Auto:
		return Auto, nil
	case CPU:
		return CPU, nil
	case GPU:
		return GPU, nil
	case CUDA:
		return CUDA, nil
	case WebGPU:
		return WebGPU, nil
	case CoreML:
		return CoreML, nil
	default:
		return "", fmt.Errorf("device %q is not one of auto, cpu, gpu, cuda, webgpu, coreml", o.Device)
	}
}

func (o Options) logf(format string, args ...any) {
	if o.Log != nil {
		o.Log(format, args...)
	}
}

// Info describes a loaded model.
type Info struct {
	Repo          string  `json:"repo"`
	Revision      string  `json:"revision"`
	Variant       string  `json:"variant"`
	Device        string  `json:"device"`
	Fallback      string  `json:"fallback,omitempty"`
	ModelSource   string  `json:"model_source"`
	ModelDir      string  `json:"model_dir,omitempty"`
	Runtime       string  `json:"runtime"`
	RuntimeSource string  `json:"runtime_source"`
	ORTVersion    string  `json:"ort_version"`
	Calibrated    bool    `json:"calibrated"`
	LoadSeconds   float64 `json:"load_seconds"`
}

// Model is a loaded d1-2B. Its methods are safe for concurrent use; forward
// passes are serialised, one session on one device.
type Model struct {
	info    Info
	builder *prompt.Builder
	cal     *prompt.Calibration
	dec     *ort.Session
	vis     *ort.Session
	mu      sync.Mutex
	// maxTokens is Options.MaxTokens, kept apart from the shared model's key
	// so changing the ceiling does not reload two gigabytes of weights.
	maxTokens atomic.Int64
}

// SetMaxTokens sets the ceiling on one packed row; n <= 0 or above
// MaxRowTokens means MaxRowTokens.
func (m *Model) SetMaxTokens(n int) { m.maxTokens.Store(int64(n)) }

// MaxTokens is the ceiling Ask refuses a row above.
func (m *Model) MaxTokens() int {
	if n := int(m.maxTokens.Load()); n > 0 && n < MaxRowTokens {
		return n
	}
	return MaxRowTokens
}

// Info describes the model.
func (m *Model) Info() Info { return m.info }

// Builder is the model's prompt builder.
func (m *Model) Builder() *prompt.Builder { return m.builder }

// Open loads the model.
func Open(ctx context.Context, o Options) (*Model, error) {
	if !ort.Supported {
		return nil, fmt.Errorf("d1 needs ONNX Runtime, which has no build for %s/%s (it runs on linux, macOS and Windows, amd64 and arm64)", runtime.GOOS, runtime.GOARCH)
	}
	device, err := o.device()
	if err != nil {
		return nil, err
	}
	start := time.Now()
	ao := assets.Options{CacheDir: o.CacheDir, Offline: o.Offline, Log: o.Log, Progress: reportAsset}
	setStatus(Status{State: StateLoading})

	var fallback string
	if backends := gpuBackends(device, ao); len(backends) > 0 {
		explicit := device != Auto
		var why []string
		for _, b := range backends {
			m, err := openAccel(ctx, o, ao, b, explicit || o.FetchGPU, explicit)
			if err == nil {
				m.SetMaxTokens(o.MaxTokens)
				m.info.LoadSeconds = time.Since(start).Seconds()
				if device == Auto || device == GPU {
					m.info.Fallback = strings.Join(why, "; ")
				}
				return m, nil
			}
			why = append(why, b+": "+err.Error())
			o.logf("d1: not on %s: %v", b, err)
		}
		fallback = strings.Join(why, "; ")
		if explicit {
			return nil, fmt.Errorf("GPU: %s (use device cpu to run on the CPU)", fallback)
		}
		o.logf("d1: running on the CPU: %s", fallback)
	} else if device == Auto {
		fallback = fmt.Sprintf("ONNX Runtime has no GPU build dcide tries by itself for %s", assets.Platform())
	}

	rt, err := assets.ResolveRuntime(ctx, assets.RuntimeOptions{Options: ao, Lib: o.ORTLib, Fetch: true})
	if err != nil {
		return nil, err
	}
	lib, err := ort.Load(rt.Path)
	if err != nil {
		return nil, err
	}
	model, err := assets.ResolveModel(ctx, assets.ModelOptions{Options: ao, Dir: o.ModelDir, Fetch: true})
	if err != nil {
		return nil, err
	}
	so := ort.SessionOptions{Provider: ort.CPU, Threads: o.Threads, Verbose: o.Verbose}
	used := CPU
	if device == CoreML {
		so.Provider, used = ort.CoreML, CoreML
	}
	m, err := build(lib, model, rt, so, used)
	if err != nil {
		return nil, err
	}
	m.SetMaxTokens(o.MaxTokens)
	m.info.Fallback = fallback
	m.info.LoadSeconds = time.Since(start).Seconds()
	return m, nil
}

// gpuBackends are the GPU builds a device tries, in order: for auto, CUDA
// where ONNX Runtime has a CUDA build, then WebGPU where it has a WebGPU
// one (not on macOS, where CoreML is asked for by name).
func gpuBackends(device string, ao assets.Options) []string {
	switch device {
	case CUDA:
		return []string{CUDA}
	case WebGPU:
		return []string{WebGPU}
	case GPU:
		if assets.FindGPU(&ao).Driver != "" || !assets.WebGPUPlatform() {
			return []string{CUDA, WebGPU}
		}
		return []string{WebGPU}
	case Auto:
		var out []string
		if assets.CUDAPlatform() {
			out = append(out, CUDA)
		}
		if assets.WebGPUPlatform() && runtime.GOOS != "darwin" {
			out = append(out, WebGPU)
		}
		return out
	}
	return nil
}

// openAccel opens the model on a GPU build: backend CUDA or WebGPU. fetch
// lets what is missing be downloaded; force tries WebGPU on a machine it
// finds no GPU on (a software Vulkan, say).
func openAccel(ctx context.Context, o Options, ao assets.Options, backend string, fetch, force bool) (*Model, error) {
	var (
		rt       *assets.Runtime
		lib      *ort.Library
		err      error
		provider = ort.CUDA
		used     = GPU
	)
	if backend == WebGPU {
		provider, used = ort.WebGPU, WebGPU
		rt, lib, err = accel.LoadWebGPU(ctx, ao, o.ORTLib, fetch, force)
	} else {
		rt, lib, err = accel.LoadCUDA(ctx, ao, o.ORTLib, fetch)
	}
	if err != nil {
		return nil, err
	}
	so := ort.SessionOptions{Provider: provider, Device: o.GPUID, Threads: o.Threads, Verbose: o.Verbose}
	// CUDA runs the q4f16 decoder. WebGPU runs the q4 one the CPU does: it is
	// as fast there, needs no 16-bit floats in the GPU's shaders (lavapipe
	// crashes on q4f16, 2026-12-11), and is downloaded already, so it is
	// fetched as the CPU would fetch it.
	gpuDecoder := backend == CUDA && o.ModelDir == ""
	model, err := assets.ResolveModel(ctx, assets.ModelOptions{Options: ao, Dir: o.ModelDir, GPU: gpuDecoder, Fetch: fetch || !gpuDecoder})
	if err != nil {
		if errors.Is(err, assets.ErrNotFetched) {
			return nil, errors.New("the q4f16 decoder for CUDA is not in the cache; `dcide fetch --gpu` downloads it")
		}
		return nil, err
	}
	return build(lib, model, rt, so, used)
}

func build(lib *ort.Library, model *assets.Model, rt *assets.Runtime, so ort.SessionOptions, device string) (*Model, error) {
	tokRaw, err := model.Bytes("tokenizer.json")
	if err != nil {
		return nil, err
	}
	tok, err := tokenizer.Parse(tokRaw)
	if err != nil {
		return nil, fmt.Errorf("tokenizer.json: %w", err)
	}
	cfg := prompt.Default
	if raw, err := model.Bytes("config.json"); err == nil {
		cfg = configFrom(raw, cfg)
	}
	var cal *prompt.Calibration
	if raw, err := model.Bytes("calibration.json"); err == nil {
		if cal, err = prompt.ParseCalibration(raw); err != nil {
			return nil, err
		}
	}
	dec, err := lib.NewSession(ort.ModelSource{Path: model.Path(model.Decoder())}, so)
	if err != nil {
		return nil, fmt.Errorf("loading %s: %w", model.Decoder(), err)
	}
	vis, err := lib.NewSession(ort.ModelSource{Path: model.Path(model.Vision())}, so)
	if err != nil {
		dec.Close()
		return nil, fmt.Errorf("loading %s: %w", model.Vision(), err)
	}
	l, _ := assets.Locked()
	m := &Model{
		builder: prompt.NewBuilder(tok, cfg),
		cal:     cal,
		dec:     dec,
		vis:     vis,
		info: Info{
			Repo: l.Model.Repo, Revision: model.Revision, Variant: model.Variant, Device: device,
			ModelSource: model.Source, ModelDir: model.Dir, Runtime: rt.Path, RuntimeSource: rt.Source,
			ORTVersion: lib.Version, Calibrated: cal != nil,
		},
	}
	setStatus(Status{State: StateReady, Device: device})
	return m, nil
}

// configFrom applies a checkpoint's d1_ keys over the defaults.
func configFrom(raw []byte, cfg prompt.Config) prompt.Config {
	var c struct {
		Codes     *int    `json:"d1_codes"`
		Numbers   *bool   `json:"d1_numbers"`
		SetSize   *int    `json:"d1_set_size"`
		MaxPixels *int    `json:"d1_vision_max_pixels"`
		BoxEdges  *string `json:"d1_box_edges"`
		Prompt    *int    `json:"d1_prompt"`
	}
	if json.Unmarshal(raw, &c) != nil {
		return cfg
	}
	if c.Codes != nil {
		cfg.Codes = *c.Codes
	}
	if c.Numbers != nil {
		cfg.Numbers = *c.Numbers
	}
	if c.SetSize != nil && *c.SetSize >= 1 {
		cfg.SetSize = *c.SetSize
	}
	if c.MaxPixels != nil && *c.MaxPixels > 0 {
		cfg.VisionMax = *c.MaxPixels
	}
	if c.BoxEdges != nil && (*c.BoxEdges == "median" || *c.BoxEdges == "interp") {
		cfg.BoxEdges = *c.BoxEdges
	}
	if c.Prompt != nil {
		cfg.Version = *c.Prompt
	}
	return cfg
}

// Close frees the sessions.
func (m *Model) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dec != nil {
		m.dec.Close()
		m.dec = nil
	}
	if m.vis != nil {
		m.vis.Close()
		m.vis = nil
	}
}
