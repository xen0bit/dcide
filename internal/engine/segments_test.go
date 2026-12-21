package engine

import (
	"context"
	"math"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/xen0bit/dcide/internal/fakemodel"
	"github.com/xen0bit/dcide/internal/input"
)

// TestCombineSegments: noul is the largest (somewhere), all the smallest,
// mean the share of time; a choice averages its options by length; a
// score reads the averaged levels; every answer keeps its timeline.
func TestCombineSegments(t *testing.T) {
	starts, ends := []float64{0, 10, 20}, []float64{10, 20, 40}
	answers := []map[string]any{
		{
			"seen": map[string]any{"type": "noul", "noul": 0.1},
			"what": map[string]any{"type": "choice", "choice": "a", "confidence": 0.8, "probabilities": map[string]any{"a": 0.8, "b": 0.2}},
			"many": map[string]any{"type": "choice", "choices": []any{}, "probabilities": map[string]any{"x": 0.1, "y": 0.3}},
			"lvl":  map[string]any{"type": "score", "score": 0.0, "probabilities": map[string]any{"0": 0.9, "1": 0.1, "2": 0.0}, "legend": map[string]any{}},
		},
		{
			"seen": map[string]any{"type": "noul", "noul": 0.9},
			"what": map[string]any{"type": "choice", "choice": "b", "confidence": 0.6, "probabilities": map[string]any{"a": 0.4, "b": 0.6}},
			"many": map[string]any{"type": "choice", "choices": []any{"x"}, "probabilities": map[string]any{"x": 0.7, "y": 0.2}},
			"lvl":  map[string]any{"type": "score", "score": 2.0, "probabilities": map[string]any{"0": 0.0, "1": 0.2, "2": 0.8}, "legend": map[string]any{}},
		},
		{
			"seen": map[string]any{"type": "noul", "noul": 0.2},
			"what": map[string]any{"type": "choice", "choice": "a", "confidence": 0.7, "probabilities": map[string]any{"a": 0.7, "b": 0.3}},
			"many": map[string]any{"type": "choice", "choices": []any{}, "probabilities": map[string]any{"x": 0.2, "y": 0.1}},
			"lvl":  map[string]any{"type": "score", "score": 0.0, "probabilities": map[string]any{"0": 0.6, "1": 0.4, "2": 0.0}, "legend": map[string]any{}},
		},
	}
	got := combineSegments(answers, starts, ends, "")
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

	seen := got["seen"].(map[string]any)
	if !near(seen["noul"].(float64), 0.9) || !near(seen["all"].(float64), 0.1) || !near(seen["mean"].(float64), 0.25*0.1+0.25*0.9+0.5*0.2) {
		t.Errorf("noul combined to %v", seen)
	}
	if segs := seen["segments"].([]any); len(segs) != 3 || segs[1].(map[string]any)["start"] != 10.0 || segs[1].(map[string]any)["noul"] != 0.9 {
		t.Errorf("noul timeline %v", seen["segments"])
	}

	what := got["what"].(map[string]any)
	pa := 0.25*0.8 + 0.25*0.4 + 0.5*0.7
	if what["choice"] != "a" || !near(what["confidence"].(float64), pa) {
		t.Errorf("choice combined to %v, want a at %v", what, pa)
	}

	many := got["many"].(map[string]any)
	if !reflect.DeepEqual(many["choices"], []any{"x"}) || !near(many["probabilities"].(map[string]any)["x"].(float64), 0.7) {
		t.Errorf("multiple choice combined to %v", many)
	}

	// Levels averaged: 0: .225+0+.3 = .525, so the median level is 0.
	if lvl := got["lvl"].(map[string]any); lvl["score"] != 0.0 {
		t.Errorf("score combined to %v, want the averaged distribution's median, 0", lvl)
	}
}

// TestRunAsksEachSegment: a video cut in three is asked about three
// times, and each answer says how each segment went.
func TestRunAsksEachSegment(t *testing.T) {
	m := &fakemodel.Model{}
	clip := filepath.Join("..", "audio", "testdata", "h264+sound.mp4")
	res, err := Run(context.Background(), m, Job{
		Questions: questions(t, "seen"),
		Sources:   []input.Source{{Name: "clip", Path: clip}},
		Input:     input.Options{Segment: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := m.Stats().Asks; n != 3 || res.Segments != 3 {
		t.Fatalf("%d asks, %d segments; want 3", n, res.Segments)
	}
	seen := res.Answers["seen"].(map[string]any)
	segs, _ := seen["segments"].([]any)
	if len(segs) != 3 || seen["noul"] != 0.9 || res.InputTokens != 30 {
		t.Errorf("answer %v, %d tokens", seen, res.InputTokens)
	}
	if last := segs[2].(map[string]any); last["start"] != 2.0 || last["end"] != 3.0 {
		t.Errorf("the last segment is %v", last)
	}

	// Whole, it is one pass with no timeline.
	m = &fakemodel.Model{}
	res, err = Run(context.Background(), m, Job{
		Questions: questions(t, "seen"),
		Sources:   []input.Source{{Name: "clip", Path: clip}},
		Input:     input.Options{Segment: input.SegmentWhole},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, has := res.Answers["seen"].(map[string]any)["segments"]; has || m.Stats().Asks != 1 || res.Segments != 0 {
		t.Errorf("whole: %v in %d asks", res.Answers, m.Stats().Asks)
	}
}

// TestCombinePicksTheSurestRead: a read takes the answer of the segment
// most sure it found one.
func TestCombinePicksTheSurestRead(t *testing.T) {
	answers := []map[string]any{
		{"gate": map[string]any{"type": "text", "text": nil, "found": 0.1}},
		{"gate": map[string]any{"type": "text", "text": "GATE 17", "found": 0.95}},
	}
	got := combineSegments(answers, []float64{0, 5}, []float64{5, 10}, "")["gate"].(map[string]any)
	if got["text"] != "GATE 17" || len(got["segments"].([]any)) != 2 {
		t.Errorf("read combined to %v", got)
	}
}
