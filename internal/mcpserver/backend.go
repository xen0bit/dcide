package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/session"
)

// Progress reports long work - a download, the model loading - to the
// client: a message, and how far along it is (total 0 when unknown).
type Progress func(message string, done, total float64)

// Backend answers the server's questions.
type Backend interface {
	// Ask answers one request. progress may be nil.
	Ask(ctx context.Context, w session.Work, progress Progress) (*engine.Result, error)
	// Status is what dcide_status reports.
	Status(ctx context.Context) (any, error)
	// Model names who answers, for flow records.
	Model() string
	Close()
}

// LocalBackend is the backend of `dcide mcp`, on the client's machine: the
// daemon's model when one is running, whatever it was loaded with; else one
// it starts exactly as a bare `dcide load` would, with the configured
// defaults, so every agent session on the machine shares one model. With
// Settings.Daemon set to never it loads a model of its own instead.
type LocalBackend struct {
	Settings session.Settings
	Openers  session.Openers
	// Exe is this program, started as `Exe serve` for the daemon.
	Exe     string
	Version string
	// Poll is how often a loading daemon is checked on (default 250ms).
	Poll time.Duration

	mu sync.Mutex
	a  session.Asker
}

// NewLocalBackend is a LocalBackend with the environment's settings:
// DCIDE_MODEL, DCIDE_DEVICE, the model `dcide models use` chose, and so on.
// daemonMode is session.DaemonAuto or session.DaemonNever.
func NewLocalBackend(daemonMode, socket, exe, version string, op session.Openers) *LocalBackend {
	o := d1.OptionsFromEnv()
	return &LocalBackend{
		Settings: session.Settings{
			D1: o, ASR: session.SpeechOptions(o, asr.OptionsFromEnv()),
			Daemon: daemonMode, Socket: socket,
		},
		Openers: op, Exe: exe, Version: version,
	}
}

// Ask asks the model, starting the daemon on the first request if none is
// running, and once more should the daemon have gone away since (unloaded,
// or its idle timeout).
func (b *LocalBackend) Ask(ctx context.Context, w session.Work, progress Progress) (*engine.Result, error) {
	for attempt := 0; ; attempt++ {
		a, err := b.asker(ctx, progress)
		if err != nil {
			return nil, err
		}
		res, err := a.Ask(ctx, w)
		if attempt == 0 && a.Daemon() != nil && errors.Is(err, daemon.ErrNotRunning) {
			b.forget(a)
			continue
		}
		return res, err
	}
}

func (b *LocalBackend) forget(a session.Asker) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.a == a {
		b.a.Close()
		b.a = nil
	}
}

func (b *LocalBackend) asker(ctx context.Context, progress Progress) (session.Asker, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.a != nil {
		return b.a, nil
	}
	if b.Settings.Daemon != session.DaemonNever {
		if err := b.ensureDaemon(ctx, progress); err != nil {
			return nil, err
		}
	}
	// Nothing is explicit: whatever the running daemon holds is used.
	s := b.Settings
	s.Explicit = nil
	a, err := session.NewAsker(ctx, s, b.Openers, session.Hooks{})
	if err != nil {
		return nil, err
	}
	b.a = a
	return a, nil
}

// ensureDaemon makes sure a daemon is running and its model loaded.
func (b *LocalBackend) ensureDaemon(ctx context.Context, progress Progress) error {
	st, err := session.DaemonStatus(ctx, b.Settings.Socket)
	if err != nil {
		return err
	}
	var c *daemon.Client
	var exited <-chan error
	switch {
	case st != nil && st.State == daemon.StateReady:
		return nil
	case st != nil:
		paths, err := daemon.Resolve(b.Settings.Socket)
		if err != nil {
			return err
		}
		c = daemon.NewClient(paths)
	default:
		if progress != nil {
			progress("starting the dcide daemon (dcide load)", 0, 0)
		}
		// No arguments: `dcide serve` reads the same environment and
		// configuration a bare `dcide load` does.
		ls, err := session.StartDaemon(ctx, b.Settings.Socket, b.Settings.D1, b.Exe, nil)
		if err != nil {
			return err
		}
		if ls.Ready != nil {
			ls.Client.Close()
			return nil
		}
		c, exited = ls.Client, ls.Exited
	}
	defer c.Close()
	return b.waitLoaded(ctx, c, exited, progress)
}

// waitLoaded waits for the daemon's model. Unlike session.WaitLoaded it
// leaves the daemon be when the call is cancelled: other sessions may be
// waiting on the same daemon, and the download goes on for the next call.
func (b *LocalBackend) waitLoaded(ctx context.Context, c *daemon.Client, exited <-chan error, progress Progress) error {
	poll := b.Poll
	if poll <= 0 {
		poll = 250 * time.Millisecond
	}
	tick := time.NewTicker(poll)
	defer tick.Stop()
	shown := ""
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-exited:
			msg := "the dcide daemon exited before the model loaded"
			if err != nil {
				msg += " (" + err.Error() + ")"
			}
			if tail := c.LogTail(15); tail != "" {
				msg += "; its log, " + c.Paths.Log + ", ends:\n" + tail
			}
			return errors.New(msg)
		case <-tick.C:
		}
		st, err := c.Status(ctx)
		if errors.Is(err, daemon.ErrNotRunning) {
			continue // not listening yet
		}
		if err != nil {
			if ctx.Err() != nil {
				continue
			}
			return err
		}
		switch st.State {
		case daemon.StateReady:
			return nil
		case daemon.StateError:
			return fmt.Errorf("the model did not load: %s (`dcide status` and the daemon's log, %s, say more)", st.Error, c.Paths.Log)
		case daemon.StateStopping:
			return errors.New("the dcide daemon is unloading; try again in a moment")
		}
		if progress == nil {
			continue
		}
		if st.Fetch != nil {
			progress(fmt.Sprintf("downloading %s (first use only)", st.Fetch.File), float64(st.Fetch.Done), float64(st.Fetch.Total))
		} else if shown != "loading" {
			shown = "loading"
			progress("loading the model", 0, 0)
		}
	}
}

// Status is `dcide status`'s report, without loading anything, and how
// this server reaches the model.
func (b *LocalBackend) Status(ctx context.Context) (any, error) {
	r, err := session.Status(ctx, b.Settings.D1, b.Settings.ASR, b.Settings.Socket, b.Version, b.Openers.Open, false)
	if err != nil {
		return nil, err
	}
	out := r.JSON()
	how := "the dcide daemon: the one running, else one this server starts with the configured defaults on the first question"
	if b.Settings.Daemon == session.DaemonNever {
		how = "a model of this server's own, loaded on the first question (--no-daemon)"
	}
	out["mcp"] = map[string]any{"answers_with": how}
	if b.Settings.Daemon == session.DaemonNever {
		out["watch"] = Watch{Note: "a server with a model of its own (--no-daemon) shows its work nowhere: without it, dcide gui's Agent tab does"}
	} else {
		out["watch"] = WatchOf(r.Daemon)
	}
	if !r.Cached.CPU && !r.Cached.GPU && r.Daemon == nil {
		out["hint"] = "the model is not downloaded yet: the first question downloads about 2 GB, which can take minutes. `dcide fetch` in a terminal gets it ahead of time."
	}
	return out, nil
}

// Model is the decision model's name.
func (b *LocalBackend) Model() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.a != nil {
		if st := b.a.Daemon(); st != nil {
			if st.Info != nil && st.Info.Model != "" {
				return st.Info.Model
			}
			if st.Options.Model != "" {
				return st.Options.Model
			}
			return assets.DefaultDecision()
		}
	}
	return session.ModelName(b.Settings)
}

// Close frees this server's own model, if it loaded one; a daemon stays.
func (b *LocalBackend) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.a != nil {
		b.a.Close()
		b.a = nil
	}
}

// FuncBackend answers with functions: how the daemon serves MCP over HTTP
// with the model it holds.
type FuncBackend struct {
	AskFunc    func(ctx context.Context, job engine.Job) (*engine.Result, error)
	StatusFunc func(ctx context.Context) (any, error)
	ModelFunc  func() string
}

// Ask asks AskFunc.
func (f FuncBackend) Ask(ctx context.Context, w session.Work, _ Progress) (*engine.Result, error) {
	return f.AskFunc(ctx, w.Job)
}

// Status is StatusFunc's.
func (f FuncBackend) Status(ctx context.Context) (any, error) { return f.StatusFunc(ctx) }

// Model is ModelFunc's.
func (f FuncBackend) Model() string { return f.ModelFunc() }

// Close does nothing: the daemon owns the model.
func (f FuncBackend) Close() {}
