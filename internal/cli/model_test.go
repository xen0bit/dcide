package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/daemon"
)

// TestRealModel runs dcide end to end on the real d1-2B. It needs
// DCIDE_TEST_D1_DIR (a folder with onnx/, tokenizer.json, calibration.json,
// config.json) and DCIDE_TEST_ORT_LIB (an onnxruntime library); CI has
// neither and skips it.
func TestRealModel(t *testing.T) {
	dir, lib := os.Getenv("DCIDE_TEST_D1_DIR"), os.Getenv("DCIDE_TEST_ORT_LIB")
	if dir == "" || lib == "" {
		t.Skip("set DCIDE_TEST_D1_DIR and DCIDE_TEST_ORT_LIB to run the model")
	}
	ask := func(stdin string, args ...string) map[string]any {
		t.Helper()
		var out, errb bytes.Buffer
		env := Env{Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errb, Open: OpenD1, Version: "test"}
		args = append([]string{"--offline", "--device", "cpu", "--model-dir", dir, "--ort-lib", lib, "--raw"}, args...)
		if code := Main(args, env); code != ExitOK {
			t.Fatalf("%v: exit %d: %s", args, code, errb.String())
		}
		var got map[string]any
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("%v: %s", err, out.String())
		}
		return got
	}

	got := ask("I was charged twice for my order, please refund me", "refund=Is this a refund request?", "-c", "dept=Which team?", "-o", "billing", "-o", "shipping")
	if p := got["refund"].(map[string]any)["noul"].(float64); p < 0.5 {
		t.Errorf("refund: P(yes) = %.3f", p)
	}
	if c := got["dept"].(map[string]any)["choice"]; c != "billing" {
		t.Errorf("dept: %v", c)
	}

	got = ask("", "-f", filepath.Join("..", "d1", "testdata", "shapes.png"), "-c", "shape=Which shape is shown?", "--options", "circle,square,triangle")
	if c := got["shape"].(map[string]any)["choice"]; c != "square" {
		t.Errorf("shape: %v", c)
	}
}

// TestRealModelDaemon loads the real model into a daemon, asks a batch of
// pictures through it, and checks the answers are the ones a model of the
// call's own gives: same model, same device, so bit for bit.
func TestRealModelDaemon(t *testing.T) {
	dir, lib := os.Getenv("DCIDE_TEST_D1_DIR"), os.Getenv("DCIDE_TEST_ORT_LIB")
	if dir == "" || lib == "" {
		t.Skip("set DCIDE_TEST_D1_DIR and DCIDE_TEST_ORT_LIB to run the model")
	}
	isolate(t)
	opts := []string{"--offline", "--device", "cpu", "--model-dir", dir, "--ort-lib", lib}
	paths, err := daemon.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- daemon.Serve(ctx, daemon.Config{Paths: paths, Open: OpenD1, Version: "test",
			Options: d1.Options{Device: "cpu", ModelDir: dir, ORTLib: lib, Offline: true}})
	}()
	defer func() { cancel(); <-done }()

	pngs, _ := filepath.Glob(filepath.Join("..", "d1", "testdata", "*.png"))
	list := strings.Join(pngs, "\n")
	batch := func(extra ...string) string {
		t.Helper()
		var out, errb bytes.Buffer
		env := Env{Stdin: strings.NewReader(list), Stdout: &out, Stderr: &errb, Open: OpenD1, Version: "test"}
		args := append(append(append([]string{}, opts...), extra...), "--each", "paths", "-a", "Is there a circle?", "-c", "Which shape?", "--options", "circle,square,triangle")
		if code := Main(args, env); code != ExitOK {
			t.Fatalf("%v: exit %d: %s", extra, code, errb.String())
		}
		return out.String()
	}
	// The daemon may still be loading; the first ask waits for it.
	remote := batch()
	local := batch("--no-daemon")
	if remote != local {
		t.Errorf("the daemon and a model of the call's own disagree:\n%s\n%s", remote, local)
	}
	if !strings.Contains(remote, "circle.png\t") || strings.Count(remote, "\n") != len(pngs) {
		t.Errorf("batch output:\n%s", remote)
	}
}
