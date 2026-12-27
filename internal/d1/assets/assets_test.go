package assets

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLockPinsEverything(t *testing.T) {
	l, err := Locked()
	if err != nil {
		t.Fatal(err)
	}
	if l.Decision.Default != "d1-2B" {
		t.Fatalf("default decision model %q", l.Decision.Default)
	}
	for name, v := range l.Decision.Variants {
		if v.Repo == "" || len(v.Revision) != 40 || v.Graphs.Decoder == "" || v.Family == "" || v.Label == "" {
			t.Errorf("%s: %+v", name, v)
		}
		for _, f := range append(append([]string{}, v.CPU...), v.GPU...) {
			p, ok := v.Files[f]
			if !ok || len(p.SHA256) != 64 || p.Size <= 0 {
				t.Errorf("%s: %s is not pinned: %+v", name, f, p)
			}
		}
		for _, g := range []string{v.Graphs.Decoder, v.Graphs.Vision, v.Graphs.Audio} {
			if g != "" && !slices.Contains(v.CPU, g) {
				t.Errorf("%s: graph %s is not among the CPU files", name, g)
			}
		}
		if v.Graphs.DecoderGPU != "" && !slices.Contains(v.GPU, v.Graphs.DecoderGPU) {
			t.Errorf("%s: GPU decoder %s is not among the GPU files", name, v.Graphs.DecoderGPU)
		}
		if (v.Graphs.Vision != "") != v.Reads(Image) || (v.Graphs.Audio != "") != v.Reads(Audio) {
			t.Errorf("%s: modalities %v do not match graphs %+v", name, v.Modalities, v.Graphs)
		}
	}
	if v := l.Decision.Variants["d1-2B"]; v.Repo != "LiquidAI/d1-2B-ONNX" {
		t.Fatalf("d1-2B is %s", v.Repo)
	}
	for _, plat := range []string{"linux/amd64", "linux/arm64", "darwin/arm64", "windows/amd64", "windows/arm64"} {
		w, ok := l.ONNXRuntime.CPU[plat]
		if !ok || len(w.SHA256) != 64 || len(w.Libs) != 1 || !strings.HasPrefix(w.URL, "https://files.pythonhosted.org/") {
			t.Errorf("no ONNX Runtime pinned for %s: %+v", plat, w)
		}
	}
	for plat := range l.ONNXRuntime.CUDA {
		if len(l.CUDA[plat]) == 0 {
			t.Errorf("a CUDA ONNX Runtime for %s but no CUDA libraries", plat)
		}
	}
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// TestFetchResumesAndVerifies serves a file that fails halfway the first
// time: the second request must ask for the rest, and the result must pass
// the checksum.
func TestFetchResumesAndVerifies(t *testing.T) {
	body := bytes.Repeat([]byte("d1-weights "), 10000)
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if rng := r.Header.Get("Range"); rng != "" {
			var start int
			_, _ = fmt.Sscanf(rng, "bytes=%d-", &start)
			w.Header().Set("Content-Range", "bytes")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(body[start:])
			return
		}
		if calls == 1 {
			w.Header().Set("Content-Length", "110000")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body[:50000])
			return // the client sees an unexpected EOF
		}
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	dir := t.TempDir()
	dst := filepath.Join(dir, "w.bin")
	o := &Options{CacheDir: dir}
	if err := fetch(context.Background(), o, srv.URL, dst, sum(body), int64(len(body)), nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dst)
	if !bytes.Equal(got, body) {
		t.Fatal("downloaded bytes differ")
	}
	if ok, _ := verified(dst, sum(body), int64(len(body))); !ok {
		t.Fatal("not verified after the download")
	}
	if calls < 2 {
		t.Errorf("%d requests; the interrupted download was not resumed", calls)
	}
}

func TestFetchRejectsWrongChecksum(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("tampered")) }))
	defer srv.Close()
	dir := t.TempDir()
	dst := filepath.Join(dir, "w.bin")
	err := fetch(context.Background(), &Options{CacheDir: dir}, srv.URL, dst, sum([]byte("original")), 8, nil)
	if err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("got %v, want a checksum error", err)
	}
	if _, err := os.Stat(dst); err == nil {
		t.Fatal("a file that failed its checksum was kept")
	}
}

func TestOfflineRefuses(t *testing.T) {
	dir := t.TempDir()
	err := fetch(context.Background(), &Options{CacheDir: dir, Offline: true}, "http://unused", filepath.Join(dir, "x"), "", 0, nil)
	if !errors.Is(err, ErrOffline) {
		t.Fatalf("got %v, want ErrOffline", err)
	}
}

// TestUnzipKeepsOnlyWhatIsAsked mirrors taking ONNX Runtime out of its
// wheel: the library and its providers, flat, the WebGPU plugin's Direct3D
// runtime in its own folder, nothing else.
func TestUnzipKeepsOnlyWhatIsAsked(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range []string{"onnxruntime/capi/libonnxruntime.so.1.32.0", "onnxruntime/capi/libonnxruntime_providers_shared.so", "onnxruntime/capi/D3D12/D3D12Core.dll", "onnxruntime/__init__.py"} {
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte(name))
	}
	_ = zw.Close()
	dir := t.TempDir()
	archive := filepath.Join(dir, "x.whl")
	_ = os.WriteFile(archive, buf.Bytes(), 0o644)
	out := filepath.Join(dir, "out")
	keep := func(name string) bool {
		return name == "onnxruntime/capi/libonnxruntime.so.1.32.0" || companions.MatchString(filepath.Base(name)) || strings.Contains(name, "/D3D12/")
	}
	if err := unzip(archive, out, keep); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(out)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "D3D12,libonnxruntime.so.1.32.0,libonnxruntime_providers_shared.so" {
		t.Fatalf("unpacked %v", names)
	}
	if _, err := os.Stat(filepath.Join(out, "D3D12", "D3D12Core.dll")); err != nil {
		t.Error(err)
	}
}

func TestModelNotFetchedIsAnError(t *testing.T) {
	_, err := ResolveModel(context.Background(), ModelOptions{Options: Options{CacheDir: t.TempDir()}})
	if !errors.Is(err, ErrNotFetched) {
		t.Fatalf("got %v, want ErrNotFetched", err)
	}
}

func TestDecisionVariants(t *testing.T) {
	names := DecisionVariants()
	if len(names) < 2 || names[0] != "d1-2B" {
		t.Fatalf("variants %v", names)
	}
	if name, _, err := DecisionVariantOf(""); err != nil || name != "d1-2B" {
		t.Fatalf("default: %q %v", name, err)
	}
	if name, _, err := DecisionVariantOf("D1-OMNI-2b"); err != nil || name != "d1-omni-2B" {
		t.Fatalf("case-insensitive: %q %v", name, err)
	}
	if _, _, err := DecisionVariantOf("gpt"); err == nil || !strings.Contains(err.Error(), "d1-2B") {
		t.Fatalf("unknown: %v", err)
	}
	if IsDecisionVariant("cohere-transcribe-2") || !IsDecisionVariant("d1-2B") {
		t.Fatal("IsDecisionVariant")
	}
	for _, d := range DecisionVariants() {
		for _, a := range ASRVariants() {
			if strings.EqualFold(d, a) {
				t.Fatalf("%s is both a decision and a speech model", d)
			}
		}
	}
}

// TestWantedKeepsSharedWeights: a GPU graph that reads the CPU graph's
// weights (clef-2's) lists them, and gets them without the CPU graph itself.
func TestWantedKeepsSharedWeights(t *testing.T) {
	v := DecisionVariant{
		Graphs: Graphs{Decoder: "m.onnx", DecoderGPU: "g.onnx"},
		CPU:    []string{"m.onnx", "m.onnx_data", "m.onnx_data_1", "tokenizer.json"},
		GPU:    []string{"g.onnx", "g.onnx_data", "m.onnx_data", "m.onnx_data_1"},
	}
	want := []string{"tokenizer.json", "g.onnx", "g.onnx_data", "m.onnx_data", "m.onnx_data_1"}
	if got := wanted(v, true); !slices.Equal(got, want) {
		t.Fatalf("wanted %v, want %v", got, want)
	}
}

func TestWantedSwapsTheDecoderOnCUDA(t *testing.T) {
	_, v, _ := DecisionVariantOf("d1-omni-2B")
	got := wanted(v, true)
	if slices.Contains(got, "onnx/decoder_q4.onnx") || slices.Contains(got, "onnx/decoder_q4.onnx_data") ||
		!slices.Contains(got, "onnx/decoder_q4f16.onnx") || !slices.Contains(got, "onnx/audio_encoder.onnx_data") {
		t.Fatalf("wanted %v", got)
	}
}
