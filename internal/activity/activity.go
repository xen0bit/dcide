// Package activity is what agents do with dcide over MCP, as it happens:
// each call, the questions it asks, of what, and the answers as they come.
// The MCP servers publish it to a Feed the daemon holds in memory; the
// window and the web page follow the feed. Nothing of it is written to
// disk, and nothing in it lets a watcher change what an agent does.
package activity

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/xen0bit/dcide/internal/flow"
)

// States of a call and of its items.
const (
	Waiting   = "waiting" // an item not reached yet
	Running   = "running"
	Done      = "done"
	Failed    = "failed"
	Cancelled = "cancelled"
)

// Session is one agent's connection to an MCP server.
type Session struct {
	ID string `json:"id"`
	// Agent is what the client calls itself, and Folder the folder it
	// started the server in ("" for one elsewhere, over HTTP).
	Agent  string `json:"agent"`
	Folder string `json:"folder,omitempty"`
	// Connected is false once it has gone.
	Connected bool `json:"connected"`

	// TTL is how long after a session is last heard of it is taken for
	// gone, in seconds.
	TTL int `json:"ttl,omitempty"`
}

// Input is something a call was asked about. Items name inputs by their
// place in Call.Inputs.
type Input struct {
	Name string `json:"name"`
	Kind string `json:"kind,omitempty"`
	// Path is a file on this machine; watchers over HTTP are not told it.
	Path string `json:"path,omitempty"`
	Text string `json:"text,omitempty"`
	// Data are bytes given whole. The feed keeps them, and tells watchers
	// Held: they ask for them by the call and the input's place.
	Data []byte `json:"data,omitempty"`
	Held bool   `json:"held,omitempty"`
	// Lost says why the input cannot be had: too large to keep.
	Lost string `json:"lost,omitempty"`
}

// Flow is a flow a call checked, ran or tested, as it was then.
type Flow struct {
	Name string `json:"name"`
	// Key tells the file apart from others for a watcher not told where it
	// is.
	Key string `json:"key,omitempty"`
	// Path is its file; "" for one given inline, which nobody has saved.
	// Saved says it has a file, to a watcher not told the path.
	Path  string     `json:"path,omitempty"`
	Saved bool       `json:"saved,omitempty"`
	Flow  *flow.Flow `json:"flow,omitempty"`
	// Subflows are the flow files its sub-flow nodes run, by name; those it
	// embeds are in Flow.
	Subflows map[string]*flow.Flow `json:"subflows,omitempty"`
	Issues   []flow.Issue          `json:"issues,omitempty"`
	// Error is why there is no Flow: a file that is not one.
	Error string `json:"error,omitempty"`
}

// Runs reports whether nothing stops the flow running.
func (f Flow) Runs() bool {
	return f.Flow != nil && !slices.ContainsFunc(f.Issues, func(i flow.Issue) bool { return !i.Warning })
}

// Item is one piece of a call's work: an ask's one answer, each input of
// an ask_each, a flow's run, or each case of a test set.
type Item struct {
	I     int    `json:"i"`
	Name  string `json:"name,omitempty"`
	State string `json:"state"`
	// Inputs are what it read, as places in Call.Inputs.
	Inputs []int `json:"inputs,omitempty"`
	// Flow is the flow it ran, as a place in Call.Flows, for a run.
	Flow int `json:"flow,omitempty"`

	Answers  json.RawMessage `json:"answers,omitempty"` // an ask's, in order
	Tokens   int             `json:"tokens,omitempty"`
	Seconds  float64         `json:"seconds,omitempty"`
	Device   string          `json:"device,omitempty"`
	Fallback string          `json:"fallback,omitempty"`
	Segments int             `json:"segments,omitempty"`

	Steps  []flow.Step `json:"steps,omitempty"` // a run's, so far
	Ending string      `json:"ending,omitempty"`
	Run    string      `json:"run,omitempty"` // its id, as the history keeps it
	// Expect is the ending a test case should reach, and Pass whether it
	// did.
	Expect string `json:"expect,omitempty"`
	Pass   bool   `json:"pass,omitempty"`

	Error string `json:"error,omitempty"`
}

// Over reports whether nothing more will come of the item.
func (i Item) Over() bool { return i.State != Waiting && i.State != Running }

// Call is one tool call.
type Call struct {
	ID      string    `json:"id"`
	Tool    string    `json:"tool"`
	Session Session   `json:"session"`
	Started time.Time `json:"started"`
	Seconds float64   `json:"seconds,omitempty"`
	State   string    `json:"state"`
	// Stage is what a running call is doing: downloading, waiting, asking.
	Stage string `json:"stage,omitempty"`
	Error string `json:"error,omitempty"`
	Model string `json:"model,omitempty"`

	Questions json.RawMessage `json:"questions,omitempty"`
	Inputs    []Input         `json:"inputs,omitempty"`
	Items     []Item          `json:"items,omitempty"`
	Flows     []Flow          `json:"flows,omitempty"`
}

// Over reports whether the call has ended.
func (c *Call) Over() bool { return c.State != Running }

// StepAt is a step taken by a call's item.
type StepAt struct {
	I    int       `json:"i"`
	Step flow.Step `json:"step"`
}

// End is how a call ended.
type End struct {
	State   string  `json:"state"`
	Error   string  `json:"error,omitempty"`
	Seconds float64 `json:"seconds"`
}

// Update is one thing that happened. One of its parts is set.
type Update struct {
	Call string `json:"call,omitempty"`

	Session *Session `json:"session,omitempty"` // connected, still here, or gone
	Start   *Call    `json:"start,omitempty"`
	Model   string   `json:"model,omitempty"`
	Stage   *string  `json:"stage,omitempty"`
	// Item replaces what is known of an item, but for its name, inputs,
	// flow, expectation and steps where the update leaves them out.
	Item *Item   `json:"item,omitempty"`
	Step *StepAt `json:"step,omitempty"`
	End  *End    `json:"end,omitempty"`
	// Gone says the feed no longer keeps the call.
	Gone bool `json:"gone,omitempty"`
}

// Snapshot is everything a feed holds, calls oldest first.
type Snapshot struct {
	// Feed tells one feed from the next: a daemon started again has
	// another.
	Feed     string    `json:"feed"`
	Sessions []Session `json:"sessions"`
	Calls    []*Call   `json:"calls"`
	// Dropped is how many calls were let go to make room.
	Dropped int `json:"dropped,omitempty"`
}

// Line is one line a watcher is sent: a snapshot, an update, or neither,
// which only says the feed is still there.
type Line struct {
	Snapshot *Snapshot `json:"snapshot,omitempty"`
	Update   *Update   `json:"update,omitempty"`
}

// Apply is the snapshot after u. Calls already handed out do not change:
// one that u touches is copied.
func (s *Snapshot) Apply(u Update) {
	switch {
	case u.Session != nil:
		s.seen(*u.Session)
		return
	case u.Start != nil:
		s.seen(u.Start.Session)
		s.Calls = append(slices.Clip(s.Calls), u.Start)
		return
	}
	at := slices.IndexFunc(s.Calls, func(c *Call) bool { return c.ID == u.Call })
	if at < 0 {
		return
	}
	if u.Gone {
		s.Calls = slices.Delete(slices.Clone(s.Calls), at, at+1)
		return
	}
	s.Calls = slices.Clone(s.Calls)
	s.Calls[at] = s.Calls[at].apply(u)
}

// seen records a session, new or known.
func (s *Snapshot) seen(n Session) {
	s.Sessions = slices.Clone(s.Sessions)
	for i, old := range s.Sessions {
		if old.ID == n.ID {
			s.Sessions[i] = n
			return
		}
	}
	s.Sessions = append(s.Sessions, n)
}

func (c *Call) apply(u Update) *Call {
	n := *c
	if u.Model != "" {
		n.Model = u.Model
	}
	switch {
	case u.Stage != nil:
		n.Stage = *u.Stage
	case u.Item != nil && u.Item.I >= 0 && u.Item.I < len(c.Items):
		n.Items = slices.Clone(c.Items)
		old, it := n.Items[u.Item.I], *u.Item
		if it.Name == "" {
			it.Name = old.Name
		}
		if it.Expect == "" {
			it.Expect = old.Expect
		}
		if it.Steps == nil {
			it.Steps = old.Steps
		}
		if it.Inputs == nil {
			it.Inputs = old.Inputs
		}
		if it.Flow == 0 {
			it.Flow = old.Flow
		}
		n.Items[it.I] = it
	case u.Step != nil && u.Step.I >= 0 && u.Step.I < len(c.Items):
		n.Items = slices.Clone(c.Items)
		it := &n.Items[u.Step.I]
		it.State = Running
		it.Steps = append(slices.Clip(it.Steps), u.Step.Step)
	case u.End != nil:
		n.State, n.Error, n.Seconds, n.Stage = u.End.State, u.End.Error, u.End.Seconds, ""
		// Items the call never came to end with it.
		n.Items = slices.Clone(c.Items)
		for i := range n.Items {
			if !n.Items[i].Over() {
				n.Items[i].State = Cancelled
				if n.State == Failed {
					n.Items[i].State = Failed
				}
			}
		}
	}
	return &n
}

// After is s for a watcher that had old: when the daemon was started again
// its feed is another, empty one, and what the watcher saw before is kept,
// ended, below it.
func (s Snapshot) After(old Snapshot) Snapshot {
	if old.Feed == "" || old.Feed == s.Feed {
		return s
	}
	have := map[string]bool{}
	for _, c := range s.Calls {
		have[c.ID] = true
	}
	var calls []*Call
	for _, c := range old.Calls {
		if have[c.ID] {
			continue
		}
		if !c.Over() {
			c = c.apply(Update{End: &End{State: Cancelled, Error: "the daemon stopped before this ended here"}})
		}
		calls = append(calls, c)
	}
	s.Calls = append(calls, s.Calls...)
	return s
}

// Run is an item's run as the history keeps one, for drawing or running
// again; nil for an item that is not a run. Inputs of it given whole are
// named, without their bytes.
func (c *Call) Run(it Item) *flow.Run {
	if it.Flow >= len(c.Flows) || c.Flows[it.Flow].Flow == nil {
		return nil
	}
	f := c.Flows[it.Flow]
	r := &flow.Run{
		ID: it.Run, Kind: flow.RunFlow, Name: f.Name, Path: f.Path, Flow: f.Flow, Model: c.Model,
		Started: c.Started, Seconds: it.Seconds, Steps: it.Steps, Ending: it.Ending,
		Error: it.Error, Stopped: it.State == Cancelled, Test: "",
	}
	if c.Tool == "flow_test" {
		r.Test = it.Name
	}
	for _, i := range it.Inputs {
		if i >= 0 && i < len(c.Inputs) {
			r.Inputs = append(r.Inputs, c.Inputs[i].FlowInput())
		}
	}
	return r
}

// FlowInput is the input as a run reads it.
func (in Input) FlowInput() flow.Input {
	return flow.Input{Name: in.Name, Path: in.Path, Text: in.Text, Kind: in.Kind, Data: in.Data}
}

// absolute reports whether p says where on a machine a file is, whichever
// kind of machine wrote it.
func absolute(p string) bool {
	return filepath.IsAbs(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) ||
		len(p) > 2 && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

// base is a path's last part, whichever machine wrote it.
func base(p string) string {
	if p == "" {
		return ""
	}
	return path.Base(strings.ReplaceAll(filepath.ToSlash(p), `\`, "/"))
}

// Redacted is what a watcher over HTTP is told of an update: files by
// name, not by where they are.
func (u Update) Redacted() Update {
	if u.Session != nil {
		s := u.Session.redacted()
		u.Session = &s
	}
	if u.Start != nil {
		u.Start = u.Start.redacted()
	}
	if u.Step != nil {
		st := *u.Step
		st.Step = bareStep(st.Step, true)
		u.Step = &st
	}
	if u.Item != nil && u.Item.Steps != nil {
		it := *u.Item
		it.Steps = redactSteps(it.Steps)
		u.Item = &it
	}
	return u
}

// Redacted is Update.Redacted for a whole snapshot.
func (s Snapshot) Redacted() Snapshot {
	s.Sessions = slices.Clone(s.Sessions)
	for i := range s.Sessions {
		s.Sessions[i] = s.Sessions[i].redacted()
	}
	s.Calls = slices.Clone(s.Calls)
	for i := range s.Calls {
		s.Calls[i] = s.Calls[i].redacted()
	}
	return s
}

func (s Session) redacted() Session {
	s.Folder = base(s.Folder)
	return s
}

func (c *Call) redacted() *Call {
	n := *c
	n.Session = n.Session.redacted()
	n.Inputs = slices.Clone(n.Inputs)
	for i := range n.Inputs {
		in := &n.Inputs[i]
		if in.Path != "" {
			if absolute(in.Name) {
				in.Name = base(in.Name)
			}
			in.Path, in.Held = "", true
		}
	}
	n.Flows = slices.Clone(n.Flows)
	for i := range n.Flows {
		f := &n.Flows[i]
		if f.Saved = f.Path != ""; f.Saved {
			sum := sha256.Sum256([]byte(f.Path))
			f.Key = hex.EncodeToString(sum[:8])
		}
		f.Path = ""
		f.Flow = bareFlow(f.Flow)
		if f.Subflows != nil {
			subs := make(map[string]*flow.Flow, len(f.Subflows))
			for k, s := range f.Subflows {
				subs[k] = bareFlow(s)
			}
			f.Subflows = subs
		}
	}
	n.Items = slices.Clone(n.Items)
	for i := range n.Items {
		n.Items[i].Steps = redactSteps(n.Items[i].Steps)
	}
	return &n
}

// bareFlow is a flow whose sample inputs do not say where on this machine
// they are.
func bareFlow(f *flow.Flow) *flow.Flow {
	if f == nil || len(f.Subflows) == 0 && !slices.ContainsFunc(f.Inputs, func(in flow.Input) bool { return absolute(in.Path) }) {
		return f
	}
	n := *f
	if len(f.Subflows) > 0 {
		n.Subflows = make(map[string]*flow.Flow, len(f.Subflows))
		for k, s := range f.Subflows {
			n.Subflows[k] = bareFlow(s)
		}
	}
	n.Inputs = slices.Clone(f.Inputs)
	for i := range n.Inputs {
		if absolute(n.Inputs[i].Path) {
			n.Inputs[i].Path = base(n.Inputs[i].Path)
		}
	}
	return &n
}

func redactSteps(ss []flow.Step) []flow.Step {
	out := slices.Clone(ss)
	for i := range out {
		out[i] = bareStep(out[i], true)
	}
	return out
}

// bareStep is a step without the inputs of the runs in it, which are the
// run's own; and, with paths, without where their flows' files are.
func bareStep(s flow.Step, paths bool) flow.Step {
	if s.Sub != nil {
		s.Sub = bareRun(s.Sub, paths)
	}
	if s.Runs != nil {
		s.Runs = slices.Clone(s.Runs)
		for i, r := range s.Runs {
			s.Runs[i] = bareRun(r, paths)
		}
	}
	return s
}

func bareRun(r *flow.Run, paths bool) *flow.Run {
	if r == nil {
		return nil
	}
	sub := *r
	sub.Inputs = nil
	if paths {
		sub.Path = base(sub.Path)
	}
	sub.Steps = slices.Clone(sub.Steps)
	for i := range sub.Steps {
		sub.Steps[i] = bareStep(sub.Steps[i], paths)
	}
	return &sub
}
