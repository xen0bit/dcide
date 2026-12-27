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

// clefRef is the output of internal/tools/d1fixtures' reference_clef.py, or
// of reference_clef2.py, which has no FP32 and leaves out a text's positions.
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

func loadClefRef(t *testing.T, file string) clefRef {
	var ref clefRef
	testdata.Load(t, file, &ref)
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
	testClefRows(t, "clef", "", loadClefRef(t, "reference_clef.json"))
}

// TestClef2Rows is TestClefRows for clef-2: its tokenizer, and states over
// clef-flash's 4,096 tokens.
func TestClef2Rows(t *testing.T) {
	c := testClefRows(t, "clef2", clef2Decision, loadClefRef(t, "reference_clef2.json"))
	if r := c.rules(); c.maxTokens != 8192 || r.model != "clef-2" || r.hidden != 2048 || c.pad != 248044 {
		t.Errorf("clef-2 reads %d tokens, %+v, pad %d", c.maxTokens, r, c.pad)
	}
}

// clef2Decision is what dcide reads of export_clef2.py's decision.json.
const clef2Decision = `{"model": "clef-2", "max_tokens": 8192, "pad": 248044, "contract": {"seq_multiple": 64},
	"type_index": {"noul": 0, "choice": 1, "score": 2}, "media": {"hidden": 2048}}`

func testClefRows(t *testing.T, tokenizer, decision string, ref clefRef) *clef {
	fam, err := newMarkerFamily(assets.FamilyClef, familyTokenizer(t, tokenizer), []byte(decision))
	if err != nil {
		t.Fatal(err)
	}
	c := fam.(*clef)
	for _, cs := range ref.Cases {
		req := vlxCaseRequest(t, cs.State, cs.Questions, cs.Images, cs.Video)
		media, err := qwenPrepare(req.Media, c.rules())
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
			if cs.Positions[axis] == nil && len(media.inputs) == 0 {
				for i := range cs.IDs {
					cs.Positions[axis] = append(cs.Positions[axis], int64(i))
				}
			}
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
	return c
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
	for _, c := range loadClefRef(t, "reference_clef.json").Cases {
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

// TestClef2Answers answers clef-2's cases with dcide's graph, from
// DCIDE_TEST_CLEF2_DIR (export_clef2.py's output) or, when that is "cache",
// from what `dcide fetch` put there: the only way to CUDA's own graph. The
// CPU is held to the same graph's answers in Python, a GPU to PyTorch's.
// DCIDE_TEST_CLEF2_REFERENCE names another reference_clef2.py output, such
// as a rehearsal's.
func TestClef2Answers(t *testing.T) {
	dir, lib := os.Getenv("DCIDE_TEST_CLEF2_DIR"), os.Getenv("DCIDE_TEST_ORT_LIB")
	if dir == "" || lib == "" {
		t.Skip("set DCIDE_TEST_CLEF2_DIR and DCIDE_TEST_ORT_LIB to run clef-2")
	}
	device := os.Getenv("DCIDE_TEST_DEVICE")
	if device == "" {
		device = CPU
	}
	var ref clefRef
	f := os.Getenv("DCIDE_TEST_CLEF2_REFERENCE")
	rehearsal := f != "" // random weights: quantizing them alone moves answers by 0.13
	if rehearsal {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &ref); err != nil {
			t.Fatal(err)
		}
	} else {
		ref = loadClefRef(t, "reference_clef2.json")
	}
	o := Options{Model: "clef-2", Device: device, ModelDir: dir, ORTLib: lib, Offline: true}
	if dir == "cache" {
		o.ModelDir = ""
	}
	if !assets.IsDecisionVariant(o.Model) { // before it is pinned, a folder runs under its family's other name
		o.Model = "clef-flash"
	}
	m, err := Open(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	worst, sum, n, flips := 0.0, 0.0, 0, 0
	for _, c := range ref.Cases {
		req := vlxCaseRequest(t, c.State, c.Questions, c.Images, c.Video)
		resp, err := m.Ask(context.Background(), req)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		for i, q := range req.Questions {
			w := c.Rows[i]
			if len(w.Q4) == 0 || len(w.PyTorch) == 0 {
				t.Fatal("reference_clef2.json has no answers yet: run reference_clef2.py without --rows-only")
			}
			got := markerProbs(t, m.marker, q.Question, resp.Answers[q.Name].(map[string]any))
			q4, pt := w.Q4, w.PyTorch
			if q.Question.Type == "choice" { // the reference's are in name order
				q4, pt = make([]float64, len(got)), make([]float64, len(got))
				for k, o := range q.Question.Options {
					at := slices.Index(w.Options, o.Name)
					q4[k], pt[k] = w.Q4[at], w.PyTorch[at]
				}
			}
			if d := worstDiff(got, q4); device == CPU && d > 2e-3 {
				t.Errorf("%s/%s: %v, want %v", c.Name, q.Name, got, q4)
			}
			d := worstDiff(got, pt)
			if device != CPU && !rehearsal && d > 0.15 {
				t.Errorf("%s/%s on %s: %v, PyTorch %v", c.Name, q.Name, device, got, pt)
			}
			if slices.Index(got, slices.Max(got)) != slices.Index(pt, slices.Max(pt)) {
				flips++
			}
			worst, sum, n = math.Max(worst, d), sum+d, n+1
		}
	}
	t.Logf("%s against Cloudflare's PyTorch code: worst %.4f, mean %.4f, %d of %d picks changed", device, worst, sum/float64(n), flips, n)
}
