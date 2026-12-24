package activity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xen0bit/dcide/internal/flow"
)

func start(id string) Update {
	return Update{Call: id, Start: &Call{ID: id, Tool: "ask", Session: Session{ID: "s", Agent: "test", Connected: true}, Started: time.Now(), State: Running, Items: []Item{{State: Waiting, Name: "a", Inputs: []int{0}}}}}
}

func end(id string) Update { return Update{Call: id, End: &End{State: Done, Seconds: 1}} }

// watch follows f on a goroutine; got returns what it holds now.
func watch(t *testing.T, f *Feed) (got func() Snapshot, stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	var s Snapshot
	first, done := make(chan struct{}), make(chan error, 1)
	var once sync.Once
	go func() {
		done <- f.Watch(ctx, func(ls ...Line) error {
			mu.Lock()
			defer mu.Unlock()
			for _, l := range ls {
				if l.Snapshot != nil {
					s = *l.Snapshot
				}
				if l.Update != nil {
					s.Apply(*l.Update)
				}
			}
			once.Do(func() { close(first) })
			return nil
		})
	}()
	<-first
	t.Cleanup(cancel)
	return func() Snapshot { mu.Lock(); defer mu.Unlock(); return s }, func() error { cancel(); return <-done }
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("never: %s", what)
}

func TestWatchersSeeWhatTheFeedHolds(t *testing.T) {
	f := NewFeed()
	f.Publish(start("before"))
	got, _ := watch(t, f)
	if s := got(); len(s.Calls) != 1 || len(s.Sessions) != 1 {
		t.Fatalf("a late watcher was sent %+v", s)
	}
	f.Publish(start("c"),
		Update{Call: "c", Item: &Item{I: 0, State: Running}},
		Update{Call: "c", Step: &StepAt{Step: flow.Step{Node: "n1"}}},
		Update{Call: "c", Step: &StepAt{Step: flow.Step{Node: "n2"}}},
		Update{Call: "c", Model: "m"},
		Update{Call: "c", Item: &Item{I: 0, State: Done, Answers: json.RawMessage(`{"a":1}`)}},
		end("c"), end("before"),
		Update{Call: "nobody", End: &End{State: Done}})
	eventually(t, "both watcher and feed at the end", func() bool {
		s := got()
		return len(s.Calls) == 2 && s.Calls[0].Over() && s.Calls[1].Over()
	})
	if a, b := got(), f.Snapshot(); !reflect.DeepEqual(a, b) {
		t.Errorf("the watcher has %+v, the feed %+v", a, b)
	}
	c := got().Calls[1]
	it := c.Items[0]
	if it.Name != "a" || len(it.Steps) != 2 || len(it.Inputs) != 1 || c.Model != "m" || string(it.Answers) != `{"a":1}` {
		t.Errorf("the item is %+v of %+v", it, c)
	}
	// An item its call never came to ended with it.
	if got().Calls[0].Items[0].State != Cancelled {
		t.Errorf("a waiting item outlived its call: %+v", got().Calls[0].Items[0])
	}
}

func TestApplyLeavesWhatWasHandedOut(t *testing.T) {
	var s Snapshot
	s.Apply(start("c"))
	old, calls := s.Calls[0], s.Calls
	s.Apply(Update{Call: "c", Step: &StepAt{Step: flow.Step{Node: "n"}}})
	s.Apply(end("c"))
	if old.State != Running || len(old.Items[0].Steps) != 0 || calls[0] != old {
		t.Errorf("a call handed out changed: %+v", old)
	}
}

func TestSlowWatcherHoldsNobodyUp(t *testing.T) {
	f := NewFeed()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stuck, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	snapshots := 0
	var s Snapshot
	go func() {
		_ = f.Watch(ctx, func(ls ...Line) error {
			once.Do(func() { close(stuck); <-release })
			mu.Lock()
			defer mu.Unlock()
			for _, l := range ls {
				if l.Snapshot != nil {
					snapshots++
					s = *l.Snapshot
				}
				if l.Update != nil {
					s.Apply(*l.Update)
				}
			}
			return nil
		})
	}()
	<-stuck
	f.Publish(start("c"))
	stage := ""
	for i := range 3 * maxBehind {
		stage = fmt.Sprint(i)
		f.Publish(Update{Call: "c", Stage: &stage}) // must return, though nobody reads
	}
	close(release)
	eventually(t, "the slow watcher caught up afresh", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return snapshots == 2 && len(s.Calls) == 1 && s.Calls[0].Stage == stage
	})
}

func TestFeedIsBounded(t *testing.T) {
	f := NewFeed()
	f.Publish(start("running"))
	for i := range maxCalls + 20 {
		id := fmt.Sprint(i)
		f.Publish(start(id), end(id))
	}
	s := f.Snapshot()
	if len(s.Calls) != maxCalls || s.Calls[0].ID != "running" || s.Dropped != 21 {
		t.Errorf("%d calls, the first %s, %d dropped", len(s.Calls), s.Calls[0].ID, s.Dropped)
	}
	// By size too.
	big := func(id string) Update {
		u := start(id)
		u.Start.Inputs = []Input{{Name: "b", Data: make([]byte, 30<<20)}}
		return u
	}
	for i := range 8 {
		id := "big" + fmt.Sprint(i)
		f.Publish(big(id), end(id))
	}
	if f.total > maxBytes {
		t.Errorf("the feed takes %d bytes", f.total)
	}
	if _, err := f.Input("big0", 0); !errors.Is(err, ErrNoInput) {
		t.Errorf("a call let go still has its input: %v", err)
	}
	f.Publish(end("running"))
	f.Clear()
	if s := f.Snapshot(); len(s.Calls) != 0 || f.total != 0 || len(f.data) != 0 {
		t.Errorf("after Clear: %d calls, %d bytes, %d held", len(s.Calls), f.total, len(f.data))
	}
}

func TestInputs(t *testing.T) {
	f := NewFeed()
	long := strings.Repeat("x", inlineText+1)
	u := start("c")
	u.Start.Inputs = []Input{{Name: "pic", Data: []byte{1, 2}}, {Name: "long", Text: long}, {Name: "short", Text: "hi"}, {Name: "file", Path: "/a/b.png"}, {Name: "huge", Data: make([]byte, maxInput+1)}}
	f.Publish(u)
	c := f.Snapshot().Calls[0]
	if c.Inputs[0].Data != nil || !c.Inputs[0].Held || c.Inputs[1].Text != "" || !c.Inputs[1].Held || c.Inputs[2].Text != "hi" {
		t.Errorf("watchers are sent %+v", c.Inputs[:3])
	}
	for i, want := range []string{"\x01\x02", long, "hi"} {
		if in, err := f.Input("c", i); err != nil || string(in.Data) != want {
			t.Errorf("input %d: %d bytes, %v", i, len(in.Data), err)
		}
	}
	if in, err := f.Input("c", 3); err != nil || in.Path != "/a/b.png" {
		t.Errorf("the file: %+v, %v", in, err)
	}
	for _, i := range []int{-1, 4, 5} {
		if _, err := f.Input("c", i); err == nil {
			t.Errorf("input %d was given", i)
		}
	}
}

func TestSessionsGo(t *testing.T) {
	f := NewFeed()
	now := time.Now()
	f.now = func() time.Time { return now }
	s := Session{ID: "s", Agent: "test", Connected: true, TTL: 45}
	f.Publish(Update{Session: &s}, start("c"))
	f.Publish(Update{Session: &s})
	now = now.Add(40 * time.Second)
	f.Publish(Update{Session: &s})
	now = now.Add(40 * time.Second)
	if f.Sweep(); !f.Snapshot().Sessions[0].Connected {
		t.Error("a session heard of 40 s ago was taken for gone")
	}
	now = now.Add(10 * time.Second)
	f.Sweep()
	if got := f.Snapshot(); got.Sessions[0].Connected || got.Calls[0].State != Cancelled {
		t.Errorf("a silent session: %+v, its call %s", got.Sessions[0], got.Calls[0].State)
	}
}

func TestCloseEndsWatchers(t *testing.T) {
	f := NewFeed()
	done := make(chan error, 1)
	first := make(chan struct{}, 8)
	go func() {
		done <- f.Watch(context.Background(), func(...Line) error { first <- struct{}{}; return nil })
	}()
	<-first
	f.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Watch outlived its feed")
	}
	if err := f.Watch(context.Background(), nil); err != nil {
		t.Error(err)
	}
	f.Publish(start("late")) // and does nothing
}

func TestAfterARestart(t *testing.T) {
	a, b := NewFeed(), NewFeed()
	a.Publish(start("old"), start("both"))
	b.Publish(start("both"), start("new"))
	s := b.Snapshot().After(a.Snapshot())
	if len(s.Calls) != 3 || s.Calls[0].ID != "old" || s.Calls[0].State != Cancelled || s.Calls[1].State != Running {
		t.Errorf("%+v", s.Calls)
	}
	if same := b.Snapshot().After(b.Snapshot()); len(same.Calls) != 2 {
		t.Errorf("the same feed again has %d calls", len(same.Calls))
	}
}

func TestRedacted(t *testing.T) {
	fl := &flow.Flow{Name: "f", Inputs: []flow.Input{{Path: "/home/someone/x/a.png"}, {Path: "b.png"}}}
	fl.Subflows = map[string]*flow.Flow{"in": {Name: "in", Inputs: []flow.Input{{Path: "/home/someone/x/c.png"}}}}
	sub := &flow.Run{Path: "/home/someone/x/sub.flow.json", Inputs: []flow.Input{{Path: "/home/someone/x/a.png"}}}
	u := start("c")
	u.Start.Session.Folder = "/home/someone/x"
	u.Start.Inputs = []Input{{Name: "a.png", Path: "/home/someone/x/a.png"}}
	u.Start.Flows = []Flow{{Name: "f", Path: "/home/someone/x/f.flow.json", Flow: fl, Subflows: map[string]*flow.Flow{"s": fl}}}
	f := NewFeed()
	f.Publish(u, Update{Call: "c", Step: &StepAt{Step: flow.Step{Node: "s", Sub: sub}}})
	for _, v := range []any{f.Snapshot().Redacted(), u.Redacted(), Update{Step: &StepAt{Step: flow.Step{Sub: sub}}}.Redacted(), Update{Session: &u.Start.Session}.Redacted()} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "someone") {
			t.Errorf("a watcher over HTTP is told where files are: %s", b)
		}
	}
	red := f.Snapshot().Redacted().Calls[0]
	if !red.Flows[0].Saved || !red.Inputs[0].Held || fl.Inputs[0].Path != "/home/someone/x/a.png" {
		t.Errorf("%+v", red)
	}
}

func TestAbsolute(t *testing.T) {
	for p, want := range map[string]bool{
		"/home/a/b.png": true, `C:\a\b.png`: true, "C:/a/b.png": true, `\\server\share\b.png`: true,
		"b.png": false, "a/b.png": false, "": false, "a:b": false,
	} {
		if got := absolute(p); got != want {
			t.Errorf("absolute(%q) = %v", p, got)
		}
	}
}

func TestRedactedEach(t *testing.T) {
	inner := &flow.Run{Path: "/home/x/deep.flow.json", Inputs: []flow.Input{{Path: "/home/x/secret.txt"}}}
	run := &flow.Run{Path: "/home/x/one.flow.json", Inputs: []flow.Input{{Path: "/home/x/secret.txt"}}, Steps: []flow.Step{{Sub: inner}}}
	b, err := json.Marshal(Update{Step: &StepAt{Step: flow.Step{Runs: []*flow.Run{run}}}}.Redacted())
	if err != nil || strings.Contains(string(b), "/home/x") || !strings.Contains(string(b), "deep.flow.json") {
		t.Errorf("%s %v", b, err)
	}
	if run.Path != "/home/x/one.flow.json" || inner.Inputs == nil {
		t.Error("the run itself was changed")
	}
}
