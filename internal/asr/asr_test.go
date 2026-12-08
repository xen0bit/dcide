package asr

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/audio"
)

// script is a joint network that answers from a table: at frame t (read
// from the frame's first value), the n-th call gives token and duration.
type script struct {
	vocab int
	moves map[int][][2]int // frame -> (token, duration) per call there
	calls map[int]int
	lasts []int
}

func (s *script) start() state { return state{h: []float32{0}} }

func (s *script) step(_ context.Context, frame []float32, last int, st state) ([]float32, state, error) {
	t := int(frame[0])
	k := s.calls[t]
	s.calls[t]++
	s.lasts = append(s.lasts, last)
	mv := [2]int{s.vocab - 1, 1} // blank, one frame
	if k < len(s.moves[t]) {
		mv = s.moves[t][k]
	}
	logits := make([]float32, s.vocab+durationLogits)
	logits[mv[0]] = 1
	logits[s.vocab+mv[1]] = 1
	return logits, state{h: []float32{st.h[0] + 1}}, nil
}

// encoder is a [1, 1024, frames] output whose first channel numbers the
// frames.
func encoder(frames int) []float32 {
	e := make([]float32, encoderWidth*frames)
	for t := range frames {
		e[t] = float32(t)
	}
	return e
}

func TestGreedy(t *testing.T) {
	const vocab, blank = 6, 5
	s := &script{vocab: vocab, calls: map[int]int{}, moves: map[int][][2]int{
		0: {{1, 0}, {2, 0}, {blank, 0}}, // two tokens at frame 0, then a blank saying 0 moves on 1
		1: {{3, 2}},                     // a token that skips to frame 3
		3: {{blank, 4}},                 // a blank skipping past the end
	}}
	ids, at, err := greedy(context.Background(), s, encoder(8), 8, 6, blank, vocab)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ids, []int{1, 2, 3}; !equal(got, want) {
		t.Errorf("ids %v, want %v", got, want)
	}
	if got, want := at, []int{0, 0, 1}; !equal(got, want) {
		t.Errorf("frames %v, want %v", got, want)
	}
	// Each step is fed the last token kept, the blank before any.
	if got, want := s.lasts, []int{blank, 1, 2, 2, 3}; !equal(got, want) {
		t.Errorf("fed %v, want %v", got, want)
	}
}

func TestGreedyCapsTokensAtAFrame(t *testing.T) {
	const vocab, blank = 4, 3
	moves := make([][2]int, 50)
	for i := range moves {
		moves[i] = [2]int{1, 0} // a token, staying put, forever
	}
	s := &script{vocab: vocab, calls: map[int]int{}, moves: map[int][][2]int{0: moves}}
	ids, _, err := greedy(context.Background(), s, encoder(2), 2, 1, blank, vocab)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != maxPerStep {
		t.Errorf("%d tokens at one frame, want %d", len(ids), maxPerStep)
	}
}

func equal(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestDetokenize(t *testing.T) {
	vocab := []string{" The", " qu", "ick", " fox", ",", " it", "'s", " 4", "2", "."}
	text, words := detokenize(vocab, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, []int{0, 3, 5, 9, 11, 12, 14, 20, 21, 22}, 1)
	if want := "The quick fox, it's 42."; text != want {
		t.Errorf("text %q, want %q", text, want)
	}
	want := []Word{{"The", 1, 1.08}, {"quick", 1.24, 1.48}, {"fox,", 1.72, 1.96}, {"it's", 1.96, 2.2}, {"42.", 2.6, 2.84}}
	if len(words) != len(want) {
		t.Fatalf("words %+v", words)
	}
	for i := range want {
		if words[i] != want[i] {
			t.Errorf("word %d: %+v, want %+v", i, words[i], want[i])
		}
	}
}

func TestSpaces(t *testing.T) {
	for in, want := range map[string]string{
		" Hello world":    "Hello world",
		"a , b":           "a, b",
		"end .":           "end.",
		" Grüße aus Köln": "Grüße aus Köln",
		"trailing ":       "trailing",
	} {
		if got := spaces(in); got != want {
			t.Errorf("spaces(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseVocab(t *testing.T) {
	v, blank, err := parseVocab("<unk> 0\n▁the 1\ns 2\n<blk> 3\n")
	if err != nil {
		t.Fatal(err)
	}
	if blank != 3 || len(v) != 4 || v[1] != " the" || v[2] != "s" {
		t.Errorf("vocab %q, blank %d", v, blank)
	}
	if _, _, err := parseVocab("a 0\nb 1\n"); err == nil {
		t.Error("a vocabulary without <blk> parsed")
	}
}

func TestWindows(t *testing.T) {
	rate := 100
	s := make([]float32, 150*rate) // 150 s at a toy rate
	for i := range s {
		s[i] = 1
	}
	for i := 55 * rate; i < 55*rate+20; i++ {
		s[i] = 0 // a quiet moment 55 s in
	}
	w := windows(s, rate)
	if len(w) != 3 || w[0][0] != 0 || w[len(w)-1][1] != len(s) {
		t.Fatalf("windows %v", w)
	}
	if cut := w[0][1]; cut < 55*rate || cut > 55*rate+20 {
		t.Errorf("first cut at %d, want the quiet stretch at %d", cut, 55*rate)
	}
	for i := 1; i < len(w); i++ {
		if w[i][0] != w[i-1][1] {
			t.Errorf("windows %v leave a gap", w)
		}
		if w[i][1]-w[i][0] > windowSeconds*rate {
			t.Errorf("window %v is longer than %d s", w[i], windowSeconds)
		}
	}
}

// TestRealModel transcribes testdata speech with the real Parakeet. It
// needs DCIDE_TEST_ASR_DIR (a folder with the model's files) and
// DCIDE_TEST_ORT_LIB (an onnxruntime library); CI has neither and skips
// it. The reference is onnx-asr's transcript of the same file.
func TestRealModel(t *testing.T) {
	dir, lib := os.Getenv("DCIDE_TEST_ASR_DIR"), os.Getenv("DCIDE_TEST_ORT_LIB")
	if dir == "" || lib == "" {
		t.Skip("set DCIDE_TEST_ASR_DIR and DCIDE_TEST_ORT_LIB to run the speech model")
	}
	m, err := Open(context.Background(), Options{Dir: dir, ORTLib: lib, Offline: true})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	p, err := audio.DecodeFile("../audio/testdata/speech.wav", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.Transcribe(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	const want = "The quick brown fox jumps over the lazy dog, please refund my order, I was charged twice."
	if got.Text != want {
		t.Errorf("transcript %q\nwant       %q", got.Text, want)
	}
	if len(got.Words) != len(strings.Fields(want)) {
		t.Errorf("%d words: %+v", len(got.Words), got.Words)
	}
	if len(got.Words) > 1 && got.Words[1].Start != 0.24 {
		t.Errorf("second word at %.2f s, want 0.24 (onnx-asr's)", got.Words[1].Start)
	}

	// Silence transcribes to nothing, and a sliver of sound too.
	for _, n := range []int{audio.Rate, 100} {
		empty, err := m.Transcribe(context.Background(), audio.PCM{Samples: make([]float32, n), Rate: audio.Rate})
		if err != nil {
			t.Fatal(err)
		}
		if empty.Text != "" {
			t.Errorf("%d samples of silence: %q", n, empty.Text)
		}
	}
}
