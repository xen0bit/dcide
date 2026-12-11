package cli

import (
	"context"
	"fmt"
	"text/tabwriter"

	"github.com/xen0bit/dcide/internal/config"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/session"
)

const modelsUsage = `Usage:
  dcide models [--json]      the speech models: which is downloaded, which is used
  dcide models use NAME      use NAME unless --asr-model or $DCIDE_ASR_MODEL say
                             otherwise, from now on (saved in %s)
  dcide models use --reset   go back to the default

d1-2B answers the questions; the speech model writes sound down for it. Fetch
one ahead with dcide fetch --asr-model NAME, or let the first sound do it.

`

// runModels is `dcide models [use NAME]`: the speech models to choose
// from, and the default saved in dcide's config file.
func runModels(ctx context.Context, args []string, env Env) error {
	fs, m := subFlags("models")
	asJSON := fs.Bool("json", false, "print JSON")
	reset := fs.Bool("reset", false, "with use, forget the saved choice")
	help := fs.BoolP("help", "h", false, "show this help")
	if err := fs.Parse(args); err != nil {
		return usageError{Err: err}
	}
	if *help {
		_, _ = fmt.Fprintf(env.Stdout, modelsUsage+"%s", config.Path(), fs.FlagUsages())
		return nil
	}
	o := m.apply(fs, d1.OptionsFromEnv())
	switch {
	case fs.NArg() == 0:
		if *reset {
			return usagef("--reset goes with use")
		}
		return listModels(env, m.speech(fs, o, env).Model, m.assetOptions(o, env), *asJSON)
	case fs.Arg(0) != "use":
		return usagef("models takes use NAME, not %q", fs.Arg(0))
	case *reset && fs.NArg() == 1:
		return useModel(ctx, env, "")
	case !*reset && fs.NArg() == 2:
		return useModel(ctx, env, fs.Arg(1))
	default:
		return usagef("models use takes one speech model's name, or --reset")
	}
}

func listModels(env Env, selected string, ao assets.Options, asJSON bool) error {
	if _, _, err := assets.ASRVariantOf(selected); err != nil {
		return err
	}
	ms := session.ASRModels(ao, selected)
	if asJSON {
		var out []map[string]any
		for _, m := range ms {
			out = append(out, map[string]any{"name": m.Name, "label": m.Label, "size": m.Size, "cached": m.Cached, "default": m.Default, "selected": m.Selected})
		}
		return writeJSON(env.Stdout, map[string]any{"asr_models": out}, true)
	}
	w := tabwriter.NewWriter(env.Stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "\tSPEECH MODEL\tSIZE\tDOWNLOADED\t")
	for _, m := range ms {
		mark, got := " ", "no"
		if m.Selected {
			mark = "*"
		}
		if m.Cached {
			got = "yes"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", mark, m.Name, assets.HumanBytes(m.Size), got, m.Label)
	}
	_ = w.Flush()
	_, _ = fmt.Fprintln(env.Stdout, "\n* is used. `dcide models use NAME` changes it.")
	return nil
}

func useModel(ctx context.Context, env Env, name string) error {
	c, err := config.Load()
	if err != nil {
		return err
	}
	if name != "" {
		if name, _, err = assets.ASRVariantOf(name); err != nil {
			return usageError{Err: err}
		}
		if def := assets.ASRVariants()[0]; name == def {
			name = "" // the default, left to follow the lock's
		}
	}
	c.ASRModel = name
	if err := config.Save(c); err != nil {
		return err
	}
	shown, _, _ := assets.ASRVariantOf(name)
	_, _ = fmt.Fprintf(env.Stderr, "dcide: sound is written down with %s from now on (%s)\n", shown, config.Path())
	if st, err := runningDaemon(ctx); err == nil && st.Options.ASRModel != "" && st.Options.ASRModel != shown {
		_, _ = fmt.Fprintf(env.Stderr, "dcide: the loaded model keeps %s until `dcide unload`\n", st.Options.ASRModel)
	}
	return nil
}

// runningDaemon is the status of the daemon on the default socket, if one
// is running.
func runningDaemon(ctx context.Context) (*daemon.Status, error) {
	paths, err := daemon.Resolve("")
	if err != nil {
		return nil, err
	}
	c := daemon.NewClient(paths)
	defer c.Close()
	return c.Status(ctx)
}
