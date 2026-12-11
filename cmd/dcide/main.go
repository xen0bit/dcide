// Command dcide asks LiquidAI's d1-2B decision model typed questions about
// text, pictures, video and sound piped into it, and prints calibrated
// answers.
//
//	echo "I was charged twice" | dcide "Is this a billing issue?"
package main

import (
	"os"
	"runtime/debug"

	"github.com/xen0bit/dcide/internal/cli"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/session"
)

// openModel and openSpeech load the models; a dcide_fakemodel build swaps
// in fakes.
var (
	openModel  cli.Opener       = cli.OpenD1
	openSpeech cli.SpeechOpener = cli.OpenASR
)

// runGUI runs `dcide gui`; gui.go sets it unless built with -tags nogui.
var runGUI func(args []string, app session.App) error

// version and commit are set by the release build (-ldflags -X).
var (
	version = ""
	commit  = ""
)

func main() {
	v := version
	if v == "" {
		v = "devel"
		if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			v = bi.Main.Version // go install github.com/xen0bit/dcide/cmd/dcide@vX
		}
	}
	assets.UserAgent = "dcide/" + v
	if commit != "" {
		v += " (" + commit + ")"
	}
	env := cli.SystemEnv(v)
	env.Open, env.OpenASR = openModel, openSpeech
	env.GUI = runGUI
	os.Exit(cli.Main(os.Args[1:], env))
}
