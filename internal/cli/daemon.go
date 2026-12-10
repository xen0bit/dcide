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
		return usageError{err}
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
	if env.OpenASR != nil {
		so := f.model.speech(fs, o, Env{Stderr: env.Stderr})
		if err := so.Check(); err != nil {
			return usageError{err}
		}
		if f.model.verbose {
			so.Log = log
		}
		so.Progress = nil
		openASR = func(ctx context.Context) (engine.Transcriber, error) { return env.OpenASR(ctx, so) }
	}
	err = daemon.Serve(ctx, daemon.Config{
		Paths: paths, Options: o, Open: env.Open, OpenASR: openASR,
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
		return usageError{err}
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
	paths, err := daemon.Resolve(f.socket)
	if err != nil {
		return err
	}
	want := f.model.apply(fs, d1.OptionsFromEnv())
	c := daemon.NewClient(paths)
	defer c.Close()

	st, err := c.Status(ctx)
	switch {
	case err == nil:
		if st.Protocol != daemon.ProtocolVersion {
			return fmt.Errorf("a dcide %s daemon is running (protocol %d); `dcide unload` it first", st.Version, st.Protocol)
		}
		if got, w := st.Options, daemon.OptionsOf(want); !sameModel(got, w) {
			return fmt.Errorf("a model is already loaded with --device %s%s; `dcide unload` first to load another",
				got.Device, dirNote(got.ModelDir))
		}
		if st.State == daemon.StateReady {
			_, _ = fmt.Fprintf(env.Stderr, "dcide: already loaded (pid %d)\n", st.PID)
			return writeJSON(env.Stdout, st, env.StdoutTTY)
		}
		return waitLoaded(ctx, env, c, nil)
	case !errors.Is(err, daemon.ErrNotRunning):
		return err
	}
	if running, _ := c.Running(); running {
		// Started, not listening yet: another load is bringing it up.
		return waitLoaded(ctx, env, c, nil)
	}
	_, exited, err := c.Spawn(env.Exe, append([]string{"serve"}, args...))
	if err != nil {
		return fmt.Errorf("starting the daemon: %w", err)
	}
	return waitLoaded(ctx, env, c, exited)
}

func sameModel(a, b daemon.ModelOptions) bool {
	return normDevice(a.Device) == normDevice(b.Device) && samePath(a.ModelDir) == samePath(b.ModelDir) &&
		samePath(a.ORTLib) == samePath(b.ORTLib) && a.GPUID == b.GPUID
}

func dirNote(dir string) string {
	if dir == "" {
		return ""
	}
	return " from " + dir
}

// waitLoaded polls the daemon until its model is ready, drawing its
// downloads, and reports why when it is not. Interrupted, it unloads the
// daemon it was waiting for rather than leave a half-loaded one behind.
func waitLoaded(ctx context.Context, env Env, c *daemon.Client, exited <-chan error) error {
	p := &progress{w: env.Stderr, tty: env.StderrTTY}
	defer p.done()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	shown := false
	for {
		select {
		case <-ctx.Done():
			p.done()
			uctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = c.Unload(uctx)
			return errors.New("load interrupted; the daemon was told to unload")
		case err := <-exited:
			p.done()
			msg := "the daemon exited before the model loaded"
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
			p.done()
			dev := st.Options.Device
			if st.Info != nil {
				dev = st.Info.Device
			}
			_, _ = fmt.Fprintf(env.Stderr, "dcide: d1-2B loaded on %s (pid %d); `dcide unload` frees it\n", dev, st.PID)
			return writeJSON(env.Stdout, st, env.StdoutTTY)
		case daemon.StateError:
			p.done()
			return fmt.Errorf("the model did not load: %s", st.Error)
		case daemon.StateStopping:
			p.done()
			return errors.New("the daemon is unloading")
		}
		if st.Fetch != nil {
			p.asset(assets.Event{Step: "fetching", Name: st.Fetch.File, Done: st.Fetch.Done, Total: st.Fetch.Total})
		} else if !shown && env.StderrTTY {
			p.done()
			_, _ = fmt.Fprint(env.Stderr, "loading d1-2B...")
			p.open, shown = true, true
		}
	}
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
		return usageError{err}
	}
	if *help {
		_, _ = fmt.Fprint(env.Stdout, "Usage: dcide unload [--force] [--timeout D]\n\nStops the daemon `dcide load` started, freeing the model's memory. Questions\nalready being answered finish first.\n\n"+fs.FlagUsages())
		return nil
	}
	paths, err := daemon.Resolve(*socket)
	if err != nil {
		return err
	}
	c := daemon.NewClient(paths)
	defer c.Close()
	pid, _ := c.PID()

	err = c.Unload(ctx)
	if errors.Is(err, daemon.ErrNotRunning) {
		running, _ := c.Running()
		if !running {
			_, _ = fmt.Fprintln(env.Stderr, "dcide: nothing loaded")
			return nil
		}
		if !*force {
			return fmt.Errorf("the daemon (pid %d) holds its lock but does not answer; `dcide unload --force` kills it", pid)
		}
		return kill(ctx, env, c, pid)
	}
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	if err := c.WaitGone(wctx); err != nil {
		if !*force || ctx.Err() != nil {
			return fmt.Errorf("the daemon (pid %d) has not unloaded after %s: %w; `dcide unload --force` kills it", pid, *timeout, err)
		}
		return kill(ctx, env, c, pid)
	}
	_, _ = fmt.Fprintf(env.Stderr, "dcide: unloaded (pid %d)\n", pid)
	return nil
}

func kill(ctx context.Context, env Env, c *daemon.Client, pid int) error {
	if err := c.Kill(); err != nil {
		return fmt.Errorf("killing the daemon (pid %d): %w", pid, err)
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := c.WaitGone(wctx); err != nil {
		return fmt.Errorf("the daemon (pid %d) was killed but still holds its lock: %w", pid, err)
	}
	// A killed daemon leaves its socket and pid file; the next load removes
	// them anyway, but a tidy runtime folder is less confusing.
	_ = os.Remove(c.Paths.Socket)
	_ = os.Remove(c.Paths.PID)
	_, _ = fmt.Fprintf(env.Stderr, "dcide: killed (pid %d)\n", pid)
	return nil
}
