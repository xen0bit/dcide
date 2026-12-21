package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/fakemodel"
	"github.com/xen0bit/dcide/internal/progress"
)

// shortDir is a temporary folder with a path short enough for a unix
// socket on every platform (t.TempDir's can pass macOS's 104 bytes).
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "dc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

type running struct {
	c     *Client
	fake  *fakemodel.Model
	paths Paths
	done  chan error
	stop  context.CancelFunc
}

// start runs a daemon on a fake model until the test ends.
func start(t *testing.T, edit func(*Config, *fakemodel.Model)) *running {
	t.Helper()
	paths, err := Resolve(filepath.Join(shortDir(t), "d.sock"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakemodel.Model{}
	cfg := Config{
		Paths: paths, Options: d1.Options{Device: "cpu"}, Version: "test",
		Open: func(context.Context, d1.Options) (engine.Model, error) { return fake, nil },
	}
	if edit != nil {
		edit(&cfg, fake)
	}
	listening := make(chan struct{})
	cfg.Listening = func() { close(listening) }
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{c: NewClient(paths), fake: fake, paths: paths, done: make(chan error, 1), stop: cancel}
	go func() { r.done <- Serve(ctx, cfg) }()
	select {
	case <-listening:
	case err := <-r.done:
		t.Fatalf("Serve: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.done:
		case <-time.After(10 * time.Second):
			t.Error("the daemon did not stop")
		}
		r.c.Close()
	})
	return r
}

func (r *running) waitReady(t *testing.T) *Status {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st, err := r.c.Status(context.Background())
		if err == nil && st.State != StateLoading {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the model never loaded")
	return nil
}

const twoQuestions = `{"zeta": {"type": "noul", "instructions": "Z?"}, "alpha": {"type": "choice", "instructions": "A?", "criteria": {"x": null, "y": null}}}`

func TestAskRoundTrip(t *testing.T) {
	r := start(t, nil)
	st := r.waitReady(t)
	if st.State != StateReady || st.Protocol != ProtocolVersion || st.Options.Device != "cpu" || st.Info == nil || st.PID != os.Getpid() {
		t.Fatalf("status %+v", st)
	}
	file := filepath.Join(t.TempDir(), "in.txt")
	if err := os.WriteFile(file, []byte("yes please"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, in := range []Input{{Name: "inline", Data: []byte("yes please")}, {Name: "file", Path: file}} {
		resp, err := r.c.Ask(context.Background(), AskRequest{Questions: json.RawMessage(twoQuestions), Inputs: []Input{in}})
		if err != nil {
			t.Fatalf("%s: %v", in.Name, err)
		}
		if !strings.HasPrefix(string(resp.Answers), `{"zeta":{`) || !strings.Contains(string(resp.Answers), `"noul":0.9`) {
			t.Errorf("%s: answers %s", in.Name, resp.Answers)
		}
		if resp.Device != "fake" {
			t.Errorf("device %q", resp.Device)
		}
	}
	st, _ = r.c.Status(context.Background())
	if st.Requests != 2 || st.InFlight != 0 {
		t.Errorf("requests %d, in flight %d", st.Requests, st.InFlight)
	}
}

func TestAskErrors(t *testing.T) {
	r := start(t, nil)
	r.waitReady(t)
	q := json.RawMessage(`{"a": {"type": "noul", "instructions": "A?"}}`)
	cases := []struct {
		name string
		req  AskRequest
		code string
	}{
		{"no questions", AskRequest{Inputs: []Input{{Data: []byte("x")}}}, CodeBadRequest},
		{"bad question", AskRequest{Questions: json.RawMessage(`{"a": {"type": "noul"}}`), Inputs: []Input{{Data: []byte("x")}}}, CodeBadRequest},
		{"relative path", AskRequest{Questions: q, Inputs: []Input{{Path: "in.txt"}}}, CodeBadRequest},
		{"bad kind", AskRequest{Questions: q, Inputs: []Input{{Data: []byte("x"), Kind: "sound"}}}, CodeBadRequest},
		{"unreadable input", AskRequest{Questions: q, Inputs: []Input{{Name: "bad", Data: []byte("{nope"), Kind: "json"}}}, CodeInput},
		{"missing file", AskRequest{Questions: q, Inputs: []Input{{Path: filepath.Join(t.TempDir(), "gone.png")}}}, CodeInput},
		{"empty input", AskRequest{Questions: q, Inputs: []Input{{Data: []byte("  ")}}}, CodeInput},
	}
	for _, c := range cases {
		_, err := r.c.Ask(context.Background(), c.req)
		var e *Error
		if !errors.As(err, &e) || e.Code != c.code {
			t.Errorf("%s: %v, want code %s", c.name, err, c.code)
		}
	}
	if !IsInput(&Error{Code: CodeInput}) {
		t.Error("IsInput")
	}
}

func TestModelErrorIsReported(t *testing.T) {
	r := start(t, func(_ *Config, f *fakemodel.Model) {
		f.Fail = func(any) error { return errors.New("boom") }
	})
	r.waitReady(t)
	_, err := r.c.Ask(context.Background(), AskRequest{Questions: json.RawMessage(`{"a": {"type": "noul", "instructions": "A?"}}`), Inputs: []Input{{Data: []byte("x")}}})
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeModel || !strings.Contains(e.Message, "boom") {
		t.Errorf("%v", err)
	}
}

func ask(r *running, ctx context.Context, text string) error {
	_, err := r.c.Ask(ctx, AskRequest{Questions: json.RawMessage(`{"a": {"type": "noul", "instructions": "A?"}}`), Inputs: []Input{{Data: []byte(text)}}})
	return err
}

func TestConcurrencyIsBounded(t *testing.T) {
	r := start(t, func(c *Config, f *fakemodel.Model) {
		c.MaxConcurrent = 2
		f.Delay = 100 * time.Millisecond
	})
	r.waitReady(t)
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := ask(r, context.Background(), "x"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := r.fake.Stats().MaxInFlight; got != 2 {
		t.Errorf("at most %d at once, want 2", got)
	}
}

func TestClientGoneCancelsTheRequest(t *testing.T) {
	r := start(t, func(_ *Config, f *fakemodel.Model) { f.Delay = 10 * time.Second })
	r.waitReady(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := ask(r, ctx, "x"); err == nil {
		t.Fatal("an ask past its deadline succeeded")
	}
	deadline := time.Now().Add(5 * time.Second)
	for r.fake.Stats().Canceled == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the model kept running after its client left")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestUnloadFinishesWhatIsInFlight(t *testing.T) {
	r := start(t, func(_ *Config, f *fakemodel.Model) { f.Delay = 300 * time.Millisecond })
	r.waitReady(t)
	asked := make(chan error, 1)
	go func() { asked <- ask(r, context.Background(), "x") }()
	time.Sleep(50 * time.Millisecond)
	if err := r.c.Unload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := <-asked; err != nil {
		t.Errorf("the ask in flight at unload failed: %v", err)
	}
	select {
	case err := <-r.done:
		r.done <- err // for the cleanup
		if err != nil {
			t.Errorf("Serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the daemon did not stop")
	}
	if !r.fake.Stats().Closed {
		t.Error("the model was not closed")
	}
	for _, f := range []string{r.paths.Socket, r.paths.PID} {
		if _, err := os.Stat(f); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is still there: %v", f, err)
		}
	}
	if running, _ := r.c.Running(); running {
		t.Error("the lock is still held")
	}
	if _, err := r.c.Status(context.Background()); !errors.Is(err, ErrNotRunning) {
		t.Errorf("status after unload: %v", err)
	}
}

func TestIdleTimeoutUnloads(t *testing.T) {
	r := start(t, func(c *Config, f *fakemodel.Model) { c.IdleTimeout = 300 * time.Millisecond })
	r.waitReady(t)
	// A request resets the clock.
	time.Sleep(200 * time.Millisecond)
	if err := ask(r, context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := r.c.Status(context.Background()); err != nil {
		t.Fatalf("unloaded before its idle timeout: %v", err)
	}
	select {
	case err := <-r.done:
		r.done <- err
	case <-time.After(5 * time.Second):
		t.Fatal("still loaded long after its idle timeout")
	}
	if !r.fake.Stats().Closed {
		t.Error("the model was not closed")
	}
}

func TestIdleClockStartsWhenLoaded(t *testing.T) {
	release := make(chan struct{})
	r := start(t, func(c *Config, f *fakemodel.Model) {
		c.IdleTimeout = 300 * time.Millisecond
		c.Open = func(context.Context, d1.Options) (engine.Model, error) { <-release; return f, nil }
	})
	time.Sleep(500 * time.Millisecond) // a slow load, longer than the timeout
	close(release)
	r.waitReady(t)
	time.Sleep(100 * time.Millisecond)
	if _, err := r.c.Status(context.Background()); err != nil {
		t.Fatalf("unloaded as soon as it loaded: %v", err)
	}
}

func TestAskWaitsForTheLoad(t *testing.T) {
	release := make(chan struct{})
	r := start(t, func(c *Config, f *fakemodel.Model) {
		c.Open = func(context.Context, d1.Options) (engine.Model, error) { <-release; return f, nil }
	})
	st, err := r.c.Status(context.Background())
	if err != nil || st.State != StateLoading {
		t.Fatalf("status %+v, %v", st, err)
	}
	asked := make(chan error, 1)
	go func() { asked <- ask(r, context.Background(), "x") }()
	time.Sleep(50 * time.Millisecond)
	close(release)
	if err := <-asked; err != nil {
		t.Errorf("an ask made while loading: %v", err)
	}
}

func TestLoadErrorIsReportedThenExits(t *testing.T) {
	old := lingerOnError
	lingerOnError = 300 * time.Millisecond
	defer func() { lingerOnError = old }()
	r := start(t, func(c *Config, _ *fakemodel.Model) {
		c.Open = func(context.Context, d1.Options) (engine.Model, error) { return nil, errors.New("no such model") }
	})
	st := r.waitReady(t)
	if st.State != StateError || !strings.Contains(st.Error, "no such model") {
		t.Errorf("status %+v", st)
	}
	err := ask(r, context.Background(), "x")
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeModel {
		t.Errorf("ask on a failed load: %v", err)
	}
	select {
	case err := <-r.done:
		r.done <- err
		if err == nil || !strings.Contains(err.Error(), "no such model") {
			t.Errorf("Serve returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a daemon whose model failed did not exit")
	}
}

func TestOneDaemonAtATime(t *testing.T) {
	r := start(t, nil)
	err := Serve(context.Background(), Config{Paths: r.paths, Open: func(context.Context, d1.Options) (engine.Model, error) { return r.fake, nil }})
	if !errors.Is(err, ErrRunning) {
		t.Errorf("a second daemon: %v", err)
	}
	if running, err := r.c.Running(); !running || err != nil {
		t.Errorf("Running = %v, %v", running, err)
	}
	if pid, err := r.c.PID(); pid != os.Getpid() || err != nil {
		t.Errorf("PID = %d, %v", pid, err)
	}
}

func TestStaleSocketIsReplaced(t *testing.T) {
	dir := shortDir(t)
	paths, err := Resolve(filepath.Join(dir, "d.sock"))
	if err != nil {
		t.Fatal(err)
	}
	// What a killed daemon leaves: a socket file nobody listens on.
	if err := os.WriteFile(paths.Socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c := NewClient(paths)
	defer c.Close()
	if _, err := c.Status(context.Background()); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("a stale socket: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	listening := make(chan struct{})
	go func() {
		done <- Serve(ctx, Config{Paths: paths, Listening: func() { close(listening) },
			Open: func(context.Context, d1.Options) (engine.Model, error) { return &fakemodel.Model{}, nil }})
	}()
	select {
	case <-listening:
	case err := <-done:
		t.Fatalf("Serve over a stale socket: %v", err)
	}
	if _, err := c.Status(context.Background()); err != nil {
		t.Errorf("status: %v", err)
	}
	cancel()
	<-done
}

func TestNotRunning(t *testing.T) {
	paths, err := Resolve(filepath.Join(shortDir(t), "none.sock"))
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient(paths)
	defer c.Close()
	if _, err := c.Status(context.Background()); !errors.Is(err, ErrNotRunning) {
		t.Errorf("status: %v", err)
	}
	if err := c.Unload(context.Background()); !errors.Is(err, ErrNotRunning) {
		t.Errorf("unload: %v", err)
	}
	if running, err := c.Running(); running || err != nil {
		t.Errorf("Running = %v, %v", running, err)
	}
}

func TestResolve(t *testing.T) {
	t.Setenv("DCIDE_SOCKET", "")
	dir := shortDir(t)
	t.Setenv("DCIDE_RUNTIME_DIR", dir)
	p, err := Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if p.Socket != filepath.Join(dir, "dcide.sock") || p.Lock != filepath.Join(dir, "dcide.lock") || p.Log != filepath.Join(dir, "dcide.log") {
		t.Errorf("paths %+v", p)
	}
	t.Setenv("DCIDE_SOCKET", filepath.Join(dir, "x", "my.sock"))
	if p, _ := Resolve(""); p.Socket != filepath.Join(dir, "x", "my.sock") || p.PID != filepath.Join(dir, "x", "my.pid") {
		t.Errorf("DCIDE_SOCKET paths %+v", p)
	}
	if _, err := Resolve(filepath.Join(dir, strings.Repeat("d", 120), "s.sock")); err == nil {
		t.Error("an over-long socket path was accepted")
	}
}

func TestEnsureRefusesASharedFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("folder modes do not apply")
	}
	dir := filepath.Join(shortDir(t), "run")
	if err := os.Mkdir(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := (Paths{Dir: dir}).Ensure(); !errors.Is(err, errNotPrivate) {
		t.Errorf("a world-writable folder: %v", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := (Paths{Dir: dir}).Ensure(); err != nil {
		t.Errorf("a private folder: %v", err)
	}
}

func TestAskWithProgress(t *testing.T) {
	r := start(t, nil)
	r.waitReady(t)
	var mu sync.Mutex
	var events []progress.Event
	ctx := progress.With(context.Background(), func(e progress.Event) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, e)
	})
	ctx = progress.Inside(ctx) // the daemon's events nest under the caller's
	resp, err := r.c.Ask(ctx, AskRequest{Questions: json.RawMessage(twoQuestions), Inputs: []Input{{Name: "inline", Data: []byte("yes please")}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(resp.Answers), `"noul":0.9`) {
		t.Errorf("answers %s", resp.Answers)
	}
	mu.Lock()
	var sawReading, sawDone bool
	for _, e := range events {
		if e.Depth < 1 {
			t.Errorf("event %+v not nested", e)
		}
		sawReading = sawReading || e.Stage == progress.Reading
		sawDone = sawDone || (e.Unit == "ask" && e.Done == 1 && e.Total == 1)
	}
	if !sawReading || !sawDone {
		t.Errorf("events %+v", events)
	}
	mu.Unlock()

	// An input error still comes back as one.
	_, err = r.c.Ask(ctx, AskRequest{Questions: json.RawMessage(twoQuestions), Inputs: []Input{{Name: "bad", Data: []byte("{nope"), Kind: "json"}}})
	if !IsInput(err) {
		t.Errorf("bad input: %v", err)
	}
	// And a bad request is refused before anything streams.
	_, err = r.c.Ask(ctx, AskRequest{Inputs: []Input{{Data: []byte("x")}}})
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeBadRequest {
		t.Errorf("no questions: %v", err)
	}
}
