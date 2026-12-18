package d1

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/internal/testdata"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/d1/tokenizer"
)

// markerRef is internal/tools/d1fixtures/reference_markers.py's output.
type markerRef struct {
	Julia []struct {
		Name      string          `json:"name"`
		State     json.RawMessage `json:"state"`
		Questions json.RawMessage `json:"questions"`
		Rows      []struct {
			Question      string    `json:"question"`
			IDs           []int64   `json:"ids"`
			Markers       []int64   `json:"markers"`
			QType         int64     `json:"qtype"`
			ONNX          []float64 `json:"onnx"`
			Probabilities []float64 `json:"probabilities"`
		} `json:"rows"`
		PyTorch [][]float64 `json:"pytorch"`
	} `json:"julia"`
	GLiNER []struct {
		Name      string          `json:"name"`
		State     json.RawMessage `json:"state"`
		Questions json.RawMessage `json:"questions"`
		IDs       []int64         `json:"ids"`
		Markers   []int64         `json:"markers"`
		Answers   []struct {
			Question      string    `json:"question"`
			Probabilities []float64 `json:"probabilities"`
		} `json:"answers"`
	} `json:"gliner"`
}

func loadMarkerRef(t *testing.T) markerRef {
	var ref markerRef
	testdata.Load(t, "reference_markers.json", &ref)
	if len(ref.Julia) < 5 || len(ref.GLiNER) < 5 {
		t.Fatalf("only %d Julia and %d GLiNER cases", len(ref.Julia), len(ref.GLiNER))
	}
	return ref
}

func markerRequest(t *testing.T, state, questions json.RawMessage) Request {
	s, err := prompt.DecodeOrdered(state)
	if err != nil {
		t.Fatal(err)
	}
	q, err := prompt.DecodeOrdered(questions)
	if err != nil {
		t.Fatal(err)
	}
	qs, err := prompt.ParseQuestions(q)
	if err != nil {
		t.Fatal(err)
	}
	return Request{State: s, Questions: qs}
}

// familyTokenizer is a family's tokenizer.json from DCIDE_TEST_TOKENIZERS,
// as TestFamilies reads them.
func familyTokenizer(t *testing.T, name string) *tokenizer.Tokenizer {
	dir := os.Getenv("DCIDE_TEST_TOKENIZERS")
	if dir == "" {
		t.Skip("set DCIDE_TEST_TOKENIZERS to a folder of NAME.json tokenizers")
	}
	raw, err := os.ReadFile(filepath.Join(dir, name+".json"))
	if err != nil {
		t.Skip(err)
	}
	tok, err := tokenizer.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// TestMarkerRows serializes the cases as Julia's julia/data.py and gliner2's
// processor did, token for token.
func TestMarkerRows(t *testing.T) {
	ref := loadMarkerRef(t)
	t.Run("julia", func(t *testing.T) {
		fam, err := newMarkerFamily(assets.FamilyJulia, familyTokenizer(t, "julia"))
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range ref.Julia {
			req := markerRequest(t, c.State, c.Questions)
			state, err := stateText(req.State)
			if err != nil {
				t.Fatal(err)
			}
			rows, err := fam.rows(state, req.Questions)
			if err != nil {
				t.Fatalf("%s: %v", c.Name, err)
			}
			if len(rows) != len(c.Rows) {
				t.Fatalf("%s: %d rows, want %d", c.Name, len(rows), len(c.Rows))
			}
			for i, r := range rows {
				w := c.Rows[i]
				if !slices.Equal(r.ids, w.IDs) || !slices.Equal(r.markers, w.Markers) || r.qtype != w.QType {
					t.Errorf("%s/%s:\n got %v %v %d\nwant %v %v %d", c.Name, w.Question, r.ids, r.markers, r.qtype, w.IDs, w.Markers, w.QType)
				}
			}
		}
	})
	t.Run("gliner", func(t *testing.T) {
		fam, err := newMarkerFamily(assets.FamilyGLiNER, familyTokenizer(t, "gliner"))
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range ref.GLiNER {
			req := markerRequest(t, c.State, c.Questions)
			state, err := stateText(req.State)
			if err != nil {
				t.Fatal(err)
			}
			rows, err := fam.rows(state, req.Questions)
			if err != nil {
				t.Fatalf("%s: %v", c.Name, err)
			}
			if len(rows) != 1 || !slices.Equal(rows[0].ids, c.IDs) || !slices.Equal(rows[0].markers, c.Markers) {
				t.Errorf("%s:\n got %v\nwant %v %v", c.Name, rows, c.IDs, c.Markers)
			}
		}
	})
}

// markerProbs reads an answer's probabilities back in marker order.
func markerProbs(t *testing.T, fam markerFamily, q prompt.Question, a map[string]any) []float64 {
	n := 2
	switch q.Type {
	case prompt.Choice:
		n = len(q.Options)
	case prompt.Score:
		n = len(q.Levels)
	}
	out := make([]float64, n)
	switch q.Type {
	case prompt.Noul:
		p := a["noul"].(float64)
		out[fam.noulTrue()], out[1-fam.noulTrue()] = p, 1-p
	case prompt.Choice:
		ps := a["probabilities"].(map[string]any)
		for i, o := range q.Options {
			out[i] = ps[o.Name].(float64)
		}
	default:
		ps := a["probabilities"].(map[string]any)
		for i := range out {
			out[i] = ps[strconv.Itoa(i)].(float64)
		}
	}
	return out
}

func worstDiff(a, b []float64) float64 {
	w := 0.0
	for i := range a {
		w = math.Max(w, math.Abs(a[i]-b[i]))
	}
	return w
}

// TestMarkerAnswers answers the cases with the pinned graphs, from
// DCIDE_TEST_JULIA_DIR and DCIDE_TEST_GLINER_DIR (the repos' files as
// pinned), against the reference: Julia's over the same graph, GLiNER's
// PyTorch's against its fp16 graph.
func TestMarkerAnswers(t *testing.T) {
	ref := loadMarkerRef(t)
	lib := os.Getenv("DCIDE_TEST_ORT_LIB")
	open := func(t *testing.T, name, env string) *Model {
		dir := os.Getenv(env)
		if dir == "" || lib == "" {
			t.Skipf("set %s and DCIDE_TEST_ORT_LIB to run %s", env, name)
		}
		m, err := Open(context.Background(), Options{Model: name, Device: CPU, ModelDir: dir, ORTLib: lib, Offline: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(m.Close)
		return m
	}
	t.Run("julia", func(t *testing.T) {
		m := open(t, "julia-1", "DCIDE_TEST_JULIA_DIR")
		for _, c := range ref.Julia {
			req := markerRequest(t, c.State, c.Questions)
			resp, err := m.Ask(context.Background(), req)
			if err != nil {
				t.Fatalf("%s: %v", c.Name, err)
			}
			for i, q := range req.Questions {
				got := markerProbs(t, m.marker, q.Question, resp.Answers[q.Name].(map[string]any))
				if d := worstDiff(got, c.Rows[i].Probabilities); d > 1e-4 {
					t.Errorf("%s/%s: %v, want %v", c.Name, q.Name, got, c.Rows[i].Probabilities)
				}
				if i < len(c.PyTorch) {
					if d := worstDiff(got, softmaxF(c.PyTorch[i])); d > 1e-3 {
						t.Errorf("%s/%s: %v, PyTorch %v", c.Name, q.Name, got, softmaxF(c.PyTorch[i]))
					}
				}
			}
		}
	})
	t.Run("gliner", func(t *testing.T) {
		m := open(t, "gliner2.5-decide", "DCIDE_TEST_GLINER_DIR")
		for _, c := range ref.GLiNER {
			req := markerRequest(t, c.State, c.Questions)
			resp, err := m.Ask(context.Background(), req)
			if err != nil {
				t.Fatalf("%s: %v", c.Name, err)
			}
			for i, q := range req.Questions {
				got := markerProbs(t, m.marker, q.Question, resp.Answers[q.Name].(map[string]any))
				if d := worstDiff(got, c.Answers[i].Probabilities); d > 2e-3 {
					t.Errorf("%s/%s: %v, PyTorch %v", c.Name, q.Name, got, c.Answers[i].Probabilities)
				}
			}
		}
	})
}

func softmaxF(z []float64) []float64 {
	f := make([]float32, len(z))
	for i, x := range z {
		f[i] = float32(x)
	}
	return softmax32(f)
}
