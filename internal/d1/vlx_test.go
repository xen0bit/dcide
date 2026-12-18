package d1

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/internal/testdata"
	"github.com/xen0bit/dcide/internal/d1/prompt"
)

// vlxRef is internal/tools/d1fixtures/reference_vlx.py's output.
type vlxRef struct {
	Cases []struct {
		Name      string          `json:"name"`
		State     json.RawMessage `json:"state"`
		Questions json.RawMessage `json:"questions"`
		Rows      []struct {
			Question        string    `json:"question"`
			Text            string    `json:"text"`
			IDs             []int64   `json:"ids"`
			OptionPositions []int64   `json:"option_positions"`
			PyTorch         []float64 `json:"pytorch"`
			Q4              []float64 `json:"q4"`
		} `json:"rows"`
	} `json:"cases"`
}

func loadVLXRef(t *testing.T) vlxRef {
	var ref vlxRef
	testdata.Load(t, "reference_vlx.json", &ref)
	if len(ref.Cases) < 4 {
		t.Fatalf("only %d cases", len(ref.Cases))
	}
	return ref
}

// vlxCodes are VLX's answer codes: A to Z, then AA, AB, ... as
// decision_config.json lists them (the ones that stay one token).
func vlxCodes(t *testing.T) []byte {
	dir := os.Getenv("DCIDE_TEST_VLX_DIR")
	if dir == "" {
		t.Skip("set DCIDE_TEST_VLX_DIR to omlab/VLX-Decide-1.0-2B's files (decision_config.json)")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "decision_config.json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestVLXRows renders each question as vlx_decide.data.make_example did:
// the prompt, its ids, and each option's last token.
func TestVLXRows(t *testing.T) {
	fam, err := newMarkerFamily(assets.FamilyVLX, familyTokenizer(t, "vlx"), vlxCodes(t))
	if err != nil {
		t.Fatal(err)
	}
	v := fam.(*vlx)
	for _, c := range loadVLXRef(t).Cases {
		req := markerRequest(t, c.State, c.Questions)
		rows, err := fam.rows(req.State, req.Questions)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		for i, r := range rows {
			w := c.Rows[i]
			text, _, err := prompt.VLXPrompt(req.State, req.Questions[i].Question, v.codes)
			if err != nil {
				t.Fatal(err)
			}
			if text != w.Text {
				t.Errorf("%s/%s: prompt\n got %q\nwant %q", c.Name, w.Question, text, w.Text)
				continue
			}
			if !slices.Equal(r.ids, w.IDs) {
				t.Errorf("%s/%s: ids\n got %v\nwant %v", c.Name, w.Question, r.ids, w.IDs)
			}
			if !slices.Equal(r.markers, w.OptionPositions) {
				t.Errorf("%s/%s: option positions %v, want %v", c.Name, w.Question, r.markers, w.OptionPositions)
			}
		}
	}
}

// TestVLXAnswers answers the cases with the pinned graph, from
// DCIDE_TEST_VLX_ONNX_DIR, against the reference over the same graph and
// against VLX's PyTorch model.
func TestVLXAnswers(t *testing.T) {
	dir, lib := os.Getenv("DCIDE_TEST_VLX_ONNX_DIR"), os.Getenv("DCIDE_TEST_ORT_LIB")
	if dir == "" || lib == "" {
		t.Skip("set DCIDE_TEST_VLX_ONNX_DIR and DCIDE_TEST_ORT_LIB to run VLX-Decide")
	}
	m, err := Open(context.Background(), Options{Model: "vlx-decide-2b", Device: CPU, ModelDir: dir, ORTLib: lib, Offline: true})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	worst := 0.0
	for _, c := range loadVLXRef(t).Cases {
		req := markerRequest(t, c.State, c.Questions)
		resp, err := m.Ask(context.Background(), req)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		for i, q := range req.Questions {
			got := markerProbs(t, m.marker, q.Question, resp.Answers[q.Name].(map[string]any))
			if d := worstDiff(got, c.Rows[i].Q4); d > 2e-3 {
				t.Errorf("%s/%s: %v, want %v", c.Name, q.Name, got, c.Rows[i].Q4)
			}
			worst = math.Max(worst, worstDiff(got, c.Rows[i].PyTorch))
		}
	}
	t.Logf("worst against PyTorch: %.4f", worst)
}
