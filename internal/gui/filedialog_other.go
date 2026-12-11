//go:build !(linux || freebsd || openbsd || netbsd)

package gui

// nativeDialog: on macOS and Windows Tk's dialogs are the system's own.
func nativeDialog(string, request) ([]string, error) { return nil, errNoNative }
