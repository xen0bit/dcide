package webui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/audio"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/vision"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/fakemodel"
	"github.com/xen0bit/dcide/internal/flow"
	"github.com/xen0bit/dcide/internal/progress"
)

// fake is a WebModel over the fake model, counting loads.
type fake struct {
	mu     sync.Mutex
	model  string
	loads  []string
	m      *fakemodel.Model
	speech *fakemodel.Speech
}

func newFake(t *testing.T) *fake {
	m, err := fakemodel.Open(context.Background(), d1.Options{})
	if err != nil {
		t.Fatal(err)
	}
	sp, err := fakemodel.OpenSpeech(context.Background(), asr.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return &fake{model: "d1-2B", m: m, speech: sp}
}

func (f *fake) web() daemon.WebModel {
	return daemon.WebModel{
		Ask: func(ctx context.Context, job engine.Job) (*engine.Result, error) {
			return engine.Run(ctx, f.m, job)
		},
		Transcribe: func(ctx context.Context, p audio.PCM) (asr.Transcript, error) {
			return f.speech.Transcribe(ctx, p)
		},
		Status: func() daemon.Status {
			f.mu.Lock()
			defer f.mu.Unlock()
			return daemon.Status{State: "ready", Options: daemon.ModelOptions{Model: f.model}, Paths: daemon.Paths{Socket: "/secret/d.sock"}}
		},
		Model:      func() string { f.mu.Lock(); defer f.mu.Unlock(); return f.model },
		VideoRules: func() vision.VideoRules { return vision.D1Video },
		Load: func(model, device string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if model == "nope" {
				return fmt.Errorf("no model %q", model)
			}
			f.loads = append(f.loads, model+"/"+device)
			f.model = model
			return nil
		},
		CancelLoad: func() {},
		Options:    func() d1.Options { return d1.Options{Model: "d1-2B", CacheDir: "/home/someone/.cache"} },
	}
}

func newTest(t *testing.T, files fstest.MapFS) (*httptest.Server, *fake) {
	t.Helper()
	f := newFake(t)
	o := Options{Version: "test", Model: f.web(), MaxBody: 8 << 20}
	if files != nil {
		o.Files = files
	}
	h := New(o)
	srv := httptest.NewServer(h)
	t.Cleanup(func() {
		srv.Close()
		_ = h.Close()
	})
	return srv, f
}

func post(t *testing.T, srv *httptest.Server, path string, body any) (*http.Response, []byte) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(srv.URL+"/ui/api/"+path, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp, out
}

func get(t *testing.T, srv *httptest.Server, path string) (*http.Response, []byte) {
	t.Helper()
	resp, err := http.Get(srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp, out
}

func upload(t *testing.T, srv *httptest.Server, name string, data []byte) map[string]any {
	t.Helper()
	resp, err := http.Post(srv.URL+"/ui/api/media?name="+name, "application/octet-stream", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var m map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("upload %s: %d %v", name, resp.StatusCode, m)
	}
	return m
}

// lines reads a newline-delimited JSON answer.
// lines are a stream's lines, but for its progress lines (see
// progressLines).
func lines(t *testing.T, b []byte) []map[string]json.RawMessage {
	t.Helper()
	var out []map[string]json.RawMessage
	for _, m := range allLines(t, b) {
		if _, ok := m["progress"]; !ok {
			out = append(out, m)
		}
	}
	return out
}

func allLines(t *testing.T, b []byte) []map[string]json.RawMessage {
	t.Helper()
	var out []map[string]json.RawMessage
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		out = append(out, m)
	}
	return out
}

// progressLines are a stream's progress snapshots, in order.
func progressLines(t *testing.T, b []byte) []progress.Snapshot {
	t.Helper()
	var out []progress.Snapshot
	for _, m := range allLines(t, b) {
		if raw, ok := m["progress"]; ok {
			var p progress.Snapshot
			if err := json.Unmarshal(raw, &p); err != nil {
				t.Fatal(err)
			}
			out = append(out, p)
		}
	}
	return out
}

func TestPage(t *testing.T) {
	files := fstest.MapFS{
		"index.html":         {Data: []byte("<!DOCTYPE html><title>dcide</title>")},
		"index-abc12345.js":  {Data: []byte("console.log(1)")},
		"index-abc12345.css": {Data: []byte("body{}")},
	}
	srv, _ := newTest(t, files)
	resp, body := get(t, srv, "/ui/")
	if resp.StatusCode != 200 || !strings.Contains(string(body), "<title>dcide") {
		t.Fatalf("/ui/: %d %s", resp.StatusCode, body)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("CSP %q", csp)
	}
	if resp.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("index.html cached: %q", resp.Header.Get("Cache-Control"))
	}
	resp, _ = get(t, srv, "/ui/index-abc12345.js")
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
		t.Errorf("hashed bundle: %d %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	// A path of the page's own falls back to it; a missing file does not.
	if resp, _ := get(t, srv, "/ui/flows"); resp.StatusCode != 200 {
		t.Errorf("/ui/flows: %d", resp.StatusCode)
	}
	if resp, _ := get(t, srv, "/ui/missing.js"); resp.StatusCode != 404 {
		t.Errorf("/ui/missing.js: %d", resp.StatusCode)
	}
	if resp, body := get(t, srv, "/ui/api/nothing"); resp.StatusCode != 404 || !strings.Contains(string(body), "error") {
		t.Errorf("unknown API path: %d %s", resp.StatusCode, body)
	}
}

func TestPageNotBuilt(t *testing.T) {
	srv, _ := newTest(t, nil)
	resp, body := get(t, srv, "/ui/")
	if !strings.Contains(string(body), "without its web page") || !strings.Contains(string(body), "--no-web") {
		t.Fatalf("not built: %d %s", resp.StatusCode, body)
	}
	// The API works without the page.
	if resp, _ := get(t, srv, "/ui/api/info"); resp.StatusCode != 200 {
		t.Errorf("info: %d", resp.StatusCode)
	}
}

func TestInfoAndStatus(t *testing.T) {
	srv, _ := newTest(t, nil)
	_, body := get(t, srv, "/ui/api/info")
	var info struct {
		Model       string            `json:"model"`
		Speech      bool              `json:"speech"`
		AskExamples []json.RawMessage `json:"ask_examples"`
		NodeKinds   []map[string]string
		Help        map[string]string `json:"help"`
	}
	if err := json.Unmarshal(body, &info); err != nil {
		t.Fatal(err)
	}
	if info.Model != "d1-2B" || !info.Speech || len(info.AskExamples) == 0 || info.Help["flows"] == "" || info.Help["glossary"] == "" {
		t.Errorf("info: %s", body)
	}
	_, body = get(t, srv, "/ui/api/status")
	if strings.Contains(string(body), "/secret/") || strings.Contains(string(body), "/home/someone") {
		t.Errorf("status shows the server's paths: %s", body)
	}
}

func TestAsk(t *testing.T) {
	srv, _ := newTest(t, nil)
	resp, body := post(t, srv, "ask", map[string]any{
		"questions": json.RawMessage(`{"refund": {"type": "noul", "instructions": "Refund?"}, "topic": {"type": "choice", "instructions": "Topic", "criteria": {"2": null, "1": null}}}`),
		"inputs":    []map[string]any{{"name": "text", "text": "yes, a refund please"}},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("ask: %d %s", resp.StatusCode, body)
	}
	var res struct {
		Names   []string        `json:"names"`
		Answers json.RawMessage `json:"answers"`
		Lines   []string        `json:"lines"`
		Run     *flow.Run       `json:"run"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.Names, ",") != "refund,topic" || len(res.Lines) != 2 {
		t.Errorf("answer: %s", body)
	}
	if i, j := bytes.Index(res.Answers, []byte(`"refund"`)), bytes.Index(res.Answers, []byte(`"topic"`)); i < 0 || j < i {
		t.Errorf("answers out of order: %s", res.Answers)
	}
	if res.Run == nil || res.Run.Kind != flow.RunAsk || len(res.Run.Steps) != 3 {
		t.Errorf("run: %+v", res.Run)
	}
}

func TestAskStreamsProgress(t *testing.T) {
	srv, _ := newTest(t, nil)
	resp, body := post(t, srv, "ask", map[string]any{
		"questions": json.RawMessage(`{"refund": {"type": "noul", "instructions": "Refund?"}}`),
		"inputs":    []map[string]any{{"name": "text", "text": "yes, a refund please"}},
		"stream":    true,
	})
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/x-ndjson") {
		t.Fatalf("ask: %d %s", resp.StatusCode, body)
	}
	ls := lines(t, body)
	var res struct{ Names []string }
	if len(ls) != 1 || json.Unmarshal(ls[0]["result"], &res) != nil || len(res.Names) != 1 {
		t.Fatalf("result: %s", body)
	}
	ps := progressLines(t, body)
	if len(ps) == 0 || !ps[len(ps)-1].Done || ps[len(ps)-1].Fraction != 1 {
		t.Fatalf("progress: %+v", ps)
	}
	// An input the model cannot read fails in the stream, as an input's
	// fault.
	_, body = post(t, srv, "ask", map[string]any{
		"questions": json.RawMessage(`{"a": {"type": "noul", "instructions": "x"}}`),
		"inputs":    []map[string]any{{"text": "{nope", "kind": "json"}},
		"stream":    true,
	})
	ls = lines(t, body)
	if len(ls) != 1 || string(ls[0]["input"]) != "true" || string(ls[0]["status"]) != "422" {
		t.Errorf("bad input: %s", body)
	}
}

func TestAskRefusals(t *testing.T) {
	srv, _ := newTest(t, nil)
	for name, c := range map[string]struct {
		body any
		code int
	}{
		"no questions": {map[string]any{"questions": json.RawMessage(`{}`), "inputs": []map[string]any{{"text": "x"}}}, 400},
		"bad question": {map[string]any{"questions": json.RawMessage(`{"a": {"type": "colour"}}`), "inputs": []map[string]any{{"text": "x"}}}, 400},
		"no inputs":    {map[string]any{"questions": json.RawMessage(`{"a": {"type": "noul"}}`)}, 400},
		"lost file":    {map[string]any{"questions": json.RawMessage(`{"a": {"type": "noul", "instructions": "x"}}`), "inputs": []map[string]any{{"media": "nosuch"}}}, 410},
	} {
		resp, body := post(t, srv, "ask", c.body)
		if resp.StatusCode != c.code {
			t.Errorf("%s: %d, want %d: %s", name, resp.StatusCode, c.code, body)
		}
	}
	// Not JSON.
	resp, err := http.Post(srv.URL+"/ui/api/ask", "text/plain", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain: %d", resp.StatusCode)
	}
}

func TestMedia(t *testing.T) {
	srv, _ := newTest(t, nil)
	m := upload(t, srv, "note.txt", []byte("yes, a refund"))
	if m["kind"] != "text" {
		t.Errorf("kind: %v", m)
	}
	id := m["id"].(string)
	// Asked about by its id.
	resp, body := post(t, srv, "ask", map[string]any{
		"questions": json.RawMessage(`{"a": {"type": "noul", "instructions": "yes?"}}`),
		"inputs":    []map[string]any{{"name": "note.txt", "media": id}},
	})
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"note.txt"`) {
		t.Errorf("ask by id: %d %s", resp.StatusCode, body)
	}
	// What it is, then forgotten.
	if resp, body := get(t, srv, "/ui/api/media/"+id); resp.StatusCode != 200 || !strings.Contains(string(body), `"kind":"text"`) {
		t.Errorf("get: %d %q", resp.StatusCode, body)
	}
	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/ui/api/media/"+id, nil)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode >= 300 {
		t.Errorf("delete: %v %v", resp, err)
	}
	if resp, _ := get(t, srv, "/ui/api/media/"+id); resp.StatusCode != http.StatusGone && resp.StatusCode != http.StatusNotFound {
		t.Errorf("after delete: %d", resp.StatusCode)
	}
	// A name cannot reach outside the store.
	m = upload(t, srv, "..%2F..%2Fescape.txt", []byte("x"))
	if strings.Contains(fmt.Sprint(m["name"]), "/") {
		t.Errorf("name kept its path: %v", m)
	}
}

func TestCheckQuestions(t *testing.T) {
	srv, _ := newTest(t, nil)
	_, body := post(t, srv, "questions/check", map[string]any{"questions": json.RawMessage(`{"a": {"type": "choice", "instructions": "x", "criteria": {}}, "b": {"type": "noul", "instructions": "y"}}`)})
	var r struct {
		Errors map[string]string `json:"errors"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		t.Fatal(err)
	}
	if r.Errors["a"] == "" || r.Errors["b"] != "" {
		t.Errorf("check: %s", body)
	}
}

func TestCommand(t *testing.T) {
	srv, _ := newTest(t, nil)
	_, body := post(t, srv, "command", map[string]any{
		"questions": json.RawMessage(`{"a": {"type": "noul", "instructions": "it's ok?"}}`),
		"inputs":    []map[string]any{{"name": "text", "text": "hello"}},
		"url":       "http://127.0.0.1:8080/",
	})
	var r struct {
		Command string   `json:"command"`
		Curl    []string `json:"curl"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.Command, "dcide ") || len(r.Curl) != 1 || !strings.Contains(r.Curl[0], "http://127.0.0.1:8080/v1/systemone") {
		t.Errorf("command: %s", body)
	}
}

func TestBatch(t *testing.T) {
	srv, _ := newTest(t, nil)
	_, body := post(t, srv, "batch", map[string]any{
		"questions": json.RawMessage(`{"ok": {"type": "noul", "instructions": "yes?"}}`),
		"source":    "lines",
		"list":      "yes one\nno two\n\nyes three",
		"mark":      "yes",
		"threshold": 0.5,
	})
	ls := lines(t, body)
	var rows, marked int
	for _, l := range ls {
		if r, ok := l["row"]; ok {
			rows++
			var row struct{ Marked bool }
			_ = json.Unmarshal(r, &row)
			if row.Marked {
				marked++
			}
		}
	}
	if rows != 3 || marked != 2 || ls[len(ls)-1]["done"] == nil {
		t.Errorf("batch: %d rows, %d marked: %s", rows, marked, body)
	}
	// Its progress counts the three rows, blank lines left out.
	ps := progressLines(t, body)
	var most progress.Level
	for _, p := range ps {
		if len(p.Levels) > 0 && p.Levels[0].Done >= most.Done {
			most = p.Levels[0]
		}
	}
	if most.Unit != "row" || most.Total != 3 || most.Done != 3 || !ps[len(ps)-1].Done {
		t.Errorf("batch progress: %+v", ps)
	}
	// Marking needs exactly one yes-or-no question.
	resp, body := post(t, srv, "batch", map[string]any{
		"questions": json.RawMessage(`{"a": {"type": "noul", "instructions": "a"}, "b": {"type": "noul", "instructions": "b"}}`),
		"source":    "lines", "list": "x", "mark": "yes",
	})
	if resp.StatusCode != 400 {
		t.Errorf("mark with two questions: %d %s", resp.StatusCode, body)
	}
}

func TestTranscribe(t *testing.T) {
	srv, _ := newTest(t, nil)
	wav := filepath.Join(t.TempDir(), "tone.wav")
	writeWAV(t, wav, 16000)
	data, _ := os.ReadFile(wav)
	m := upload(t, srv, "tone.wav", data)
	_, body := post(t, srv, "transcribe", map[string]any{"inputs": []map[string]any{{"name": "tone.wav", "media": m["id"]}}})
	if !strings.Contains(string(body), `"item"`) || !strings.Contains(string(body), "seconds of sound") {
		t.Errorf("transcribe: %s", body)
	}
}

// writeWAV writes n samples of a tone, 16 kHz mono.
func writeWAV(t *testing.T, path string, n int) {
	t.Helper()
	var b bytes.Buffer
	data := make([]byte, 2*n)
	for i := range n {
		v := int16((i % 40) * 400)
		data[2*i], data[2*i+1] = byte(v), byte(v>>8)
	}
	le := func(v uint32, size int) {
		for i := range size {
			b.WriteByte(byte(v >> (8 * i)))
		}
	}
	b.WriteString("RIFF")
	le(uint32(36+len(data)), 4)
	b.WriteString("WAVEfmt ")
	le(16, 4)
	le(1, 2)
	le(1, 2)
	le(16000, 4)
	le(32000, 4)
	le(2, 2)
	le(16, 2)
	b.WriteString("data")
	le(uint32(len(data)), 4)
	b.Write(data)
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

const triage = `{"name": "triage", "start": "start", "nodes": [
 {"id": "start", "kind": "start", "next": "read"},
 {"id": "read", "kind": "ask", "questions": {"refund": {"type": "noul", "instructions": "Refund?"}}, "branches": [{"when": [{"ref": "refund", "is": "yes"}], "to": "refund"}], "next": "queue"},
 {"id": "refund", "kind": "end", "ending": "refund"},
 {"id": "queue", "kind": "end", "ending": "queue"}]}`

func TestFlowRun(t *testing.T) {
	srv, _ := newTest(t, nil)
	_, body := post(t, srv, "flows/run", map[string]any{"flow": json.RawMessage(triage), "inputs": []map[string]any{{"name": "text", "text": "yes refund"}}})
	ls := lines(t, body)
	steps := 0
	var run flow.Run
	for _, l := range ls {
		if l["step"] != nil {
			steps++
		}
		if r := l["run"]; r != nil {
			if err := json.Unmarshal(r, &run); err != nil {
				t.Fatal(err)
			}
		}
	}
	if steps != 3 || run.Ending != "refund" {
		t.Fatalf("run: %d steps, ending %q: %s", steps, run.Ending, body)
	}

	// Edit the answer at step 2 to no: the fork goes to the queue.
	_, body = post(t, srv, "flows/fork", map[string]any{"run": run, "step": 2, "answers": json.RawMessage(`{"refund": {"type": "noul", "noul": 0.1}}`)})
	var fork struct {
		Script []flow.Step `json:"script"`
	}
	if err := json.Unmarshal(body, &fork); err != nil || len(fork.Script) != 2 {
		t.Fatalf("fork: %s", body)
	}
	_, body = post(t, srv, "flows/run", map[string]any{"flow": json.RawMessage(triage), "inputs": []map[string]any{{"text": "yes refund"}}, "script": fork.Script, "parent": run.ID, "fork_step": 2})
	ls = lines(t, body)
	if err := json.Unmarshal(ls[len(ls)-1]["run"], &run); err != nil {
		t.Fatal(err)
	}
	if run.Ending != "queue" || run.Parent == "" || run.ForkStep != 2 {
		t.Errorf("forked run: ending %q parent %q step %d", run.Ending, run.Parent, run.ForkStep)
	}
}

func TestFlowRunHuman(t *testing.T) {
	srv, _ := newTest(t, nil)
	_, body := post(t, srv, "flows/run", map[string]any{"flow": json.RawMessage(triage), "inputs": []map[string]any{{"text": "yes refund"}}, "human": true})
	ls := lines(t, body)
	last := ls[len(ls)-1]
	var p struct {
		Node      string          `json:"node"`
		Questions json.RawMessage `json:"questions"`
		About     string          `json:"about"`
	}
	if err := json.Unmarshal(last["pending"], &p); err != nil || p.Node != "read" || !strings.Contains(p.About, "yes refund") {
		t.Fatalf("pending: %s", body)
	}
	var run flow.Run
	_ = json.Unmarshal(last["run"], &run)
	// The person says no.
	script := append(run.Steps, flow.Step{Node: "read", Kind: "ask", Answers: json.RawMessage(`{"refund": {"type": "noul", "noul": 0.0}}`), Edited: true})
	_, body = post(t, srv, "flows/run", map[string]any{"flow": json.RawMessage(triage), "inputs": []map[string]any{{"text": "yes refund"}}, "human": true, "script": script})
	ls = lines(t, body)
	last = ls[len(ls)-1]
	if last["pending"] != nil {
		t.Fatalf("still pending: %s", body)
	}
	_ = json.Unmarshal(last["run"], &run)
	if run.Ending != "queue" || run.Model != "you" {
		t.Errorf("human run: ending %q model %q", run.Ending, run.Model)
	}
}

func TestFlowSubflow(t *testing.T) {
	srv, _ := newTest(t, nil)
	parent := `{"name": "outer", "start": "s", "nodes": [
	 {"id": "s", "kind": "start", "next": "sub"},
	 {"id": "sub", "kind": "flow", "flow": "lib/triage.flow.json", "branches": [{"when": [{"ref": "ending", "is": "refund"}], "to": "money"}], "next": "other"},
	 {"id": "money", "kind": "end", "ending": "money"},
	 {"id": "other", "kind": "end", "ending": "other"}]}`
	_, body := post(t, srv, "flows/run", map[string]any{
		"flow": json.RawMessage(parent), "subflows": map[string]json.RawMessage{"triage.flow.json": json.RawMessage(triage)},
		"inputs": []map[string]any{{"text": "yes"}},
	})
	ls := lines(t, body)
	var run flow.Run
	_ = json.Unmarshal(ls[len(ls)-1]["run"], &run)
	if run.Ending != "money" {
		t.Errorf("sub-flow run: %q %s", run.Ending, run.Error)
	}
}

func TestFlowTest(t *testing.T) {
	srv, _ := newTest(t, nil)
	cases := []map[string]any{
		{"name": "yes", "inputs": []map[string]any{{"text": "yes"}}, "expect": "refund"},
		{"name": "no", "inputs": []map[string]any{{"text": "no"}}, "expect": "refund"},
	}
	_, body := post(t, srv, "flows/test", map[string]any{"flow": json.RawMessage(triage), "cases": cases})
	ls := lines(t, body)
	var rep flow.Report
	if err := json.Unmarshal(ls[len(ls)-1]["report"], &rep); err != nil {
		t.Fatalf("no report: %s", body)
	}
	if rep.Passed != 1 || rep.Failed != 1 || len(ls) != 3 {
		t.Errorf("report: %+v", rep)
	}
	// Against that report, nothing changed.
	_, body = post(t, srv, "flows/test", map[string]any{"flow": json.RawMessage(triage), "cases": cases, "prev": rep})
	ls = lines(t, body)
	if string(ls[len(ls)-1]["changes"]) != "[]" {
		t.Errorf("changes: %s", ls[len(ls)-1]["changes"])
	}
}

func TestFlowCheckAndEdit(t *testing.T) {
	srv, _ := newTest(t, nil)
	_, body := post(t, srv, "flows/check", map[string]any{"flow": json.RawMessage(triage)})
	var c struct {
		Runs    bool     `json:"runs"`
		Endings []string `json:"endings"`
	}
	if err := json.Unmarshal(body, &c); err != nil || !c.Runs || strings.Join(c.Endings, ",") != "queue,refund" && strings.Join(c.Endings, ",") != "refund,queue" {
		t.Errorf("check: %s", body)
	}
	// Add a rule wired from the ask node: it takes the first free way out.
	_, body = post(t, srv, "flows/edit", map[string]any{"op": "add", "flow": json.RawMessage(triage), "kind": "rule", "id": "start"})
	var e struct {
		Flow flow.Flow `json:"flow"`
		ID   string    `json:"id"`
	}
	if err := json.Unmarshal(body, &e); err != nil || e.ID == "" || e.Flow.Node(e.ID) == nil {
		t.Fatalf("add: %s", body)
	}
	// Rename it, then remove it.
	b, _ := json.Marshal(e.Flow)
	_, body = post(t, srv, "flows/edit", map[string]any{"op": "rename", "flow": json.RawMessage(b), "id": e.ID, "to": "gate"})
	if !strings.Contains(string(body), `"gate"`) {
		t.Errorf("rename: %s", body)
	}
	if resp, _ := post(t, srv, "flows/edit", map[string]any{"op": "rename", "flow": json.RawMessage(b), "id": e.ID, "to": "has space"}); resp.StatusCode != 400 {
		t.Errorf("rename to a bad id: %d", resp.StatusCode)
	}
	_, body = post(t, srv, "flows/edit", map[string]any{"op": "remove", "flow": json.RawMessage(b), "id": e.ID})
	if strings.Contains(string(body), `"`+e.ID+`"`) {
		t.Errorf("remove: %s", body)
	}
	if resp, _ := post(t, srv, "flows/edit", map[string]any{"op": "explode", "flow": json.RawMessage(b)}); resp.StatusCode != 400 {
		t.Errorf("unknown op: %d", resp.StatusCode)
	}
}

func TestFlowExportAndExamples(t *testing.T) {
	srv, _ := newTest(t, nil)
	for _, f := range []string{"svg", "dot", "text"} {
		resp, body := post(t, srv, "flows/export", map[string]any{"flow": json.RawMessage(triage), "format": f})
		if resp.StatusCode != 200 || len(body) == 0 {
			t.Errorf("export %s: %d", f, resp.StatusCode)
		}
		if f == "svg" && !strings.Contains(resp.Header.Get("Content-Security-Policy"), "sandbox") {
			t.Errorf("an SVG export is served without a sandbox")
		}
	}
	_, body := get(t, srv, "/ui/api/examples")
	var ex []struct {
		Name  string   `json:"name"`
		Flow  string   `json:"flow"`
		Files []string `json:"files"`
	}
	if err := json.Unmarshal(body, &ex); err != nil || len(ex) == 0 {
		t.Fatalf("examples: %s", body)
	}
	resp, body := get(t, srv, "/ui/api/examples/"+ex[0].Name+"/"+ex[0].Flow)
	if resp.StatusCode != 200 {
		t.Fatalf("example flow: %d", resp.StatusCode)
	}
	if _, err := flow.Parse(body); err != nil {
		t.Errorf("example flow: %v", err)
	}
	if resp, _ := get(t, srv, "/ui/api/examples/../../etc/passwd"); resp.StatusCode == 200 {
		t.Errorf("an example path left the examples")
	}
}

func TestFromQuestionsAndCompare(t *testing.T) {
	srv, _ := newTest(t, nil)
	_, body := post(t, srv, "flows/from-questions", map[string]any{"questions": json.RawMessage(`{"refund": {"type": "noul", "instructions": "r"}, "topic": {"type": "choice", "instructions": "t", "criteria": {"a": null, "b": null}}}`), "inputs": []map[string]any{{"text": "hi"}}})
	f, err := flow.Parse(body)
	if err != nil || f.Name != "refund-topic" || f.Err() != nil {
		t.Fatalf("from questions: %v %s", err, body)
	}
	a := flow.Run{ID: "a", Steps: []flow.Step{{Node: "s", Kind: "start", Next: "x"}}, Ending: "x"}
	b := flow.Run{ID: "b", Steps: []flow.Step{{Node: "s", Kind: "start", Next: "y"}}, Ending: "y"}
	_, body = post(t, srv, "runs/compare", map[string]any{"a": a, "b": b})
	if !strings.Contains(string(body), "- ") || !strings.Contains(string(body), "+ ") {
		t.Errorf("compare: %s", body)
	}
}

func TestModelsLoad(t *testing.T) {
	srv, f := newTest(t, nil)
	_, body := get(t, srv, "/ui/api/models")
	if !strings.Contains(string(body), `"loaded":true`) {
		t.Errorf("models: %s", body)
	}
	resp, body := post(t, srv, "models/load", map[string]any{"model": "d1-3B", "device": "cpu"})
	if resp.StatusCode != http.StatusAccepted || len(f.loads) != 1 || f.loads[0] != "d1-3B/cpu" {
		t.Errorf("load: %d %s %v", resp.StatusCode, body, f.loads)
	}
	if resp, _ := post(t, srv, "models/load", map[string]any{"model": "nope"}); resp.StatusCode != http.StatusConflict {
		t.Errorf("load nope: %d", resp.StatusCode)
	}
	if resp, _ := post(t, srv, "models/load", map[string]any{}); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("load nothing: %d", resp.StatusCode)
	}
}

func TestModelsLoadOffWithoutTheFlag(t *testing.T) {
	f := newFake(t)
	m := f.web()
	m.Load, m.CancelLoad = nil, nil
	srv := httptest.NewServer(New(Options{Version: "test", Model: m}))
	t.Cleanup(srv.Close)
	for _, p := range []string{"models/load", "models/cancel"} {
		resp, body := post(t, srv, p, map[string]any{"model": "d1-3B"})
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "--http-allow-model-changes") {
			t.Errorf("%s: %d %s", p, resp.StatusCode, body)
		}
	}
	_, body := get(t, srv, "/ui/api/info")
	var info map[string]any
	_ = json.Unmarshal(body, &info)
	if info["load"] != false || info["converters"] != false {
		t.Errorf("info: load %v, converters %v", info["load"], info["converters"])
	}
	if len(f.loads) != 0 {
		t.Errorf("loaded %v", f.loads)
	}
}

func TestUploadRefusesConverterFiles(t *testing.T) {
	srv, _ := newTest(t, nil)
	for _, name := range []string{"report.pdf", "old.DOC", "sheet.xls", "notes.odt"} {
		resp, err := http.Post(srv.URL+"/ui/api/media?name="+name, "application/octet-stream", strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnsupportedMediaType || !strings.Contains(string(body), "--http-allow-converters") {
			t.Errorf("%s: %d %s", name, resp.StatusCode, body)
		}
	}
	// What dcide reads itself is taken.
	upload(t, srv, "memo.docx", []byte("PK"))

	h := New(Options{Version: "test", Model: newFake(t).web(), Converters: true})
	srv2 := httptest.NewServer(h)
	t.Cleanup(func() { srv2.Close(); _ = h.Close() })
	upload(t, srv2, "report.pdf", []byte("%PDF-1.4"))
}

func TestMediaStoreLimits(t *testing.T) {
	s := newMediaStore(1 << 20)
	s.maxFiles, s.ttl = 2, time.Hour
	t.Cleanup(func() { _ = s.close() })
	var ids []string
	for i := range 3 {
		m, err := s.add(fmt.Sprintf("f%d.txt", i), strings.NewReader("hello"), 100)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.ID)
		time.Sleep(time.Millisecond)
	}
	if _, ok := s.get(ids[0]); ok {
		t.Error("the oldest of three kept past MaxFiles 2")
	}
	if _, ok := s.get(ids[2]); !ok {
		t.Error("the newest was removed")
	}
	s.mu.Lock()
	s.files[ids[2]].used = time.Now().Add(-2 * time.Hour)
	s.mu.Unlock()
	if _, ok := s.get(ids[2]); ok {
		t.Error("a file unused past the TTL is still served")
	}
}

func TestBatchItemCap(t *testing.T) {
	f := newFake(t)
	h := New(Options{Version: "test", Model: f.web(), MaxItems: 2})
	srv := httptest.NewServer(h)
	t.Cleanup(func() { srv.Close(); _ = h.Close() })
	resp, body := post(t, srv, "batch", map[string]any{
		"questions": json.RawMessage(`{"q": {"type": "noul", "instructions": "Q?"}}`),
		"source":    "lines", "list": "a\nb\nc\n",
	})
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("three items past a cap of two: %d %s", resp.StatusCode, body)
	}
}

// TestMediaText is a document's text as the page previews it.
func TestMediaText(t *testing.T) {
	srv, _ := newTest(t, nil)
	doc, err := os.ReadFile(filepath.Join("..", "flow", "examples", "grade-memo", "memos", "move-to-annual.docx"))
	if err != nil {
		t.Fatal(err)
	}
	m := upload(t, srv, "memo.docx", doc)
	resp, body := get(t, srv, "/ui/api/media/"+m["id"].(string)+"/text")
	var got struct {
		Text string `json:"text"`
		Cut  bool   `json:"cut"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &got) != nil || !strings.Contains(got.Text, "annual") || got.Cut {
		t.Errorf("text: %d %.300s", resp.StatusCode, body)
	}
	m = upload(t, srv, "broken.docx", []byte("not a zip"))
	if resp, body := get(t, srv, "/ui/api/media/"+m["id"].(string)+"/text"); resp.StatusCode != http.StatusUnprocessableEntity || strings.Contains(string(body), "dcide-web-") {
		t.Errorf("broken: %d %s", resp.StatusCode, body)
	}
	m = upload(t, srv, "note.txt", []byte("hello"))
	if resp, _ := get(t, srv, "/ui/api/media/"+m["id"].(string)+"/text"); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("not a document: %d", resp.StatusCode)
	}
	if resp, _ := get(t, srv, "/ui/api/media/nope/text"); resp.StatusCode != http.StatusGone {
		t.Errorf("gone: %d", resp.StatusCode)
	}
}

// TestFlowRunItem runs a node that reads "item" over an upload, in a batch.
func TestFlowRunItem(t *testing.T) {
	srv, _ := newTest(t, nil)
	m := upload(t, srv, "mail.txt", []byte("yes refund"))
	f := json.RawMessage(strings.Replace(triage, `"kind": "ask",`, `"kind": "ask", "inputs": ["item"],`, 1))
	_, body := post(t, srv, "flows/run", map[string]any{"flow": f, "batch": "b1", "inputs": []map[string]any{{"name": "mail.txt", "media": m["id"], "item": true}}})
	ls := lines(t, body)
	var run flow.Run
	if err := json.Unmarshal(ls[len(ls)-1]["run"], &run); err != nil {
		t.Fatal(err)
	}
	if run.Error != "" || run.Ending != "refund" || run.Batch != "b1" || !run.Inputs[0].Item {
		t.Errorf("run: %s", body)
	}
}

const eachFlow = `{"name": "outer", "start": "s", "outputs": {"n.json": {"value": "vars.got"}}, "nodes": [
 {"id": "s", "kind": "start", "next": "scan"},
 {"id": "scan", "kind": "each", "over": "inputs", "flow": "triage.flow.json", "collect": "got", "on_error": "skip", "branches": [{"when": [{"ref": "count", "above": 1}], "to": "many"}], "next": "few"},
 {"id": "many", "kind": "end"}, {"id": "few", "kind": "end"}]}`

func TestFlowEach(t *testing.T) {
	srv, _ := newTest(t, nil)
	id := upload(t, srv, "a.txt", []byte("yes"))["id"]
	req := map[string]any{
		"flow": json.RawMessage(eachFlow), "subflows": map[string]json.RawMessage{"triage.flow.json": json.RawMessage(triage)},
		"inputs": []map[string]any{{"media": id, "name": "a.txt"}, {"media": upload(t, srv, "b.txt", []byte("no"))["id"], "name": "b.txt"}},
	}
	_, body := post(t, srv, "flows/run", req)
	ls := lines(t, body)
	var run flow.Run
	_ = json.Unmarshal(ls[len(ls)-1]["run"], &run)
	if run.Ending != "many" || len(run.Steps) != 3 || len(run.Steps[1].Runs) != 2 || run.Steps[1].Runs[0].ItemName() != "a.txt" || run.Steps[1].Runs[0].Ending != "refund" || !strings.Contains(run.Outputs["n.json"], "refund") {
		t.Fatalf("run: %s", body)
	}
	for _, r := range run.Steps[1].Runs {
		if len(r.Inputs) != 1 || r.Inputs[0].Path != "" {
			t.Errorf("an item's inputs say where they were uploaded: %+v", r.Inputs)
		}
	}
	// A person is asked in the flow it runs, once: not again a file.
	req["human"] = true
	_, body = post(t, srv, "flows/run", req)
	if n := strings.Count(string(body), `"pending"`); n != 1 || !strings.Contains(string(body), `"node":"scan/read"`) {
		t.Errorf("pending %d times: %s", n, body)
	}

	_, body = post(t, srv, "flows/test", map[string]any{"flow": json.RawMessage(eachFlow), "subflows": req["subflows"], "cases": []map[string]any{
		{"name": "fixed", "inputs": []map[string]any{{"text": "x"}}, "answers": map[string]any{"scan/read": map[string]any{"refund": 0.9}}, "expect": "few", "assert": []string{`runs("scan")[0].ending == "refund"`, "len(vars.got) == 2"}},
	}})
	if !strings.Contains(string(body), "not so: len(vars.got) == 2") || strings.Contains(string(body), `not so: runs`) {
		t.Errorf("assertions: %s", body)
	}
}

// lastRun is the run a stream ends with.
func lastRun(t *testing.T, body []byte) flow.Run {
	t.Helper()
	ls := lines(t, body)
	var run flow.Run
	if err := json.Unmarshal(ls[len(ls)-1]["run"], &run); err != nil {
		t.Fatalf("no run: %s", body)
	}
	return run
}

// TestFlowMissingSubflow says which flows a flow needs when it is checked,
// not once it runs, and takes one that has them in it.
func TestFlowMissingSubflow(t *testing.T) {
	srv, _ := newTest(t, nil)
	b, err := os.ReadFile(filepath.Join("..", "flow", "examples", "review-repo-bundle", "review-repo-bundle.flow.json"))
	if err != nil {
		t.Fatal(err)
	}
	var whole, bare map[string]json.RawMessage
	if err := errors.Join(json.Unmarshal(b, &whole), json.Unmarshal(b, &bare)); err != nil {
		t.Fatal(err)
	}
	delete(bare, "subflows")
	var got struct {
		Runs    bool
		Missing []string
		Issues  []flow.Issue
	}
	check := func(body map[string]any) {
		t.Helper()
		got.Missing, got.Issues = nil, nil
		if _, out := post(t, srv, "flows/check", body); json.Unmarshal(out, &got) != nil {
			t.Fatalf("%s", out)
		}
	}
	check(map[string]any{"flow": bare})
	if got.Runs || !slices.Equal(got.Missing, []string{"scan.flow.json", "recheck.flow.json"}) || got.Issues[0].Node == "" {
		t.Errorf("without them: %+v", got)
	}
	check(map[string]any{"flow": bare, "subflows": whole["subflows"]})
	if !got.Runs || got.Missing != nil {
		t.Errorf("beside it: %+v", got)
	}
	check(map[string]any{"flow": whole})
	if !got.Runs || got.Missing != nil {
		t.Errorf("in it: %+v", got)
	}
	_, out := post(t, srv, "flows/run", map[string]any{"flow": whole, "inputs": []map[string]any{{"text": "yes"}}})
	if run := lastRun(t, out); run.Error != "" || run.Ending == "" || len(run.Flow.Subflows) != 2 {
		t.Errorf("run: %q %s", run.Ending, run.Error)
	}
	_, out = post(t, srv, "flows/run", map[string]any{"flow": bare, "inputs": []map[string]any{{"text": "yes"}}})
	if run := lastRun(t, out); !strings.Contains(run.Error, "missing sub-flow scan.flow.json") || len(run.Steps) > 0 {
		t.Errorf("run without them: %q after %d steps", run.Error, len(run.Steps))
	}
}
