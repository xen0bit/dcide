// Package asr transcribes speech with NVIDIA's Parakeet TDT 0.6B v3
// (CC-BY-4.0), as onnx-asr exports it to ONNX, on the ONNX Runtime the d1
// engine loads: a log-mel front end (nemo128.onnx), a FastConformer
// encoder (int8) and a token-and-duration transducer whose joint network
// is run a step at a time, greedily, as onnx-asr's NemoConformerTdt does.
//
// Parakeet v3 reads 25 European languages: Bulgarian, Croatian, Czech,
// Danish, Dutch, English, Estonian, Finnish, French, German, Greek,
// Hungarian, Italian, Latvian, Lithuanian, Maltese, Polish, Portuguese,
// Romanian, Russian, Slovak, Slovenian, Spanish, Swedish and Ukrainian.
package asr

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/xen0bit/dcide/internal/audio"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/ort"
)

// Word is a word of a transcript and the seconds it spans.
type Word struct {
	Text  string  `json:"text"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
}

// Transcript is what was said.
type Transcript struct {
	Text  string `json:"text"`
	Words []Word `json:"words"`
}

// Options say where the speech model and ONNX Runtime come from.
type Options struct {
	Dir      string // a folder holding the model's files: used as is
	CacheDir string
	ORTLib   string
	Offline  bool
	Threads  int
	Verbose  bool
	Log      func(format string, args ...any)
	Progress func(assets.Event)
}

// OptionsFromEnv reads DCIDE_ASR_DIR, DCIDE_CACHE_DIR, DCIDE_ORT_LIB,
// DCIDE_OFFLINE and DCIDE_THREADS.
func OptionsFromEnv() Options {
	o := Options{Dir: assets.Env("ASR_DIR"), CacheDir: assets.Env("CACHE_DIR"), ORTLib: assets.LibFromEnv()}
	switch strings.ToLower(assets.Env("OFFLINE")) {
	case "1", "true", "yes":
		o.Offline = true
	}
	if n, err := strconv.Atoi(assets.Env("THREADS")); err == nil && n > 0 {
		o.Threads = n
	}
	return o
}

func (o Options) logf(format string, args ...any) {
	if o.Log != nil {
		o.Log(format, args...)
	}
}

// Info describes a loaded model.
type Info struct {
	Source      string  `json:"source"`
	Revision    string  `json:"revision"`
	LoadSeconds float64 `json:"load_seconds"`
}

// Model is a loaded Parakeet. Transcribe is safe for concurrent use; runs
// are serialised.
type Model struct {
	info  Info
	pre   *ort.Session
	enc   *ort.Session
	dec   *ort.Session
	vocab []string
	blank int
	mu    sync.Mutex
}

// Info describes the model.
func (m *Model) Info() Info { return m.info }

// Open loads the speech model, downloading it (about 670 MB) when it is
// not in the cache and o is not Offline. It runs on the CPU, on the ONNX
// Runtime this process loaded already if it loaded one.
func Open(ctx context.Context, o Options) (*Model, error) {
	if !ort.Supported {
		return nil, fmt.Errorf("transcribing needs ONNX Runtime, which has no build for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	start := time.Now()
	ao := assets.Options{CacheDir: o.CacheDir, Offline: o.Offline, Log: o.Log, Progress: o.Progress}
	lib := ort.Loaded()
	if lib == nil || o.ORTLib != "" {
		rt, err := assets.ResolveRuntime(ctx, assets.RuntimeOptions{Options: ao, Lib: o.ORTLib, Fetch: true})
		if err != nil {
			return nil, err
		}
		if lib, err = ort.Load(rt.Path); err != nil {
			return nil, err
		}
	}
	files, err := assets.ResolveASR(ctx, assets.ASROptions{Options: ao, Dir: o.Dir, Fetch: true})
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(files.Path(assets.ASRVocab))
	if err != nil {
		return nil, err
	}
	vocab, blank, err := parseVocab(string(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", assets.ASRVocab, err)
	}
	so := ort.SessionOptions{Provider: ort.CPU, Threads: o.Threads, Verbose: o.Verbose}
	m := &Model{vocab: vocab, blank: blank, info: Info{Source: files.Source, Revision: files.Revision}}
	for _, s := range []struct {
		dst  **ort.Session
		name string
	}{{&m.pre, assets.ASRPreprocessor}, {&m.enc, assets.ASREncoder}, {&m.dec, assets.ASRDecoder}} {
		o.logf("asr: loading %s", s.name)
		if *s.dst, err = lib.NewSession(ort.ModelSource{Path: files.Path(s.name)}, so); err != nil {
			m.Close()
			return nil, fmt.Errorf("loading %s: %w", s.name, err)
		}
	}
	m.info.LoadSeconds = time.Since(start).Seconds()
	return m, nil
}

// Close frees the sessions.
func (m *Model) Close() {
	for _, s := range []*ort.Session{m.pre, m.enc, m.dec} {
		if s != nil {
			s.Close()
		}
	}
	m.pre, m.enc, m.dec = nil, nil, nil
}

// parseVocab reads vocab.txt: a token and its id a line, ▁ for a space.
// The blank is <blk>.
func parseVocab(s string) ([]string, int, error) {
	var vocab []string
	blank := -1
	for line := range strings.SplitSeq(strings.TrimRight(s, "\n"), "\n") {
		line = strings.TrimRight(line, "\r")
		i := strings.LastIndexByte(line, ' ')
		if i < 0 {
			return nil, 0, fmt.Errorf("malformed line %q", line)
		}
		id, err := strconv.Atoi(line[i+1:])
		if err != nil || id < 0 || id > 1<<20 {
			return nil, 0, fmt.Errorf("malformed line %q", line)
		}
		for len(vocab) <= id {
			vocab = append(vocab, "")
		}
		tok := line[:i]
		vocab[id] = strings.ReplaceAll(tok, "▁", " ")
		if tok == "<blk>" {
			blank = id
		}
	}
	if blank < 0 {
		return nil, 0, errors.New("no <blk> token")
	}
	return vocab, blank, nil
}

// Constants of the model and of how it is run.
const (
	frameSeconds   = 0.08 // an encoder frame: 10 ms features, subsampled 8x
	maxPerStep     = 10   // tokens emitted at one frame at most (onnx-asr's default)
	windowSeconds  = 60   // the most audio encoded at once, bounding the encoder's memory
	searchSeconds  = 10   // where in a window's end to look for a quiet place to cut
	quietSeconds   = 0.1
	encoderWidth   = 1024
	durationLogits = 5 // TDT durations 0 to 4 frames
)

// Transcribe writes down what is said in p. Audio longer than a minute is
// cut at its quietest moments into windows of at most a minute, each read
// on its own.
func (m *Model) Transcribe(ctx context.Context, p audio.PCM) (Transcript, error) {
	if p.Rate != audio.Rate {
		return Transcript{}, fmt.Errorf("transcribing takes %d Hz sound, not %d Hz", audio.Rate, p.Rate)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pre == nil {
		return Transcript{}, errors.New("the speech model is closed")
	}
	var out Transcript
	var texts []string
	for _, w := range windows(p.Samples, p.Rate) {
		ids, frames, err := m.window(ctx, p.Samples[w[0]:w[1]])
		if err != nil {
			return Transcript{}, err
		}
		offset := float64(w[0]) / float64(p.Rate)
		text, words := detokenize(m.vocab, ids, frames, offset)
		if text != "" {
			texts = append(texts, text)
		}
		out.Words = append(out.Words, words...)
	}
	out.Text = strings.Join(texts, " ")
	if out.Words == nil {
		out.Words = []Word{}
	}
	return out, nil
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

// quietest is the middle of the quietest stretch of width samples in
// s[lo:hi], stepping half a width at a time.
func quietest(s []float32, lo, hi, width int) int {
	best, at := math.Inf(1), hi
	for i := lo; i+width <= hi; i += width / 2 {
		var e float64
		for _, v := range s[i : i+width] {
			e += float64(v) * float64(v)
		}
		if e < best {
			best, at = e, i+width/2
		}
	}
	return at
}

// minSamples is the shortest window worth running: under one window of
// the front end's FFT, the encoder has no frame to give.
const minSamples = 400

// window transcribes one window: the token ids emitted and the encoder
// frame each was emitted at.
func (m *Model) window(ctx context.Context, s []float32) ([]int, []int, error) {
	if len(s) < minSamples {
		return nil, nil, nil
	}
	n := int64(len(s))
	feats, err := m.pre.Run(ctx, map[string]ort.Tensor{
		"waveforms":      ort.F32Tensor(s, 1, n),
		"waveforms_lens": ort.I64Tensor([]int64{n}, 1),
	}, []string{"features", "features_lens"})
	if err != nil {
		return nil, nil, fmt.Errorf("the speech front end: %w", err)
	}
	f, fl := feats["features"], feats["features_lens"]
	enc, err := m.enc.Run(ctx, map[string]ort.Tensor{
		"audio_signal": f,
		"length":       fl,
	}, []string{"outputs", "encoded_lengths"})
	if err != nil {
		return nil, nil, fmt.Errorf("the speech encoder: %w", err)
	}
	out, lens := enc["outputs"], enc["encoded_lengths"]
	if len(out.Shape) != 3 || out.Shape[1] != encoderWidth || len(lens.I64) != 1 {
		return nil, nil, fmt.Errorf("the speech encoder gave a %v tensor", out.Shape)
	}
	frames := int(out.Shape[2])
	used := min(int(lens.I64[0]), frames)
	return greedy(ctx, &joint{s: m.dec}, out.F32, frames, used, m.blank, len(m.vocab))
}

// stepper runs the joint network for one frame and the last token emitted.
type stepper interface {
	step(ctx context.Context, frame []float32, last int, st state) (logits []float32, next state, err error)
	start() state
}

// state is the prediction network's two LSTM states.
type state struct{ h, c []float32 }

// greedy decodes a token-and-duration transducer greedily: at each frame
// the joint network gives token logits and duration logits; a non-blank
// token is kept and advances the prediction network, and the frame moves
// on by the most likely duration (by one after a blank that says zero, or
// after maxPerStep tokens at one frame). enc is the encoder's [1, 1024,
// frames] output.
func greedy(ctx context.Context, j stepper, enc []float32, frames, used, blank, vocab int) ([]int, []int, error) {
	var ids, at []int
	st := j.start()
	frame := make([]float32, encoderWidth)
	emitted := 0
	for t := 0; t < used; {
		for d := range encoderWidth {
			frame[d] = enc[d*frames+t]
		}
		last := blank
		if len(ids) > 0 {
			last = ids[len(ids)-1]
		}
		logits, next, err := j.step(ctx, frame, last, st)
		if err != nil {
			return nil, nil, err
		}
		if len(logits) < vocab+durationLogits {
			return nil, nil, fmt.Errorf("the joint network gave %d logits, want %d", len(logits), vocab+durationLogits)
		}
		token := argmax(logits[:vocab])
		step := argmax(logits[vocab : vocab+durationLogits])
		if token != blank {
			st = next
			ids = append(ids, token)
			at = append(at, t)
			emitted++
		}
		switch {
		case step > 0:
			t += step
			emitted = 0
		case token == blank || emitted == maxPerStep:
			t++
			emitted = 0
		}
	}
	return ids, at, nil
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

// joint is the decoder_joint graph.
type joint struct{ s *ort.Session }

const (
	lstmLayers = 2
	lstmWidth  = 640
)

func (j *joint) start() state {
	return state{h: make([]float32, lstmLayers*lstmWidth), c: make([]float32, lstmLayers*lstmWidth)}
}

func (j *joint) step(ctx context.Context, frame []float32, last int, st state) ([]float32, state, error) {
	out, err := j.s.Run(ctx, map[string]ort.Tensor{
		"encoder_outputs": ort.F32Tensor(frame, 1, encoderWidth, 1),
		"targets":         ort.I32Tensor([]int32{int32(last)}, 1, 1),
		"target_length":   ort.I32Tensor([]int32{1}, 1),
		"input_states_1":  ort.F32Tensor(st.h, lstmLayers, 1, lstmWidth),
		"input_states_2":  ort.F32Tensor(st.c, lstmLayers, 1, lstmWidth),
	}, []string{"outputs", "output_states_1", "output_states_2"})
	if err != nil {
		return nil, state{}, fmt.Errorf("the speech decoder: %w", err)
	}
	return out["outputs"].F32, state{h: out["output_states_1"].F32, c: out["output_states_2"].F32}, nil
}

// detokenize joins tokens into text as onnx-asr does: ▁ is a space, a
// space at the start or before anything but a letter or digit is dropped.
// Words start at a token that begins with a space; their times are their
// tokens' frames, offset seconds in.
func detokenize(vocab []string, ids, frames []int, offset float64) (string, []Word) {
	var b strings.Builder
	var words []Word
	for k, id := range ids {
		tok := ""
		if id >= 0 && id < len(vocab) {
			tok = vocab[id]
		}
		b.WriteString(tok)
		t := offset + float64(frames[k])*frameSeconds
		if strings.HasPrefix(tok, " ") || len(words) == 0 {
			words = append(words, Word{Text: tok, Start: t, End: t + frameSeconds})
			continue
		}
		w := &words[len(words)-1]
		w.Text += tok
		w.End = t + frameSeconds
	}
	out := words[:0]
	for _, w := range words {
		w.Text = strings.TrimSpace(w.Text)
		w.Start, w.End = round(w.Start), round(w.End)
		if w.Text != "" {
			out = append(out, w)
		}
	}
	return spaces(b.String()), out
}

// spaces drops a leading space and any space not followed by a letter,
// digit or underscore (onnx-asr's `\A\s|\s\B|(\s)\b`), and makes the rest
// plain spaces.
func spaces(s string) string {
	r := []rune(s)
	var b strings.Builder
	for i, c := range r {
		if !unicode.IsSpace(c) {
			b.WriteRune(c)
			continue
		}
		if i == 0 || i+1 >= len(r) || !isWord(r[i+1]) {
			continue
		}
		b.WriteByte(' ')
	}
	return b.String()
}

func isWord(c rune) bool {
	return c == '_' || unicode.IsLetter(c) || unicode.IsDigit(c) || unicode.Is(unicode.Mn, c)
}

func round(v float64) float64 { return math.Round(v*100) / 100 }
