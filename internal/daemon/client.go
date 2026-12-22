package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/xen0bit/dcide/internal/progress"
)

// ErrNotRunning is a client finding no daemon at its socket: none was
// started, or the one that was has gone.
var ErrNotRunning = errors.New("no dcide daemon is running")

// Client talks to the daemon at Paths.
type Client struct {
	Paths Paths
	hc    *http.Client
}

type dialError struct{ err error }

func (e *dialError) Error() string { return e.err.Error() }
func (e *dialError) Unwrap() error { return e.err }

// NewClient is a client for the daemon at p.
func NewClient(p Paths) *Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 2 * time.Second}
			c, err := d.DialContext(ctx, "unix", p.Socket)
			if err != nil {
				return nil, &dialError{err}
			}
			return c, nil
		},
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     30 * time.Second,
	}
	return &Client{Paths: p, hc: &http.Client{Transport: tr}}
}

// Close releases idle connections.
func (c *Client) Close() { c.hc.CloseIdleConnections() }

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	return c.stream(ctx, method, path, body, func(dec *json.Decoder) error {
		if out == nil {
			return nil
		}
		return dec.Decode(out)
	})
}

// statusError is an answer that is not the daemon's own error: another
// version's, without the endpoint asked.
type statusError struct {
	code   int
	status string
}

func (e *statusError) Error() string { return "the dcide daemon answered " + e.status }

// stream makes a request and hands a successful answer's JSON to read.
func (c *Client) stream(ctx context.Context, method, path string, body any, read func(*json.Decoder) error) error {
	return c.request(ctx, method, path, body, func(r io.Reader) error { return read(json.NewDecoder(r)) })
}

// request makes a request and hands a successful answer's body to read.
func (c *Client) request(ctx context.Context, method, path string, body any, read func(io.Reader) error) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	// The host is ignored: the transport always dials the socket.
	req, err := http.NewRequestWithContext(ctx, method, "http://dcide"+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		var de *dialError
		if errors.As(err, &de) {
			return fmt.Errorf("%w (%v)", ErrNotRunning, de.err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("talking to the dcide daemon: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		var eb errorBody
		if err := json.NewDecoder(resp.Body).Decode(&eb); err != nil || eb.Error == nil {
			return &statusError{resp.StatusCode, resp.Status}
		}
		return eb.Error
	}
	return read(resp.Body)
}

// Status is the daemon's status, or ErrNotRunning.
func (c *Client) Status(ctx context.Context) (*Status, error) {
	var st Status
	if err := c.do(ctx, http.MethodGet, "/v1/status", nil, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

// Ask asks the daemon one request.
func (c *Client) Ask(ctx context.Context, req AskRequest) (*AskResponse, error) {
	if progress.On(ctx) {
		return c.askProgress(ctx, req)
	}
	var out AskResponse
	if err := c.do(ctx, http.MethodPost, "/v1/ask", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// askProgress is Ask with the daemon's progress reported to ctx as it
// comes.
func (c *Client) askProgress(ctx context.Context, req AskRequest) (*AskResponse, error) {
	req.Progress = true
	var out *AskResponse
	var askErr error
	err := c.stream(ctx, http.MethodPost, "/v1/ask", req, func(dec *json.Decoder) error {
		for {
			var l AskLine
			if err := dec.Decode(&l); err != nil {
				if errors.Is(err, io.EOF) {
					return fmt.Errorf("the dcide daemon stopped answering")
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return fmt.Errorf("reading the dcide daemon's answer: %w", err)
			}
			switch {
			case l.Progress != nil:
				progress.Forward(ctx, *l.Progress)
			case l.Error != nil:
				askErr = l.Error
				return nil
			case l.Result != nil:
				out = l.Result
				return nil
			}
		}
	})
	if err != nil {
		return nil, err
	}
	if askErr != nil {
		return nil, askErr
	}
	return out, nil
}

// Unload asks the daemon to stop. It returns once the daemon has agreed;
// WaitGone waits for it to finish.
func (c *Client) Unload(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/v1/unload", nil, nil)
}

// Running reports whether a daemon holds the lock: alive, whether or not its
// socket answers yet.
func (c *Client) Running() (bool, error) {
	if _, err := os.Stat(c.Paths.Lock); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	unlock, held, err := tryLock(c.Paths.Lock)
	if err != nil {
		return false, err
	}
	if !held {
		unlock()
	}
	return held, nil
}

// WaitGone waits until no daemon holds the lock: the process has exited, or
// is about to with nothing left to do.
func (c *Client) WaitGone(ctx context.Context) error {
	for {
		running, err := c.Running()
		if err != nil || !running {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// PID is the daemon's process id, from its pid file.
func (c *Client) PID() (int, error) {
	raw, err := os.ReadFile(c.Paths.PID)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(raw)))
}

// Kill ends the daemon's process without waiting for it to unload.
func (c *Client) Kill() error {
	pid, err := c.PID()
	if err != nil {
		return err
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}

// Spawn starts `exe args...` (a `dcide serve`) detached from this process,
// its output going to the daemon log. The channel says when it exits, for as
// long as this process lives to see it.
func (c *Client) Spawn(exe string, args []string) (*exec.Cmd, <-chan error, error) {
	if err := c.Paths.Ensure(); err != nil {
		return nil, nil, err
	}
	logf, err := os.OpenFile(c.Paths.Log, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = logf.Close() }() // the child has its own copy
	cmd := exec.Command(exe, args...)
	cmd.Stdout, cmd.Stderr = logf, logf
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	return cmd, exited, nil
}

// LogTail is the last n lines of the daemon log.
func (c *Client) LogTail(n int) string {
	raw, err := os.ReadFile(c.Paths.Log)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
