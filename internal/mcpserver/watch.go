package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xen0bit/dcide/internal/activity"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/flow"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/progress"
)

// What an agent does with these tools is published as it does it, for the
// person whose agent it is to watch: in the window's Agent tab, and the web
// page's. Publishing never fails a call, nor holds one up.

// Watch says, in dcide_status, where a person can watch.
type Watch struct {
	// Window is the command that opens the window, and URL the web page's
	// Agent tab, when it is served.
	Window string `json:"window,omitempty"`
	URL    string `json:"url,omitempty"`
	Note   string `json:"note,omitempty"`
}

// WatchOf is where the work of agents using the daemon st is shown.
func WatchOf(st *daemon.Status) Watch {
	w := Watch{Window: "dcide gui (its Agent tab)"}
	if st == nil || !st.WebActivity || st.HTTP == "" {
		w.Note = "the web page shows agents' work when the model is loaded with --http ADDR --http-activity"
		return w
	}
	addr := st.HTTP
	if host, port, err := net.SplitHostPort(addr); err == nil {
		if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
			addr = net.JoinHostPort("localhost", port)
		}
	}
	w.URL = "http://" + addr + daemon.WebPrefix + "#agent"
	return w
}

// --- publishing to the daemon ----------------------------------------------

// Bounds on what waits for a daemon: an agent may work for a while before
// one is loaded, or with none.
const (
	maxPending      = 2000
	maxPendingBytes = 64 << 20
	sessionTTL      = 45 // seconds; heard from every sessionBeat
	sessionBeat     = 15 * time.Second
	// httpTTL is a session over HTTP, which says nothing between calls.
	httpTTL = 600
)

// Publisher posts updates to the daemon at a socket, in order, from a
// goroutine of its own. While no daemon runs it keeps them, the latest
// ones, for the one the first question starts.
type Publisher struct {
	c    *daemon.Client
	wake chan struct{}
	quit chan struct{}
	done chan struct{}

	mu       sync.Mutex
	pending  []activity.Update
	weights  []int
	bytes    int
	sessions map[string]activity.Session
}

// NewPublisher starts a publisher; Close it.
func NewPublisher(socket string) (*Publisher, error) {
	paths, err := daemon.Resolve(socket)
	if err != nil {
		return nil, err
	}
	p := &Publisher{c: daemon.NewClient(paths), wake: make(chan struct{}, 1), quit: make(chan struct{}), done: make(chan struct{}), sessions: map[string]activity.Session{}}
	go p.run()
	return p, nil
}

// Publish queues updates.
func (p *Publisher) Publish(us ...activity.Update) {
	p.mu.Lock()
	for _, u := range us {
		if u.Session != nil {
			p.sessions[u.Session.ID] = *u.Session
		} else if u.Start != nil {
			p.sessions[u.Start.Session.ID] = u.Start.Session
		}
		p.pending = append(p.pending, u)
		p.weights = append(p.weights, weight(u))
		p.bytes += p.weights[len(p.weights)-1]
	}
	for len(p.pending) > maxPending || p.bytes > maxPendingBytes && len(p.pending) > 1 {
		p.bytes -= p.weights[0]
		p.pending, p.weights = p.pending[1:], p.weights[1:]
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// weight is about how many bytes an update holds; only inputs weigh much.
func weight(u activity.Update) int {
	n := 1 << 10
	if u.Start != nil {
		for _, in := range u.Start.Inputs {
			n += len(in.Data) + len(in.Text)
		}
	}
	if u.Item != nil {
		n += len(u.Item.Answers)
	}
	return n
}

// Close sends what is left, if a daemon is there to take it, and says the
// sessions have gone.
func (p *Publisher) Close() {
	p.mu.Lock()
	var gone []activity.Update
	for _, s := range p.sessions {
		s.Connected = false
		gone = append(gone, activity.Update{Session: &s})
	}
	p.mu.Unlock()
	p.Publish(gone...)
	close(p.quit)
	<-p.done
	p.c.Close()
}

func (p *Publisher) run() {
	defer close(p.done)
	beat := time.NewTicker(sessionBeat)
	defer beat.Stop()
	var retry <-chan time.Time
	for {
		select {
		case <-p.quit:
			p.flush(2 * time.Second)
			return
		case <-beat.C:
			p.mu.Lock()
			for _, s := range p.sessions {
				// Behind what waits, which may be the session's first word.
				p.pending = append(p.pending, activity.Update{Session: &s})
				p.weights = append(p.weights, 0)
			}
			p.mu.Unlock()
		case <-p.wake:
			if retry != nil {
				continue // the retry will send it
			}
		case <-retry:
		}
		retry = nil
		if wait := p.flush(10 * time.Second); wait > 0 {
			retry = time.After(wait)
		}
	}
}

// flush posts what waits, and returns how long to leave it when it could
// not.
func (p *Publisher) flush(timeout time.Duration) time.Duration {
	for {
		p.mu.Lock()
		us, ws := p.pending, p.weights
		p.pending, p.weights, p.bytes = nil, nil, 0
		p.mu.Unlock()
		if len(us) == 0 {
			return 0
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		err := p.c.PublishActivity(ctx, us)
		cancel()
		switch {
		case err == nil:
			continue
		case errors.Is(err, daemon.ErrNotRunning):
			p.mu.Lock()
			p.pending, p.weights = append(us, p.pending...), append(ws, p.weights...)
			p.compact()
			p.mu.Unlock()
			return 500 * time.Millisecond
		case errors.Is(err, daemon.ErrNoActivity):
			return 30 * time.Second // an older daemon; another may follow it
		default:
			return time.Second // what was sent is lost, not sent twice
		}
	}
}

// compact counts what waits again, keeping one word of each session.
func (p *Publisher) compact() {
	seen := map[string]bool{}
	var us []activity.Update
	var ws []int
	p.bytes = 0
	for i, u := range p.pending {
		if u.Session != nil && u.Session.Connected {
			if seen[u.Session.ID] {
				continue
			}
			seen[u.Session.ID] = true
		}
		us, ws = append(us, u), append(ws, p.weights[i])
		p.bytes += p.weights[i]
	}
	p.pending, p.weights = us, ws
}

// --- following a call ------------------------------------------------------

// watched are the tools whose calls are published.
var watched = map[string]bool{"ask": true, "ask_each": true, "flow_run": true, "flow_check": true, "flow_test": true}

// tracker publishes one call. A nil tracker does nothing.
type tracker struct {
	t       *tools
	sink    activity.Sink
	id      string
	tool    string
	session activity.Session
	began   time.Time

	mu      sync.Mutex
	started bool
	stage   string
}

type trackerKey struct{}

// track begins following a call, and is ctx with its tracker.
func (t *tools) track(ctx context.Context, req *mcp.CallToolRequest, tool string) (context.Context, *tracker) {
	if t.opts.Activity == nil || !watched[tool] {
		return ctx, nil
	}
	tr := &tracker{t: t, sink: t.opts.Activity, id: activity.NewID(), tool: tool, began: time.Now()}
	var ss *mcp.ServerSession
	if req != nil {
		ss = req.Session
	}
	tr.session = t.sessionOf(ss)
	return context.WithValue(ctx, trackerKey{}, tr), tr
}

func trackerOf(ctx context.Context) *tracker {
	tr, _ := ctx.Value(trackerKey{}).(*tracker)
	return tr
}

// sessionOf is who is calling: what the client calls itself, and the
// folder it started this server in.
func (t *tools) sessionOf(ss *mcp.ServerSession) activity.Session {
	s := activity.Session{ID: t.server, Agent: "agent", Connected: true, TTL: httpTTL}
	if t.opts.Local {
		s.TTL, s.Folder = sessionTTL, t.opts.Base
	}
	if ss == nil {
		return s
	}
	if id := ss.ID(); id != "" {
		// Its hash: the id itself lets a caller speak for the session.
		h := sha256.Sum256([]byte(t.server + id))
		s.ID = hex.EncodeToString(h[:8])
	}
	if p := ss.InitializeParams(); p != nil && p.ClientInfo != nil {
		s.Agent = agentName(p.ClientInfo)
	}
	return s
}

// greet publishes an agent's session as it says who it is, before it calls
// anything: watchers see that it is connected.
func (t *tools) greet(next mcp.MethodHandler) mcp.MethodHandler {
	var mu sync.Mutex
	last := activity.Session{}
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		res, err := next(ctx, method, req)
		if ss, ok := req.GetSession().(*mcp.ServerSession); ok && ss != nil {
			if p := ss.InitializeParams(); p != nil && p.ClientInfo != nil {
				s := t.sessionOf(ss)
				mu.Lock()
				news := s != last
				last = s
				mu.Unlock()
				if news {
					t.opts.Activity.Publish(activity.Update{Session: &s})
				}
			}
		}
		return res, err
	}
}

func agentName(i *mcp.Implementation) string {
	switch {
	case i.Title != "":
		return i.Title
	case i.Name == "claude-code":
		return "Claude Code"
	case i.Name != "":
		return i.Name
	}
	return "agent"
}

// start publishes the call: what is asked, of what.
func (tr *tracker) start(c activity.Call) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.started {
		return
	}
	tr.started = true
	if !tr.t.opts.Local {
		// A caller elsewhere names no file of this machine, whatever its
		// flow says: the page would serve it.
		for i := range c.Inputs {
			c.Inputs[i].Path = ""
		}
	}
	c.ID, c.Tool, c.Session, c.Started, c.State = tr.id, tr.tool, tr.session, tr.began, activity.Running
	tr.sink.Publish(activity.Update{Call: tr.id, Start: &c})
}

func (tr *tracker) publish(u activity.Update) {
	if tr == nil {
		return
	}
	u.Call = tr.id
	tr.sink.Publish(u)
}

// say publishes what the call is doing, when that is news.
func (tr *tracker) say(stage string) {
	if tr == nil || stage == "" {
		return
	}
	tr.mu.Lock()
	same := !tr.started || tr.stage == stage
	tr.stage = stage
	tr.mu.Unlock()
	if !same {
		tr.publish(activity.Update{Stage: &stage})
	}
}

// progress is p with the call's stages published too: a download, the
// model loading.
func (tr *tracker) progress(p Progress) Progress {
	if tr == nil {
		return p
	}
	var mu sync.Mutex
	var last time.Time
	return func(msg string, done, total float64) {
		if p != nil {
			p(msg, done, total)
		}
		if total > 0 {
			// A download says how far along it is, not at every step.
			mu.Lock()
			skip := done < total && time.Since(last) < 500*time.Millisecond
			if !skip {
				last = time.Now()
			}
			mu.Unlock()
			if skip {
				return
			}
			msg += " " + percent(done/total)
		}
		tr.say(msg)
	}
}

func percent(f float64) string {
	b, _ := json.Marshal(int(100 * min(1, max(0, f))))
	return string(b) + "%"
}

// context is ctx with the daemon's own stages published: waiting for the
// model, reading, thinking.
func (tr *tracker) context(ctx context.Context) context.Context {
	if tr == nil {
		return ctx
	}
	return progress.With(ctx, func(e progress.Event) {
		if e.Stage != "" {
			tr.say(e.Stage)
		}
	})
}

// model says who answered.
func (tr *tracker) model() {
	if tr != nil {
		tr.publish(activity.Update{Model: tr.t.opts.Backend.Model()})
	}
}

// end publishes how the call ended. A call refused before it started - its
// arguments did not read - is published whole, so it is seen to have been.
func (tr *tracker) end(ctx context.Context, err error) {
	if tr == nil {
		return
	}
	tr.start(activity.Call{})
	e := &activity.End{State: activity.Done, Seconds: time.Since(tr.began).Seconds()}
	switch {
	case ctx.Err() != nil:
		e.State = activity.Cancelled
	case err != nil:
		e.State, e.Error = activity.Failed, err.Error()
	}
	tr.publish(activity.Update{End: e})
}

// running says item i has begun.
func (tr *tracker) running(i int) {
	if tr != nil {
		tr.publish(activity.Update{Item: &activity.Item{I: i, State: activity.Running}})
	}
}

// answered publishes item i's answers, or why it has none.
func (tr *tracker) answered(ctx context.Context, i int, res *engine.Result, err error) {
	if tr == nil {
		return
	}
	it := &activity.Item{I: i, State: activity.Done}
	if err == nil {
		var b []byte
		if b, err = res.MarshalAnswers(); err == nil {
			it.Answers, it.Tokens, it.Seconds, it.Device, it.Fallback, it.Segments = b, res.InputTokens, res.Seconds, res.Device, res.Fallback, res.Segments
		}
	}
	if err != nil {
		it.State, it.Error = activity.Failed, err.Error()
		if ctx.Err() != nil {
			it.State, it.Error = activity.Cancelled, ""
		}
	}
	tr.publish(activity.Update{Item: it})
}

// ran publishes a run's end, as item i. steps says to send its steps too,
// which were not sent as it took them.
func (tr *tracker) ran(i int, run *flow.Run, res *flow.Result, steps bool) {
	if tr == nil || run == nil {
		return
	}
	it := &activity.Item{I: i, State: activity.Done, Run: run.ID, Ending: run.Ending, Seconds: run.Seconds, Tokens: run.Tokens(), Error: run.Error}
	switch {
	case run.Stopped:
		it.State = activity.Cancelled
	case run.Error != "":
		it.State = activity.Failed
	}
	if steps {
		it.Steps = run.Steps
	}
	if res != nil {
		it.Pass = res.Pass
	}
	tr.publish(activity.Update{Item: it})
}

// activityInputs are an ask's inputs as the feed has them.
func activityInputs(ss []input.Source) []activity.Input {
	out := make([]activity.Input, len(ss))
	for i, s := range ss {
		out[i] = activity.Input{Name: s.Name, Path: s.Path, Data: s.Data, Kind: string(s.Kind)}
		if s.Path == "" && (s.Kind == input.Text || s.Kind == input.JSON) {
			out[i].Text, out[i].Data = string(s.Data), nil
		}
		if s.Kind == input.Auto {
			out[i].Kind = ""
		}
	}
	return out
}

// runInputs are a run's inputs as the feed has them.
func runInputs(ins []flow.Input) []activity.Input {
	out := make([]activity.Input, len(ins))
	for i, in := range ins {
		out[i] = activity.Input{Name: in.Label(), Path: in.Path, Text: in.Text, Data: in.Data, Kind: in.Kind}
	}
	return out
}

// upto are the places from a to b.
func upto(a, b int) []int {
	out := make([]int, 0, b-a)
	for ; a < b; a++ {
		out = append(out, a)
	}
	return out
}

// flowDoc is a flow as the feed has it: with its sub-flows and what is
// wrong with it. p is its file, "" for one given inline, whose sub-flows
// load finds.
func flowDoc(fl *flow.Flow, p string, load func(string) (*flow.Flow, error)) activity.Flow {
	d := activity.Flow{Name: fl.Name, Path: p, Flow: fl.Clone(), Issues: fl.Check()}
	d.Flow.Layout(false)
	d.Subflows = activity.Subflows(fl, func(from, name string) (*flow.Flow, string, error) {
		if p == "" {
			if load == nil {
				return nil, "", errors.New("not given")
			}
			f, err := load(name)
			return f, "", err
		}
		at := name
		if !filepath.IsAbs(at) {
			at = filepath.Join(filepath.Dir(from), name)
		}
		f, err := flow.Load(at)
		return f, at, err
	}, p)
	return d
}
