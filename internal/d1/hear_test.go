package d1

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"testing"

	"github.com/xen0bit/dcide/internal/audio"
	"github.com/xen0bit/dcide/internal/d1/prompt"
)

// TestOmniLogMel checks the omni front end against what d1-Omni-2B's own
// Lfm3OmniFeatureExtractor computes for the same clip (omni_mel.json: some
// frames of its [128, frames] output).
func TestOmniLogMel(t *testing.T) {
	raw, err := os.ReadFile("testdata/omni_mel.json")
	if err != nil {
		t.Fatal(err)
	}
	var want struct {
		Source string      `json:"source"`
		Frames int         `json:"frames"`
		At     []int       `json:"at"`
		Mel    [][]float64 `json:"mel"`
	}
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	pcm, err := audio.DecodeFile("../../"+want.Source, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	feats, frames := omniLogMel(pcm.Samples)
	if frames != want.Frames || len(feats) != omniMelBins*frames {
		t.Fatalf("%d frames (%d values), want %d", frames, len(feats), want.Frames)
	}
	worst := 0.0
	for i, at := range want.At {
		for m := range omniMelBins {
			worst = max(worst, math.Abs(float64(feats[m*frames+at])-want.Mel[i][m]))
		}
	}
	if worst > 1e-4 {
		t.Errorf("features differ from the extractor's by up to %g", worst)
	}
	if got := omniTokens(frames); got != (want.Frames+7)/8 {
		t.Errorf("%d tokens", got)
	}
}

func TestOmniLengths(t *testing.T) {
	for _, c := range []struct{ samples, padded, frames, tokens int }{
		{1, 400, 1, 1},
		{400, 400, 1, 1},
		{401, 560, 2, 1},
		{16000, 16080, 99, 13},
	} {
		if p, f := omniPadded(c.samples), omniFrames(c.samples); p != c.padded || f != c.frames || omniTokens(f) != c.tokens {
			t.Errorf("%d samples: padded %d, %d frames, %d tokens; want %d, %d, %d", c.samples, p, f, omniTokens(f), c.padded, c.frames, c.tokens)
		}
	}
}

// TestOmniHears runs d1-Omni-2B (DCIDE_TEST_OMNI_DIR, a folder of its q4
// files, and DCIDE_TEST_ORT_LIB) on a spoken clip: "The quick brown fox
// jumps over the lazy dog. Please refund my order, I was charged twice."
func TestOmniHears(t *testing.T) {
	dir, lib := os.Getenv("DCIDE_TEST_OMNI_DIR"), os.Getenv("DCIDE_TEST_ORT_LIB")
	if dir == "" || lib == "" {
		t.Skip("set DCIDE_TEST_OMNI_DIR and DCIDE_TEST_ORT_LIB to run d1-Omni-2B")
	}
	m, err := Open(context.Background(), Options{Model: "d1-omni-2B", Device: CPU, ModelDir: dir, ORTLib: lib, Offline: true})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if info := m.Info(); info.Model != "d1-omni-2B" || !info.Reads("audio") || !info.Reads("image") {
		t.Fatalf("info %+v", info)
	}
	pcm, err := audio.DecodeFile("../audio/testdata/speech.wav", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	noul := func(name, q string) prompt.Named {
		return prompt.Named{Name: name, Question: prompt.Question{Type: prompt.Noul, Instructions: q}}
	}
	resp, err := m.Ask(context.Background(), Request{
		Media:     []Media{{Sound: pcm.Samples}},
		Questions: []prompt.Named{noul("refund", "Does the speaker ask for a refund?"), noul("weather", "Is the speaker talking about the weather?")},
	})
	if err != nil {
		t.Fatal(err)
	}
	yes := func(name string) float64 { return resp.Answers[name].(map[string]any)["noul"].(float64) }
	if yes("refund") < 0.8 || yes("weather") > 0.3 {
		t.Errorf("answers %v", resp.Answers)
	}
	// Pictures still go through: the decoder takes an empty audio_features.
	resp, err = m.Ask(context.Background(), Request{
		Media:     []Media{{Picture: picture(t, "shapes.png")}},
		Questions: []prompt.Named{noul("red", "Is there a red square?")},
	})
	if err != nil || yes("red") < 0.5 {
		t.Errorf("a picture: %v %v", resp, err)
	}
}
