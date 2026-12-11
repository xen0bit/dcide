// Package asr transcribes speech with Cohere Transcribe 2 (2B, Apache-2.0),
// as onnx-community exports it to ONNX (q4), on the ONNX Runtime the d1
// engine loads: a log-mel front end in Go, a FastConformer encoder, and a
// Transformer decoder run greedily over its key-value cache, as transformers'
// CohereAsrV2ForConditionalGeneration generates.
//
// It reads 14 languages: Arabic, Chinese, Dutch, English, French, German,
// Greek, Italian, Japanese, Korean, Polish, Portuguese, Spanish and
// Vietnamese, detecting which unless told.
package asr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xen0bit/dcide/internal/audio"
	"github.com/xen0bit/dcide/internal/config"
	"github.com/xen0bit/dcide/internal/d1/accel"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/ort"
)

// Word is a word of a transcript and the seconds it spans.
type Word struct {
	Text  string  `json:"text"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
}

// Transcript is what was said. Words are not timed yet: they are always
// empty.
//
// TODO(alignment): time words as CohereAsrV2Processor.align_word_timestamps
// does, from the encoder's word_timestamp_logits (CTC forced alignment over
// the alignment tokenizer's labels, _align_row) and word_boundary_logits
// (_place_word_boundaries).
type Transcript struct {
	Text  string `json:"text"`
	Words []Word `json:"words"`
}

// The devices the speech model runs on.
const (
	Auto   = "auto" // the GPU when d1 runs on it, else the CPU
	CPU    = "cpu"
	GPU    = "gpu" // the best GPU: CUDA on NVIDIA, else WebGPU
	CUDA   = "cuda"
	WebGPU = "webgpu" // any GPU, through WebGPU
)

// Options say where the speech model and ONNX Runtime come from, what it
// runs on, and the language it hears.
type Options struct {
	Dir      string // a folder holding the model's files: used as is
	Model    string // a pinned speech model by name (assets.ASRVariants); "": the default
	CacheDir string
	ORTLib   string
	Offline  bool
	Threads  int
	Device   string // Auto (""), CPU, GPU, CUDA or WebGPU
	GPUID    int
	Language string // one of Languages; "": the model detects it
	Verbose  bool
	Log      func(format string, args ...any)
	Progress func(assets.Event)
}

// OptionsFromEnv reads DCIDE_ASR_DIR, DCIDE_ASR_MODEL (else the default
// dcide's config file names), DCIDE_ASR_DEVICE, DCIDE_ASR_LANGUAGE,
// DCIDE_CACHE_DIR, DCIDE_ORT_LIB, DCIDE_OFFLINE, DCIDE_THREADS and
// DCIDE_GPU_ID.
func OptionsFromEnv() Options {
	o := Options{
		Dir: assets.Env("ASR_DIR"), CacheDir: assets.Env("CACHE_DIR"), ORTLib: assets.LibFromEnv(),
		Device: assets.Env("ASR_DEVICE"), Language: assets.Env("ASR_LANGUAGE"),
		Model: assets.Env("ASR_MODEL"),
	}
	if o.Model == "" {
		o.Model = config.Get().ASRModel
	}
	switch strings.ToLower(assets.Env("OFFLINE")) {
	case "1", "true", "yes":
		o.Offline = true
	}
	if n, err := strconv.Atoi(assets.Env("THREADS")); err == nil && n > 0 {
		o.Threads = n
	}
	if n, err := strconv.Atoi(assets.Env("GPU_ID")); err == nil && n >= 0 {
		o.GPUID = n
	}
	return o
}

func (o Options) logf(format string, args ...any) {
	if o.Log != nil {
		o.Log(format, args...)
	}
}

// Check reports a device or language the model does not know.
func (o Options) Check() error {
	switch strings.ToLower(o.Device) {
	case "", Auto, CPU, GPU, CUDA, WebGPU:
	default:
		return fmt.Errorf("speech device %q: want auto, cpu, gpu, cuda or webgpu", o.Device)
	}
	if o.Dir == "" {
		if _, _, err := assets.ASRVariantOf(o.Model); err != nil {
			return err
		}
	}
	if o.Language != "" && !slices.Contains(Languages, o.Language) {
		return fmt.Errorf("language %q: the speech model knows %s", o.Language, strings.Join(Languages, ", "))
	}
	return nil
}

// Info describes a loaded model.
type Info struct {
	Model       string  `json:"model,omitempty"` // the variant's name; "" for a folder
	Source      string  `json:"source"`
	Revision    string  `json:"revision"`
	Device      string  `json:"device"`
	Fallback    string  `json:"fallback,omitempty"` // why auto did not use the GPU
	LoadSeconds float64 `json:"load_seconds"`
}

// FallbackNote is why auto settled for the CPU, as a clause to end a
// sentence with, or "".
func (i Info) FallbackNote() string {
	if i.Fallback == "" {
		return ""
	}
	return " (not the GPU: " + i.Fallback + ")"
}

// Model is a loaded Cohere Transcribe. Transcribe is safe for concurrent
// use; runs are serialised.
type Model struct {
	info     Info
	dims     dims
	enc      *ort.Session
	dec      *ort.Session
	tok      *tokens
	prompt   []int64
	eos      int
	language string
	mu       sync.Mutex
}

// Info describes the model.
func (m *Model) Info() Info { return m.info }

// Open loads the speech model, downloading it (2.3 GB, or 0.5 GB for Nano) when it is not
// in the cache and o is not Offline. It runs on the ONNX Runtime this
// process loaded already if it loaded one: on the GPU when that runtime is
// a GPU build (Device auto) or when asked to (Device gpu, cuda, webgpu),
// else on the CPU.
func Open(ctx context.Context, o Options) (*Model, error) {
	if !ort.Supported {
		return nil, fmt.Errorf("transcribing needs ONNX Runtime, which has no build for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	if err := o.Check(); err != nil {
		return nil, err
	}
	device := strings.ToLower(o.Device)
	if device == "" {
		device = Auto
	}
	start := time.Now()
	ao := assets.Options{CacheDir: o.CacheDir, Offline: o.Offline, Log: o.Log, Progress: o.Progress}
	files, err := assets.ResolveASR(ctx, assets.ASROptions{Options: ao, Dir: o.Dir, Variant: o.Model, Fetch: true})
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(files.Path(assets.ASRTokenizer))
	if err != nil {
		return nil, err
	}
	tok, err := parseTokens(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", assets.ASRTokenizer, err)
	}
	m := &Model{tok: tok, language: o.Language, dims: defaultDims, info: Info{Model: files.Variant, Source: files.Source, Revision: files.Revision}}
	if raw, err := os.ReadFile(files.Path("config.json")); err == nil {
		if m.dims, err = dimsFrom(raw); err != nil {
			return nil, fmt.Errorf("the speech model's config.json: %w", err)
		}
	}
	if m.prompt, m.eos, err = decoderPrompt(tok, o.Language); err != nil {
		return nil, err
	}

	lib, provider, fallback, err := pickRuntime(ctx, o, ao, device)
	if err != nil {
		return nil, err
	}
	if provider != ort.CPU {
		err = m.load(lib, files, ort.SessionOptions{Provider: provider, Device: o.GPUID, Threads: o.Threads, Verbose: o.Verbose}, o)
		if err == nil {
			m.info.Device = GPU
			if provider == ort.WebGPU {
				m.info.Device = WebGPU
			}
		} else if device != Auto {
			return nil, fmt.Errorf("the speech model on the GPU: %w (use --asr-device cpu to run it on the CPU)", err)
		} else {
			fallback = err.Error()
			o.logf("asr: running on the CPU: %s", fallback)
		}
	}
	if m.info.Device == "" {
		if err := m.load(lib, files, ort.SessionOptions{Provider: ort.CPU, Threads: o.Threads, Verbose: o.Verbose}, o); err != nil {
			return nil, err
		}
		m.info.Device = CPU
	}
	if device == Auto {
		m.info.Fallback = fallback
	}
	m.info.LoadSeconds = time.Since(start).Seconds()
	return m, nil
}

// pickRuntime is the ONNX Runtime the speech model runs on and the
// provider to try first. A process runs one runtime: the one d1 loaded, if
// it did, so for auto the speech model follows d1 onto whichever GPU it is
// on (CUDA or WebGPU); for gpu, cuda and webgpu, that build is loaded unless
// d1 loaded another. fallback says why auto settled for the CPU.
func pickRuntime(ctx context.Context, o Options, ao assets.Options, device string) (*ort.Library, ort.Provider, string, error) {
	lib := ort.Loaded()
	if o.ORTLib != "" {
		lib = nil // a runtime named for this run: resolved below
	}
	want := map[string]ort.Provider{GPU: "", CUDA: ort.CUDA, WebGPU: ort.WebGPU}
	if p, gpu := want[device]; gpu {
		if lib != nil {
			acc := accel.Of(lib)
			if acc == ort.CPU || p != "" && acc != p {
				return nil, "", "", fmt.Errorf("the speech model on %s needs the matching GPU build of ONNX Runtime, and %s is loaded already (run d1 there too, --device %s)", device, lib.Path, device)
			}
			return lib, acc, "", nil
		}
		var errs []string
		for _, b := range []ort.Provider{ort.CUDA, ort.WebGPU} {
			if p != "" && b != p || p == "" && b == ort.CUDA && assets.FindGPU(&ao).Driver == "" {
				continue
			}
			var err error
			if b == ort.CUDA {
				_, lib, err = accel.LoadCUDA(ctx, ao, o.ORTLib, true)
			} else {
				_, lib, err = accel.LoadWebGPU(ctx, ao, o.ORTLib, true, true)
			}
			if err == nil {
				return lib, b, "", nil
			}
			errs = append(errs, string(b)+": "+err.Error())
		}
		return nil, "", "", fmt.Errorf("the speech model on the GPU: %s", strings.Join(errs, "; "))
	}
	if device == Auto && lib != nil {
		if acc := accel.Of(lib); acc != ort.CPU {
			return lib, acc, "", nil
		}
	}
	if lib == nil {
		rt, err := assets.ResolveRuntime(ctx, assets.RuntimeOptions{Options: ao, Lib: o.ORTLib, Fetch: true})
		if err != nil {
			return nil, "", "", err
		}
		if lib, err = ort.Load(rt.Path); err != nil {
			return nil, "", "", err
		}
		if acc := accel.Of(lib); device == Auto && acc != ort.CPU {
			return lib, acc, "", nil
		}
	}
	fallback := ""
	if device == Auto {
		fallback = "d1 is not on the GPU (--asr-device gpu puts the speech model there)"
	}
	return lib, ort.CPU, fallback, nil
}

func (m *Model) load(lib *ort.Library, files *assets.ASR, so ort.SessionOptions, o Options) error {
	m.Close()
	var err error
	for _, s := range []struct {
		dst  **ort.Session
		name string
	}{{&m.enc, assets.ASREncoder}, {&m.dec, assets.ASRDecoder}} {
		o.logf("asr: loading %s (%s)", s.name, so.Provider)
		if *s.dst, err = lib.NewSession(ort.ModelSource{Path: files.Path(s.name)}, so); err != nil {
			m.Close()
			return fmt.Errorf("loading %s: %w", s.name, err)
		}
	}
	return nil
}

// Close frees the sessions.
func (m *Model) Close() {
	for _, s := range []*ort.Session{m.enc, m.dec} {
		if s != nil {
			s.Close()
		}
	}
	m.enc, m.dec = nil, nil
}

// decoderPrompt is the tokens every window's transcript starts from, as
// the processor's prompt_template writes them for punctuated verbatim
// transcripts, and the end-of-text token.
func decoderPrompt(t *tokens, language string) ([]int64, int, error) {
	lang := "<|unklang|>"
	if language != "" {
		lang = "<|" + language + "|>"
	}
	var ids []int64
	for _, piece := range []string{"▁", "<|startofcontext|>", "<|startoftranscript|>", "<|pnc|>", "<|verbatim|>", lang} {
		id, err := t.id(piece)
		if err != nil {
			return nil, 0, err
		}
		ids = append(ids, int64(id))
	}
	eos, err := t.id("<|endoftext|>")
	return ids, eos, err
}

// Constants of the model and of how it is run.
const (
	windowSeconds = 35  // the longest window read at once (max_audio_clip_s)
	searchSeconds = 5   // where in a window's end to look for a quiet place to cut
	quietSeconds  = 0.1 // the stretch whose energy is weighed (1600 samples)
	maxLength     = 512 // tokens in a window's sequence, prompt included (generation_config)

)

// dims are the decoder's shapes the cache is built to. Cohere Transcribe 2
// and its Nano share all but the number of layers; config.json says which.
type dims struct {
	Layers     int // decoder layers
	KVHeads    int // the self-attention's key-value heads
	CrossHeads int // the cross-attention's heads (its keys and values)
	HeadDim    int
	Width      int // the decoder's width, which the encoder projects to
}

// defaultDims are Cohere Transcribe 2's, for a folder without config.json.
var defaultDims = dims{Layers: 8, KVHeads: 4, CrossHeads: 8, HeadDim: 128, Width: 1024}

// dimsFrom reads the decoder's shapes from a checkpoint's config.json.
func dimsFrom(raw []byte) (dims, error) {
	var c struct {
		Decoder struct {
			Layers  int `json:"num_hidden_layers"`
			Heads   int `json:"num_attention_heads"`
			KVHeads int `json:"num_key_value_heads"`
			HeadDim int `json:"head_dim"`
			Hidden  int `json:"hidden_size"`
		} `json:"decoder_config"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return dims{}, err
	}
	d, dc := defaultDims, c.Decoder
	for _, f := range []struct {
		dst *int
		v   int
	}{{&d.Layers, dc.Layers}, {&d.CrossHeads, dc.Heads}, {&d.KVHeads, dc.KVHeads}, {&d.HeadDim, dc.HeadDim}, {&d.Width, dc.Hidden}} {
		if f.v > 0 {
			*f.dst = f.v
		}
	}
	if dc.HeadDim == 0 && dc.Hidden > 0 && dc.Heads > 0 {
		d.HeadDim = dc.Hidden / dc.Heads
	}
	return d, nil
}

// Transcribe writes down what is said in p. Audio longer than 35 s is cut
// at its quietest moments into windows of at most 35 s, each read on its
// own, and their texts joined.
func (m *Model) Transcribe(ctx context.Context, p audio.PCM) (Transcript, error) {
	if p.Rate != audio.Rate {
		return Transcript{}, fmt.Errorf("transcribing takes %d Hz sound, not %d Hz", audio.Rate, p.Rate)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.enc == nil {
		return Transcript{}, errors.New("the speech model is closed")
	}
	var texts []string
	for _, w := range windows(p.Samples, p.Rate) {
		ids, err := m.window(ctx, p.Samples[w[0]:w[1]])
		if err != nil {
			return Transcript{}, err
		}
		if text := strings.TrimSpace(m.tok.decode(ids)); text != "" {
			texts = append(texts, text)
		}
	}
	return Transcript{Text: join(texts, m.language), Words: []Word{}}, nil
}

// join joins windows' texts as the processor's decode does: with a space,
// or none for Chinese and Japanese.
func join(texts []string, language string) string {
	if joined := strings.Join(texts, ""); unspaced(language, joined) {
		return joined
	}
	return strings.Join(texts, " ")
}

// windows cuts n samples into windows of at most windowSeconds, each
// ending at the quietest quietSeconds in its last searchSeconds.
func windows(s []float32, rate int) [][2]int {
	most := windowSeconds * rate
	var out [][2]int
	for start := 0; start < len(s); {
		end := start + most
		if end >= len(s) {
			out = append(out, [2]int{start, len(s)})
			break
		}
		end = quietest(s, end-searchSeconds*rate, end, int(quietSeconds*float64(rate)))
		out = append(out, [2]int{start, end})
		start = end
	}
	if len(out) == 0 {
		out = append(out, [2]int{0, 0})
	}
	return out
}

// quietest is where the quietest stretch of width samples in s[lo:hi]
// starts, stepping a width at a time, as the feature extractor's
// _find_split_point_energy does.
func quietest(s []float32, lo, hi, width int) int {
	if hi-lo <= width {
		return (lo + hi) / 2
	}
	best, at := math.Inf(1), lo
	for i := lo; i < hi-width; i += width {
		var e float64
		for _, v := range s[i : i+width] {
			e += float64(v) * float64(v)
		}
		if e < best {
			best, at = e, i
		}
	}
	return at
}

// minSamples is the shortest window worth running: a second of feature
// frames is far from needed, but under a few frames the encoder's 8x
// subsampling has nothing to give.
const minSamples = 8 * hopLength

// window transcribes one window: the token ids generated after the prompt.
func (m *Model) window(ctx context.Context, s []float32) ([]int, error) {
	if len(s) < minSamples {
		return nil, nil
	}
	feats, frames := logMel(s, dither)
	enc, err := m.enc.Run(ctx, map[string]ort.Tensor{
		"input_features": ort.F32Tensor(feats, 1, int64(frames), melBins),
	}, []string{"last_hidden_state"})
	if err != nil {
		return nil, fmt.Errorf("the speech encoder: %w", err)
	}
	hidden := enc["last_hidden_state"]
	if len(hidden.Shape) != 3 || hidden.Shape[2] != int64(m.dims.Width) {
		return nil, fmt.Errorf("the speech encoder gave a %v tensor", hidden.Shape)
	}
	return m.generate(ctx, hidden)
}

// generate decodes greedily from the prompt to <|endoftext|>, feeding the
// decoder one token at a time over its key-value cache. The encoder's keys
// and values (the cross-attention's) are computed at the first step and fed
// back unchanged after it.
func (m *Model) generate(ctx context.Context, hidden ort.Tensor) ([]int, error) {
	encLen := hidden.Shape[1]
	past := map[string]ort.Tensor{}
	var firstOut, stepOut []string
	d := m.dims
	for l := range d.Layers {
		for _, kv := range []string{"key", "value"} {
			dec := fmt.Sprintf("past_key_values.%d.decoder.%s", l, kv)
			enc := fmt.Sprintf("past_key_values.%d.encoder.%s", l, kv)
			past[dec] = ort.F32Tensor(nil, 1, int64(d.KVHeads), 0, int64(d.HeadDim))
			past[enc] = ort.F32Tensor(nil, 1, int64(d.CrossHeads), 0, int64(d.HeadDim))
			firstOut = append(firstOut, present(dec), present(enc))
			stepOut = append(stepOut, present(dec))
		}
	}
	firstOut = append(firstOut, "logits")
	stepOut = append(stepOut, "logits")

	input := slices.Clone(m.prompt)
	outputs := firstOut
	var ids []int
	for length := len(m.prompt); length < maxLength; length++ {
		in := map[string]ort.Tensor{
			"input_ids":             ort.I64Tensor(input, 1, int64(len(input))),
			"encoder_hidden_states": hidden,
		}
		for k, v := range past {
			in[k] = v
		}
		out, err := m.dec.Run(ctx, in, outputs)
		if err != nil {
			return nil, fmt.Errorf("the speech decoder: %w", err)
		}
		logits := out["logits"]
		vocab := len(m.tok.pieces)
		if len(logits.Shape) != 3 || int(logits.Shape[2]) < vocab {
			return nil, fmt.Errorf("the speech decoder gave %v logits", logits.Shape)
		}
		width := int(logits.Shape[2])
		last := logits.F32[len(logits.F32)-width:]
		next := argmax(last)
		if next == m.eos {
			break
		}
		ids = append(ids, next)
		for _, name := range outputs[:len(outputs)-1] {
			past["past_key_values"+strings.TrimPrefix(name, "present")] = out[name]
		}
		if length == len(m.prompt) { // the first step gave the cross-attention cache
			for l := range d.Layers {
				for _, kv := range []string{"key", "value"} {
					if got := past[fmt.Sprintf("past_key_values.%d.encoder.%s", l, kv)].Shape; len(got) != 4 || got[2] != encLen {
						return nil, fmt.Errorf("the speech decoder's cross-attention cache is %v, want %d positions", got, encLen)
					}
				}
			}
			outputs = stepOut
		}
		input = []int64{int64(next)}
	}
	return ids, nil
}

func present(past string) string {
	return "present" + strings.TrimPrefix(past, "past_key_values")
}

func argmax(v []float32) int {
	best := 0
	for i, x := range v {
		if x > v[best] {
			best = i
		}
	}
	return best
}
