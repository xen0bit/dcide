// Package d1 runs d1-family decision models inside dcide - LiquidAI's d1-2B
// by default, a 2B vision-language model, and the others the lock pins in
// its layout - which answer typed questions about a state - text, a JSON
// document, pictures, a video, for an omni model sound - in one forward
// pass, with calibrated probabilities and no generated tokens.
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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xen0bit/dcide/internal/config"
	"github.com/xen0bit/dcide/internal/d1/accel"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/ort"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/d1/tokenizer"
	"github.com/xen0bit/dcide/internal/d1/vision"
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
	// Model is the decision model, by its name in the lock ("": the default,
	// d1-2B, unless `dcide models use` chose another).
	Model    string
	Device   string // auto (default), cpu, gpu, cuda, webgpu, coreml
	ModelDir string // a folder with onnx/, tokenizer.json, calibration.json: used as is, read as Model's layout
	CacheDir string
	ORTLib   string // an onnxruntime library to load instead of the pinned one
	Offline  bool   // never download
	// FetchGPU lets device auto download what a GPU needs: the CUDA stack
	// (several gigabytes) and the fp16 decoder, or the WebGPU plugin. Off, auto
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

// OptionsFromEnv reads DCIDE_MODEL (else the config file's choice),
// DCIDE_DEVICE, DCIDE_MODEL_DIR, DCIDE_CACHE_DIR,
// DCIDE_ORT_LIB (or ONNXRUNTIME_LIB), DCIDE_OFFLINE, DCIDE_THREADS,
// DCIDE_GPU_ID and DCIDE_MAX_TOKENS, each falling back to pwrq's PWRQ_D1_
// name (see assets.Env).
func OptionsFromEnv() Options {
	o := Options{
		Model:    assets.Env("MODEL"),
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
	if o.Model == "" {
		o.Model = config.Get().Model
	}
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
	// Model is the decision model's name in the lock; Label describes it.
	Model string `json:"model,omitempty"`
	Label string `json:"label,omitempty"`
	// Family is the model's family in the lock: d1, vlx, ...
	Family        string  `json:"family,omitempty"`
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
	// Modalities are what the model reads itself: text always, and image,
	// video and audio when it has the graphs for them.
	Modalities []string `json:"modalities,omitempty"`
	// Questions are the question types it answers; empty means every type.
	Questions []string `json:"questions,omitempty"`
}

// VideoRules is how a model of family samples and sizes video.
func VideoRules(family string) vision.VideoRules {
	switch family {
	case assets.FamilyVLX:
		return vision.VLXVideo
	case assets.FamilyClef:
		return vision.ClefVideo
	}
	return vision.D1Video
}

// Reads reports whether the model reads a modality itself. An Info from an
// older daemon names none and read text, pictures and video.
func (i Info) Reads(modality string) bool {
	if len(i.Modalities) == 0 {
		return modality != assets.Audio
	}
	return modality == assets.Text || slices.Contains(i.Modalities, modality)
}

// Answers reports whether the model answers a question type.
func (i Info) Answers(typ string) bool {
	return len(i.Questions) == 0 || slices.Contains(i.Questions, typ)
}

// Model is a loaded d1-family decision model. Its methods are safe for
// concurrent use; forward passes are serialised, one session on one device.
type Model struct {
	info    Info
	builder *prompt.Builder
	cal     *prompt.Calibration
	dec     *ort.Session
	reopen  func() (*ort.Session, error) // loads dec again
	vis     *ort.Session                 // nil for a model that reads no pictures
	// lfm2 is set for a model that reads pictures as LFM2-VL does (d1-3B):
	// SigLIP2 tiles, and no video.
	lfm2 *vision.LFM2
	aud  *ort.Session // nil for a model that hears no sound
	// marker is set for a model that scores option markers (Julia-1,
	// GLiNER2) rather than d1's packed rows.
	marker markerFamily
	// omni is set for d1-omni, whose decoder takes embeddings: embed is
	// its token embedding.
	omni  *omni
	embed *ort.Session
	// audioInput says the decoder takes audio_features, which must then be
	// given even when there is no sound.
	audioInput bool
	mu         sync.Mutex
	// maxTokens is Options.MaxTokens, kept apart from the shared model's key
	// so changing the ceiling does not reload two gigabytes of weights.
	maxTokens atomic.Int64
}

// SetMaxTokens sets the ceiling on one packed row; n <= 0 or above
// MaxRowTokens means MaxRowTokens.
func (m *Model) SetMaxTokens(n int) { m.maxTokens.Store(int64(n)) }

// MaxTokens is the ceiling Ask refuses a row above.
func (m *Model) MaxTokens() int {
	most := MaxRowTokens
	if m.info.Family == assets.FamilyD1 && m.info.Device != CPU {
		most = d1GPUTokens
	}
	if n := int(m.maxTokens.Load()); n > 0 && n < most {
		return n
	}
	return most
}

// raiseHint is how a row past MaxTokens could be read after all.
func (m *Model) raiseHint() string {
	if m.info.Family == assets.FamilyD1 && m.info.Device != CPU {
		return fmt.Sprintf("or use --device cpu, which is slower and reads up to %d", MaxRowTokens)
	}
	return fmt.Sprintf("or raise DCIDE_MAX_TOKENS (--max-tokens) up to %d", MaxRowTokens)
}

// runDecoder runs the decoder. A session that ran out of memory keeps what
// it took, which can leave none for the shortest text after it, so it is
// opened anew. The caller holds mu.
func (m *Model) runDecoder(ctx context.Context, in map[string]ort.Tensor, outputs []string, tokens int, what string) (map[string]ort.Tensor, error) {
	out, err := m.dec.Run(ctx, in, outputs)
	if err == nil {
		return out, nil
	}
	err = m.outOfMemory(err, tokens, what)
	if errors.Is(err, ErrOutOfMemory) && m.reopen != nil {
		m.dec.Close()
		dec, again := m.reopen()
		if m.dec = dec; again != nil {
			m.dec = nil
			return nil, fmt.Errorf("the model could not be loaded again (%w) after: %w", again, err)
		}
	}
	return nil, err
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
	ao := assets.Options{Model: o.Model, CacheDir: o.CacheDir, Offline: o.Offline, Log: o.Log, Progress: reportAsset}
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
			return nil, fmt.Errorf("the q4f16 decoder for CUDA is not in the cache; `dcide fetch --gpu%s` downloads it", modelFlag(o.Model))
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
	visionKind := ""
	if raw, err := model.Bytes("config.json"); err == nil {
		cfg = configFrom(raw, cfg)
		var c struct {
			Vision string `json:"d1_vision"`
		}
		_ = json.Unmarshal(raw, &c)
		visionKind = c.Vision
	}
	var cal *prompt.Calibration
	if raw, err := model.Bytes("calibration.json"); err == nil {
		if cal, err = prompt.ParseCalibration(raw); err != nil {
			return nil, err
		}
	}
	var marker markerFamily
	var om *omni
	switch model.Pin.Family {
	case assets.FamilyD1:
	case assets.FamilyOmni:
		raw, _ := model.Bytes("config.json")
		if om, err = newOmni(tok, raw); err != nil {
			return nil, fmt.Errorf("%s: %w", model.Name, err)
		}
		visionKind = "lfm2_vl_bilinear"
	default:
		decision, _ := model.Bytes("decision.json")
		if model.Pin.Family == assets.FamilyVLX {
			decision, _ = model.Bytes("decision_config.json")
		}
		if marker, err = newMarkerFamily(model.Pin.Family, tok, decision); err != nil {
			return nil, fmt.Errorf("%s: %w", model.Name, err)
		}
		if marker == nil {
			return nil, fmt.Errorf("%s is a %s model, which this dcide cannot run", model.Name, model.Pin.Family)
		}
	}
	open := func() (*ort.Session, error) {
		return lib.NewSession(ort.ModelSource{Path: model.Path(model.Decoder())}, so)
	}
	dec, err := open()
	if err != nil {
		return nil, fmt.Errorf("loading %s: %w", model.Decoder(), err)
	}
	m := &Model{
		builder:    prompt.NewBuilder(tok, cfg),
		cal:        cal,
		dec:        dec,
		reopen:     open,
		marker:     marker,
		omni:       om,
		audioInput: model.Audio() != "",
		info: Info{
			Model: model.Name, Label: model.Pin.Label, Family: model.Pin.Family,
			Repo: model.Pin.Repo, Revision: model.Revision, Variant: model.Variant, Device: device,
			ModelSource: model.Source, ModelDir: model.Dir, Runtime: rt.Path, RuntimeSource: rt.Source,
			ORTVersion: lib.Version, Calibrated: cal != nil,
			Modalities: []string{assets.Text}, Questions: model.Pin.Questions,
		},
	}
	if g := model.Vision(); g != "" {
		if m.vis, err = lib.NewSession(ort.ModelSource{Path: model.Path(g)}, so); err != nil {
			m.Close()
			return nil, fmt.Errorf("loading %s: %w", g, err)
		}
		switch visionKind {
		case "":
			m.info.Modalities = append(m.info.Modalities, assets.Image, assets.Video)
		case "lfm2_vl", "lfm2_vl_bilinear":
			name := "processor_config.json"
			if om != nil {
				name = "preprocessor_config.json"
			}
			raw, err := model.Bytes(name)
			if err != nil {
				m.Close()
				return nil, err
			}
			c, err := vision.ParseLFM2(raw)
			if err != nil {
				m.Close()
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			c.Bilinear = visionKind == "lfm2_vl_bilinear"
			m.lfm2 = &c
			m.info.Modalities = append(m.info.Modalities, assets.Image)
		default:
			m.Close()
			return nil, fmt.Errorf("%s reads pictures as %s, which this dcide cannot", model.Name, visionKind)
		}
	}
	if g := model.Embed(); g != "" {
		if m.embed, err = lib.NewSession(ort.ModelSource{Path: model.Path(g)}, so); err != nil {
			m.Close()
			return nil, fmt.Errorf("loading %s: %w", g, err)
		}
	}
	if om != nil {
		m.info.Calibrated = len(om.temps) > 0
	}
	if g := model.Audio(); g != "" {
		if m.aud, err = lib.NewSession(ort.ModelSource{Path: model.Path(g)}, so); err != nil {
			m.Close()
			return nil, fmt.Errorf("loading %s: %w", g, err)
		}
		m.info.Modalities = append(m.info.Modalities, assets.Audio)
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
		Layout    *string `json:"d1_layout"`
		Lead      *string `json:"d1_lead"`
		Score     *string `json:"d1_score_readout"`
		Image     *string `json:"d1_image_token"`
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
	if c.Layout != nil {
		cfg.Tree = *c.Layout == "tree"
	}
	if c.Score != nil {
		cfg.ScoreReadout = *c.Score
	}
	if c.Lead != nil {
		cfg.Lead = *c.Lead
	}
	if c.Image != nil {
		cfg.ImageToken = *c.Image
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
	if m.aud != nil {
		m.aud.Close()
		m.aud = nil
	}
	if m.embed != nil {
		m.embed.Close()
		m.embed = nil
	}
}

// modelFlag is " --model NAME" for a message, "" for the default.
func modelFlag(name string) string {
	if name == "" || strings.EqualFold(name, assets.DefaultDecision()) {
		return ""
	}
	return " --model " + name
}
