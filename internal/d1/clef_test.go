package d1

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"slices"
	"testing"

	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/internal/testdata"
	"github.com/xen0bit/dcide/internal/d1/ort"
)

// clefRef is internal/tools/d1fixtures/reference_clef.py's output.
type clefRef struct {
	Cases []struct {
		Name      string          `json:"name"`
		State     json.RawMessage `json:"state"`
		Questions json.RawMessage `json:"questions"`
		Images    []string        `json:"images"`
		Video     []string        `json:"video"` // frames at 2 a second
		IDs       []int64         `json:"ids"`
		Positions [3][]int64      `json:"positions"`
		Encoder   []struct {
			Grid   [3]int64 `json:"grid"`
			SHA256 string   `json:"sha256"`
		} `json:"encoder"`
		Rows []struct {
			Question     string    `json:"question"`
			Options      []string  `json:"options"`
			QuestionSpan []int64   `json:"question_span"`
			OptionSpans  [][]int64 `json:"option_spans"`
			PyTorch      []float64 `json:"pytorch"`
			FP32         []float64 `json:"fp32"`
			Q4           []float64 `json:"q4"`
		} `json:"rows"`
	} `json:"cases"`
}

func loadClefRef(t *testing.T) clefRef {
	var ref clefRef
	testdata.Load(t, "reference_clef.json", &ref)
	if len(ref.Cases) < 9 {
		t.Fatalf("only %d cases", len(ref.Cases))
	}
	return ref
}

// TestClefRows serializes the cases as joint_schema_model.py's
// encode_record did, its processor reading the pictures and video: the ids,
// their 3D positions, each encoder call's pixels, and the question and
// option spans.
func TestClefRows(t *testing.T) {
	fam, err := newMarkerFamily(assets.FamilyClef, familyTokenizer(t, "clef"), nil)
	if err != nil {
		t.Fatal(err)
	}
	c := fam.(*clef)
	for _, cs := range loadClefRef(t).Cases {
		req := vlxCaseRequest(t, cs.State, cs.Questions, cs.Images, cs.Video)
		media, err := qwenPrepare(req.Media, clefRules)
		if err != nil {
			t.Fatalf("%s: %v", cs.Name, err)
		}
		rows, err := c.rowsWith(req.State, req.Questions, media, ort.Tensor{})
		if err != nil {
			t.Fatalf("%s: %v", cs.Name, err)
		}
		r := rows[0]
		if !slices.Equal(r.ids, cs.IDs) {
			t.Errorf("%s: ids\n got %v\nwant %v", cs.Name, r.ids, cs.IDs)
			continue
		}
		pos, total := r.extra["position_ids"].I64, int(r.extra["position_ids"].Shape[1])
		for axis := range 3 {
			if got := pos[axis*total : axis*total+len(r.ids)]; !slices.Equal(got, cs.Positions[axis]) {
				t.Errorf("%s: positions on axis %d\n got %v\nwant %v", cs.Name, axis, got, cs.Positions[axis])
			}
		}
		if len(media.inputs) != len(cs.Encoder) {
			t.Errorf("%s: %d encoder calls, want %d", cs.Name, len(media.inputs), len(cs.Encoder))
		} else {
			for k, in := range media.inputs {
				raw := make([]byte, 4*len(in.Pixels))
				for j, x := range in.Pixels {
					binary.LittleEndian.PutUint32(raw[4*j:], math.Float32bits(x))
				}
				grid := [3]int64{1, int64(in.GH * 2), int64(in.GW * 2)}
				if sum := sha256.Sum256(raw); grid != cs.Encoder[k].Grid || hex.EncodeToString(sum[:]) != cs.Encoder[k].SHA256 {
					t.Errorf("%s: encoder call %d: grid %v, pixels %x; want %v, %s", cs.Name, k, grid, sum[:6], cs.Encoder[k].Grid, cs.Encoder[k].SHA256[:12])
				}
			}
		}
		var qs, os []int64
		for _, w := range cs.Rows {
			qs = append(qs, w.QuestionSpan...)
			for _, s := range w.OptionSpans {
				os = append(os, s...)
			}
		}
		if got := r.extra["question_spans"].I64; !slices.Equal(got, qs) {
			t.Errorf("%s: question spans %v, want %v", cs.Name, got, qs)
		}
		if got := r.extra["option_spans"].I64; !slices.Equal(got, os) {
			t.Errorf("%s: option spans %v, want %v", cs.Name, got, os)
		}
		if n := r.extra["input_ids"].Shape[1]; n%64 != 0 || n < int64(len(cs.IDs)) || int64(total) != n {
			t.Errorf("%s: %d padded ids, %d positions", cs.Name, n, total)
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
	worst, worstPT := 0.0, 0.0
	for _, c := range loadClefRef(t).Cases {
		req := vlxCaseRequest(t, c.State, c.Questions, c.Images, c.Video)
		resp, err := m.Ask(context.Background(), req)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		for i, q := range req.Questions {
			got := markerProbs(t, m.marker, q.Question, resp.Answers[q.Name].(map[string]any))
			w := c.Rows[i]
			want, fp32, pt := w.Q4, w.FP32, w.PyTorch
			if q.Question.Type == "choice" { // the reference's are in name order
				want, fp32, pt = make([]float64, len(got)), make([]float64, len(got)), make([]float64, len(got))
				for k, o := range q.Question.Options {
					at := slices.Index(w.Options, o.Name)
					want[k], fp32[k], pt[k] = w.Q4[at], w.FP32[at], w.PyTorch[at]
				}
			}
			worstPT = math.Max(worstPT, worstDiff(got, pt))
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
	t.Logf("worst against the fp32 graph: %.4f; against Cloudflare's PyTorch model: %.4f", worst, worstPT)
}
