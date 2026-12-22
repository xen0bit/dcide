package daemon

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/xen0bit/dcide/internal/activity"
	"github.com/xen0bit/dcide/internal/fakemodel"
)

func TestActivityOverTheSocket(t *testing.T) {
	r := start(t, nil)
	r.waitReady(t)
	ctx := context.Background()
	s := activity.Session{ID: "s", Agent: "test", Connected: true}
	c := &activity.Call{ID: "c", Tool: "ask", Session: s, Inputs: []activity.Input{{Name: "p", Data: []byte("bytes")}, {Name: "f", Path: "/x"}}}
	if err := r.c.PublishActivity(ctx, []activity.Update{{Call: "c", Start: c}}); err != nil {
		t.Fatal(err)
	}
	lines, watched := make(chan activity.Line, 16), make(chan error, 1)
	go func() { watched <- r.c.WatchActivity(ctx, func(l activity.Line) { lines <- l }) }()
	if l := <-lines; l.Snapshot == nil || len(l.Snapshot.Calls) != 1 {
		t.Fatalf("first %+v", l)
	}
	if err := r.c.PublishActivity(ctx, []activity.Update{{Call: "c", End: &activity.End{State: activity.Done}}}); err != nil {
		t.Fatal(err)
	}
	if l := <-lines; l.Update == nil || l.Update.End == nil {
		t.Fatalf("then %+v", l)
	}
	if b, err := r.c.ActivityInput(ctx, "c", 0); err != nil || string(b) != "bytes" {
		t.Errorf("%q, %v", b, err)
	}
	for _, i := range []int{1, 2} {
		if _, err := r.c.ActivityInput(ctx, "c", i); err == nil {
			t.Errorf("input %d was given", i)
		}
	}
	if err := r.c.ClearActivity(ctx); err != nil {
		t.Fatal(err)
	}
	if l := <-lines; l.Snapshot == nil || len(l.Snapshot.Calls) != 0 {
		t.Errorf("after clearing %+v", l)
	}

	// Watching holds up neither the end of the daemon nor the watcher.
	if err := r.c.Unload(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-watched:
		if !errors.Is(err, ErrNotRunning) {
			t.Errorf("the watch ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the daemon did not stop with a watcher")
	}
}

func TestWatchingKeepsNoIdleDaemon(t *testing.T) {
	r := start(t, func(c *Config, _ *fakemodel.Model) { c.IdleTimeout = 300 * time.Millisecond })
	r.waitReady(t)
	done := make(chan error, 1)
	go func() { done <- r.c.WatchActivity(context.Background(), func(activity.Line) {}) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a watcher kept an idle daemon loaded")
	}
}

func TestActivityOfAnOlderDaemon(t *testing.T) {
	if err := noActivity(&statusError{http.StatusNotFound, "404 Not Found"}); !errors.Is(err, ErrNoActivity) {
		t.Errorf("%v", err)
	}
}

func TestActivityOnThePage(t *testing.T) {
	off := startWeb(t, HTTPConfig{}, 0)
	if off.m.Activity != nil || off.waitReady(t).WebActivity {
		t.Error("the page was given agents' work without --http-activity")
	}
	on := startWeb(t, HTTPConfig{Activity: true}, 0)
	if on.m.Activity == nil || !on.waitReady(t).WebActivity {
		t.Error("--http-activity gave the page nothing")
	}
	// Not over HTTP but on the page: the socket's endpoints are its own.
	if r := call(t, "GET", on.base+"/v1/activity", nil, nil); r.code != http.StatusNotFound {
		t.Errorf("GET /v1/activity over HTTP: %d", r.code)
	}
	for _, c := range []HTTPConfig{{Addr: "127.0.0.1:1", Web: true, Public: true, Activity: true}, {Addr: "127.0.0.1:1", Activity: true}} {
		if c.Check() == nil {
			t.Errorf("%+v was let through", c)
		}
	}
}
