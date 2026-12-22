package gui

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xen0bit/dcide/internal/activity"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/flow"
	"github.com/xen0bit/dcide/internal/session"
)

// What the watcher knows of the daemon it follows.
const (
	feedNone = "none" // no daemon yet
	feedLive = "live"
	feedLost = "lost" // there was one
	feedOld  = "old"  // one of a version that keeps no feed
)

// agentFeed follows the daemon's feed of what agents do, for as long as the
// window is open: over again when the daemon stops and another starts.
type agentFeed struct {
	// changed is called, from any goroutine, once something is new; not
	// again until read.
	changed func()

	mu     sync.Mutex
	snap   activity.Snapshot
	state  string
	told   bool
	cancel context.CancelFunc
	client *daemon.Client
	files  map[string]string // "call/input" → a file of its bytes, "" while they come
	dir    string            // of those files
}

func newAgentFeed(changed func()) *agentFeed {
	return &agentFeed{changed: changed, state: feedNone, files: map[string]string{}}
}

// follow follows the daemon on socket, instead of any other.
func (a *agentFeed) follow(socket string) {
	ctx, cancel := context.WithCancel(context.Background())
	a.mu.Lock()
	if a.cancel != nil {
		a.cancel()
	}
	a.cancel = cancel
	a.mu.Unlock()
	paths, err := daemon.Resolve(socket)
	if err != nil {
		return
	}
	c := daemon.NewClient(paths)
	a.mu.Lock()
	a.client = c
	a.mu.Unlock()
	go func() {
		defer c.Close()
		for ctx.Err() == nil {
			err := c.WatchActivity(ctx, func(l activity.Line) { a.take(ctx, l) })
			if ctx.Err() != nil {
				return
			}
			a.mu.Lock()
			switch {
			case errors.Is(err, daemon.ErrNoActivity):
				a.setState(feedOld)
			case a.state == feedLive:
				a.setState(feedLost)
			case a.state == feedOld:
				a.setState(feedNone)
			}
			a.mu.Unlock()
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}()
}

func (a *agentFeed) setState(s string) {
	if a.state != s {
		a.state = s
		a.tell()
	}
}

// tell says something is new; a.mu is held.
func (a *agentFeed) tell() {
	if !a.told {
		a.told = true
		go a.changed()
	}
}

func (a *agentFeed) take(ctx context.Context, l activity.Line) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	a.setState(feedLive)
	switch {
	case l.Snapshot != nil:
		a.snap = l.Snapshot.After(a.snap)
	case l.Update != nil:
		a.snap.Apply(*l.Update)
	default:
		return
	}
	a.tell()
}

// read is everything known now.
func (a *agentFeed) read() (activity.Snapshot, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.told = false
	return a.snap, a.state
}

// clear lets go of the calls that have ended, those of a daemon that is
// gone too.
func (a *agentFeed) clear() error {
	a.mu.Lock()
	c := a.client
	a.snap.Calls = slices.DeleteFunc(slices.Clone(a.snap.Calls), func(c *activity.Call) bool { return c.Over() })
	a.tell()
	a.mu.Unlock()
	if c == nil {
		return nil
	}
	if err := c.ClearActivity(context.Background()); err != nil && !errors.Is(err, daemon.ErrNotRunning) {
		return err
	}
	return nil
}

// stop ends the watching and removes the files it made.
func (a *agentFeed) stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel != nil {
		a.cancel()
	}
	if a.dir != "" {
		_ = os.RemoveAll(a.dir) // made by keep, for this window only
	}
}

// file is the file of input i of c: the agent's own, or one of the bytes
// or text the agent gave, made for this window. It may wait for the
// daemon. ok is false for an input no longer to be had.
func (a *agentFeed) file(c *activity.Call, i int) (path string, ok bool) {
	in := c.Inputs[i]
	switch {
	case in.Path != "":
		return in.Path, fileExists(in.Path)
	case in.Lost != "":
		return "", false
	}
	key := inputKey(c, i)
	a.mu.Lock()
	path, client := a.files[key], a.client
	a.mu.Unlock()
	if path != "" {
		return path, true
	}
	data := []byte(in.Text)
	if in.Held {
		if client == nil {
			return "", false
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var err error
		if data, err = client.ActivityInput(ctx, c.ID, i); err != nil {
			return "", false
		}
	}
	path, err := a.keep(c.ID, i, in, data)
	return path, err == nil
}

func inputKey(c *activity.Call, i int) string { return c.ID + "/" + strconv.Itoa(i) }

// have is file's path if it is there already, without waiting.
func (a *agentFeed) have(c *activity.Call, i int) string {
	if p := c.Inputs[i].Path; p != "" {
		return p
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.files[inputKey(c, i)]
}

// keep writes an input's bytes to a file of this window's, by its name, so
// a flow's nodes that name it still find it.
func (a *agentFeed) keep(call string, i int, in activity.Input, data []byte) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.dir == "" {
		d, err := os.MkdirTemp("", "dcide-agent-")
		if err != nil {
			return "", err
		}
		a.dir = d
	}
	dir := filepath.Join(a.dir, call, strconv.Itoa(i))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	p := filepath.Join(dir, safeName(in.Name))
	if err := os.WriteFile(p, data, 0o600); err != nil {
		return "", err
	}
	a.files[call+"/"+strconv.Itoa(i)] = p
	return p, nil
}

// safeName is an input's name as a file's.
func safeName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, s)
	s = strings.Trim(s, " .")
	if s == "" {
		return "input"
	}
	return s
}

// inputs are a call's inputs at places as a run here reads them, and the
// names of those no longer to be had. The first text goes as text, unless
// files is set; the window has one box for it, so the others are files. It
// may wait for the daemon.
func (a *agentFeed) inputs(c *activity.Call, places []int, files bool) (ins []flow.Input, gone []string) {
	text := files
	for _, i := range places {
		in := c.Inputs[i]
		if in.Path == "" && !in.Held && in.Lost == "" && !text && (in.Name == "" || in.Name == "text") {
			text = true
			ins = append(ins, in.FlowInput())
			continue
		}
		p, ok := a.file(c, i)
		if !ok {
			gone = append(gone, in.Name)
			continue
		}
		f := flow.Input{Path: p, Kind: in.Kind}
		if in.Name != filepath.Base(p) {
			f.Name = in.Name
		}
		ins = append(ins, f)
	}
	return ins, gone
}

// agentGroup is one agent's calls, newest first.
type agentGroup struct {
	session activity.Session
	calls   []*activity.Call
}

// agentGroups are the sessions, the one that asked last first; those
// connected that have asked nothing yet come before.
func agentGroups(s activity.Snapshot) []agentGroup {
	var out []agentGroup
	for _, c := range slices.Backward(s.Calls) {
		at := slices.IndexFunc(out, func(g agentGroup) bool { return g.session.ID == c.Session.ID })
		if at < 0 {
			ses := c.Session
			ses.Connected = false
			if i := slices.IndexFunc(s.Sessions, func(x activity.Session) bool { return x.ID == ses.ID }); i >= 0 {
				ses = s.Sessions[i]
			}
			at = len(out)
			out = append(out, agentGroup{session: ses})
		}
		out[at].calls = append(out[at].calls, c)
	}
	for _, ses := range s.Sessions {
		if ses.Connected && !slices.ContainsFunc(out, func(g agentGroup) bool { return g.session.ID == ses.ID }) {
			out = append([]agentGroup{{session: ses}}, out...)
		}
	}
	return out
}

// connectedAgents names who is connected.
func connectedAgents(s activity.Snapshot) []string {
	var out []string
	for _, x := range s.Sessions {
		if x.Connected && !slices.Contains(out, x.Agent) {
			out = append(out, x.Agent)
		}
	}
	return out
}

// rowFilter picks an ask_each's items: all, the failed, or those with a
// question answered so.
type rowFilter struct{ label, question, value string }

const (
	everyAnswer  = "every answer"
	failedAnswer = "failed"
)

// rowFilters are what an ask_each's items can be picked by.
func rowFilters(c *activity.Call) []rowFilter {
	out := []rowFilter{{label: everyAnswer}, {label: failedAnswer}}
	qs, _, err := callQuestions(c)
	if err != nil {
		return out
	}
	for _, q := range qs {
		var values []string
		switch q.Question.Type {
		case "noul":
			values = []string{"yes", "no"}
		case "choice":
			for _, o := range q.Question.Options {
				values = append(values, o.Name)
			}
		}
		for _, v := range values {
			out = append(out, rowFilter{q.Name + ": " + v, q.Name, v})
		}
	}
	return out
}

// fits reports whether an item is among those picked.
func (f rowFilter) fits(it activity.Item, threshold float64) bool {
	if f.question == "" {
		return f.label != failedAnswer || it.State == activity.Failed
	}
	a := plain(answersOf(it)[f.question])
	switch {
	case a == nil:
		return false
	case a["type"] == "noul":
		return (num(a["noul"]) >= threshold) == (f.value == "yes")
	case a["choices"] != nil:
		return slices.Contains(choiceNames(a), f.value)
	}
	return a["choice"] == f.value
}

// answersOf are an item's answers by question.
func answersOf(it activity.Item) map[string]any {
	var m map[string]any
	_ = json.Unmarshal(it.Answers, &m)
	return m
}

// answerCells are an item's answers to questions, as -a prints them.
func answerCells(it activity.Item, questions []string) []string {
	m := answersOf(it)
	out := make([]string, len(questions))
	for i, q := range questions {
		if a, ok := m[q]; ok {
			if s, err := session.Scalar(a); err == nil {
				out[i] = s
			}
		}
	}
	return out
}
