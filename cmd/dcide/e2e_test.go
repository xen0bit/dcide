package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestDaemonEndToEnd runs the real binary - built with the fake model - the
// way a person would: load, ask, ask a batch, status, unload. It is what
// proves the daemon detaches, locks and shuts down on each platform, which
// no in-process test can.
func TestDaemonEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the binary")
	}
	bin := filepath.Join(t.TempDir(), "dcide")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-tags", "dcide_fakemodel", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building: %v\n%s", err, out)
	}
	rt, err := os.MkdirTemp("", "dc") // short: it holds the socket
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(rt) }()
	env := append(os.Environ(), "DCIDE_RUNTIME_DIR="+rt, "DCIDE_SOCKET=", "DCIDE_DAEMON=", "DCIDE_OFFLINE=1")

	run := func(stdin string, args ...string) (string, string, int) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = env
		cmd.Stdin = strings.NewReader(stdin)
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := cmd.Run()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out.String(), errb.String(), code
	}
	// Whatever happens, leave no daemon behind.
	t.Cleanup(func() { run("", "unload", "--force", "--timeout", "5s") })

	out, errs, code := run("", "load", "--device", "cpu")
	if code != 0 {
		t.Fatalf("load: exit %d\n%s\n%s", code, errs, out)
	}
	var st struct {
		State string `json:"state"`
		PID   int    `json:"pid"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil || st.State != "ready" || st.PID == 0 {
		t.Fatalf("load printed %q (%v)", out, err)
	}
	for _, f := range []string{"dcide.sock", "dcide.pid", "dcide.lock"} {
		if _, err := os.Stat(filepath.Join(rt, f)); err != nil {
			t.Errorf("after load: %v", err)
		}
	}

	// A second load is a no-op; one for another device is refused.
	if _, errs, code := run("", "load", "--device", "cpu"); code != 0 || !strings.Contains(errs, "already loaded") {
		t.Errorf("load again: exit %d, %s", code, errs)
	}
	if _, errs, code := run("", "load", "--device", "gpu"); code != 2 || !strings.Contains(errs, "dcide unload") {
		t.Errorf("load another: exit %d, %s", code, errs)
	}

	// Asks go to the daemon: -v says so.
	for range 3 {
		out, errs, code := run("yes please", "-v", "-a", "Is it yes?")
		if code != 0 || out != "0.9\n" || !strings.Contains(errs, "asking the loaded model") {
			t.Fatalf("ask: exit %d, %q, %s", code, out, errs)
		}
	}
	if _, errs, code := run("x", "--device", "gpu", "Q?"); code != 2 || !strings.Contains(errs, "--no-daemon") {
		t.Errorf("a mismatched ask: exit %d, %s", code, errs)
	}

	// A batch of files, by path.
	dir := t.TempDir()
	var paths []string
	for i, c := range []string{"yes", "no", "yes"} {
		p := filepath.Join(dir, string(rune('a'+i))+".txt")
		if err := os.WriteFile(p, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	out, errs, code = run(strings.Join(paths, "\n")+"\n", "--each", "paths", "-e", "Q?")
	if code != 0 || out != paths[0]+"\n"+paths[2]+"\n" {
		t.Errorf("batch: exit %d, %q, %s", code, out, errs)
	}

	// Sound, through the daemon: a file by path, and piped.
	tone := filepath.Join("..", "..", "internal", "audio", "testdata", "tone.flac")
	if out, errs, code := run("", "-a", "-f", tone, "Is it yes?"); code != 0 || out != "0.9\n" {
		t.Errorf("a sound file: exit %d, %q, %s", code, out, errs)
	}
	m4a, err := os.ReadFile(filepath.Join("..", "..", "internal", "audio", "testdata", "tone.m4a"))
	if err != nil {
		t.Fatal(err)
	}
	if out, errs, code := run(string(m4a), "-a", "Is it yes?"); code != 0 || out != "0.9\n" {
		t.Errorf("a piped sound: exit %d, %q, %s", code, out, errs)
	}

	out, _, code = run("", "status")
	var status struct {
		Daemon *struct {
			State    string `json:"state"`
			Requests int    `json:"requests"`
		} `json:"daemon"`
	}
	if err := json.Unmarshal([]byte(out), &status); err != nil || code != 0 || status.Daemon == nil || status.Daemon.State != "ready" || status.Daemon.Requests < 6 {
		t.Errorf("status: exit %d, %v, %s", code, err, out)
	}

	if _, errs, code := run("", "unload"); code != 0 || !strings.Contains(errs, "unloaded") {
		t.Fatalf("unload: exit %d, %s", code, errs)
	}
	for _, f := range []string{"dcide.sock", "dcide.pid"} {
		if _, err := os.Stat(filepath.Join(rt, f)); !os.IsNotExist(err) {
			t.Errorf("%s after unload: %v", f, err)
		}
	}
	if _, errs, code := run("", "unload"); code != 0 || !strings.Contains(errs, "nothing loaded") {
		t.Errorf("unload again: exit %d, %s", code, errs)
	}
	// The process is gone: the log ends with its goodbye.
	deadline := time.Now().Add(5 * time.Second)
	for {
		log, _ := os.ReadFile(filepath.Join(rt, "dcide.log"))
		if strings.Contains(string(log), "unloaded") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the daemon's log does not end with its unload:\n%s", log)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// With no daemon, the call loads the model itself.
	if out, errs, code := run("yes", "-v", "-a", "Q?"); code != 0 || out != "0.9\n" || strings.Contains(errs, "asking the loaded model") {
		t.Errorf("after unload: exit %d, %q, %s", code, out, errs)
	}
	// And transcribes on its own.
	if out, errs, code := run("", "transcribe", tone); code != 0 || out != "yes, 1.0 seconds of sound\n" {
		t.Errorf("transcribe: exit %d, %q, %s", code, out, errs)
	}
}
