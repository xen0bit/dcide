package accel

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/ort"
)

// TestWebGPUPlugin loads the WebGPU plugin into DCIDE_TEST_ORT_LIB (a CPU
// onnxruntime library) and opens d1-2B's vision encoder on it, given
// DCIDE_TEST_DEVICE=webgpu, a GPU, the plugin in the cache (`dcide fetch
// --gpu --gpu-backend webgpu`) and DCIDE_TEST_D1_DIR.
func TestWebGPUPlugin(t *testing.T) {
	lib, dir := os.Getenv("DCIDE_TEST_ORT_LIB"), os.Getenv("DCIDE_TEST_D1_DIR")
	if lib == "" || dir == "" || os.Getenv("DCIDE_TEST_DEVICE") != "webgpu" {
		t.Skip("set DCIDE_TEST_ORT_LIB, DCIDE_TEST_D1_DIR and DCIDE_TEST_DEVICE=webgpu")
	}
	ao := assets.Options{Offline: true}
	rt, l, err := LoadWebGPU(context.Background(), ao, lib, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if rt.Plugin == "" || Of(l) != ort.WebGPU || ort.Loaded() != l {
		t.Errorf("runtime %+v offers %s", rt, Of(l))
	}
	if _, again, err := LoadWebGPU(context.Background(), ao, lib, false, false); err != nil || again != l {
		t.Errorf("a second load: %v, the same library %v", err, again == l)
	}
	s, err := l.NewSession(ort.ModelSource{Path: filepath.Join(dir, "onnx", "vision_encoder_q8.onnx")}, ort.SessionOptions{Provider: ort.WebGPU})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	// What loads the same file for the CPU is not on the GPU.
	cpu, err := ort.Load(lib)
	if err != nil {
		t.Fatal(err)
	}
	if Of(cpu) != ort.CPU {
		t.Errorf("the CPU library offers %s", Of(cpu))
	}
	// A plugin that cannot load is an error, and does not stop the next.
	if _, err := ort.LoadPlugin(lib, filepath.Join(t.TempDir(), "none.so"), WebGPUProvider); err == nil {
		t.Error("loaded a plugin that does not exist")
	}
}
