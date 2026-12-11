//go:build !nogui && !(freebsd && !cgo)

// The window is left out with -tags nogui, and on FreeBSD without cgo:
// tk9.0 loads Tcl/Tk there through purego, whose cgo stand-in does not
// build with CGO_ENABLED=0 on FreeBSD.

package main

import (
	"os"
	"runtime"

	"github.com/xen0bit/dcide/internal/gui"
)

func init() {
	// Tk must run on the thread that started it, and on macOS that must be
	// the main thread: pin the main goroutine to it before anything else
	// runs, but only for `dcide gui`, so the command line stays free.
	if len(os.Args) > 1 && (os.Args[1] == "gui" || os.Args[1] == "--gui") {
		runtime.LockOSThread()
	}
	runGUI = gui.Run
}
