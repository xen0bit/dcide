package mcpserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/fakemodel"
	"github.com/xen0bit/dcide/internal/flow"
	"github.com/xen0bit/dcide/internal/session"
)

// isolate keeps a test away from any daemon the person running the tests
// has loaded, from their history and config, and from the network.
func isolate(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "dcm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	t.Setenv("DCIDE_RUNTIME_DIR", d)
	t.Setenv("DCIDE_SOCKET", "")
	t.Setenv("DCIDE_DAEMON", "")
	t.Setenv("DCIDE_OFFLINE", "1")
	t.Setenv("DCIDE_CONFIG", filepath.Join(d, "config.json"))
	t.Setenv("DCIDE_HISTORY", filepath.Join(d, "history"))
	t.Setenv("DCIDE_ASR_MODEL", "")
	t.Setenv("DCIDE_MODEL", "")
	return d
}

func fakeOpeners(fake *fakemodel.Model) session.Openers {
	return session.Openers{Open: func(context.Context, d1.Options) (engine.Model, error) { return fake, nil }}
}

// connect runs a server on a model of its own (no daemon) over an
// in-memory pipe, with base as its working folder.
func connect(t *testing.T, fake *fakemodel.Model, base string, local bool) *mcp.ClientSession {
	t.Helper()
	b := NewLocalBackend(session.DaemonNever, "", "", "test", fakeOpeners(fake))
	t.Cleanup(b.Close)
	return connectOpts(t, Options{Backend: b, Local: local, Base: base}, nil)
}

func connectOpts(t *testing.T, opts Options, copts *mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	opts.Version, opts.Logger = "test", slog.New(slog.DiscardHandler)
	server := NewServer(opts)
	ct, st := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "1"}, copts)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// call invokes a tool and returns its text, failing the test on a tool
// error unless wantErr is set.
func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any, wantErr bool) string {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	if res.IsError != wantErr {
		t.Fatalf("%s: IsError %v, want %v: %s", name, res.IsError, wantErr, sb.String())
	}
	return sb.String()
}

// callRawOnly invokes a tool with arguments written as JSON, keys in
// order.
func callRawOnly(t *testing.T, cs *mcp.ClientSession, name, args string, wantErr bool) string {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: json.RawMessage(args)})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if res.IsError != wantErr {
		t.Fatalf("%s: IsError %v, want %v: %s", name, res.IsError, wantErr, text)
	}
	return text
}

func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
		if tl.Name == "ask" {
			b, _ := json.Marshal(tl.InputSchema)
			if !strings.Contains(string(b), "d1 / TypeSafe question object") {
				t.Errorf("ask's questions are not described: %s", b)
			}
		}
	}
	slices.Sort(names)
	return names
}

func TestTools(t *testing.T) {
	isolate(t)
	local := connect(t, &fakemodel.Model{}, t.TempDir(), true)
	want := []string{"ask", "ask_each", "dcide_status", "flow_bundle", "flow_check", "flow_examples", "flow_run", "flow_show", "flow_test", "guide"}
	if got := toolNames(t, local); !slices.Equal(got, want) {
		t.Errorf("local tools %v, want %v", got, want)
	}
	// Over HTTP there is no test set to read from disk.
	remote := connect(t, &fakemodel.Model{}, t.TempDir(), false)
	if got := toolNames(t, remote); slices.Contains(got, "flow_test") {
		t.Errorf("remote tools %v include flow_test", got)
	}
}

func TestAskKeepsTheQuestionsOrder(t *testing.T) {
	isolate(t)
	fake := &fakemodel.Model{}
	cs := connect(t, fake, t.TempDir(), true)
	out := callRawOnly(t, cs, "ask", `{"questions": {"zeta": {"type": "noul", "instructions": "Is it yes?"}, "alpha": {"type": "choice", "instructions": "Which?", "criteria": {"a": "the first", "b": "the second"}}}, "text": "yes indeed"}`, false)
	var got struct {
		Answers     json.RawMessage `json:"answers"`
		InputTokens int             `json:"input_tokens"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err, out)
	}
	a := string(got.Answers)
	if !strings.Contains(a, `"noul":0.9`) || strings.Index(a, `"zeta"`) > strings.Index(a, `"alpha"`) {
		t.Errorf("answers %s: want zeta (P(yes) 0.9) before alpha", a)
	}
	if fake.Stats().Asks != 1 {
		t.Errorf("asked %d times", fake.Stats().Asks)
	}
}

func TestAskReadsAVideoInSegments(t *testing.T) {
	isolate(t)
	base := t.TempDir()
	clip, err := os.ReadFile(filepath.Join("..", "audio", "testdata", "h264+sound.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "clip.mp4"), clip, 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &fakemodel.Model{}
	cs := connect(t, fake, base, true)
	q := map[string]any{"seen": map[string]any{"type": "noul", "instructions": "Is it a test card?"}}
	out := call(t, cs, "ask", map[string]any{"questions": q, "files": []string{"clip.mp4"}, "no_audio": true, "segment": "1"}, false)
	if !strings.Contains(out, `"segments"`) || fake.Stats().Asks != 3 {
		t.Errorf("segment 1: %d asks, %s", fake.Stats().Asks, out)
	}
}

func TestAskInputs(t *testing.T) {
	isolate(t)
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "note.txt"), []byte("yes"), 0o644); err != nil {
		t.Fatal(err)
	}
	cs := connect(t, &fakemodel.Model{}, base, true)
	q := map[string]any{"ok": map[string]any{"type": "noul", "instructions": "Is it yes?"}}
	if out := call(t, cs, "ask", map[string]any{"questions": q, "files": []string{"*.txt"}}, false); !strings.Contains(out, `"noul":0.9`) {
		t.Errorf("a file by glob: %s", out)
	}
	if out := call(t, cs, "ask", map[string]any{"questions": q, "data": []map[string]any{{"base64": base64.StdEncoding.EncodeToString([]byte("no")), "kind": "text"}}}, false); !strings.Contains(out, `"noul":0.1`) {
		t.Errorf("data: %s", out)
	}
	if out := call(t, cs, "ask", map[string]any{"questions": q, "json": map[string]any{"says": "yes"}}, false); !strings.Contains(out, `"noul":0.9`) {
		t.Errorf("json: %s", out)
	}
	// Questions sent as a JSON string are read too.
	if out := call(t, cs, "ask", map[string]any{"questions": `{"ok": {"type": "noul", "instructions": "Is it yes?"}}`, "text": "yes"}, false); !strings.Contains(out, `"noul":0.9`) {
		t.Errorf("questions as a string: %s", out)
	}

	for name, args := range map[string]map[string]any{
		"no input":       {"questions": q},
		"no file":        {"questions": q, "files": []string{"missing.txt"}},
		"no match":       {"questions": q, "files": []string{"*.png"}},
		"bad question":   {"questions": map[string]any{"x": map[string]any{"type": "noul"}}, "text": "hi"},
		"unknown type":   {"questions": map[string]any{"x": map[string]any{"type": "poem", "instructions": "Write"}}, "text": "hi"},
		"empty":          {"questions": map[string]any{}, "text": "hi"},
		"bad base64":     {"questions": q, "data": []map[string]any{{"base64": "%%%"}}},
		"a folder named": {"questions": q, "files": []string{"."}},
		"bad segment":    {"questions": q, "text": "hi", "segment": "soon"},
	} {
		t.Run(name, func(t *testing.T) { call(t, cs, "ask", args, true) })
	}

	// Over HTTP, nothing is read by path.
	remote := connect(t, &fakemodel.Model{}, base, false)
	if out := call(t, remote, "ask", map[string]any{"questions": q, "files": []string{"note.txt"}}, true); !strings.Contains(out, "not by path") {
		t.Errorf("remote path: %s", out)
	}
}

func TestAskEach(t *testing.T) {
	isolate(t)
	base := t.TempDir()
	for name, body := range map[string]string{
		"a/one.txt": "yes", "a/b/two.txt": "no", "a/b/c/three.txt": "yes", "a/.hidden/four.txt": "yes", "five.md": "yes",
	} {
		p := filepath.Join(base, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cs := connect(t, &fakemodel.Model{}, base, true)
	q := map[string]any{"ok": map[string]any{"type": "noul", "instructions": "Is it yes?"}}

	out := call(t, cs, "ask_each", map[string]any{"questions": q, "paths": []string{"**/*.txt"}, "yes_only": true}, false)
	var yes struct {
		Items int      `json:"items"`
		Yes   []string `json:"yes"`
	}
	if err := json.Unmarshal([]byte(out), &yes); err != nil {
		t.Fatal(err, out)
	}
	if yes.Items != 3 || !slices.Equal(yes.Yes, []string{"a/b/c/three.txt", "a/one.txt"}) {
		t.Errorf("yes_only over **/*.txt: %s", out)
	}

	out = call(t, cs, "ask_each", map[string]any{"questions": q, "texts": []string{"yes", "no"}}, false)
	if !strings.Contains(out, `"brief":{"ok":"0.9"}`) || !strings.Contains(out, `"brief":{"ok":"0.1"}`) {
		t.Errorf("texts, brief: %s", out)
	}
	out = call(t, cs, "ask_each", map[string]any{"questions": q, "texts": []string{"yes"}, "brief": false}, false)
	if !strings.Contains(out, `"answers":{"ok":{"noul":0.9,"type":"noul"}}`) {
		t.Errorf("texts, whole answers: %s", out)
	}

	call(t, cs, "ask_each", map[string]any{"questions": q, "paths": []string{"**/*.txt"}, "limit": 2}, true)
	call(t, cs, "ask_each", map[string]any{"questions": map[string]any{
		"a": map[string]any{"type": "noul", "instructions": "A?"}, "b": map[string]any{"type": "noul", "instructions": "B?"},
	}, "texts": []string{"x"}, "yes_only": true}, true)
	call(t, cs, "ask_each", map[string]any{"questions": q}, true)
}

func TestAskEachReportsProgress(t *testing.T) {
	isolate(t)
	var mu sync.Mutex
	var seen []float64
	b := NewLocalBackend(session.DaemonNever, "", "", "test", fakeOpeners(&fakemodel.Model{}))
	t.Cleanup(b.Close)
	cs := connectOpts(t, Options{Backend: b, Local: true, Base: t.TempDir()}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, r *mcp.ProgressNotificationClientRequest) {
			mu.Lock()
			seen = append(seen, r.Params.Progress)
			mu.Unlock()
		},
	})
	params := &mcp.CallToolParams{Name: "ask_each", Arguments: map[string]any{
		"questions": map[string]any{"ok": map[string]any{"type": "noul", "instructions": "Is it yes?"}},
		"texts":     []string{"yes", "no", "yes"},
	}}
	params.SetProgressToken("tok")
	if _, err := cs.CallTool(context.Background(), params); err != nil {
		t.Fatal(err)
	}
	// The last notification may trail the result.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(seen)
		last := 0.0
		if n > 0 {
			last = seen[n-1]
		}
		mu.Unlock()
		if last == 3 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("progress %v, want it to end at 3", seen)
}

func copyExample(t *testing.T, name string) string {
	t.Helper()
	p, err := flow.CopyExample(name, t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFlows(t *testing.T) {
	d := isolate(t)
	base := t.TempDir()
	cs := connect(t, &fakemodel.Model{}, base, true)
	fp := copyExample(t, "support-triage")

	out := call(t, cs, "flow_run", map[string]any{"flow": fp, "text": "yes this is spam"}, false)
	var run briefRunOut
	if err := json.Unmarshal([]byte(out), &run); err != nil {
		t.Fatal(err, out)
	}
	if run.Outcome != "ignore" || run.ID == "" || len(run.Steps) < 2 || run.Steps[1].Answers["spam"] != "0.9" {
		t.Errorf("flow_run: %s", out)
	}
	h := flow.History{Dir: filepath.Join(d, "history")}
	if _, err := h.Load(run.ID); err != nil {
		t.Errorf("the run was not kept: %v", err)
	}
	// With no inputs, a flow from a file runs on its samples.
	if out := call(t, cs, "flow_run", map[string]any{"flow": fp, "history": false}, false); !strings.Contains(out, "sample inputs") || strings.Contains(out, `"run"`) {
		t.Errorf("flow_run on samples, no history: %s", out)
	}
	// The whole record.
	if out := call(t, cs, "flow_run", map[string]any{"flow": fp, "text": "no", "full": true, "history": false}, false); !strings.Contains(out, `"steps"`) || !strings.Contains(out, `"flow":{`) {
		t.Errorf("flow_run full: %s", out)
	}

	// A flow given whole, with a sub-flow.
	inline := `{"flow_json": {"name": "outer", "start": "s", "nodes": [
		{"id": "s", "kind": "start", "next": "sub"},
		{"id": "sub", "kind": "flow", "flow": "inner.flow.json", "branches": [{"when": [{"ref": "ending", "is": "yes"}], "to": "y"}], "next": "n"},
		{"id": "y", "kind": "end", "ending": "yes"}, {"id": "n", "kind": "end", "ending": "no"}]},
	"subflows": {"inner.flow.json": {"name": "inner", "start": "s", "nodes": [
		{"id": "s", "kind": "start", "next": "a"},
		{"id": "a", "kind": "ask", "questions": {"ok": {"type": "noul", "instructions": "Yes?"}}, "branches": [{"when": [{"ref": "ok", "is": "yes"}], "to": "y"}], "next": "n"},
		{"id": "y", "kind": "end", "ending": "yes"}, {"id": "n", "kind": "end", "ending": "no"}]}},
	"text": "yes", "history": false}`
	if out := callRawOnly(t, cs, "flow_run", inline, false); !strings.Contains(out, `"outcome":"yes"`) || !strings.Contains(out, `"sub":{`) {
		t.Errorf("flow_run inline: %s", out)
	}
	call(t, cs, "flow_run", map[string]any{"text": "hi"}, true)
	call(t, cs, "flow_run", map[string]any{"flow": fp, "inputs": []map[string]any{{"text": "a", "path": fp}}}, true)

	out = call(t, cs, "flow_check", map[string]any{"paths": []string{filepath.Join(filepath.Dir(fp), "*.flow.json")}}, false)
	if !strings.Contains(out, `"ok":true`) || !strings.Contains(out, "escalate") {
		t.Errorf("flow_check: %s", out)
	}
	out = callRawOnly(t, cs, "flow_check", `{"flow_json": {"name": "bad", "start": "nowhere", "nodes": []}}`, false)
	if !strings.Contains(out, `"ok":false`) {
		t.Errorf("flow_check of a broken flow: %s", out)
	}
	if out := call(t, cs, "flow_show", map[string]any{"flow": fp}, false); !strings.Contains(out, "refund") {
		t.Errorf("flow_show: %s", out)
	}

	tests := filepath.Join(filepath.Dir(fp), "support-triage.tests.json")
	out = call(t, cs, "flow_test", map[string]any{"paths": []string{tests}}, false)
	var rep struct {
		Passed, Failed int
		Suites         []suiteOut
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err, out)
	}
	if rep.Passed+rep.Failed != 5 || len(rep.Suites) != 1 || rep.Suites[0].Error != "" {
		t.Errorf("flow_test: %s", out)
	}

	if out := call(t, cs, "flow_examples", nil, false); !strings.Contains(out, "grade-memo") {
		t.Errorf("flow_examples: %s", out)
	}
	if out := call(t, cs, "flow_examples", map[string]any{"name": "check-receipt"}, false); !strings.Contains(out, `"start"`) || !strings.Contains(out, `"cases"`) {
		t.Errorf("flow_examples name: %s", out)
	}
	dst := filepath.Join(base, "ex")
	call(t, cs, "flow_examples", map[string]any{"copy_to": "ex"}, false)
	if _, err := os.Stat(filepath.Join(dst, "grade-memo", "grade-memo.flow.json")); err != nil {
		t.Errorf("copy_to: %v", err)
	}

	// Over HTTP, flows come whole.
	remote := connect(t, &fakemodel.Model{}, base, false)
	if out := call(t, remote, "flow_run", map[string]any{"flow": fp, "text": "x"}, true); !strings.Contains(out, "flow_json") {
		t.Errorf("remote flow by path: %s", out)
	}
	call(t, remote, "flow_examples", map[string]any{"copy_to": "ex2"}, true)
}

func TestResources(t *testing.T) {
	isolate(t)
	cs := connect(t, &fakemodel.Model{}, t.TempDir(), true)
	res, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "dcide://guide"})
	if err != nil || !strings.Contains(res.Contents[0].Text, "noul") {
		t.Fatalf("guide: %v", err)
	}
	res, err = cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "dcide://flow-example/support-triage"})
	if err != nil || len(res.Contents) != 2 || !strings.Contains(res.Contents[0].Text, "refund") {
		t.Fatalf("example: %v", err)
	}
	if _, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "dcide://flow-example/nope"}); err == nil {
		t.Error("a missing example was read")
	}
}

func TestStatusDoesNotLoad(t *testing.T) {
	isolate(t)
	opened := false
	b := NewLocalBackend(session.DaemonAuto, "", "", "test", session.Openers{Open: func(context.Context, d1.Options) (engine.Model, error) {
		opened = true
		return &fakemodel.Model{}, nil
	}})
	cs := connectOpts(t, Options{Backend: b, Local: true}, nil)
	out := call(t, cs, "dcide_status", nil, false)
	if opened || !strings.Contains(out, `"answers_with"`) || !strings.Contains(out, `"daemon":null`) {
		t.Errorf("opened %v: %s", opened, out)
	}
}

// serveFake runs a daemon on a fake model, at the isolated runtime folder,
// serving HTTP (and MCP at /mcp) when hc is set.
func serveFake(t *testing.T, fake *fakemodel.Model, hc *daemon.HTTPConfig) *daemon.Status {
	t.Helper()
	paths, err := daemon.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	listening := make(chan struct{})
	cfg := daemon.Config{
		Paths: paths, Options: d1.Options{Device: "cpu"}, Version: "test", HTTP: hc,
		Open:      func(context.Context, d1.Options) (engine.Model, error) { return fake, nil },
		Listening: func() { close(listening) },
	}
	if hc != nil && hc.MCP {
		cfg.MCP = func(m daemon.MCPModel) http.Handler {
			return Handler(Options{Version: "test", Logger: slog.New(slog.DiscardHandler), Backend: FuncBackend{
				AskFunc:    m.Ask,
				StatusFunc: func(context.Context) (any, error) { return m.Status(), nil },
				ModelFunc:  m.Model,
			}})
		}
	}
	go func() { done <- daemon.Serve(ctx, cfg) }()
	select {
	case <-listening:
	case err := <-done:
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); <-done })
	c := daemon.NewClient(paths)
	defer c.Close()
	st, err := c.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestLocalBackendUsesTheRunningDaemon(t *testing.T) {
	isolate(t)
	// The daemon holds another model than this server would load: it is
	// used anyway, as it is.
	t.Setenv("DCIDE_DEVICE", "webgpu")
	fake := &fakemodel.Model{}
	serveFake(t, fake, nil)
	b := NewLocalBackend(session.DaemonAuto, "", "", "test", session.Openers{Open: func(context.Context, d1.Options) (engine.Model, error) {
		t.Error("the server loaded a model of its own")
		return nil, os.ErrInvalid
	}})
	t.Cleanup(b.Close)
	cs := connectOpts(t, Options{Backend: b, Local: true}, nil)
	q := map[string]any{"ok": map[string]any{"type": "noul", "instructions": "Is it yes?"}}
	if out := call(t, cs, "ask", map[string]any{"questions": q, "text": "yes"}, false); !strings.Contains(out, `"noul":0.9`) {
		t.Errorf("ask: %s", out)
	}
	if fake.Stats().Asks != 1 {
		t.Errorf("the daemon was asked %d times", fake.Stats().Asks)
	}
}

func TestLocalBackendStartsADaemon(t *testing.T) {
	isolate(t)
	// The program started as the daemon fails at once: the error says so,
	// rather than the call hanging.
	exe := filepath.Join(t.TempDir(), "no-such-dcide")
	b := NewLocalBackend(session.DaemonAuto, "", exe, "test", session.Openers{})
	t.Cleanup(b.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := b.Ask(ctx, session.Work{}, nil)
	if err == nil || !strings.Contains(err.Error(), "daemon") {
		t.Errorf("err %v", err)
	}
}

func TestHTTP(t *testing.T) {
	isolate(t)
	fake := &fakemodel.Model{}
	st := serveFake(t, fake, &daemon.HTTPConfig{Addr: "127.0.0.1:0", MCP: true})
	if !st.MCP || st.HTTP == "" {
		t.Fatalf("status %+v", st)
	}
	ctx := context.Background()
	client := mcp.NewClient(&mcp.Implementation{Name: "remote-agent", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: "http://" + st.HTTP + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	q := map[string]any{"ok": map[string]any{"type": "noul", "instructions": "Is it yes?"}}
	if out := call(t, cs, "ask", map[string]any{"questions": q, "text": "yes"}, false); !strings.Contains(out, `"noul":0.9`) {
		t.Errorf("ask over HTTP: %s", out)
	}
	if out := call(t, cs, "ask", map[string]any{"questions": q, "files": []string{"/etc/hostname"}}, true); !strings.Contains(out, "not by path") {
		t.Errorf("a path over HTTP: %s", out)
	}
	if out := call(t, cs, "dcide_status", nil, false); !strings.Contains(out, `"state":"ready"`) || strings.Contains(out, "dcide.sock") {
		t.Errorf("status over HTTP: %s", out)
	}

	// The System One API's guards hold for /mcp: a request addressed to
	// another host is refused (DNS rebinding).
	req, _ := http.NewRequest(http.MethodPost, "http://"+st.HTTP+"/mcp", strings.NewReader(`{}`))
	req.Host = "evil.example:80"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("another host: %d", resp.StatusCode)
	}
}

func TestHTTPNeedsAKey(t *testing.T) {
	isolate(t)
	st := serveFake(t, &fakemodel.Model{}, &daemon.HTTPConfig{Addr: "127.0.0.1:0", MCP: true, APIKeys: []string{"sekrit"}})
	resp, err := http.Post("http://"+st.HTTP+"/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no key: %d", resp.StatusCode)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "remote-agent", Version: "1"}, nil)
	hc := &http.Client{Transport: bearer{"sekrit"}}
	cs, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: "http://" + st.HTTP + "/mcp", HTTPClient: hc}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	if names := toolNames(t, cs); !slices.Contains(names, "ask") {
		t.Errorf("tools with a key: %v", names)
	}
}

type bearer struct{ key string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.key)
	return http.DefaultTransport.RoundTrip(r)
}

func TestFlowRunThatFailsIsAToolError(t *testing.T) {
	isolate(t)
	fake := &fakemodel.Model{Fail: func(any) error { return os.ErrDeadlineExceeded }}
	cs := connect(t, fake, t.TempDir(), true)
	out := call(t, cs, "flow_run", map[string]any{"flow": copyExample(t, "support-triage"), "text": "hello"}, true)
	if !strings.Contains(out, "stopped at node") {
		t.Errorf("%s", out)
	}
}

// TestFlowsOverFiles runs a flow with each nodes, resumes it, writes what
// it makes, and tests it with fixed answers.
func TestFlowsOverFiles(t *testing.T) {
	d := isolate(t)
	base := t.TempDir()
	cs := connect(t, &fakemodel.Model{}, base, true)
	call(t, cs, "flow_examples", map[string]any{"copy_to": "ex"}, false)
	fp := "ex/review-code/review-code.flow.json"
	if out := call(t, cs, "flow_check", map[string]any{"paths": []string{"ex/review-code/*.flow.json"}}, false); strings.Contains(out, "issues") {
		t.Errorf("flow_check: %s", out)
	}

	out := call(t, cs, "flow_run", map[string]any{"flow": fp, "files": []string{"ex/review-code/src/**/*.c"}, "out_dir": "report"}, false)
	var run briefRunOut
	if err := json.Unmarshal([]byte(out), &run); err != nil {
		t.Fatal(err, out)
	}
	if len(run.Steps) < 2 || len(run.Steps[1].Runs) != 1 || run.Steps[1].Runs[0].Item != "ex/review-code/src/net/greet.c" || len(run.Wrote) != 2 || run.Outputs != nil {
		t.Fatalf("flow_run: %s", out)
	}
	if b, err := os.ReadFile(filepath.Join(base, "report", "report.md")); err != nil || !strings.HasPrefix(string(b), "# Code review: "+run.Outcome) {
		t.Errorf("the report: %s %v", b, err)
	}
	if out := call(t, cs, "flow_run", map[string]any{"resume": run.ID}, false); !strings.Contains(out, `"outcome":"`+run.Outcome+`"`) || !strings.Contains(out, "report.md") || strings.Contains(out, `"wrote"`) {
		t.Errorf("resume: %s", out)
	}
	h := flow.History{Dir: filepath.Join(d, "history")}
	if old, err := h.Load(run.ID); err != nil || old.Base != base {
		t.Errorf("the run kept: %v", err)
	}
	call(t, cs, "flow_run", map[string]any{"resume": run.ID, "text": "x"}, true)
	call(t, cs, "flow_run", map[string]any{"resume": "nope"}, true)

	out = call(t, cs, "flow_test", map[string]any{"paths": []string{"ex/**/*.tests.json"}, "tags": []string{"logic"}}, false)
	if !strings.Contains(out, `"passed":1,"failed":0}`) || strings.Contains(out, "support-triage") {
		t.Errorf("flow_test by tag: %s", out)
	}
	call(t, cs, "flow_test", map[string]any{"paths": []string{"ex/**/*.tests.json"}, "tags": []string{"nope"}}, true)
	if out := call(t, cs, "flow_examples", map[string]any{"name": "review-code"}, false); !strings.Contains(out, "// verify.flow.json") {
		t.Errorf("an example's sub-flows: %s", out)
	}

	// A folder: the flow's patterns say what is read, or the call's.
	rp := "ex/review-repo/review-repo.flow.json"
	out = call(t, cs, "flow_run", map[string]any{"flow": rp, "files": []string{"ex/review-repo/repo"}}, false)
	run = briefRunOut{}
	if err := json.Unmarshal([]byte(out), &run); err != nil || len(run.Took) != 1 || !strings.HasPrefix(run.Took[0], "4 files from ") || len(run.Steps[1].Runs) != 4 {
		t.Fatalf("a folder: %v %s", err, out)
	}
	if out = call(t, cs, "flow_run", map[string]any{"flow": rp, "files": []string{"ex/review-repo/repo"}, "exclude": []string{"*.py", "*.md"}}, false); !strings.Contains(out, `"took":["1 file from `) {
		t.Errorf("exclude: %s", out)
	}
	call(t, cs, "flow_run", map[string]any{"flow": rp, "files": []string{"ex/review-repo/repo"}, "include": []string{"*.rs"}}, true)
	if out = call(t, cs, "ask_each", map[string]any{"questions": map[string]any{"q": map[string]any{"type": "noul", "instructions": "?"}}, "paths": []string{"ex/review-repo/repo"}, "include": []string{"*.py"}, "exclude": []string{"test"}}, false); strings.Count(out, ".py") != 3 {
		t.Errorf("ask_each over a folder: %s", out)
	}
	call(t, cs, "flow_check", map[string]any{"paths": []string{"ex"}}, true)

	remote := connect(t, &fakemodel.Model{}, base, false)
	call(t, remote, "flow_run", map[string]any{"resume": run.ID}, true)
	call(t, remote, "flow_run", map[string]any{"flow_json": map[string]any{}, "files": []string{"ex"}}, true)
	call(t, remote, "flow_run", map[string]any{"flow_json": map[string]any{}, "text": "x", "out_dir": base}, true)
}

func TestGuideTool(t *testing.T) {
	isolate(t)
	cs := connect(t, &fakemodel.Model{}, t.TempDir(), false)
	if out := call(t, cs, "guide", nil, false); !strings.Contains(out, "collections") || !strings.Contains(out, "# Flows") {
		t.Errorf("guide: %s", out)
	}
	if out := call(t, cs, "guide", map[string]any{"section": "expressions"}, false); !strings.Contains(out, "dedupe(") {
		t.Errorf("guide expressions: %s", out)
	}
	if out := call(t, cs, "guide", map[string]any{"section": "all"}, false); !strings.Contains(out, "# Test sets") {
		t.Errorf("guide all: %s", out)
	}
	if out := call(t, cs, "guide", map[string]any{"section": "nope"}, true); !strings.Contains(out, "schema") {
		t.Errorf("a missing section: %s", out)
	}
}
