package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/pflag"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/session"
)

// serveFlags are the flags `load` and `serve` share: the model's, and the
// daemon's own.
type serveFlags struct {
	model         modelFlags
	idleTimeout   time.Duration
	maxConcurrent int
	socket        string
	help          bool
}

func newServeFlags(name string) (*pflag.FlagSet, *serveFlags) {
	fs := pflag.NewFlagSet("dcide "+name, pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	fs.SortFlags = false
	f := &serveFlags{}
	f.model.register(fs)
	fs.DurationVar(&f.idleTimeout, "idle-timeout", 0, "unload after this long without a question, e.g. 30m (default: never)")
	fs.IntVar(&f.maxConcurrent, "max-concurrent", 4, "requests read and answered at once; the model itself runs one at a time")
	fs.StringVar(&f.socket, "socket", "", "the socket to listen on (default $DCIDE_SOCKET, else the runtime folder)")
	fs.BoolVarP(&f.help, "help", "h", false, "show this help")
	return fs, f
}

const loadUsage = `Usage: dcide load [flags]

Loads d1-2B into a background process that keeps it, so later dcide calls
skip loading it. They use it on their own; --no-daemon opts a call out.
'dcide unload' frees it. The model stays loaded until then, unless
--idle-timeout says otherwise.

`

const serveUsage = `Usage: dcide serve [flags]

Runs the process 'dcide load' starts, in the foreground: for systemd,
launchd, or a terminal. SIGINT or SIGTERM, or 'dcide unload', unloads it.

`

func logTo(w io.Writer) func(string, ...any) {
	return func(format string, args ...any) {
		_, _ = fmt.Fprintf(w, "%s dcide: %s\n", time.Now().Format(time.RFC3339), fmt.Sprintf(format, args...))
	}
}

// runServe is `dcide serve`: the daemon itself.
func runServe(ctx context.Context, args []string, env Env) error {
	fs, f := newServeFlags("serve")
	if err := fs.Parse(args); err != nil {
		return usageError{Err: err}
	}
	if f.help {
		_, _ = fmt.Fprint(env.Stdout, serveUsage+fs.FlagUsages())
		return nil
	}
	if fs.NArg() > 0 {
		return usagef("serve takes no arguments, not %q", fs.Arg(0))
	}
	paths, err := daemon.Resolve(f.socket)
	if err != nil {
		return err
	}
	o := f.model.apply(fs, d1.OptionsFromEnv())
	log := logTo(env.Stderr)
	if f.model.verbose {
		o.Log = log
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	var openASR func(context.Context) (engine.Transcriber, error)
	var asrModel string
	if env.OpenASR != nil {
		so := f.model.speech(fs, o, Env{Stderr: env.Stderr})
		if err := so.Check(); err != nil {
			return usageError{Err: err}
		}
		if f.model.verbose {
			so.Log = log
		}
		so.Progress = nil
		if so.Dir == "" {
			asrModel, _, _ = assets.ASRVariantOf(so.Model)
		}
		openASR = func(ctx context.Context) (engine.Transcriber, error) { return env.OpenASR(ctx, so) }
	}
	err = daemon.Serve(ctx, daemon.Config{
		Paths: paths, Options: o, Open: env.Open, OpenASR: openASR, ASRModel: asrModel,
		IdleTimeout: f.idleTimeout, MaxConcurrent: f.maxConcurrent,
		Version: env.Version, Log: log,
	})
	if errors.Is(err, daemon.ErrRunning) {
		c := daemon.NewClient(paths)
		if pid, perr := c.PID(); perr == nil {
			return fmt.Errorf("%w (pid %d); `dcide status` shows it, `dcide unload` stops it", err, pid)
		}
	}
	return err
}

// runLoad is `dcide load`: start the daemon, wait until its model is
// loaded, and print its status.
func runLoad(ctx context.Context, args []string, env Env) error {
	fs, f := newServeFlags("load")
	foreground := fs.Bool("foreground", false, "run in this terminal instead of the background (as dcide serve)")
	if err := fs.Parse(args); err != nil {
		return usageError{Err: err}
	}
	if f.help {
		_, _ = fmt.Fprint(env.Stdout, loadUsage+fs.FlagUsages())
		return nil
	}
	if fs.NArg() > 0 {
		return usagef("load takes no arguments, not %q", fs.Arg(0))
	}
	if *foreground {
		return runServe(ctx, withoutFlag(args, "--foreground"), env)
	}
	want := f.model.apply(fs, d1.OptionsFromEnv())
	ls, err := session.StartDaemon(ctx, f.socket, want, env.Exe, args)
	if err != nil {
		return err
	}
	defer ls.Client.Close()
	if ls.Ready != nil {
		_, _ = fmt.Fprintf(env.Stderr, "dcide: already loaded (pid %d)\n", ls.Ready.PID)
		return writeJSON(env.Stdout, ls.Ready, env.StdoutTTY)
	}
	return waitLoaded(ctx, env, ls)
}

// waitLoaded waits for the daemon's model, drawing its downloads, and
// prints its status once it is loaded.
func waitLoaded(ctx context.Context, env Env, ls *session.LoadStart) error {
	p := &progress{w: env.Stderr, tty: env.StderrTTY}
	defer p.done()
	shown := false
	st, err := session.WaitLoaded(ctx, ls.Client, ls.Exited, func(st *daemon.Status) {
		if st.Fetch != nil {
			p.asset(assets.Event{Step: "fetching", Name: st.Fetch.File, Done: st.Fetch.Done, Total: st.Fetch.Total})
		} else if !shown && env.StderrTTY {
			p.done()
			_, _ = fmt.Fprint(env.Stderr, "loading d1-2B...")
			p.open, shown = true, true
		}
	})
	p.done()
	if err != nil {
		return err
	}
	dev := st.Options.Device
	if st.Info != nil {
		dev = st.Info.Device
	}
	_, _ = fmt.Fprintf(env.Stderr, "dcide: d1-2B loaded on %s (pid %d); `dcide unload` frees it\n", dev, st.PID)
	return writeJSON(env.Stdout, st, env.StdoutTTY)
}

// withoutFlag is args without a boolean flag.
func withoutFlag(args []string, flag string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if a != flag && a != flag+"=true" {
			out = append(out, a)
		}
	}
	return out
}

// runUnload is `dcide unload`: stop the daemon, freeing its model.
func runUnload(ctx context.Context, args []string, env Env) error {
	fs := pflag.NewFlagSet("dcide unload", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	socket := fs.String("socket", "", "the daemon's socket (default $DCIDE_SOCKET, else the runtime folder)")
	force := fs.Bool("force", false, "kill the daemon if it has not unloaded within --timeout")
	timeout := fs.Duration("timeout", time.Minute, "how long to wait for questions in flight to finish")
	help := fs.BoolP("help", "h", false, "show this help")
	if err := fs.Parse(args); err != nil {
		return usageError{Err: err}
	}
	if *help {
		_, _ = fmt.Fprint(env.Stdout, "Usage: dcide unload [--force] [--timeout D]\n\nStops the daemon `dcide load` started, freeing the model's memory. Questions\nalready being answered finish first.\n\n"+fs.FlagUsages())
		return nil
	}
	what, pid, err := session.Unload(ctx, *socket, *force, *timeout)
	if err != nil {
		return err
	}
	switch what {
	case session.NothingLoaded:
		_, _ = fmt.Fprintln(env.Stderr, "dcide: nothing loaded")
	default:
		_, _ = fmt.Fprintf(env.Stderr, "dcide: %s (pid %d)\n", what, pid)
	}
	return nil
}
