package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/fakemodel"
)

// isolate keeps a test away from any daemon the person running the tests
// has loaded, and from the network.
func isolate(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "dc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	t.Setenv("DCIDE_RUNTIME_DIR", d)
	t.Setenv("DCIDE_SOCKET", "")
	t.Setenv("DCIDE_DAEMON", "")
	t.Setenv("DCIDE_OFFLINE", "1")
	t.Setenv("DCIDE_CONFIG", filepath.Join(d, "config.json"))
	t.Setenv("DCIDE_ASR_MODEL", "")
	return d
}

// syncBuffer is a buffer two goroutines can share.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type fakeRun struct {
	code           int
	stdout, stderr string
	opens          int
}

// runFake runs dcide with a fakemodel opener; noLocal makes a local load an
// error, to prove a daemon answered.
func runFake(t *testing.T, stdin io.Reader, fake *fakemodel.Model, noLocal bool, args ...string) fakeRun {
	t.Helper()
	var out, errb syncBuffer
	var mu sync.Mutex
	opens := 0
	env := Env{
		Stdin: stdin, Stdout: &out, Stderr: &errb, Version: "test",
		Open: func(context.Context, d1.Options) (Model, error) {
			mu.Lock()
			opens++
			mu.Unlock()
			if noLocal {
				return nil, errors.New("this test loads no model of its own")
			}
			return fake, nil
		},
	}
	code := Main(args, env)
	return fakeRun{code, out.String(), errb.String(), opens}
}

// serveFake runs a daemon on a fake model at the isolated runtime folder.
func serveFake(t *testing.T, fake *fakemodel.Model, device string) daemon.Paths {
	t.Helper()
	paths, err := daemon.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	listening := make(chan struct{})
	go func() {
		done <- daemon.Serve(ctx, daemon.Config{
			Paths: paths, Options: d1.Options{Device: device}, Version: "test",
			Open:      func(context.Context, d1.Options) (engine.Model, error) { return fake, nil },
			Listening: func() { close(listening) },
		})
	}()
	select {
	case <-listening:
	case err := <-done:
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); <-done })
	return paths
}

func TestAskUsesTheLoadedModel(t *testing.T) {
	isolate(t)
	fake := &fakemodel.Model{}
	serveFake(t, fake, "cpu")
	r := runFake(t, strings.NewReader("yes indeed"), nil, true, "--raw", "Is it yes?")
	if r.code != ExitOK || !strings.Contains(r.stdout, `"noul":0.9`) || r.opens != 0 {
		t.Fatalf("exit %d, opens %d, stdout %s, stderr %s", r.code, r.opens, r.stdout, r.stderr)
	}
	if fake.Stats().Asks != 1 {
		t.Errorf("the daemon was asked %d times", fake.Stats().Asks)
	}
	// --no-daemon loads a model of its own instead.
	own := &fakemodel.Model{}
	r = runFake(t, strings.NewReader("yes"), own, false, "--no-daemon", "-a", "Q?")
	if r.code != ExitOK || r.opens != 1 || own.Stats().Asks != 1 || fake.Stats().Asks != 1 {
		t.Errorf("--no-daemon: exit %d, opens %d, %s", r.code, r.opens, r.stderr)
	}
	// So does DCIDE_DAEMON=never.
	t.Setenv("DCIDE_DAEMON", "never")
	if r := runFake(t, strings.NewReader("yes"), own, false, "-a", "Q?"); r.opens != 1 {
		t.Errorf("DCIDE_DAEMON=never: opens %d", r.opens)
	}
}

func TestWithoutADaemonTheModelIsLoadedForTheCall(t *testing.T) {
	isolate(t)
	fake := &fakemodel.Model{}
	r := runFake(t, strings.NewReader("yes"), fake, false, "-a", "Q?")
	if r.code != ExitOK || r.opens != 1 || r.stdout != "0.9\n" || !fake.Stats().Closed {
		t.Errorf("exit %d, opens %d, stdout %q, closed %v", r.code, r.opens, r.stdout, fake.Stats().Closed)
	}
}

func TestMismatchedDaemonIsRefused(t *testing.T) {
	isolate(t)
	serveFake(t, &fakemodel.Model{}, "cpu")
	for _, args := range [][]string{{"--device", "gpu"}, {"--model-dir", "/elsewhere"}, {"--ort-lib", "/x/libonnxruntime.so"}} {
		r := runFake(t, strings.NewReader("x"), nil, true, append(args, "Q?")...)
		if r.code != ExitError || !strings.Contains(r.stderr, "dcide unload") || !strings.Contains(r.stderr, "--no-daemon") {
			t.Errorf("%v: exit %d, %s", args, r.code, r.stderr)
		}
	}
	// What the daemon matches, or what is only set at load, is fine.
	for _, args := range [][]string{{"--device", "cpu"}, {"--threads", "3"}} {
		if r := runFake(t, strings.NewReader("x"), nil, true, append(args, "Q?")...); r.code != ExitOK {
			t.Errorf("%v: exit %d, %s", args, r.code, r.stderr)
		}
	}
}

func TestCompatible(t *testing.T) {
	fs, _ := newServeFlags("x")
	if err := compatible(&daemon.Status{Protocol: 99, Version: "v9"}, d1.Options{}, fs); err == nil || !strings.Contains(err.Error(), "dcide unload && dcide load") {
		t.Errorf("another protocol: %v", err)
	}
	if err := compatible(&daemon.Status{Protocol: daemon.ProtocolVersion, State: daemon.StateError, Error: "boom"}, d1.Options{}, fs); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("a failed daemon: %v", err)
	}
	if normDevice("") != "auto" || normDevice("CUDA") != "cuda" {
		t.Error("normDevice")
	}
	// A daemon loaded with auto serves the GPU device it landed on, and no
	// other.
	_ = fs.Set("device", "cuda")
	onCUDA := &daemon.Status{Protocol: daemon.ProtocolVersion, State: daemon.StateReady, Options: daemon.ModelOptions{Device: "auto"}, Info: &d1.Info{Device: "gpu"}}
	if err := compatible(onCUDA, d1.Options{Device: "cuda"}, fs); err != nil {
		t.Errorf("cuda on a daemon running on CUDA: %v", err)
	}
	if err := compatible(onCUDA, d1.Options{Device: "webgpu"}, fs); err == nil {
		t.Error("webgpu on a daemon running on CUDA: no error")
	}
	onWebGPU := &daemon.Status{Protocol: daemon.ProtocolVersion, State: daemon.StateReady, Options: daemon.ModelOptions{Device: "auto"}, Info: &d1.Info{Device: "webgpu"}}
	if err := compatible(onWebGPU, d1.Options{Device: "gpu"}, fs); err != nil {
		t.Errorf("gpu on a daemon running on WebGPU: %v", err)
	}
}

func TestFilesGoToTheDaemonByAbsolutePath(t *testing.T) {
	isolate(t)
	serveFake(t, &fakemodel.Model{}, "")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("yes"), 0o600); err != nil {
		t.Fatal(err)
	}
	wd, _ := os.Getwd()
	t.Chdir(dir)
	defer t.Chdir(wd)
	if r := runFake(t, strings.NewReader(""), nil, true, "-f", "note.txt", "-a", "Q?"); r.code != ExitOK || r.stdout != "0.9\n" {
		t.Errorf("a relative path: exit %d, %q %s", r.code, r.stdout, r.stderr)
	}
	r := runFake(t, strings.NewReader(""), nil, true, "-f", "missing.png", "Q?")
	if r.code != ExitError || !strings.Contains(r.stderr, "missing.png") {
		t.Errorf("a missing file: exit %d, %s", r.code, r.stderr)
	}
}

func TestPipedVideoIsSpooledAndRemoved(t *testing.T) {
	isolate(t)
	serveFake(t, &fakemodel.Model{}, "")
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	video, err := os.ReadFile(filepath.Join("..", "d1", "video", "testdata", "h264.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	r := runFake(t, bytes.NewReader(video), nil, true, "-a", "Q?")
	if r.code != ExitOK || r.stdout != "0.9\n" {
		t.Fatalf("exit %d, %q, %s", r.code, r.stdout, r.stderr)
	}
	left, _ := filepath.Glob(filepath.Join(tmp, "dcide-*"))
	if len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestSchemaRoundTripsThroughTheDaemon(t *testing.T) {
	isolate(t)
	fake := &fakemodel.Model{}
	serveFake(t, fake, "")
	args := []string{"--raw", "spam=Is it spam?", "--if-yes", "ads",
		"-c", "dept=Which?", "-o", "billing=Charges", "-o", "shipping", "--multiple",
		"--score", "u=Urgency?", "--levels", "low,high",
		"-n", "age=Age?", "--range", "0,100", "--step", "5",
		"--boxes", "cups=Cups", "--max", "3",
		"-s", `{"zz": {"type": "date", "instructions": "When?"}}`}
	remote := runFake(t, strings.NewReader("x"), nil, true, args...)
	local := runFake(t, strings.NewReader("x"), &fakemodel.Model{}, false, append([]string{"--no-daemon"}, args...)...)
	if remote.code != ExitOK || local.code != ExitOK {
		t.Fatalf("exits %d (%s) and %d (%s)", remote.code, remote.stderr, local.code, local.stderr)
	}
	if remote.stdout != local.stdout {
		t.Errorf("the daemon and a local model answer differently:\n%s\n%s", remote.stdout, local.stdout)
	}
	if !strings.HasPrefix(remote.stdout, `{"spam":`) || !strings.Contains(remote.stdout, `"zz":`) {
		t.Errorf("order: %s", remote.stdout)
	}
}

// --- batches ---

func writeFiles(t *testing.T, contents ...string) []string {
	t.Helper()
	dir := t.TempDir()
	var out []string
	for i, c := range contents {
		p := filepath.Join(dir, "f"+strconv.Itoa(i)+".txt")
		if err := os.WriteFile(p, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func TestBatchPathsExitCode(t *testing.T) {
	isolate(t)
	files := writeFiles(t, "yes", "no", "yes")
	list := strings.Join(files, "\n") + "\n"
	r := runFake(t, strings.NewReader(list), &fakemodel.Model{}, false, "--each", "paths", "-e", "Q?")
	if r.code != ExitOK || r.stdout != files[0]+"\n"+files[2]+"\n" || r.opens != 1 {
		t.Errorf("exit %d, opens %d, stdout %q, %s", r.code, r.opens, r.stdout, r.stderr)
	}
	r = runFake(t, strings.NewReader(list), &fakemodel.Model{}, false, "--each", "paths", "-e", "--invert-match", "Q?")
	if r.code != ExitOK || r.stdout != files[1]+"\n" {
		t.Errorf("--invert-match: exit %d, %q", r.code, r.stdout)
	}
	r = runFake(t, strings.NewReader(files[1]+"\n"), &fakemodel.Model{}, false, "--each", "paths", "-e", "Q?")
	if r.code != ExitNo || r.stdout != "" {
		t.Errorf("no match: exit %d, %q", r.code, r.stdout)
	}
	// NUL-separated, with a name a newline would have split.
	odd := writeFiles(t, "yes")[0]
	weird := filepath.Join(filepath.Dir(odd), "a\nb.txt")
	if err := os.Rename(odd, weird); err == nil {
		r = runFake(t, strings.NewReader(weird+"\x00"), &fakemodel.Model{}, false, "--each", "paths", "-0", "-a", "Q?")
		if r.code != ExitOK || r.stdout != tsvEscape(weird)+"\t0.9\n" {
			t.Errorf("-0: exit %d, %q, %s", r.code, r.stdout, r.stderr)
		}
	}
}

func TestBatchLinesAndJSONL(t *testing.T) {
	isolate(t)
	r := runFake(t, strings.NewReader("yes\tthis\n\nno\r\n"), &fakemodel.Model{}, false, "--each", "lines", "-a", "Q?")
	if r.code != ExitOK || r.stdout != "yes\\tthis\t0.9\nno\t0.1\n" {
		t.Errorf("lines -a: exit %d, %q", r.code, r.stdout)
	}
	r = runFake(t, strings.NewReader("{\"a\": \"yes\"}\nnot json\n[\"no\"]\n"), &fakemodel.Model{}, false, "--each", "jsonl", "Q?")
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if r.code != ExitError || len(lines) != 3 {
		t.Fatalf("jsonl: exit %d, %q", r.code, r.stdout)
	}
	var recs []batchRecord
	for _, l := range lines {
		var rec batchRecord
		if err := json.Unmarshal([]byte(l), &rec); err != nil {
			t.Fatal(err)
		}
		recs = append(recs, rec)
	}
	if recs[0].Line != 1 || recs[0].Error != "" || recs[0].InputTokens == nil || recs[1].Line != 2 || recs[1].Error == "" || recs[2].Line != 3 {
		t.Errorf("records %+v", recs)
	}
	if strings.Count(r.stderr, "line 2:") != 1 {
		t.Errorf("the error names its line once: %q", r.stderr)
	}
}

func TestBatchFilesAndSharedInputs(t *testing.T) {
	isolate(t)
	files := writeFiles(t, "yes", "no")
	r := runFake(t, strings.NewReader(""), &fakemodel.Model{}, false, "--each", "files", "-f", files[0], "-f", files[1], "--raw", "Q?")
	if r.code != ExitOK || strings.Count(r.stdout, "\n") != 2 || strings.Contains(r.stdout, "input_tokens") {
		t.Errorf("files --raw: exit %d, %q", r.code, r.stdout)
	}
	// A picture given beside --each lines goes with every line.
	png := filepath.Join("..", "d1", "testdata", "tiny.png")
	r = runFake(t, strings.NewReader("no\nno\n"), &fakemodel.Model{}, false, "--each", "lines", "-f", png, "-a", "Q?")
	if r.code != ExitOK || r.stdout != "no\t0.9\nno\t0.9\n" {
		t.Errorf("shared picture: exit %d, %q, %s", r.code, r.stdout, r.stderr)
	}
}

func TestBatchKeepsOrder(t *testing.T) {
	isolate(t)
	fake := &fakemodel.Model{DelayOf: func(any) time.Duration { return time.Duration(rand.IntN(20)) * time.Millisecond }}
	var in strings.Builder
	var want strings.Builder
	for i := range 40 {
		in.WriteString("item " + strconv.Itoa(i) + "\n")
		want.WriteString("item " + strconv.Itoa(i) + "\t0.1\n")
	}
	r := runFake(t, strings.NewReader(in.String()), fake, false, "--each", "lines", "-j", "6", "-a", "Q?")
	if r.code != ExitOK || r.stdout != want.String() {
		t.Errorf("exit %d, out of order:\n%s", r.code, r.stdout)
	}
	if got := fake.Stats().MaxInFlight; got < 2 || got > 6 {
		t.Errorf("%d in flight at most, want 2..6", got)
	}
	r = runFake(t, strings.NewReader(in.String()), fake, false, "--each", "lines", "-j", "6", "--unordered", "-a", "Q?")
	if r.code != ExitOK || strings.Count(r.stdout, "\n") != 40 {
		t.Errorf("--unordered: exit %d, %d lines", r.code, strings.Count(r.stdout, "\n"))
	}
}

func TestBatchFailFast(t *testing.T) {
	isolate(t)
	fake := &fakemodel.Model{Delay: 5 * time.Millisecond, Fail: func(s any) error {
		if s == "bad" {
			return errors.New("boom")
		}
		return nil
	}}
	in := "ok\nbad\n" + strings.Repeat("ok\n", 200)
	r := runFake(t, strings.NewReader(in), fake, false, "--each", "lines", "-j", "1", "--fail-fast", "-a", "Q?")
	if r.code != ExitError || !strings.Contains(r.stderr, "boom") || strings.Contains(r.stderr, "canceled") {
		t.Errorf("exit %d, stderr %q", r.code, r.stderr)
	}
	if n := strings.Count(r.stdout, "\n"); n > 5 {
		t.Errorf("%d items answered after the failure", n)
	}
	// Without it, a failure does not stop the rest.
	r = runFake(t, strings.NewReader("ok\nbad\nok\n"), fake, false, "--each", "lines", "-a", "Q?")
	if r.code != ExitError || strings.Count(r.stdout, "\n") != 2 {
		t.Errorf("no --fail-fast: exit %d, %q", r.code, r.stdout)
	}
}

func TestBatchThroughTheDaemon(t *testing.T) {
	isolate(t)
	fake := &fakemodel.Model{}
	serveFake(t, fake, "")
	files := writeFiles(t, "yes", "no", "yes")
	r := runFake(t, strings.NewReader(strings.Join(files, "\n")), nil, true, "--each", "paths", "-e", "Q?")
	if r.code != ExitOK || r.stdout != files[0]+"\n"+files[2]+"\n" || fake.Stats().Asks != 3 {
		t.Errorf("exit %d, %q, %s", r.code, r.stdout, r.stderr)
	}
}

// Items are answered as their lines arrive, not once stdin ends:
// `tail -f log | dcide --each lines` has to work.
func TestBatchStreams(t *testing.T) {
	isolate(t)
	pr, pw := io.Pipe()
	var out, errb syncBuffer
	env := Env{Stdin: pr, Stdout: &out, Stderr: &errb, Version: "test",
		Open: func(context.Context, d1.Options) (Model, error) { return &fakemodel.Model{}, nil }}
	done := make(chan int, 1)
	go func() { done <- Main([]string{"--each", "lines", "-j", "1", "-e", "Error?"}, env) }()
	if _, err := io.WriteString(pw, "yes first\n"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for out.String() != "yes first\n" {
		if time.Now().After(deadline) {
			t.Fatalf("the first line was not answered before stdin ended: %q %q", out.String(), errb.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, _ = io.WriteString(pw, "no\nyes second\n")
	_ = pw.Close()
	if code := <-done; code != ExitOK || out.String() != "yes first\nyes second\n" {
		t.Errorf("exit %d, %q", code, out.String())
	}
}

func TestBatchUsageErrors(t *testing.T) {
	isolate(t)
	cases := map[string][]string{
		"unknown mode":         {"--each", "rows", "Q?"},
		"files without -f":     {"--each", "files", "Q?"},
		"stdin twice":          {"--each", "lines", "-f", "-", "Q?"},
		"schema on stdin":      {"--each", "lines", "-s", "-"},
		"invert without -e":    {"--each", "lines", "--invert-match", "Q?"},
		"no jobs":              {"--each", "lines", "-j", "0", "Q?"},
		"exit code, two nouls": {"--each", "lines", "-e", "A?", "B?"},
	}
	for name, args := range cases {
		if r := runFake(t, strings.NewReader(`{"a": {"type": "noul", "instructions": "A?"}}`), &fakemodel.Model{}, false, args...); r.code != ExitError {
			t.Errorf("%s: exit %d", name, r.code)
		}
	}
	if r := runFake(t, strings.NewReader("\n\n"), &fakemodel.Model{}, false, "--each", "lines", "-e", "Q?"); r.code != ExitNo || !strings.Contains(r.stderr, "no items") {
		t.Errorf("an empty list: exit %d, %q", r.code, r.stderr)
	}
}

func TestStatusReportsTheDaemon(t *testing.T) {
	isolate(t)
	serveFake(t, &fakemodel.Model{}, "cpu")
	r := runFake(t, strings.NewReader(""), nil, true, "status")
	var got map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil {
		t.Fatalf("%v: %s %s", err, r.stdout, r.stderr)
	}
	d, _ := got["daemon"].(map[string]any)
	if d == nil || d["state"] != "ready" || r.opens != 0 {
		t.Errorf("daemon %v, opens %d", got["daemon"], r.opens)
	}
}

func TestUnloadWithNothingLoaded(t *testing.T) {
	isolate(t)
	if r := runFake(t, strings.NewReader(""), nil, true, "unload"); r.code != ExitOK || !strings.Contains(r.stderr, "nothing loaded") {
		t.Errorf("exit %d, %q", r.code, r.stderr)
	}
}

func TestUnloadStopsTheDaemon(t *testing.T) {
	isolate(t)
	fake := &fakemodel.Model{}
	paths := serveFake(t, fake, "")
	if r := runFake(t, strings.NewReader(""), nil, true, "unload"); r.code != ExitOK || !strings.Contains(r.stderr, "unloaded") {
		t.Fatalf("exit %d, %q", r.code, r.stderr)
	}
	if !fake.Stats().Closed {
		t.Error("the model was not closed")
	}
	if _, err := os.Stat(paths.Socket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("socket: %v", err)
	}
}

// TestHeldModel: a load says which model it is loading, not d1-2B always.
func TestHeldModel(t *testing.T) {
	t.Setenv("DCIDE_MODEL", "")
	for want, st := range map[string]*daemon.Status{
		"clef-flash":             {Options: daemon.ModelOptions{Model: "clef-flash"}},
		"kev-4b":                 {Options: daemon.ModelOptions{Model: "clef-flash"}, Info: &d1.Info{Model: "kev-4b"}},
		assets.DefaultDecision(): {},
	} {
		if got := heldModel(st); got != want {
			t.Errorf("%+v: %q, not %q", st.Options, got, want)
		}
	}
}
