package activity

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/xen0bit/dcide/internal/flow"
)

// What a feed keeps. Past them the oldest calls that have ended go first.
const (
	maxCalls = 200
	maxBytes = 96 << 20
	// maxInput is the largest input given whole that is kept.
	maxInput = 32 << 20
	// inlineText is the longest text sent along with a call; a longer one
	// is held, and asked for.
	inlineText = 64 << 10
	maxSession = 100
	// maxBehind is how many updates a watcher may fall behind before it
	// is sent everything afresh instead.
	maxBehind = 4096
)

// Beat is how often a watcher is told the feed is still there, and gone
// sessions are looked for.
const Beat = 10 * time.Second

// Sink takes what happened. Publish does not block on a watcher, and does
// not fail: what an agent asked is answered whoever is watching.
type Sink interface {
	Publish(us ...Update)
}

// Feed is the calls agents made lately, and who follows them.
type Feed struct {
	mu       sync.Mutex
	s        Snapshot
	size     map[string]int            // bytes a call takes, by id
	total    int                       // of size
	data     map[string]map[int][]byte // inputs held, by call and place
	seen     map[string]time.Time      // sessions, by id
	watchers map[*Watcher]struct{}
	closed   bool
	now      func() time.Time
}

// NewFeed is an empty feed.
func NewFeed() *Feed {
	return &Feed{
		s:    Snapshot{Feed: NewID(), Sessions: []Session{}, Calls: []*Call{}},
		size: map[string]int{}, data: map[string]map[int][]byte{}, seen: map[string]time.Time{},
		watchers: map[*Watcher]struct{}{}, now: time.Now,
	}
}

// NewID is a random id, for a call, a session or a feed.
func NewID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Publish records what happened and tells the watchers.
func (f *Feed) Publish(us ...Update) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	for _, u := range us {
		f.publish(u)
	}
}

func (f *Feed) publish(u Update) {
	switch {
	case u.Session != nil:
		s := *u.Session
		if s.ID == "" {
			return
		}
		f.seen[s.ID] = f.now()
		i := slices.IndexFunc(f.s.Sessions, func(o Session) bool { return o.ID == s.ID })
		if i >= 0 && f.s.Sessions[i] == s {
			return // still here: nothing to tell
		}
		if i < 0 && !s.Connected {
			return
		}
		f.tell(Update{Session: &s})
		if !s.Connected {
			f.endCalls(s.ID)
		}
		f.trimSessions()
		return
	case u.Start != nil:
		c := *u.Start
		if c.ID == "" || f.size[c.ID] > 0 {
			return
		}
		f.seen[c.Session.ID] = f.now()
		c.Session.Connected = true
		f.hold(&c)
		if c.State == "" {
			c.State = Running
		}
		f.grow(c.ID, weigh(c)+1)
		f.tell(Update{Call: c.ID, Start: &c})
		f.trim()
		return
	case f.size[u.Call] == 0:
		return // a call let go, or of another feed
	}
	u.Gone = false
	if u.Step != nil {
		st := *u.Step
		st.Step = bareStep(st.Step, false)
		u.Step = &st
	}
	f.grow(u.Call, weigh(u))
	f.tell(u)
	f.trim()
}

// hold takes a call's bytes and long texts out of what watchers are sent.
func (f *Feed) hold(c *Call) {
	c.Inputs = slices.Clone(c.Inputs)
	for i := range c.Inputs {
		in := &c.Inputs[i]
		in.Held = false
		b := in.Data
		if len(in.Text) > inlineText {
			b, in.Text = []byte(in.Text), ""
			if in.Kind == "" {
				in.Kind = "text"
			}
		}
		in.Data = nil
		switch {
		case b == nil:
		case len(b) > maxInput:
			in.Lost = "too large to keep"
		default:
			in.Held = true
			if f.data[c.ID] == nil {
				f.data[c.ID] = map[int][]byte{}
			}
			f.data[c.ID][i] = b
			f.grow(c.ID, len(b))
		}
	}
}

func (f *Feed) grow(call string, n int) {
	f.size[call] += n
	f.total += n
}

// weigh is about how much memory v takes: its JSON's length.
func weigh(v any) int {
	b, _ := json.Marshal(v)
	return len(b)
}

// tell applies u and queues it for every watcher.
func (f *Feed) tell(u Update) {
	f.s.Apply(u)
	for w := range f.watchers {
		w.push(u)
	}
}

// trim lets the oldest ended calls go until the rest fit.
func (f *Feed) trim() {
	for len(f.s.Calls) > maxCalls || f.total > maxBytes {
		i := slices.IndexFunc(f.s.Calls, func(c *Call) bool { return c.Over() })
		if i < 0 || len(f.s.Calls) == 1 {
			return
		}
		f.s.Dropped++
		f.drop(f.s.Calls[i].ID)
	}
}

func (f *Feed) drop(id string) {
	f.total -= f.size[id]
	delete(f.size, id)
	delete(f.data, id)
	f.tell(Update{Call: id, Gone: true})
}

func (f *Feed) trimSessions() {
	for len(f.s.Sessions) > maxSession {
		i := slices.IndexFunc(f.s.Sessions, func(s Session) bool { return !s.Connected })
		if i < 0 {
			i = 0
		}
		delete(f.seen, f.s.Sessions[i].ID)
		f.s.Sessions = slices.Delete(slices.Clone(f.s.Sessions), i, i+1)
	}
}

// endCalls ends what a session that has gone left running.
func (f *Feed) endCalls(session string) {
	for _, c := range f.s.Calls {
		if c.Session.ID == session && !c.Over() {
			f.tell(Update{Call: c.ID, End: &End{State: Cancelled, Error: "the agent's session ended", Seconds: f.now().Sub(c.Started).Seconds()}})
		}
	}
}

// Sweep marks sessions not heard of within their TTL as gone.
func (f *Feed) Sweep() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.s.Sessions {
		if s.Connected && s.TTL > 0 && f.now().Sub(f.seen[s.ID]) > time.Duration(s.TTL)*time.Second {
			s.Connected = false
			f.tell(Update{Session: &s})
			f.endCalls(s.ID)
		}
	}
}

// Clear lets every call that has ended go, and sessions that have.
func (f *Feed) Clear() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.s.Calls {
		if c.Over() {
			f.drop(c.ID)
		}
	}
	f.s.Dropped = 0
	f.s.Sessions = slices.DeleteFunc(slices.Clone(f.s.Sessions), func(s Session) bool { return !s.Connected })
	for w := range f.watchers {
		w.refresh()
	}
}

// ErrNoInput is asking for an input the feed does not have.
var ErrNoInput = errors.New("no such input: its call may have been let go")

// Input is a call's input i: its bytes, or, for a file, only its path.
func (f *Feed) Input(call string, i int) (Input, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	at := slices.IndexFunc(f.s.Calls, func(c *Call) bool { return c.ID == call })
	if at < 0 || i < 0 || i >= len(f.s.Calls[at].Inputs) {
		return Input{}, ErrNoInput
	}
	in := f.s.Calls[at].Inputs[i]
	if b, ok := f.data[call][i]; ok {
		in.Data = b
		return in, nil
	}
	if in.Lost != "" {
		return Input{}, fmt.Errorf("%s was %s", in.Name, in.Lost)
	}
	if in.Path == "" {
		in.Data = []byte(in.Text)
	}
	return in, nil
}

// Snapshot is what the feed holds now.
func (f *Feed) Snapshot() Snapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.s
}

// Close ends every watcher, so a server shutting down need not wait for
// them.
func (f *Feed) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	for w := range f.watchers {
		w.end()
	}
}

// Watcher follows a feed.
type Watcher struct {
	f    *Feed
	wake chan struct{} // holds one: there is something to read
	// Under f.mu.
	queue []Update
	fresh bool // send a snapshot before anything queued
	ended bool
}

func (w *Watcher) signal() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *Watcher) push(u Update) {
	if w.fresh {
		return // the snapshot will have it
	}
	if len(w.queue) >= maxBehind {
		w.refresh()
		return
	}
	w.queue = append(w.queue, u)
	w.signal()
}

func (w *Watcher) refresh() {
	w.queue, w.fresh = nil, true
	w.signal()
}

func (w *Watcher) end() {
	w.ended = true
	w.signal()
}

// Watch calls send with what the feed holds, then with each update as it
// comes, and now and then with an empty line; until ctx ends, the feed
// closes (nil), or send fails.
func (f *Feed) Watch(ctx context.Context, send func(...Line) error) error {
	w := &Watcher{f: f, wake: make(chan struct{}, 1)}
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return nil
	}
	w.refresh()
	f.watchers[w] = struct{}{}
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.watchers, w)
		f.mu.Unlock()
	}()
	f.Sweep()
	beat := time.NewTicker(Beat)
	defer beat.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-beat.C:
			f.Sweep()
			if err := send(Line{}); err != nil {
				return err
			}
			continue
		case <-w.wake:
		}
		lines, ended := w.take()
		if len(lines) > 0 {
			if err := send(lines...); err != nil {
				return err
			}
		}
		if ended {
			return nil
		}
	}
}

func (w *Watcher) take() ([]Line, bool) {
	w.f.mu.Lock()
	defer w.f.mu.Unlock()
	if w.fresh {
		w.fresh = false
		s := w.f.s
		return []Line{{Snapshot: &s}}, w.ended
	}
	lines := make([]Line, len(w.queue))
	for i := range w.queue {
		lines[i].Update = &w.queue[i]
	}
	w.queue = nil
	return lines, w.ended
}

// Subflows are the flows f's sub-flow nodes run, and theirs, by file name.
// Ones that do not load are left out: running the flow says why.
func Subflows(f *flow.Flow, load func(from, name string) (*flow.Flow, string, error), from string) map[string]*flow.Flow {
	out := map[string]*flow.Flow{}
	var walk func(f *flow.Flow, from string)
	walk = func(f *flow.Flow, from string) {
		for _, n := range f.Nodes {
			name := base(n.Flow)
			if n.Kind != flow.KindFlow || name == "" || out[name] != nil || len(out) >= 32 {
				continue
			}
			sub, at, err := load(from, n.Flow)
			if err != nil {
				continue
			}
			out[name] = sub
			walk(sub, at)
		}
	}
	walk(f, from)
	if len(out) == 0 {
		return nil
	}
	return out
}
