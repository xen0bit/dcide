package cli

import (
	"context"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/xen0bit/dcide/internal/config"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/session"
)

const modelsUsage = `Usage:
  dcide models [--json]             the decision and speech models: what each reads,
                                    which is downloaded, which is used
  dcide models use NAME             use NAME - a decision model or a speech model -
                                    unless a flag or $DCIDE_MODEL / $DCIDE_ASR_MODEL
                                    say otherwise, from now on (saved in %s)
  dcide models use --reset          go back to the defaults
  dcide models use --reset KIND     go back to the default decision or speech model

The decision model answers the questions; the speech model writes sound down
for one that does not hear it itself. Fetch one ahead with
dcide fetch --model NAME (or --asr-model NAME), or let the first question do it.

`

// runModels is `dcide models [use NAME]`: the models to choose from, and
// the defaults saved in dcide's config file.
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
		return listModels(env, o.Model, m.speech(fs, o, env).Model, m.assetOptions(o, env), *asJSON)
	case fs.Arg(0) != "use":
		return usagef("models takes use NAME, not %q", fs.Arg(0))
	case *reset && fs.NArg() == 1:
		return resetModels(ctx, env, true, true)
	case *reset && fs.NArg() == 2:
		switch strings.ToLower(fs.Arg(1)) {
		case "decision", "model":
			return resetModels(ctx, env, true, false)
		case "speech", "asr":
			return resetModels(ctx, env, false, true)
		}
		return usagef("models use --reset takes decision or speech, not %q", fs.Arg(1))
	case !*reset && fs.NArg() == 2:
		return useModel(ctx, env, fs.Arg(1))
	default:
		return usagef("models use takes one model's name, or --reset")
	}
}

func listModels(env Env, decision, speech string, ao assets.Options, asJSON bool) error {
	if _, _, err := assets.DecisionVariantOf(decision); err != nil {
		return usageError{Err: err}
	}
	if _, _, err := assets.ASRVariantOf(speech); err != nil {
		return err
	}
	ds := session.DecisionModels(ao, decision)
	ms := session.ASRModels(ao, speech)
	if asJSON {
		var dout, out []map[string]any
		for _, d := range ds {
			dout = append(dout, d.JSON())
		}
		for _, m := range ms {
			out = append(out, map[string]any{"name": m.Name, "label": m.Label, "size": m.Size, "cached": m.Cached, "default": m.Default, "selected": m.Selected})
		}
		return writeJSON(env.Stdout, map[string]any{"models": dout, "asr_models": out}, true)
	}
	w := tabwriter.NewWriter(env.Stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "\tDECISION MODEL\tREADS\tSIZE\tDOWNLOADED\t")
	for _, d := range ds {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", mark(d.Selected), d.Name, reads(d.Modalities), assets.HumanBytes(d.Size), yesNo(d.Cached), d.Label)
	}
	_, _ = fmt.Fprintln(w, "\t\t\t\t\t")
	_, _ = fmt.Fprintln(w, "\tSPEECH MODEL\t\tSIZE\tDOWNLOADED\t")
	for _, m := range ms {
		_, _ = fmt.Fprintf(w, "%s\t%s\t\t%s\t%s\t%s\n", mark(m.Selected), m.Name, assets.HumanBytes(m.Size), yesNo(m.Cached), m.Label)
	}
	_ = w.Flush()
	_, _ = fmt.Fprintln(env.Stdout, "\n* is used. `dcide models use NAME` changes it. Sound goes through the speech\nmodel only for a decision model that does not read audio.")
	return nil
}

func mark(b bool) string {
	if b {
		return "*"
	}
	return " "
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// reads is a model's modalities for the table: "text image video".
func reads(ms []string) string {
	if len(ms) == 0 {
		return assets.Text
	}
	return strings.Join(ms, " ")
}

// useModel saves name, a decision or a speech model, as the default.
func useModel(ctx context.Context, env Env, name string) error {
	c, err := config.Load()
	if err != nil {
		return err
	}
	if assets.IsDecisionVariant(name) {
		name, v, _ := assets.DecisionVariantOf(name)
		c.Model = name
		if name == assets.DefaultDecision() {
			c.Model = "" // the default, left to follow the lock's
		}
		if err := config.Save(c); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(env.Stderr, "dcide: questions are answered by %s from now on (%s)\n", name, config.Path())
		if !v.Reads(assets.Image) {
			_, _ = fmt.Fprintf(env.Stderr, "dcide: %s reads text only: pictures are refused, and a video is read as its sound track\n", name)
		}
		if st, err := runningDaemon(ctx); err == nil {
			held := st.Options.Model
			if held == "" {
				held = assets.DefaultDecision()
			}
			if held != name {
				_, _ = fmt.Fprintf(env.Stderr, "dcide: the loaded model stays %s until `dcide unload`\n", held)
			}
		}
		return nil
	}
	if name, _, err = assets.ASRVariantOf(name); err != nil {
		return usageError{Err: fmt.Errorf("%q is neither a decision model (%s) nor a speech model (%s)",
			name, strings.Join(assets.DecisionVariants(), ", "), strings.Join(assets.ASRVariants(), ", "))}
	}
	if def := assets.ASRVariants()[0]; name == def {
		c.ASRModel = "" // the default, left to follow the lock's
	} else {
		c.ASRModel = name
	}
	if err := config.Save(c); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(env.Stderr, "dcide: sound is written down with %s from now on (%s)\n", name, config.Path())
	if st, err := runningDaemon(ctx); err == nil && st.Options.ASRModel != "" && st.Options.ASRModel != name {
		_, _ = fmt.Fprintf(env.Stderr, "dcide: the loaded model keeps %s until `dcide unload`\n", st.Options.ASRModel)
	}
	return nil
}

// resetModels forgets the saved decision model, speech model, or both.
func resetModels(ctx context.Context, env Env, decision, speech bool) error {
	c, err := config.Load()
	if err != nil {
		return err
	}
	if decision {
		c.Model = ""
	}
	if speech {
		c.ASRModel = ""
	}
	if err := config.Save(c); err != nil {
		return err
	}
	if decision {
		_, _ = fmt.Fprintf(env.Stderr, "dcide: questions are answered by %s from now on (%s)\n", assets.DefaultDecision(), config.Path())
	}
	if speech {
		_, _ = fmt.Fprintf(env.Stderr, "dcide: sound is written down with %s from now on (%s)\n", assets.ASRVariants()[0], config.Path())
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
