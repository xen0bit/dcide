// Package progress is how long work says how far along it is: a request,
// a video read in segments, a batch, a flow, a test set. Work reports
// through its context, so nothing in between changes its signature; what
// shows it (the window, the web page, a daemon's client) puts a Meter on
// the context and gets Snapshots: what is being done, how much of it, for
// how long, and about how long is left.
//
// Work is nested: a test set's case runs a flow, whose step asks, whose
// ask reads a video a segment at a time. A counted loop reports its count
// with Count, and runs each item in Inside(ctx), so what the item reports
// is one level down. A Stage is what is being done now, at its level.
package progress

import "context"

// Event is one report: a count when Unit is set, else a stage.
type Event struct {
	// Depth is the level, from where the Meter was put on (0).
	Depth int `json:"depth,omitempty"`
	// Unit is what a loop counts ("segment", "row", "step", "case").
	Unit string `json:"unit,omitempty"`
	// Done of Total have finished; Total is 0 when not known.
	Done  int `json:"done,omitempty"`
	Total int `json:"total,omitempty"`
	// Label names the item now running: a node, a file, a time span.
	Label string `json:"label,omitempty"`
	// Stage is what is being done, in a few words: "reading the inputs",
	// "thinking".
	Stage string `json:"stage,omitempty"`
}

// Stages work reports. Waiting stages (Loading, Queued) are not counted
// toward the rate an estimate is made from: they happen once, or depend
// on others.
const (
	Loading     = "loading the model"
	Queued      = "waiting for the model"
	Reading     = "reading the inputs"
	Transcribe  = "transcribing"
	Seeing      = "looking"
	Thinking    = "thinking"
	Hearing     = "listening"
	Combining   = "combining"
	Downloading = "downloading"
)

// waiting are the stages an estimate leaves out.
var waiting = map[string]bool{Loading: true, Queued: true, Downloading: true}

type key struct{}

type sink struct {
	f     func(Event)
	depth int
}

// With is ctx with f receiving what work under it reports, at depth 0.
func With(ctx context.Context, f func(Event)) context.Context {
	if f == nil {
		return context.WithValue(ctx, key{}, (*sink)(nil))
	}
	return context.WithValue(ctx, key{}, &sink{f: f})
}

// Detach is ctx with nothing receiving reports: for work run side by
// side, whose reports would only interleave.
func Detach(ctx context.Context) context.Context {
	if from(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, key{}, (*sink)(nil))
}

func from(ctx context.Context) *sink {
	s, _ := ctx.Value(key{}).(*sink)
	return s
}

// On says whether anything receives ctx's reports.
func On(ctx context.Context) bool { return from(ctx) != nil }

// Inside is ctx one level down: for the work of one counted item.
func Inside(ctx context.Context) context.Context {
	s := from(ctx)
	if s == nil {
		return ctx
	}
	return context.WithValue(ctx, key{}, &sink{f: s.f, depth: s.depth + 1})
}

// Stage reports what is being done now.
func Stage(ctx context.Context, stage string) {
	if s := from(ctx); s != nil {
		s.f(Event{Depth: s.depth, Stage: stage})
	}
}

// Count reports a loop's count: done of total (0: not known) have
// finished, and label is the item now running ("" when done == total).
func Count(ctx context.Context, unit string, done, total int, label string) {
	if s := from(ctx); s != nil {
		s.f(Event{Depth: s.depth, Unit: unit, Done: done, Total: total, Label: label})
	}
}

// Forward reports e, from work done elsewhere (a daemon), as if done
// here: its depth is taken from ctx's.
func Forward(ctx context.Context, e Event) {
	if s := from(ctx); s != nil {
		e.Depth += s.depth
		s.f(e)
	}
}
