package d1

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"slices"
	"testing"

	"github.com/xen0bit/dcide/internal/d1/internal/testdata"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/d1/tokenizer"
	"github.com/xen0bit/dcide/internal/d1/vision"
)

// d13BConfig is the d1_ keys export_d1_3b.py writes into d1-3B's config.json.
const d13BConfig = `{"d1_set_size": 16, "d1_layout": "tree", "d1_vision": "lfm2_vl", "d1_vision_max_pixels": 1048576,
	"d1_codes": 1, "d1_numbers": false, "d1_lead": "", "d1_image_token": "<image>",
	"d1_score_readout": "mean"}`

type d13BCase struct {
	Name        string                  `json:"name"`
	State       json.RawMessage         `json:"state"`
	Questions   json.RawMessage         `json:"questions"`
	Media       []struct{ Path string } `json:"media"`
	IDs         []int32                 `json:"ids"`
	QuestionIDs []int64                 `json:"question_ids"`
	Slots       []int64                 `json:"slots"`
	Tiles       []struct {
		Rows, Cols int
		SHA256     string `json:"sha256"`
	} `json:"tiles"`
	Answers struct {
		Answers map[string]any `json:"answers"`
		Usage   struct {
			InputTokens int `json:"input_tokens"`
		} `json:"usage"`
	} `json:"answers"`
}

func d13BCases(t *testing.T) []d13BCase {
	var ref struct {
		Cases []d13BCase `json:"cases"`
	}
	testdata.Load(t, "reference_d1_3b.json", &ref)
	if len(ref.Cases) < 4 {
		t.Fatalf("only %d cases", len(ref.Cases))
	}
	return ref.Cases
}

func (c d13BCase) request(t *testing.T) Request {
	state, err := prompt.DecodeOrdered(c.State)
	if err != nil {
		t.Fatal(err)
	}
	qraw, err := prompt.DecodeOrdered(c.Questions)
	if err != nil {
		t.Fatal(err)
	}
	questions, err := prompt.ParseQuestions(qraw)
	if err != nil {
		t.Fatal(err)
	}
	req := Request{State: state, Questions: questions}
	for _, md := range c.Media {
		req.Media = append(req.Media, Media{Picture: picture(t, md.Path)})
	}
	return req
}

// TestD13BRows builds d1-3B's prompt rows and picture tiles and compares
// them, token for token and pixel for pixel, with what d1-3B's own runner and
// transformers' LFM2-VL processor made (internal/tools/d1fixtures/reference_d1_3b.py).
func TestD13BRows(t *testing.T) {
	tok, err := tokenizer.Parse(testdata.D13BTokenizerJSON(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg := configFrom([]byte(d13BConfig), prompt.Default)
	b := prompt.NewBuilder(tok, cfg)
	for _, c := range d13BCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			req := c.request(t)
			markup := ""
			var tiles []vision.Input
			for _, md := range req.Media {
				vm, err := vision.ImageLFM2(md.Picture, vision.DefaultLFM2, cfg.VisionMax, cfg.ImageToken)
				if err != nil {
					t.Fatal(err)
				}
				markup += vm.Markup
				tiles = append(tiles, vm.Inputs...)
			}
			rows, err := b.Rows(req.State, req.Questions, markup, 0)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 {
				t.Fatalf("%d rows", len(rows))
			}
			r := rows[0]
			if !slices.Equal(r.IDs, c.IDs) {
				t.Errorf("ids differ:\n got %v\nwant %v", r.IDs, c.IDs)
			}
			if !slices.Equal(r.QuestionIDs, c.QuestionIDs) {
				t.Errorf("question ids differ:\n got %v\nwant %v", r.QuestionIDs, c.QuestionIDs)
			}
			if !slices.Equal(r.SlotPositions(), c.Slots) {
				t.Errorf("slots %v, want %v", r.SlotPositions(), c.Slots)
			}
			if len(tiles) != len(c.Tiles) {
				t.Fatalf("%d tiles, want %d", len(tiles), len(c.Tiles))
			}
			for i, in := range tiles {
				u8 := make([]byte, len(in.Pixels))
				for k, v := range in.Pixels {
					u8[k] = byte(math.RoundToEven(float64(v)*127.5 + 127.5))
				}
				sum := sha256.Sum256(u8)
				w := c.Tiles[i]
				if in.PatchRows != w.Rows || in.PatchCols != w.Cols || hex.EncodeToString(sum[:]) != w.SHA256 {
					t.Errorf("tile %d: %dx%d patches %x, want %dx%d %s", i, in.PatchRows, in.PatchCols, sum[:4], w.Rows, w.Cols, w.SHA256[:8])
				}
			}
		})
	}
}

// TestD13BMatchesReference answers the cases with the real model, from
// DCIDE_TEST_D1_3B_DIR (export_d1_3b.py's output), and compares them with
// the reference over the same graphs.
func TestD13BMatchesReference(t *testing.T) {
	dir, lib := os.Getenv("DCIDE_TEST_D1_3B_DIR"), os.Getenv("DCIDE_TEST_ORT_LIB")
	if dir == "" || lib == "" {
		t.Skip("set DCIDE_TEST_D1_3B_DIR and DCIDE_TEST_ORT_LIB to run d1-3B")
	}
	m, err := Open(context.Background(), Options{Model: "d1-3B", Device: CPU, ModelDir: dir, ORTLib: lib, Offline: true})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, c := range d13BCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			resp, err := m.Ask(context.Background(), c.request(t))
			if err != nil {
				t.Fatal(err)
			}
			if resp.InputTokens != c.Answers.Usage.InputTokens {
				t.Errorf("input tokens %d, want %d", resp.InputTokens, c.Answers.Usage.InputTokens)
			}
			for _, d := range diff("", normalize(resp.Answers), c.Answers.Answers) {
				t.Error(d)
			}
		})
	}
}
