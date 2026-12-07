//go:build unix

package daemon

import (
	"os/exec"
	"syscall"
)

// detach makes cmd its own session, so it outlives the terminal and the
// shell that started it.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
