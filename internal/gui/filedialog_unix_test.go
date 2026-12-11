//go:build linux || freebsd || openbsd || netbsd

package gui

import (
	"os"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// TestPortalDialog opens the desktop's file chooser through the portal and
// closes it again. It needs a desktop session: DCIDE_TEST_PORTAL=1.
func TestPortalDialog(t *testing.T) {
	if os.Getenv("DCIDE_TEST_PORTAL") == "" {
		t.Skip("DCIDE_TEST_PORTAL=1 opens a file dialog on the desktop")
	}
	opened := make(chan struct{})
	portalOpened = func(conn *dbus.Conn, handle dbus.ObjectPath) {
		close(opened)
		go func() {
			time.Sleep(1500 * time.Millisecond)
			_ = conn.Object("org.freedesktop.portal.Desktop", handle).Call("org.freedesktop.portal.Request.Close", 0).Err
		}()
	}
	defer func() { portalOpened = nil }()
	type result struct {
		paths []string
		err   error
	}
	done := make(chan result, 1)
	go func() {
		p, err := portalDialog("", request{title: "dcide test: closes itself", multiple: true, filters: inputFilters})
		done <- result{p, err}
	}()
	select {
	case <-opened:
	case r := <-done:
		t.Fatalf("the portal did not open a dialog: %v", r.err)
	case <-time.After(10 * time.Second):
		t.Fatal("no dialog in 10 s")
	}
	select {
	case r := <-done:
		t.Logf("closed: paths %q, err %v", r.paths, r.err)
	case <-time.After(5 * time.Second):
		// Closing a request ends it without a Response signal on some
		// portals; the dialog opening is what this checks.
		t.Log("closed without an answer")
	}
}
