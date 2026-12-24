package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xen0bit/dcide/internal/activity"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/fakemodel"
	"github.com/xen0bit/dcide/internal/session"
)

// watchedServer is a server on a model of its own, with its calls on a feed.
func watchedServer(t *testing.T, base string, local bool) (*mcp.ClientSession, *activity.Feed) {
	t.Helper()
	f := activity.NewFeed()
	b := NewLocalBackend(session.DaemonNever, "", "", "test", fakeOpeners(&fakemodel.Model{}))
	t.Cleanup(b.Close)
	return connectOpts(t, Options{Backend: b, Local: local, Base: base, Activity: f}, nil), f
}

func last(t *testing.T, f *activity.Feed) *activity.Call {
	t.Helper()
	s := f.Snapshot()
	if len(s.Calls) == 0 {
		t.Fatal("no call was published")
	}
	return s.Calls[len(s.Calls)-1]
}

var yesQuestion = map[string]any{"ok": map[string]any{"type": "noul", "instructions": "Is it yes?"}}

func TestAsksArePublished(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	cs, f := watchedServer(t, dir, true)
	for end := time.Now().Add(5 * time.Second); len(f.Snapshot().Sessions) == 0 && time.Now().Before(end); time.Sleep(time.Millisecond) {
	}
	if s := f.Snapshot().Sessions; len(s) != 1 || s[0].Agent != "test-agent" || s[0].Folder != dir || !s[0].Connected {
		t.Fatalf("connecting published %+v", s)
	}
	call(t, cs, "ask", map[string]any{"questions": yesQuestion, "text": "yes"}, false)
	c := last(t, f)
	if c.Tool != "ask" || c.State != activity.Done || !strings.Contains(string(c.Questions), "Is it yes?") || c.Inputs[0].Text != "yes" ||
		c.Items[0].State != activity.Done || !strings.Contains(string(c.Items[0].Answers), `"noul"`) {
		t.Errorf("%+v", c)
	}
	if len(f.Snapshot().Sessions) != 1 {
		t.Errorf("one agent has the sessions %+v", f.Snapshot().Sessions)
	}

	for _, n := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(n), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	call(t, cs, "ask_each", map[string]any{"questions": yesQuestion, "paths": []string{"*.txt"}}, false)
	c = last(t, f)
	if len(c.Items) != 2 || len(c.Inputs) != 2 || c.Inputs[1].Path != filepath.Join(dir, "b.txt") {
		t.Fatalf("%+v", c)
	}
	for i, it := range c.Items {
		if it.State != activity.Done || len(it.Inputs) != 1 || it.Inputs[0] != i || len(it.Answers) == 0 {
			t.Errorf("item %d: %+v", i, it)
		}
	}

	call(t, cs, "ask", map[string]any{"questions": map[string]any{"ok": map[string]any{"type": "guess"}}, "text": "x"}, true)
	if c = last(t, f); c.State != activity.Failed || c.Error == "" {
		t.Errorf("a refused call was published as %+v", c)
	}
	before := len(f.Snapshot().Calls)
	call(t, cs, "dcide_status", nil, false)
	if len(f.Snapshot().Calls) != before {
		t.Error("dcide_status was published")
	}
}

func TestFlowsArePublished(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	cs, f := watchedServer(t, dir, true)
	sub := `{"name":"sub","start":"s","nodes":[{"id":"s","kind":"start","next":"e"},{"id":"e","kind":"end","ending":"ok"}]}`
	fl := `{"name":"parent","start":"s","nodes":[{"id":"s","kind":"start","next":"q"},` +
		`{"id":"q","kind":"ask","questions":{"ok":{"type":"noul","instructions":"Yes?"}},"next":"f"},` +
		`{"id":"f","kind":"flow","flow":"sub.flow.json","next":"e"},{"id":"e","kind":"end","ending":"done"}]}`
	callRawOnly(t, cs, "flow_run", `{"flow_json":`+fl+`,"subflows":{"sub.flow.json":`+sub+`},"text":"hello"}`, false)
	c := last(t, f)
	it := c.Items[0]
	if len(c.Flows) != 1 || c.Flows[0].Path != "" || c.Flows[0].Flow.Subflows["sub.flow.json"] == nil || len(it.Steps) != 4 || it.Ending != "done" || it.State != activity.Done {
		t.Fatalf("%+v", c)
	}
	if r := c.Run(it); r == nil || r.Ending != "done" || len(r.Inputs) != 1 || r.Inputs[0].Text != "hello" {
		t.Errorf("as a run: %+v", r)
	}
	// One that would not run, and one that is no flow, are seen too.
	callRawOnly(t, cs, "flow_check", `{"flow_json":{"name":"broken","start":"s","nodes":[{"id":"s","kind":"start","next":"nowhere"}]}}`, false)
	if c = last(t, f); len(c.Flows) != 1 || c.Flows[0].Flow == nil || c.Flows[0].Runs() || len(c.Flows[0].Issues) == 0 {
		t.Errorf("%+v", c)
	}

	for n, s := range map[string]string{
		"p.flow.json": fl, "sub.flow.json": sub,
		"p.tests.json": `{"flow":"p.flow.json","cases":[{"name":"one","inputs":[{"text":"a"}],"expect":"done"},{"name":"two","inputs":[{"text":"b"}],"expect":"other"}]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	call(t, cs, "flow_test", map[string]any{"paths": []string{"p.tests.json"}, "history": false}, false)
	c = last(t, f)
	if len(c.Items) != 2 || !c.Items[0].Pass || c.Items[1].Pass || c.Items[1].Expect != "other" || len(c.Items[1].Steps) != 4 || c.Flows[0].Path != filepath.Join(dir, "p.flow.json") {
		b, _ := json.Marshal(c)
		t.Errorf("%s", b)
	}
}

func TestRemoteCallsNameNoFile(t *testing.T) {
	isolate(t)
	cs, f := watchedServer(t, t.TempDir(), false)
	fl := `{"name":"x","start":"s","inputs":[{"path":"/etc/hostname"}],"nodes":[{"id":"s","kind":"start","next":"e"},{"id":"e","kind":"end","ending":"ok"}]}`
	callRawOnly(t, cs, "flow_run", `{"flow_json":`+fl+`,"text":"t"}`, false)
	callRawOnly(t, cs, "flow_run", `{"flow_json":`+fl+`,"inputs":[{"path":"/etc/hostname"}]}`, true)
	for _, c := range f.Snapshot().Calls {
		for _, in := range c.Inputs {
			if in.Path != "" {
				t.Errorf("a caller elsewhere had %s offered to watchers", in.Path)
			}
		}
	}
}

func TestPublisherReachesTheDaemon(t *testing.T) {
	isolate(t)
	p, err := NewPublisher("")
	if err != nil {
		t.Fatal(err)
	}
	// What is published with no daemon waits for one.
	s := activity.Session{ID: "s", Agent: "early", Connected: true, TTL: sessionTTL}
	p.Publish(activity.Update{Session: &s})
	time.Sleep(50 * time.Millisecond)
	fake := &fakemodel.Model{}
	serveFake(t, fake, nil)
	b := NewLocalBackend(session.DaemonAuto, "", "", "test", session.Openers{})
	t.Cleanup(b.Close)
	cs := connectOpts(t, Options{Backend: b, Local: true, Activity: p}, nil)
	call(t, cs, "ask", map[string]any{"questions": yesQuestion, "text": "yes"}, false)
	p.Close()

	paths, _ := daemon.Resolve("")
	c := daemon.NewClient(paths)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var got activity.Snapshot
	_ = c.WatchActivity(ctx, func(l activity.Line) { got = *l.Snapshot; cancel() })
	if len(got.Calls) != 1 || got.Calls[0].State != activity.Done || len(got.Sessions) != 2 {
		t.Fatalf("the daemon holds %+v", got)
	}
	for _, s := range got.Sessions {
		if s.Connected {
			t.Errorf("%s has gone, but is shown connected", s.Agent)
		}
	}
}

func TestNobodyWatchingIsNoFailure(t *testing.T) {
	isolate(t)
	p, err := NewPublisher("")
	if err != nil {
		t.Fatal(err)
	}
	stage := "x"
	for range 3 * maxPending {
		p.Publish(activity.Update{Call: "c", Stage: &stage})
	}
	if n := len(p.pending); n > maxPending {
		t.Errorf("%d updates wait for a daemon", n)
	}
	began := time.Now()
	if p.Close(); time.Since(began) > 5*time.Second {
		t.Error("closing waited for a daemon that is not there")
	}
}

func TestWatchOf(t *testing.T) {
	if w := WatchOf(&daemon.Status{HTTP: "0.0.0.0:8080", Web: true, WebActivity: true}); w.URL != "http://localhost:8080/ui/#agent" {
		t.Errorf("%+v", w)
	}
	if w := WatchOf(&daemon.Status{HTTP: "127.0.0.1:8080", Web: true}); w.URL != "" || !strings.Contains(w.Note, "--http-activity") {
		t.Errorf("%+v", w)
	}
}
