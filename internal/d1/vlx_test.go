package d1

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/internal/testdata"
	"github.com/xen0bit/dcide/internal/d1/ort"
	"github.com/xen0bit/dcide/internal/d1/prompt"
)

// vlxRef is internal/tools/d1fixtures/reference_vlx.py's output.
type vlxRef struct {
	Cases []struct {
		Name      string          `json:"name"`
		State     json.RawMessage `json:"state"`
		Questions json.RawMessage `json:"questions"`
		Images    []string        `json:"images"`
		Video     []string        `json:"video"` // frames at 2 a second
		Rows      []struct {
			Question  string     `json:"question"`
			Text      string     `json:"text"` // its media unexpanded
			IDs       []int64    `json:"ids"`
			Positions [3][]int64 `json:"positions"`
			Encoder   []struct {
				Grid   [3]int64 `json:"grid"`
				SHA256 string   `json:"sha256"`
			} `json:"encoder"`
			OptionPositions []int64   `json:"option_positions"`
			PyTorch         []float64 `json:"pytorch"`
			Q4              []float64 `json:"q4"`
		} `json:"rows"`
	} `json:"cases"`
}

// vlxCaseRequest is a case's request, its pictures and video included.
func vlxCaseRequest(t *testing.T, state, questions json.RawMessage, images, video []string) Request {
	req := markerRequest(t, state, questions)
	for _, f := range images {
		req.Media = append(req.Media, Media{Picture: picture(t, f)})
	}
	if len(video) > 0 {
		md := Media{FPS: 2}
		for _, f := range video {
			md.Frames = append(md.Frames, picture(t, f))
		}
		req.Media = append(req.Media, md)
	}
	return req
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

// TestVLXRows renders each question as vlx_decide.data.make_example did,
// after its pictures and video as VLX's processor reads them: the prompt,
// its ids and their 3D positions, each encoder call's pixels, and each
// option's last token.
func TestVLXRows(t *testing.T) {
	fam, err := newMarkerFamily(assets.FamilyVLX, familyTokenizer(t, "vlx"), vlxCodes(t))
	if err != nil {
		t.Fatal(err)
	}
	v := fam.(*vlx)
	for _, c := range loadVLXRef(t).Cases {
		req := vlxCaseRequest(t, c.State, c.Questions, c.Images, c.Video)
		media, err := qwenPrepare(req.Media, vlxRules)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		rows, err := v.rowsWith(req.State, req.Questions, media, ort.Tensor{})
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		for i, r := range rows {
			w := c.Rows[i]
			if media.markup == "" {
				text, _, err := prompt.VLXPrompt(req.State, req.Questions[i].Question, v.codes, "")
				if err != nil {
					t.Fatal(err)
				}
				if text != w.Text {
					t.Errorf("%s/%s: prompt\n got %q\nwant %q", c.Name, w.Question, text, w.Text)
					continue
				}
			}
			if !slices.Equal(r.ids, w.IDs) {
				t.Errorf("%s/%s: ids\n got %v\nwant %v", c.Name, w.Question, r.ids, w.IDs)
				continue
			}
			pos := r.extra["position_ids"].I64
			n := len(r.ids)
			for axis := range 3 {
				if !slices.Equal(pos[axis*n:(axis+1)*n], w.Positions[axis]) {
					t.Errorf("%s/%s: positions on axis %d\n got %v\nwant %v", c.Name, w.Question, axis, pos[axis*n:(axis+1)*n], w.Positions[axis])
				}
			}
			if len(media.inputs) != len(w.Encoder) {
				t.Errorf("%s/%s: %d encoder calls, want %d", c.Name, w.Question, len(media.inputs), len(w.Encoder))
			} else {
				for k, in := range media.inputs {
					raw := make([]byte, 4*len(in.Pixels))
					for j, x := range in.Pixels {
						binary.LittleEndian.PutUint32(raw[4*j:], math.Float32bits(x))
					}
					grid := [3]int64{1, int64(in.GH * 2), int64(in.GW * 2)}
					if sum := sha256.Sum256(raw); grid != w.Encoder[k].Grid || hex.EncodeToString(sum[:]) != w.Encoder[k].SHA256 {
						t.Errorf("%s/%s: encoder call %d: grid %v, pixels %x; want %v, %s", c.Name, w.Question, k, grid, sum[:6], w.Encoder[k].Grid, w.Encoder[k].SHA256[:12])
					}
				}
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
		req := vlxCaseRequest(t, c.State, c.Questions, c.Images, c.Video)
		resp, err := m.Ask(context.Background(), req)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		for i, q := range req.Questions {
			got := markerProbs(t, m.marker, q.Question, resp.Answers[q.Name].(map[string]any))
			// The fp16 vision encoder's sums land a little apart between
			// the reference's ONNX Runtime and this one.
			tol := 2e-3
			if len(req.Media) > 0 {
				tol = 5e-3
			}
			if d := worstDiff(got, c.Rows[i].Q4); d > tol {
				t.Errorf("%s/%s: %v, want %v", c.Name, q.Name, got, c.Rows[i].Q4)
			}
			worst = math.Max(worst, worstDiff(got, c.Rows[i].PyTorch))
		}
	}
	t.Logf("worst against PyTorch: %.4f", worst)
}
