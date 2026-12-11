// Package session is what dcide does, without a command line: settings,
// the model (this process's own or the daemon's), questions, batches,
// downloads, the daemon's lifecycle and status. The command line
// (internal/cli) parses flags into it and prints what it returns; the GUI
// (internal/gui) fills it from forms and draws what it returns. Neither
// re-implements the other's logic, so the two cannot drift apart.
package session

import (
	"context"
	"fmt"

	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/engine"
)

// Opener loads d1-2B (or a fake, in tests).
type Opener func(ctx context.Context, o d1.Options) (engine.Model, error)

// SpeechOpener loads the speech model (or a fake).
type SpeechOpener func(ctx context.Context, o asr.Options) (engine.Transcriber, error)

// Openers are how models are loaded. OpenASR nil refuses sound.
type Openers struct {
	Open    Opener
	OpenASR SpeechOpener
}

// Daemon modes.
const (
	DaemonAuto  = "auto"  // use the loaded model when there is one
	DaemonNever = "never" // always load one for this process
)

// Settings say where the models come from, what they run on, and whether
// a loaded model (the daemon) is used.
type Settings struct {
	D1  d1.Options
	ASR asr.Options
	// Daemon is DaemonAuto or DaemonNever.
	Daemon string
	// Socket names the daemon's socket; "" is $DCIDE_SOCKET, else the
	// runtime folder's.
	Socket  string
	Verbose bool
	// Explicit names the settings the user chose rather than took from the
	// environment, by their flag names ("device", "model-dir", "ort-lib",
	// "threads", ...). A loaded model is refused only for an explicit
	// device, model or runtime that differs from its own.
	Explicit map[string]bool
}

// Set reports whether the setting called name was chosen explicitly.
func (s Settings) Set(name string) bool { return s.Explicit[name] }

// Hooks are how long work reports itself. Each may be nil.
type Hooks struct {
	// Warn reports what an input was read without.
	Warn func(format string, args ...any)
	// Log reports what is loaded and where it runs (the CLI's -v).
	Log func(format string, args ...any)
	// WatchModel is called while d1-2B loads; the function it returns is
	// called when loading ends. The CLI draws the download from d1.Watch.
	WatchModel func() (stop func())
}

func (h Hooks) logf(format string, args ...any) {
	if h.Log != nil {
		h.Log(format, args...)
	}
}

// UsageError is a mistake in what was asked for, the caller's to fix: the
// CLI points to --help, the GUI to the field.
type UsageError struct{ Err error }

func (e UsageError) Error() string { return e.Err.Error() }
func (e UsageError) Unwrap() error { return e.Err }

// Usagef is a UsageError.
func Usagef(format string, args ...any) error {
	return UsageError{fmt.Errorf(format, args...)}
}

// SpeechOptions is the speech model's options a: the cache, runtime,
// threads, device id and offline setting come from d1's o, so the two
// models share them, as the command line has it.
func SpeechOptions(o d1.Options, a asr.Options) asr.Options {
	a.CacheDir, a.ORTLib, a.Threads, a.Offline = o.CacheDir, o.ORTLib, o.Threads, o.Offline
	a.GPUID = o.GPUID
	return a
}

// App is what the GUI is started with: this program and how it loads
// models.
type App struct {
	Version string
	// Exe is this program, which loading the model starts again as the
	// daemon.
	Exe     string
	Openers Openers
}
