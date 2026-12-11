package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/daemon"
)

// LoadStart is what StartDaemon found or did.
type LoadStart struct {
	Client *daemon.Client
	// Ready is the status of a daemon that already had the model loaded:
	// there is nothing to wait for.
	Ready *daemon.Status
	// Exited reports the started daemon's exit, nil when this call did not
	// start one.
	Exited <-chan error
}

// StartDaemon makes sure a daemon holding want's model is running: one
// already loaded with it is reused, one still starting is waited for, and
// otherwise exe is started as `exe serve serveArgs...`. Wait for it with
// WaitLoaded unless Ready is set. The caller closes Client.
func StartDaemon(ctx context.Context, socket string, want d1.Options, exe string, serveArgs []string) (*LoadStart, error) {
	paths, err := daemon.Resolve(socket)
	if err != nil {
		return nil, err
	}
	c := daemon.NewClient(paths)
	st, err := c.Status(ctx)
	switch {
	case err == nil:
		if st.Protocol != daemon.ProtocolVersion {
			c.Close()
			return nil, fmt.Errorf("a dcide %s daemon is running (protocol %d); `dcide unload` it first", st.Version, st.Protocol)
		}
		if got, w := st.Options, daemon.OptionsOf(want); !SameModel(got, w) {
			c.Close()
			return nil, fmt.Errorf("a model is already loaded with --device %s%s; `dcide unload` first to load another",
				got.Device, dirNote(got.ModelDir))
		}
		if st.State == daemon.StateReady {
			return &LoadStart{Client: c, Ready: st}, nil
		}
		return &LoadStart{Client: c}, nil
	case !errors.Is(err, daemon.ErrNotRunning):
		c.Close()
		return nil, err
	}
	if running, _ := c.Running(); running {
		// Started, not listening yet: another load is bringing it up.
		return &LoadStart{Client: c}, nil
	}
	_, exited, err := c.Spawn(exe, append([]string{"serve"}, serveArgs...))
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("starting the daemon: %w", err)
	}
	return &LoadStart{Client: c, Exited: exited}, nil
}

// SameModel reports whether two daemons' options load the same model on
// the same device.
func SameModel(a, b daemon.ModelOptions) bool {
	return NormDevice(a.Device) == NormDevice(b.Device) && SamePath(a.ModelDir) == SamePath(b.ModelDir) &&
		SamePath(a.ORTLib) == SamePath(b.ORTLib) && a.GPUID == b.GPUID
}

func dirNote(dir string) string {
	if dir == "" {
		return ""
	}
	return " from " + dir
}

// WaitLoaded polls the daemon until its model is ready and returns its
// status, calling progress with each status while it loads (Fetch is set
// while it downloads). It reports why when the model does not load.
// Cancelled, it unloads the daemon it was waiting for rather than leave a
// half-loaded one behind.
func WaitLoaded(ctx context.Context, c *daemon.Client, exited <-chan error, progress func(*daemon.Status)) (*daemon.Status, error) {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			uctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = c.Unload(uctx)
			return nil, errors.New("load interrupted; the daemon was told to unload")
		case err := <-exited:
			msg := "the daemon exited before the model loaded"
			if err != nil {
				msg += " (" + err.Error() + ")"
			}
			if tail := c.LogTail(15); tail != "" {
				msg += "; its log, " + c.Paths.Log + ", ends:\n" + tail
			}
			return nil, errors.New(msg)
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
			return nil, err
		}
		switch st.State {
		case daemon.StateReady:
			return st, nil
		case daemon.StateError:
			return nil, fmt.Errorf("the model did not load: %s", st.Error)
		case daemon.StateStopping:
			return nil, errors.New("the daemon is unloading")
		}
		if progress != nil {
			progress(st)
		}
	}
}

// Unload outcomes.
const (
	NothingLoaded = "nothing loaded"
	Unloaded      = "unloaded"
	Killed        = "killed"
)

// Unload stops the daemon on socket, letting questions in flight finish
// for up to timeout. force kills it when it does not stop, or does not
// answer. It returns what happened and the daemon's pid.
func Unload(ctx context.Context, socket string, force bool, timeout time.Duration) (string, int, error) {
	paths, err := daemon.Resolve(socket)
	if err != nil {
		return "", 0, err
	}
	c := daemon.NewClient(paths)
	defer c.Close()
	pid, _ := c.PID()

	err = c.Unload(ctx)
	if errors.Is(err, daemon.ErrNotRunning) {
		running, _ := c.Running()
		if !running {
			return NothingLoaded, 0, nil
		}
		if !force {
			return "", pid, fmt.Errorf("the daemon (pid %d) holds its lock but does not answer; `dcide unload --force` kills it", pid)
		}
		return kill(ctx, c, pid)
	}
	if err != nil {
		return "", pid, err
	}
	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := c.WaitGone(wctx); err != nil {
		if !force || ctx.Err() != nil {
			return "", pid, fmt.Errorf("the daemon (pid %d) has not unloaded after %s: %w; `dcide unload --force` kills it", pid, timeout, err)
		}
		return kill(ctx, c, pid)
	}
	return Unloaded, pid, nil
}

func kill(ctx context.Context, c *daemon.Client, pid int) (string, int, error) {
	if err := c.Kill(); err != nil {
		return "", pid, fmt.Errorf("killing the daemon (pid %d): %w", pid, err)
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := c.WaitGone(wctx); err != nil {
		return "", pid, fmt.Errorf("the daemon (pid %d) was killed but still holds its lock: %w", pid, err)
	}
	// A killed daemon leaves its socket and pid file; the next load removes
	// them anyway, but a tidy runtime folder is less confusing.
	_ = os.Remove(c.Paths.Socket)
	_ = os.Remove(c.Paths.PID)
	return Killed, pid, nil
}

// DaemonStatus is the loaded model's status on socket, nil when no daemon
// is running.
func DaemonStatus(ctx context.Context, socket string) (*daemon.Status, error) {
	paths, err := daemon.Resolve(socket)
	if err != nil {
		return nil, err
	}
	c := daemon.NewClient(paths)
	defer c.Close()
	st, err := c.Status(ctx)
	if errors.Is(err, daemon.ErrNotRunning) {
		return nil, nil
	}
	return st, err
}

// DaemonLogTail is the last n lines of the daemon's log on socket.
func DaemonLogTail(socket string, n int) (string, error) {
	paths, err := daemon.Resolve(socket)
	if err != nil {
		return "", err
	}
	c := daemon.NewClient(paths)
	defer c.Close()
	return c.LogTail(n), nil
}
