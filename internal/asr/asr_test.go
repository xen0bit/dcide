package asr

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/audio"
)

// TestMel checks the Go front end against CohereAsrFeatureExtractor's
// features of the same sound (internal/tools/asrfixtures/reference.py).
func TestMel(t *testing.T) {
	var meta struct {
		Bins  int `json:"bins"`
		Clips []struct {
			Name    string `json:"name"`
			Samples int    `json:"samples"`
			Frames  int    `json:"frames"`
			Offset  int    `json:"offset"`
		} `json:"clips"`
	}
	raw, err := os.ReadFile("testdata/mel.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatal(err)
	}
	blob, err := os.ReadFile("testdata/mel.f32")
	if err != nil {
		t.Fatal(err)
	}
	if meta.Bins != melBins || len(meta.Clips) == 0 {
		t.Fatalf("fixture %+v", meta)
	}
	for _, c := range meta.Clips {
		p, err := audio.DecodeFile("../audio/testdata/"+c.Name, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Samples) != c.Samples {
			t.Fatalf("%s: %d samples, the fixture %d", c.Name, len(p.Samples), c.Samples)
		}
		got, frames := logMel(p.Samples, 0) // the fixture's dither is off
		if frames != c.Frames {
			t.Fatalf("%s: %d frames, want %d", c.Name, frames, c.Frames)
		}
		var worst float64
		for i, v := range got {
			want := math.Float32frombits(binary.LittleEndian.Uint32(blob[4*(c.Offset+i):]))
			worst = max(worst, math.Abs(float64(v-want)))
		}
		if worst > 2e-3 {
			t.Errorf("%s: features differ from transformers' by up to %g", c.Name, worst)
		}
	}
	if f, n := logMel(make([]float32, hopLength-1), dither); f != nil || n != 0 {
		t.Errorf("under a hop of sound gave %d frames", n)
	}
}

func TestFFT(t *testing.T) {
	a := make([]complex128, 8)
	for i := range a {
		a[i] = complex(math.Cos(2*math.Pi*float64(i)/8), 0) // one cycle
	}
	fft(a)
	for k, v := range a {
		want := 0.0
		if k == 1 || k == 7 {
			want = 4
		}
		if math.Abs(real(v)-want) > 1e-9 || math.Abs(imag(v)) > 1e-9 {
			t.Errorf("bin %d = %v, want %g", k, v, want)
		}
	}
}

func TestSlaneyBank(t *testing.T) {
	bank := slaneyBank(nFFT/2+1, melBins, 0, 8000, 16000)
	if len(bank) != melBins || len(bank[0]) != nFFT/2+1 {
		t.Fatalf("bank %dx%d", len(bank), len(bank[0]))
	}
	for m, row := range bank {
		peak := slices.Max(row)
		if peak <= 0 {
			t.Errorf("filter %d is empty", m)
		}
	}
	if math.Abs(melToHz(hzToMel(2500))-2500) > 1e-9 || math.Abs(hzToMel(500)-7.5) > 1e-12 {
		t.Error("the Slaney mel scale does not round-trip")
	}
}

const toyTokenizer = `{
  "model": {"type": "BPE", "vocab": {
    "<unk>": 0, "<|endoftext|>": 1, "▁": 2, "<|startofcontext|>": 3, "<|startoftranscript|>": 4,
    "<|pnc|>": 5, "<|verbatim|>": 6, "<|en|>": 7, "<|unklang|>": 8,
    "▁Hello": 9, ",": 10, "▁w": 11, "orld": 12, "<0xC3>": 13, "<0xA9>": 14, "<0xFF>": 15, "▁caf": 16
  }},
  "added_tokens": [
    {"id": 0, "content": "<unk>", "special": true},
    {"id": 1, "content": "<|endoftext|>", "special": true},
    {"id": 3, "content": "<|startofcontext|>", "special": true},
    {"id": 4, "content": "<|startoftranscript|>", "special": true},
    {"id": 5, "content": "<|pnc|>", "special": true},
    {"id": 6, "content": "<|verbatim|>", "special": true},
    {"id": 7, "content": "<|en|>", "special": true},
    {"id": 8, "content": "<|unklang|>", "special": true}
  ]
}`

func TestTokens(t *testing.T) {
	tok, err := parseTokens([]byte(toyTokenizer))
	if err != nil {
		t.Fatal(err)
	}
	for ids, want := range map[string]string{
		"2 3 4 5 6 7 9 10 11 12 1": " Hello, world", // specials skipped; the prompt's ▁ is a space Transcribe trims
		"16 13 14":                 "café",          // bytes fused into UTF-8
		"16 15 13":                 "caf��",
		"":                         "",
	} {
		var seq []int
		for f := range strings.FieldsSeq(ids) {
			var n int
			for _, c := range f {
				n = n*10 + int(c-'0')
			}
			seq = append(seq, n)
		}
		if got := tok.decode(seq); got != want {
			t.Errorf("decode(%s) = %q, want %q", ids, got, want)
		}
	}
	p, eos, err := decoderPrompt(tok, "en")
	if err != nil || eos != 1 || !slices.Equal(p, []int64{2, 3, 4, 5, 6, 7}) {
		t.Errorf("prompt %v, eos %d, %v", p, eos, err)
	}
	if p, _, _ := decoderPrompt(tok, ""); p[5] != 8 {
		t.Errorf("auto language prompt %v", p)
	}
	if _, _, err := decoderPrompt(tok, "fr"); err == nil {
		t.Error("a language the tokenizer lacks made a prompt")
	}
	if _, err := parseTokens([]byte(`{"model": {"type": "WordPiece", "vocab": {"a": 0}}}`)); err == nil {
		t.Error("a WordPiece tokenizer parsed")
	}
}

func TestJoin(t *testing.T) {
	for _, c := range []struct {
		texts    []string
		language string
		want     string
	}{
		{[]string{"Hello there.", "How are you?"}, "en", "Hello there. How are you?"},
		{[]string{"Hello there.", "How are you?"}, "", "Hello there. How are you?"},
		{[]string{"今日は", "いい天気です。"}, "ja", "今日はいい天気です。"},
		{[]string{"今天", "天气很好。"}, "", "今天天气很好。"},
		{[]string{"Bonjour"}, "fr", "Bonjour"},
		{nil, "", ""},
	} {
		if got := join(c.texts, c.language); got != c.want {
			t.Errorf("join(%q, %q) = %q, want %q", c.texts, c.language, got, c.want)
		}
	}
}

func TestWindows(t *testing.T) {
	rate := 100
	s := make([]float32, 100*rate) // 100 s at a toy rate
	for i := range s {
		s[i] = 1
	}
	for i := 32 * rate; i < 32*rate+20; i++ {
		s[i] = 0 // a quiet moment 32 s in
	}
	w := windows(s, rate)
	if len(w) != 4 || w[0][0] != 0 || w[len(w)-1][1] != len(s) {
		t.Fatalf("windows %v", w)
	}
	if cut := w[0][1]; cut != 32*rate {
		t.Errorf("first cut at %d, want the quiet stretch at %d", cut, 32*rate)
	}
	for i := range w {
		if i > 0 && w[i][0] != w[i-1][1] {
			t.Errorf("windows %v leave a gap", w)
		}
		if w[i][1]-w[i][0] > windowSeconds*rate {
			t.Errorf("window %v is longer than %d s", w[i], windowSeconds)
		}
	}
	if w := windows(nil, rate); len(w) != 1 || w[0] != [2]int{0, 0} {
		t.Errorf("no sound: %v", w)
	}
}

func TestCheck(t *testing.T) {
	for _, o := range []Options{{}, {Device: "GPU", Language: "ja"}, {Device: "auto"}, {Device: "cpu"}} {
		if err := o.Check(); err != nil {
			t.Errorf("%+v: %v", o, err)
		}
	}
	for _, o := range []Options{{Device: "coreml"}, {Language: "ru"}, {Language: "EN"}} {
		if err := o.Check(); err == nil {
			t.Errorf("%+v passed", o)
		}
	}
}

// TestRealModel transcribes testdata speech with the real model. It needs
// DCIDE_TEST_ASR_DIR (a folder with the model's files) and
// DCIDE_TEST_ORT_LIB (an onnxruntime library); CI has neither and skips it.
// DCIDE_TEST_ASR_DEVICE=gpu runs it on CUDA (with a GPU build of the
// runtime). The reference is transformers' greedy transcript of the same
// file, token for token (testdata/reference.json).
func TestRealModel(t *testing.T) {
	dir, lib := os.Getenv("DCIDE_TEST_ASR_DIR"), os.Getenv("DCIDE_TEST_ORT_LIB")
	if dir == "" || lib == "" {
		t.Skip("set DCIDE_TEST_ASR_DIR and DCIDE_TEST_ORT_LIB to run the speech model")
	}
	var refs []struct {
		Name     string    `json:"name"`
		Language *string   `json:"language"`
		Prompt   [][]int64 `json:"prompt"`
		IDs      [][]int   `json:"ids"`
		Text     string    `json:"text"`
	}
	raw, err := os.ReadFile("testdata/reference.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &refs); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, ref := range refs {
		language := ""
		if ref.Language != nil {
			language = *ref.Language
		}
		o := Options{Dir: dir, ORTLib: lib, Offline: true, Language: language, Device: os.Getenv("DCIDE_TEST_ASR_DEVICE")}
		m, err := Open(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s (%q) on the %s", ref.Name, language, m.Info().Device)
		if !slices.Equal(m.prompt, ref.Prompt[0]) {
			t.Errorf("prompt %v, transformers' %v", m.prompt, ref.Prompt[0])
		}
		p, err := audio.DecodeFile("../audio/testdata/"+ref.Name, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(ref.IDs) == 1 {
			ids, err := m.window(ctx, p.Samples)
			if err != nil {
				t.Fatal(err)
			}
			want := ref.IDs[0][len(ref.Prompt[0]):]
			want = want[:len(want)-1] // its <|endoftext|>
			if !slices.Equal(ids, want) {
				t.Errorf("tokens %v\nwant   %v", ids, want)
			}
		}
		got, err := m.Transcribe(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if got.Text != ref.Text {
			t.Errorf("transcript %q\nwant       %q", got.Text, ref.Text)
		}
		if got.Words == nil {
			t.Error("words are nil, not empty")
		}
		// Silence transcribes to nothing, and a sliver of sound too.
		for _, n := range []int{audio.Rate, 100} {
			empty, err := m.Transcribe(ctx, audio.PCM{Samples: make([]float32, n), Rate: audio.Rate})
			if err != nil {
				t.Fatal(err)
			}
			if empty.Text != "" {
				t.Errorf("%d samples of silence: %q", n, empty.Text)
			}
		}
		m.Close()
	}
}
