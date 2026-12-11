//go:build linux || freebsd || openbsd || netbsd

package gui

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os/exec"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// nativeDialog asks the desktop's file chooser through the XDG portal,
// else zenity; errNoNative when there is neither. Cancelled is no paths
// and no error.
func nativeDialog(parent string, r request) ([]string, error) {
	paths, err := portalDialog(parent, r)
	if !errors.Is(err, errNoNative) {
		return paths, err
	}
	return zenityDialog(r)
}

// portalOpened, for tests, is told of each dialog the portal opens.
var portalOpened func(conn *dbus.Conn, handle dbus.ObjectPath)

// portalFilter is a(sa(us)): a name and its (kind 0 = glob, pattern) rules.
type portalFilter struct {
	Name  string
	Rules []portalRule
}

type portalRule struct {
	Kind    uint32
	Pattern string
}

func portalDialog(parent string, r request) ([]string, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, errNoNative
	}
	defer func() { _ = conn.Close() }()
	token := fmt.Sprintf("dcide%d", rand.Uint32())
	// Listen before asking, so a quick answer is not missed.
	if err := conn.AddMatchSignal(dbus.WithMatchInterface("org.freedesktop.portal.Request"), dbus.WithMatchMember("Response")); err != nil {
		return nil, errNoNative
	}
	signals := make(chan *dbus.Signal, 8)
	conn.Signal(signals)

	opts := map[string]dbus.Variant{"handle_token": dbus.MakeVariant(token), "modal": dbus.MakeVariant(true)}
	method := "OpenFile"
	switch {
	case r.save:
		method = "SaveFile"
		opts["current_name"] = dbus.MakeVariant(r.name)
	case r.folder:
		opts["directory"] = dbus.MakeVariant(true)
	default:
		opts["multiple"] = dbus.MakeVariant(r.multiple)
		if len(r.filters) > 0 {
			var fs []portalFilter
			for _, f := range r.filters {
				pf := portalFilter{Name: f.name}
				for _, g := range f.globs() {
					pf.Rules = append(pf.Rules, portalRule{0, g})
				}
				fs = append(fs, pf)
			}
			opts["filters"] = dbus.MakeVariant(fs)
			opts["current_filter"] = dbus.MakeVariant(fs[0])
		}
	}
	parentWindow := ""
	if parent != "" {
		parentWindow = "x11:" + parent
	}
	var handle dbus.ObjectPath
	obj := conn.Object("org.freedesktop.portal.Desktop", "/org/freedesktop/portal/desktop")
	if err := obj.Call("org.freedesktop.portal.FileChooser."+method, 0, parentWindow, r.title, opts).Store(&handle); err != nil {
		var de dbus.Error
		if errors.As(err, &de) && (strings.HasSuffix(de.Name, ".ServiceUnknown") || strings.HasSuffix(de.Name, ".UnknownMethod") || strings.HasSuffix(de.Name, ".UnknownInterface")) {
			return nil, errNoNative
		}
		return nil, fmt.Errorf("the desktop's file dialog: %w", err)
	}
	if portalOpened != nil {
		portalOpened(conn, handle)
	}
	// The answer comes on handle's path (the token's, or one of an older
	// portal's own).
	timeout := time.After(24 * time.Hour)
	for {
		select {
		case sig := <-signals:
			if sig == nil || sig.Path != handle || len(sig.Body) < 2 {
				continue
			}
			code, _ := sig.Body[0].(uint32)
			if code != 0 {
				return nil, nil // cancelled
			}
			results, _ := sig.Body[1].(map[string]dbus.Variant)
			uris, _ := results["uris"].Value().([]string)
			var paths []string
			for _, u := range uris {
				if pu, err := url.Parse(u); err == nil && pu.Scheme == "file" {
					paths = append(paths, pu.Path)
				}
			}
			return paths, nil
		case <-timeout:
			return nil, nil
		}
	}
}

// zenityDialog is GNOME's zenity, for desktops without the portal.
func zenityDialog(r request) ([]string, error) {
	exe, err := exec.LookPath("zenity")
	if err != nil {
		return nil, errNoNative
	}
	args := []string{"--file-selection", "--title=" + r.title}
	switch {
	case r.save:
		args = append(args, "--save", "--confirm-overwrite", "--filename="+r.name)
	case r.folder:
		args = append(args, "--directory")
	default:
		if r.multiple {
			args = append(args, "--multiple", "--separator=\n")
		}
		for _, f := range r.filters {
			args = append(args, "--file-filter="+f.name+" | "+strings.Join(f.globs(), " "))
		}
	}
	out, err := exec.Command(exe, args...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return nil, nil // cancelled
		}
		return nil, fmt.Errorf("zenity: %w", err)
	}
	var paths []string
	for _, l := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if l != "" {
			paths = append(paths, l)
		}
	}
	return paths, nil
}
