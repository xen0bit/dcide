package d1

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"slices"
	"testing"

	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/internal/testdata"
)

// clefRef is internal/tools/d1fixtures/reference_clef.py's output.
type clefRef struct {
	Cases []struct {
		Name      string          `json:"name"`
		State     json.RawMessage `json:"state"`
		Questions json.RawMessage `json:"questions"`
		IDs       []int64         `json:"ids"`
		Rows      []struct {
			Question     string    `json:"question"`
			Options      []string  `json:"options"`
			QuestionSpan []int64   `json:"question_span"`
			OptionSpans  [][]int64 `json:"option_spans"`
			FP32         []float64 `json:"fp32"`
			Q4           []float64 `json:"q4"`
		} `json:"rows"`
	} `json:"cases"`
}

func loadClefRef(t *testing.T) clefRef {
	var ref clefRef
	testdata.Load(t, "reference_clef.json", &ref)
	if len(ref.Cases) < 3 {
		t.Fatalf("only %d cases", len(ref.Cases))
	}
	return ref
}

// TestClefRows serializes the cases as joint_schema_model.py's
// encode_record did: the ids, and the question and option spans.
func TestClefRows(t *testing.T) {
	fam, err := newMarkerFamily(assets.FamilyClef, familyTokenizer(t, "clef"), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range loadClefRef(t).Cases {
		req := markerRequest(t, c.State, c.Questions)
		rows, err := fam.rows(req.State, req.Questions)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		r := rows[0]
		if !slices.Equal(r.ids, c.IDs) {
			t.Errorf("%s: ids\n got %v\nwant %v", c.Name, r.ids, c.IDs)
			continue
		}
		var qs, os []int64
		for _, w := range c.Rows {
			qs = append(qs, w.QuestionSpan...)
			for _, s := range w.OptionSpans {
				os = append(os, s...)
			}
		}
		if got := r.extra["question_spans"].I64; !slices.Equal(got, qs) {
			t.Errorf("%s: question spans %v, want %v", c.Name, got, qs)
		}
		if got := r.extra["option_spans"].I64; !slices.Equal(got, os) {
			t.Errorf("%s: option spans %v, want %v", c.Name, got, os)
		}
		if n := r.extra["input_ids"].Shape[1]; n%64 != 0 || n < int64(len(c.IDs)) {
			t.Errorf("%s: %d padded ids", c.Name, n)
		}
	}
}

// TestClefAnswers answers the cases with dcide's clef-flash graph, from
// DCIDE_TEST_CLEF_DIR, against the reference over the same graph.
func TestClefAnswers(t *testing.T) {
	dir, lib := os.Getenv("DCIDE_TEST_CLEF_DIR"), os.Getenv("DCIDE_TEST_ORT_LIB")
	if dir == "" || lib == "" {
		t.Skip("set DCIDE_TEST_CLEF_DIR and DCIDE_TEST_ORT_LIB to run clef-flash")
	}
	device := os.Getenv("DCIDE_TEST_DEVICE") // cuda, with a CUDA DCIDE_TEST_ORT_LIB
	if device == "" {
		device = CPU
	}
	m, err := Open(context.Background(), Options{Model: "clef-flash", Device: device, ModelDir: dir, ORTLib: lib, Offline: true})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	worst := 0.0
	for _, c := range loadClefRef(t).Cases {
		req := markerRequest(t, c.State, c.Questions)
		resp, err := m.Ask(context.Background(), req)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		for i, q := range req.Questions {
			got := markerProbs(t, m.marker, q.Question, resp.Answers[q.Name].(map[string]any))
			w := c.Rows[i]
			want, fp32 := w.Q4, w.FP32
			if q.Question.Type == "choice" { // the reference's are in name order
				want, fp32 = make([]float64, len(got)), make([]float64, len(got))
				for k, o := range q.Question.Options {
					at := slices.Index(w.Options, o.Name)
					want[k], fp32[k] = w.Q4[at], w.FP32[at]
				}
			}
			// The reference is the q4 graph on the CPU; CUDA's kernels round
			// otherwise, so there it is held to the fp32 graph.
			if d := worstDiff(got, want); device == CPU && d > 2e-3 {
				t.Errorf("%s/%s: %v, want %v", c.Name, q.Name, got, want)
			}
			if d := worstDiff(got, fp32); device != CPU && d > 0.05 {
				t.Errorf("%s/%s on %s: %v, fp32 graph %v", c.Name, q.Name, device, got, fp32)
			}
			worst = math.Max(worst, worstDiff(got, fp32))
		}
	}
	t.Logf("worst against the fp32 graph: %.4f", worst)
}
