package runs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xen0bit/dcide/internal/harness"
)

// Event kinds a run reports.
const (
	EventStarted = "started"
	EventDone    = "done"
	EventSkipped = "skipped"
	EventFailed  = "failed"
)

// Event is one case's progress: it started, ended (Result), was already
// done, or could not run at all (Err).
type Event struct {
	Kind   string
	Case   string
	Folder string
	Result *CaseResult
	Err    error
}

// Line is the event as one line of progress.
func (e Event) Line() string {
	switch e.Kind {
	case EventStarted:
		return e.Case + ": started"
	case EventSkipped:
		return e.Case + ": already done"
	case EventFailed:
		return fmt.Sprintf("%s: FAILED %v", e.Case, e.Err)
	}
	r := e.Result
	if r == nil {
		return e.Case + ": done"
	}
	story := fmt.Sprintf("%d steps", r.Steps)
	if len(r.Outcome) > 0 && string(r.Outcome) != "null" {
		story += ", " + string(r.Outcome)
	}
	ending := ""
	if r.Ended != nil && *r.Ended != harness.Done {
		ending = fmt.Sprintf(" (%s)", *r.Ended)
	}
	failure := ""
	if f := r.Failure(); f != "" {
		failure = " | ERROR " + f
	}
	return r.Case + ": " + story + ending + failure
}

// Options shape RunCases.
type Options struct {
	// Out is the run folder.
	Out string
	// Concurrency is how many requests are in flight at once, across cases
	// and child sessions, and how many cases run at once.
	Concurrency int
	// Progress sees each case's events; nil for none.
	Progress func(Event)
	// Set names the eval set the cases come from: each case is then named
	// by its folder, and its id must match.
	Set *SetRef
	// Source names the harness.
	Source Source
	// Flags are the domain's flags, for the record.
	Flags map[string]string
	// Rerun runs again cases that already have a result.
	Rerun bool
}

// MismatchError is a run folder that holds a run of something else.
type MismatchError struct{ Msg string }

func (e *MismatchError) Error() string { return e.Msg }

type writers struct {
	trace    *harness.Trace
	decider  harness.Decider
	traceL   *lines
	requestL *lines
}

func writersOf(files *Files, d harness.Decider) (*writers, error) {
	if files == nil {
		return &writers{trace: harness.NewTrace(), decider: d}, nil
	}
	if err := os.MkdirAll(files.Folder, 0o755); err != nil {
		return nil, err
	}
	tl, err := newLines(files.Trace)
	if err != nil {
		return nil, err
	}
	rl, err := newLines(files.Requests)
	if err != nil {
		_ = tl.close()
		return nil, err
	}
	w := &writers{traceL: tl, requestL: rl}
	w.trace = harness.NewTrace(func(e harness.Entry) { tl.add(e) })
	w.decider = harness.Recording(d, func(r harness.RecordedRequest) { rl.add(r) })
	return w, nil
}

func (w *writers) done() error {
	if w.traceL == nil {
		return nil
	}
	return errors.Join(w.traceL.close(), w.requestL.close())
}

type host struct {
	files      *Files
	decider    harness.Decider
	replayRoot string
	mu         sync.Mutex
	open       []*writers
}

func (h *host) Open(_ context.Context, path []string, _ harness.Decider) (harness.SessionTarget, error) {
	var cf *Files
	if h.files != nil {
		f := SessionFiles(h.files.Sessions, path)
		cf = &f
	}
	w, err := writersOf(cf, h.decider)
	if err != nil {
		return harness.SessionTarget{}, err
	}
	var replay *harness.Replay
	if h.replayRoot != "" {
		rec := SessionFiles(filepath.Join(h.replayRoot, "sessions"), path).Trace
		if exists(rec) {
			entries, err := ReadTrace(rec)
			if err != nil {
				return harness.SessionTarget{}, err
			}
			if replay, err = harness.ReplayOf(entries, 0, false); err != nil {
				return harness.SessionTarget{}, err
			}
		}
	}
	return harness.SessionTarget{
		Trace: w.trace, Decider: w.decider, Replay: replay,
		Done: func(path []string, r harness.RunResult[json.RawMessage]) error {
			err := w.done()
			if cf != nil {
				var errv *string
				if r.Error != "" {
					errv = &r.Error
				}
				rec := struct {
					Session string          `json:"session"`
					Steps   int             `json:"steps"`
					Ended   harness.Ending  `json:"ended"`
					Error   *string         `json:"error"`
					State   json.RawMessage `json:"state"`
				}{strings.Join(path, "/"), r.Steps, r.Ended, errv, r.State}
				if len(rec.State) == 0 {
					rec.State = json.RawMessage("null")
				}
				err = errors.Join(err, writeJSON(cf.Result, rec))
			}
			return err
		},
	}, nil
}

type job struct {
	runner     harness.Runner
	folder     string
	id         string
	decider    harness.Decider
	limits     harness.Limits
	replay     *harness.Replay
	replayRoot string
	prepare    func() error
}

func baseResult(j job) CaseResult {
	folder, err := filepath.Abs(j.folder)
	if err != nil {
		folder = j.folder
	}
	return CaseResult{Case: j.id, Domain: j.runner.Name(), Version: j.runner.Version(), Model: j.decider.Model(), Folder: folder}
}

// runCase runs one case, into files when given. A case that runs again
// first loses its old result; a case that throws still gets a result.
func runCase(ctx context.Context, j job, files *Files) (CaseResult, error) {
	if files != nil {
		_ = os.Remove(files.Result)
		_ = os.RemoveAll(files.Sessions)
	}
	w, err := writersOf(files, j.decider)
	if err != nil {
		return CaseResult{}, err
	}
	rec := baseResult(j)
	run := func() error {
		if j.prepare != nil {
			if err := j.prepare(); err != nil {
				return err
			}
		}
		h := &host{files: files, decider: j.decider, replayRoot: j.replayRoot}
		cr, err := j.runner.Run(ctx, j.folder, w.decider, harness.CaseOptions{Trace: w.trace, Replay: j.replay, SessionHost: h})
		if err != nil {
			return err
		}
		ended := cr.Result.Ended
		rec.Steps, rec.Ended = cr.Result.Steps, &ended
		if cr.Result.Error != "" {
			e := cr.Result.Error
			rec.Error = &e
		}
		rec.Outcome = cr.Outcome
		return nil
	}
	if err := run(); err != nil {
		msg := err.Error()
		entries := w.trace.Entries()
		if len(entries) == 0 || entries[0].Type != harness.EntryStart {
			w.trace.Started(harness.Start{Domain: j.runner.Name(), Version: j.runner.Version(), Definition: j.runner.Definition().Hash, Case: j.id, Model: j.decider.Model(), Limits: j.limits})
		}
		w.trace.Thrown(msg)
		entries = w.trace.Entries()
		rec.Steps, rec.Ended, rec.Error, rec.Outcome = 0, nil, nil, nil
		if end, ok := harness.EndOf(entries); ok {
			e := end.Ended
			rec.Steps, rec.Ended = end.Steps, &e
			if end.Error != "" {
				s := end.Error
				rec.Error = &s
			}
		} else {
			for _, e := range entries {
				if e.Type == harness.EntryQuestions {
					rec.Steps++
				}
			}
		}
		rec.Thrown = &msg
	}
	err = w.done()
	if files != nil {
		err = errors.Join(err, writeJSON(files.Result, rec))
	}
	return rec, err
}

func now() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

func recordOf(r harness.Runner, model string, limits harness.Limits, o Options, replay *ReplayRef) Record {
	return Record{
		Domain: r.Name(), Version: r.Version(), Definition: r.Definition(), Model: model,
		Limits: limits, Switch: o.Source, Set: o.Set, Replay: replay, Started: now(), Flags: o.Flags,
	}
}

func sameRun(a, b Record) string {
	key := struct {
		D, V, H, M string
		L          harness.Limits
		S          *SetRef
		R          *ReplayRef
	}{a.Domain, a.Version, a.Definition.Hash, a.Model, a.Limits, a.Set, a.Replay}
	k, _ := json.Marshal(key)
	return string(k)
}

// startRun is the record to start from: rec, or the folder's own when it
// holds the same run, which then goes on.
func startRun(out string, rec Record) (Record, error) {
	if !exists(RunFile(out)) {
		return rec, nil
	}
	before, err := ReadRecord(out)
	if err != nil {
		return rec, err
	}
	if sameRun(*before, rec) != sameRun(rec, rec) {
		return rec, &MismatchError{fmt.Sprintf("%s holds another run (%s %s, model %s, definition %.12s); use another folder", out, before.Domain, before.Version, before.Model, before.Definition.Hash)}
	}
	rec.Started = before.Started
	return rec, nil
}

func finishRun(out string, rec Record) error {
	t, err := SumTotals(out)
	if err != nil {
		return err
	}
	f := now()
	rec.Finished, rec.Totals = &f, &t
	return writeJSON(RunFile(out), rec)
}

// RunCases runs a domain on case folders into one run folder. Cases already
// done are skipped, so a stopped run goes on where it stopped; a folder of
// another run is refused. A canceled context stops the run between cases
// and in their requests; the cases it stopped are run again next time.
func RunCases(ctx context.Context, r harness.Runner, folders []string, d harness.Decider, o Options) error {
	if err := os.MkdirAll(CasesFolder(o.Out), 0o755); err != nil {
		return err
	}
	rec, err := startRun(o.Out, recordOf(r, d.Model(), r.Limits(), o, nil))
	if err != nil {
		return err
	}
	if err := writeJSON(RunFile(o.Out), rec); err != nil {
		return err
	}
	conc := max(1, o.Concurrency)
	shared := harness.Throttled(d, harness.NewSemaphore(conc))
	var progressMu sync.Mutex
	progress := func(e Event) {
		if o.Progress != nil {
			// One event at a time, so a caller needs no lock of its own.
			progressMu.Lock()
			defer progressMu.Unlock()
			o.Progress(e)
		}
	}
	one := func(folder string) {
		id := filepath.Base(folder)
		if o.Set == nil {
			if got, err := r.CaseID(folder); err == nil {
				id = got
			}
		}
		if !o.Rerun {
			if before, err := ReadResult(o.Out, id); err == nil && before != nil && before.Thrown == nil {
				progress(Event{Kind: EventSkipped, Case: id, Folder: folder, Result: before})
				return
			}
		}
		if ctx.Err() != nil {
			return
		}
		progress(Event{Kind: EventStarted, Case: id, Folder: folder})
		j := job{runner: r, folder: folder, id: id, decider: shared, limits: r.Limits()}
		if o.Set != nil {
			j.prepare = func() error {
				found, err := r.CaseID(folder)
				if err != nil {
					return err
				}
				if found != id {
					return fmt.Errorf("the case in %s has the id %s, but the set names it %s", folder, found, id)
				}
				return nil
			}
		}
		files := CaseFiles(o.Out, id)
		res, err := runCase(ctx, j, &files)
		if err != nil {
			progress(Event{Kind: EventFailed, Case: id, Folder: folder, Err: err})
			return
		}
		progress(Event{Kind: EventDone, Case: id, Folder: folder, Result: &res})
	}
	work := make(chan string)
	var wg sync.WaitGroup
	for range min(conc, max(1, len(folders))) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range work {
				one(f)
			}
		}()
	}
	for _, f := range folders {
		if ctx.Err() != nil {
			break
		}
		work <- f
	}
	close(work)
	wg.Wait()
	return errors.Join(finishRun(o.Out, rec), ctx.Err())
}

// ReplayOptions shape ReplayCase.
type ReplayOptions struct {
	// Fork repeats this many steps when IsFork, then Decider answers.
	Fork    int
	IsFork  bool
	Decider harness.Decider
	// Out, when set, is a run folder to write the replay to, as a run of
	// one case.
	Out    string
	Source Source
}

// ReplayCase runs a case again from its trace, under the trace's limits:
// every recorded answer, state and ending, or with a fork the first steps,
// after which the decider answers. The result's Thrown says why a replay
// failed, such as a recorded answer that no longer fits.
func ReplayCase(ctx context.Context, r harness.Runner, folder, tracePath string, o ReplayOptions) (CaseResult, error) {
	entries, err := ReadTrace(tracePath)
	if err != nil {
		return CaseResult{}, err
	}
	d := o.Decider
	if !o.IsFork {
		d = harness.RecordedModel(entries)
	}
	if d == nil {
		return CaseResult{}, errors.New("a fork needs the model that goes on after it")
	}
	replay, err := harness.ReplayOf(entries, o.Fork, o.IsFork)
	if err != nil {
		return CaseResult{}, err
	}
	id, err := r.CaseID(folder)
	if err != nil {
		return CaseResult{}, err
	}
	abs, _ := filepath.Abs(tracePath)
	j := job{runner: r, folder: folder, id: id, decider: d, limits: replay.Start.Limits, replay: replay, replayRoot: filepath.Dir(abs)}
	if o.Out == "" {
		return runCase(ctx, j, nil)
	}
	if err := os.MkdirAll(CasesFolder(o.Out), 0o755); err != nil {
		return CaseResult{}, err
	}
	ref := &ReplayRef{Trace: abs}
	if o.IsFork {
		f := o.Fork
		ref.Fork = &f
	}
	rec, err := startRun(o.Out, recordOf(r, d.Model(), j.limits, Options{Source: o.Source}, ref))
	if err != nil {
		return CaseResult{}, err
	}
	if err := writeJSON(RunFile(o.Out), rec); err != nil {
		return CaseResult{}, err
	}
	files := CaseFiles(o.Out, id)
	res, err := runCase(ctx, j, &files)
	if err != nil {
		return res, err
	}
	return res, finishRun(o.Out, rec)
}
