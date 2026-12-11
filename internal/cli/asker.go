package cli

import (
	"context"
	"github.com/xen0bit/dcide/internal/asr"

	"github.com/spf13/pflag"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/session"
)

// work is one request: the job, and its questions as written.
type work = session.Work

// explicit is the flags fs was given, which session.Settings.Explicit
// takes.
func explicit(fs *pflag.FlagSet) map[string]bool {
	set := map[string]bool{}
	fs.Visit(func(f *pflag.Flag) { set[f.Name] = true })
	return set
}

// settings are an ask's model settings: the environment's, with the flags
// given laid over them.
func settings(env Env, o *options, fs *pflag.FlagSet) session.Settings {
	dopts := o.model.apply(fs, d1.OptionsFromEnv())
	mode := o.daemon
	if o.noDaemon {
		mode = session.DaemonNever
	}
	return session.Settings{
		D1: dopts, ASR: o.model.speech(fs, dopts, env),
		Daemon: mode, Socket: o.socket, Verbose: o.model.verbose, Explicit: explicit(fs),
	}
}

// hooks report on stderr: warnings, -v lines, and the model's download
// while it loads.
func hooks(env Env, verbose bool) session.Hooks {
	h := session.Hooks{Warn: warnTo(env)}
	if verbose {
		h.Log = warnTo(env)
	}
	if env.StderrTTY || verbose {
		h.WatchModel = func() func() { return watch(env.Stderr, env.StderrTTY) }
	}
	return h
}

// chooseAsker is the daemon when one is running and can serve this call,
// and a model of this process's own when none is.
func chooseAsker(ctx context.Context, env Env, o *options, fs *pflag.FlagSet) (session.Asker, error) {
	return session.NewAsker(ctx, settings(env, o, fs), session.Openers{Open: env.Open, OpenASR: env.OpenASR}, hooks(env, o.model.verbose))
}

// compatible refuses a daemon that cannot answer as this call asked.
func compatible(st *daemon.Status, want d1.Options, fs *pflag.FlagSet) error {
	return session.Compatible(st, want, explicit(fs))
}

func compatibleASR(st *daemon.Status, want asr.Options, explicit map[string]bool) error {
	return session.CompatibleASR(st, want, explicit)
}

func normDevice(d string) string { return session.NormDevice(d) }

// Daemon modes.
const (
	daemonAuto  = session.DaemonAuto
	daemonNever = session.DaemonNever
)
