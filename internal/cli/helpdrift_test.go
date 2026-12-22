package cli

import (
	"strings"
	"testing"

	"github.com/spf13/pflag"
)

// TestUsageNamesEveryFlag keeps the hand-written --help in step with the
// flags an ask takes: one added without a word in the help is caught here.
func TestUsageNamesEveryFlag(t *testing.T) {
	fs := newFlags(&options{})
	fs.VisitAll(func(f *pflag.Flag) {
		if f.Hidden {
			return
		}
		if !strings.Contains(usage, "--"+f.Name) {
			t.Errorf("dcide --help does not mention --%s", f.Name)
		}
	})
}

// TestFlowUsageNamesEveryFlag does the same for dcide flow's own flags (the
// model's are an ask's, and named there).
func TestFlowUsageNamesEveryFlag(t *testing.T) {
	model := pflag.NewFlagSet("model", pflag.ContinueOnError)
	(&modelFlags{}).register(model)
	fs := newFlowFlags("run", &flowFlags{})
	fs.VisitAll(func(f *pflag.Flag) {
		if f.Hidden || model.Lookup(f.Name) != nil {
			return
		}
		if !strings.Contains(flowUsage, "--"+f.Name) && !strings.Contains(usage, "--"+f.Name) {
			t.Errorf("dcide help flow does not mention --%s", f.Name)
		}
	})
}

// TestHelpCommand checks dcide help COMMAND is each command's own help.
func TestHelpCommand(t *testing.T) {
	for _, cmd := range []string{"load", "serve", "fetch", "models", "transcribe", "status", "unload", "flow", "mcp", "skill", "version"} {
		var out strings.Builder
		env := Env{Stdout: &out, Stderr: &out}
		if code := Main([]string{"help", cmd}, env); code != ExitOK {
			t.Errorf("dcide help %s: exit %d: %s", cmd, code, out.String())
			continue
		}
		if !strings.Contains(out.String(), "dcide "+cmd) && !strings.Contains(out.String(), "Flows:") {
			t.Errorf("dcide help %s is not its help: %.200s", cmd, out.String())
		}
	}
	var out strings.Builder
	if code := Main([]string{"help", "nope"}, Env{Stdout: &out, Stderr: &out}); code == ExitOK {
		t.Error("dcide help nope succeeded")
	}
}

// TestServeHelpNamesTheHTTPFlags keeps dcide serve --help's prose in step
// with its security flags.
func TestServeHelpNamesTheHTTPFlags(t *testing.T) {
	fs, _ := newServeFlags("serve")
	fs.VisitAll(func(f *pflag.Flag) {
		if strings.HasPrefix(f.Name, "http-") && f.Name != "http-allow-origin" && f.Name != "http-max-body" && f.Name != "http-max-media" && !strings.Contains(serveUsage, "--"+f.Name) {
			t.Errorf("dcide serve --help's text does not explain --%s", f.Name)
		}
	})
}
