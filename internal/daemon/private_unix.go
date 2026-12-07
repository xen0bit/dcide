//go:build unix

package daemon

import (
	"fmt"
	"os"
	"syscall"
)

// checkPrivate refuses a folder another user owns, or one group or others
// may write to.
func checkPrivate(dir string, st os.FileInfo) error {
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if int(sys.Uid) != os.Getuid() {
		return fmt.Errorf("%s %w: it belongs to uid %d", dir, errNotPrivate, sys.Uid)
	}
	if st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s %w: its mode is %v; chmod 700 it", dir, errNotPrivate, st.Mode().Perm())
	}
	return nil
}
