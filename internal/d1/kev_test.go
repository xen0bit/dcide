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

// kevRef is internal/tools/d1fixtures/reference_kev.py's output.
type kevRef struct {
	Cases []struct {
		Name      string          `json:"name"`
		State     json.RawMessage `json:"state"`
		Questions json.RawMessage `json:"questions"`
		IDs       []int64         `json:"ids"`
		Rows      []struct {
			Question string    `json:"question"`
			Ends     []int64   `json:"ends"`
			PyTorch  []float64 `json:"pytorch"`
			ONNX     []float64 `json:"onnx"`
		} `json:"rows"`
	} `json:"cases"`
}

// kevModels are the kev variants and their references.
var kevModels = []struct{ name, ref, env string }{
	{"kev-0.6b", "reference_kev_0.6b.json", "DCIDE_TEST_KEV_DIR"},
	{"kev-4b", "reference_kev_4b.json", "DCIDE_TEST_KEV_4B_DIR"},
}

func loadKevRef(t *testing.T, name string) kevRef {
	var ref kevRef
	testdata.Load(t, name, &ref)
	if len(ref.Cases) < 3 {
		t.Fatalf("only %d cases", len(ref.Cases))
	}
	return ref
}

// TestKevRows packs the cases as kev.api.to_record and kev.model.encode did,
// token for token.
func TestKevRows(t *testing.T) {
	fam, err := newMarkerFamily(assets.FamilyKev, familyTokenizer(t, "kev-0.6b"), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, km := range kevModels {
		testKevRows(t, fam, loadKevRef(t, km.ref))
	}
}

func testKevRows(t *testing.T, fam markerFamily, ref kevRef) {
	for _, c := range ref.Cases {
		req := markerRequest(t, c.State, c.Questions)
		rows, err := fam.rows(req.State, req.Questions)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		var ends []int64
		for _, r := range c.Rows {
			ends = append(ends, r.Ends...)
		}
		if len(rows) != 1 || !slices.Equal(rows[0].ids, c.IDs) || !slices.Equal(rows[0].markers, ends) {
			t.Errorf("%s:\n got %v\nwant %v %v", c.Name, rows, c.IDs, ends)
		}
	}
}

// TestKevAnswers answers the cases with the pinned graphs, from
// DCIDE_TEST_KEV_DIR and DCIDE_TEST_KEV_4B_DIR (onnx-community's repos),
// against the reference over the same graph and against kev's PyTorch model.
func TestKevAnswers(t *testing.T) {
	for _, km := range kevModels {
		t.Run(km.name, func(t *testing.T) { testKevAnswers(t, km.name, km.env, loadKevRef(t, km.ref)) })
	}
}

func testKevAnswers(t *testing.T, name, env string, ref kevRef) {
	dir, lib := os.Getenv(env), os.Getenv("DCIDE_TEST_ORT_LIB")
	if dir == "" || lib == "" {
		t.Skipf("set %s and DCIDE_TEST_ORT_LIB to run %s", env, name)
	}
	// DCIDE_TEST_DEVICE=cuda (and a CUDA DCIDE_TEST_ORT_LIB) runs the q4f16
	// graph, which has no reference of its own: it is held to PyTorch's.
	device := os.Getenv("DCIDE_TEST_DEVICE")
	if device == "" {
		device = CPU
	}
	m, err := Open(context.Background(), Options{Model: name, Device: device, ModelDir: dir, ORTLib: lib, Offline: true})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	worst := 0.0
	for _, c := range ref.Cases {
		req := markerRequest(t, c.State, c.Questions)
		resp, err := m.Ask(context.Background(), req)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		for i, q := range req.Questions {
			got := markerProbs(t, m.marker, q.Question, resp.Answers[q.Name].(map[string]any))
			if device == CPU {
				if d := worstDiff(got, c.Rows[i].ONNX); d > 2e-3 {
					t.Errorf("%s/%s: %v, want %v", c.Name, q.Name, got, c.Rows[i].ONNX)
				}
			} else {
				if d := worstDiff(got, c.Rows[i].PyTorch); d > 0.2 {
					t.Errorf("%s/%s on %s: %v, PyTorch %v", c.Name, q.Name, device, got, c.Rows[i].PyTorch)
				}
				if !slices.Equal(argmaxes(got), argmaxes(c.Rows[i].PyTorch)) {
					t.Logf("%s/%s on %s picks otherwise: %v, PyTorch %v", c.Name, q.Name, device, got, c.Rows[i].PyTorch)
				}
			}
			worst = math.Max(worst, worstDiff(got, c.Rows[i].PyTorch))
		}
	}
	t.Logf("worst against PyTorch: %.4f", worst)
}

// argmaxes is the index of the largest value, as a one-element slice.
func argmaxes(p []float64) []int {
	best := 0
	for i, v := range p {
		if v > p[best] {
			best = i
		}
	}
	return []int{best}
}
