// Package daemon keeps d1-2B loaded between invocations: `dcide load`
// starts a process that holds the model and answers over a unix socket only
// its user can reach, later invocations ask it, and `dcide unload` stops it.
package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Paths are where one daemon keeps its socket, lock, pid and log.
type Paths struct {
	Dir    string `json:"dir"`
	Socket string `json:"socket"`
	Lock   string `json:"lock"`
	PID    string `json:"pid"`
	Log    string `json:"log"`
}

// maxSocketPath is the longest unix socket path every platform accepts:
// macOS's sun_path holds 104 bytes with the terminating NUL.
const maxSocketPath = 103

// RuntimeDir is where the daemon's files go: DCIDE_RUNTIME_DIR, else
// $XDG_RUNTIME_DIR/dcide on Linux, else dcide/run in the user cache.
func RuntimeDir() (string, error) {
	if d := os.Getenv("DCIDE_RUNTIME_DIR"); d != "" {
		return d, nil
	}
	if runtime.GOOS == "linux" {
		if x := os.Getenv("XDG_RUNTIME_DIR"); x != "" {
			return filepath.Join(x, "dcide"), nil
		}
	}
	c, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("no place for the daemon's socket (%w); set DCIDE_RUNTIME_DIR", err)
	}
	return filepath.Join(c, "dcide", "run"), nil
}

// Resolve is the daemon's paths. socket, when set (--socket or
// DCIDE_SOCKET), names the socket and the other files sit beside it.
func Resolve(socket string) (Paths, error) {
	if socket == "" {
		socket = os.Getenv("DCIDE_SOCKET")
	}
	var p Paths
	if socket != "" {
		abs, err := filepath.Abs(socket)
		if err != nil {
			return p, err
		}
		base := strings.TrimSuffix(abs, filepath.Ext(abs))
		p = Paths{Dir: filepath.Dir(abs), Socket: abs, Lock: base + ".lock", PID: base + ".pid", Log: base + ".log"}
	} else {
		dir, err := RuntimeDir()
		if err != nil {
			return p, err
		}
		p = Paths{Dir: dir, Socket: filepath.Join(dir, "dcide.sock"), Lock: filepath.Join(dir, "dcide.lock"),
			PID: filepath.Join(dir, "dcide.pid"), Log: filepath.Join(dir, "dcide.log")}
	}
	if len(p.Socket) > maxSocketPath {
		return p, fmt.Errorf("the daemon's socket path %s is %d bytes, more than the %d a unix socket allows; set DCIDE_RUNTIME_DIR to a shorter folder", p.Socket, len(p.Socket), maxSocketPath)
	}
	return p, nil
}

// Ensure creates the folder, private to this user, and refuses one that
// another user owns or others may write to: whoever can put a socket there
// would be answering this user's questions.
func (p Paths) Ensure() error {
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return err
	}
	st, err := os.Lstat(p.Dir)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s is not a folder", p.Dir)
	}
	return checkPrivate(p.Dir, st)
}

var errNotPrivate = errors.New("is not private to this user")
