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
	"github.com/xen0bit/dcide/internal/d1/vision"
)

// omniRef is internal/tools/d1fixtures/reference_omni600.py's output.
type omniRef struct {
	Cases []struct {
		Name      string          `json:"name"`
		State     json.RawMessage `json:"state"`
		Media     []string        `json:"media"`
		Questions json.RawMessage `json:"questions"`
		Prefix    int             `json:"prefix"`
		Crops     []struct {
			Rows, Cols int
			SHA256     string `json:"sha256"`
		} `json:"crops"`
		Rows []struct {
			Question string    `json:"question"`
			IDs      []int64   `json:"ids"`
			Markers  []int64   `json:"markers"`
			PyTorch  []float64 `json:"pytorch"`
			ONNX     struct {
				FP16 []float64 `json:"fp16"`
			} `json:"onnx"`
		} `json:"rows"`
	} `json:"cases"`
}

func loadOmniRef(t *testing.T) omniRef {
	var ref omniRef
	testdata.Load(t, "reference_omni600.json", &ref)
	if len(ref.Cases) < 5 {
		t.Fatalf("only %d cases", len(ref.Cases))
	}
	return ref
}

// omniTone is reference_omni600.py's clip: two seconds of 440 and 880 Hz.
func omniTone() []float32 {
	out := make([]float32, 32000)
	for n := range out {
		x := float64(n)
		out[n] = float32(0.3*math.Sin(2*math.Pi*440*x/16000) + 0.1*math.Sin(2*math.Pi*880*x/16000))
	}
	return out
}

func omniMedia(t *testing.T, names []string) []Media {
	var out []Media
	for _, n := range names {
		if n == "tone" {
			out = append(out, Media{Sound: omniTone()})
		} else {
			out = append(out, Media{Picture: picture(t, n)})
		}
	}
	return out
}

// TestOmni600Tiles cuts the pictures as d1-omni-600M's vision.py does, with
// torchvision's bilinear antialiasing, pixel for pixel.
func TestOmni600Tiles(t *testing.T) {
	c := vision.DefaultLFM2
	c.Bilinear = true
	for _, cs := range loadOmniRef(t).Cases {
		var crops []vision.Input
		for _, md := range omniMedia(t, cs.Media) {
			if md.Picture == nil {
				continue
			}
			vm, err := vision.ImageLFM2(md.Picture, c, 0, "")
			if err != nil {
				t.Fatal(err)
			}
			crops = append(crops, vm.Inputs...)
		}
		if len(crops) != len(cs.Crops) {
			t.Fatalf("%s: %d crops, want %d", cs.Name, len(crops), len(cs.Crops))
		}
		for i, in := range crops {
			u8 := make([]byte, len(in.Pixels))
			for k, v := range in.Pixels {
				u8[k] = byte(math.RoundToEven(float64(v)*127.5 + 127.5))
			}
			sum := sha256.Sum256(u8)
			w := cs.Crops[i]
			if in.PatchRows != w.Rows || in.PatchCols != w.Cols || hex.EncodeToString(sum[:]) != w.SHA256 {
				t.Errorf("%s crop %d: %dx%d %x, want %dx%d %s", cs.Name, i, in.PatchRows, in.PatchCols, sum[:4], w.Rows, w.Cols, w.SHA256[:8])
			}
		}
	}
}

// TestOmni600Rows serializes the cases as d1-omni-600M's prompt.py did.
func TestOmni600Rows(t *testing.T) {
	o, err := newOmni(familyTokenizer(t, "omni600"), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, cs := range loadOmniRef(t).Cases {
		req := markerRequest(t, cs.State, cs.Questions)
		media, maxLen := omniText, o.maxLength
		for _, n := range cs.Media {
			if n == "tone" {
				media, maxLen = omniSound, min(o.audioLength, o.maxLength-cs.Prefix)
			} else {
				media, maxLen = omniPictures, min(o.imageLength, o.maxLength-cs.Prefix)
			}
		}
		state := req.State
		if media == omniSound && state == nil {
			state = map[string]any{}
		}
		text, err := stateText(state)
		if err != nil {
			t.Fatal(err)
		}
		for i, nq := range req.Questions {
			ids, markers, err := o.encode(text, nq.Question, maxLen, media)
			if err != nil {
				t.Fatalf("%s/%s: %v", cs.Name, nq.Name, err)
			}
			w := cs.Rows[i]
			if !slices.Equal(ids, w.IDs) || !slices.Equal(markers, w.Markers) {
				t.Errorf("%s/%s:\n got %v %v\nwant %v %v", cs.Name, nq.Name, ids, markers, w.IDs, w.Markers)
			}
		}
	}
}

// TestOmni600Answers answers the cases with the pinned graphs, from
// DCIDE_TEST_OMNI600_DIR, against the reference over the same graphs and
// against PyTorch.
func TestOmni600Answers(t *testing.T) {
	dir, lib := os.Getenv("DCIDE_TEST_OMNI600_DIR"), os.Getenv("DCIDE_TEST_ORT_LIB")
	if dir == "" || lib == "" {
		t.Skip("set DCIDE_TEST_OMNI600_DIR and DCIDE_TEST_ORT_LIB to run d1-omni-600M")
	}
	m, err := Open(context.Background(), Options{Model: "d1-omni-600M", Device: CPU, ModelDir: dir, ORTLib: lib, Offline: true})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	worst := 0.0
	for _, cs := range loadOmniRef(t).Cases {
		req := markerRequest(t, cs.State, cs.Questions)
		req.Media = omniMedia(t, cs.Media)
		resp, err := m.Ask(context.Background(), req)
		if err != nil {
			t.Fatalf("%s: %v", cs.Name, err)
		}
		for i, q := range req.Questions {
			got := markerProbs(t, omniOrder{}, q.Question, resp.Answers[q.Name].(map[string]any))
			w := cs.Rows[i]
			want := w.ONNX.FP16
			if q.Question.Type == "noul" { // the reference's are [yes, no]
				want = []float64{want[1], want[0]}
			}
			if d := worstDiff(got, want); d > 2e-3 {
				t.Errorf("%s/%s: %v, want %v", cs.Name, q.Name, got, want)
			}
			py := w.PyTorch
			if q.Question.Type == "noul" {
				py = []float64{py[1], py[0]}
			}
			worst = math.Max(worst, worstDiff(got, py))
		}
	}
	t.Logf("worst against PyTorch: %.4f", worst)
	if worst > 0.035 {
		t.Errorf("answers are %.4f from PyTorch's", worst)
	}
}

// omniOrder reads d1-omni's answers in its option order, a noul as
// [false, true].
type omniOrder struct{ markerFamily }

func (omniOrder) noulTrue() int { return 1 }
