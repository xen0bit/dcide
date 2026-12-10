package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/spf13/pflag"

	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/input"
)

// work is one request: the job, and its questions as written, which is what
// a daemon is sent.
type work struct {
	job    engine.Job
	schema []byte
}

// asker answers requests: with a model this process loads, or through the
// daemon holding one.
type asker interface {
	ask(ctx context.Context, w work) (*engine.Result, error)
	close()
}

// localAsker loads the model on its first request, after that request's
// inputs have been read, so bad input is refused before a 2 GB load.
type localAsker struct {
	env     Env
	opts    d1.Options
	verbose bool
	// speech writes sound down; it is opened only for a request with sound,
	// after d1-2B, so the two share one ONNX Runtime.
	speech *engine.Speech

	mu  sync.Mutex
	m   Model
	err error
}

// newLocalAsker is a localAsker whose speech model opens with so.
func newLocalAsker(env Env, o d1.Options, so asr.Options, verbose bool) *localAsker {
	l := &localAsker{env: env, opts: o, verbose: verbose}
	if env.OpenASR != nil {
		l.speech = &engine.Speech{Open: func(ctx context.Context) (engine.Transcriber, error) {
			if _, err := l.model(ctx); err != nil {
				return nil, err
			}
			t, err := env.OpenASR(ctx, so)
			if err != nil {
				return nil, fmt.Errorf("loading the speech model: %w", err)
			}
			if verbose {
				info := t.Info()
				_, _ = fmt.Fprintf(env.Stderr, "dcide: speech model (%s) on %s, loaded in %.1fs%s\n", info.Source, info.Device, info.LoadSeconds, info.FallbackNote())
			}
			return t, nil
		}}
	}
	return l
}

func (l *localAsker) model(ctx context.Context) (Model, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m != nil || l.err != nil {
		return l.m, l.err
	}
	var stopWatch func()
	if l.env.StderrTTY || l.verbose {
		stopWatch = watch(l.env.Stderr, l.env.StderrTTY)
	}
	l.m, l.err = l.env.Open(ctx, l.opts)
	if stopWatch != nil {
		stopWatch()
	}
	if l.err != nil {
		l.err = fmt.Errorf("loading d1-2B: %w", l.err)
		return nil, l.err
	}
	if l.verbose {
		info := l.m.Info()
		_, _ = fmt.Fprintf(l.env.Stderr, "dcide: d1-2B %s (%s) on %s, loaded in %.1fs\n", info.Variant, info.ModelSource, info.Device, info.LoadSeconds)
		if info.Fallback != "" {
			_, _ = fmt.Fprintf(l.env.Stderr, "dcide: not on the GPU: %s\n", info.Fallback)
		}
	}
	return l.m, nil
}

func (l *localAsker) ask(ctx context.Context, w work) (*engine.Result, error) {
	w.job.Input.Transcribe = l.speech.Func(ctx)
	req, err := engine.Prepare(w.job)
	if err != nil {
		return nil, err
	}
	m, err := l.model(ctx)
	if err != nil {
		return nil, err
	}
	return engine.Ask(ctx, m, req)
}

func (l *localAsker) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.speech != nil {
		l.speech.Close()
	}
	if l.m != nil {
		l.m.Close()
		l.m = nil
	}
}

// remoteAsker sends requests to the daemon.
type remoteAsker struct {
	c  *daemon.Client
	st *daemon.Status
}

func (r *remoteAsker) close() { r.c.Close() }

func (r *remoteAsker) ask(ctx context.Context, w work) (*engine.Result, error) {
	req := daemon.AskRequest{Questions: w.schema, Start: w.job.Input.Start, End: w.job.Input.End, NoAudio: w.job.Input.NoAudio, Options: w.job.Options}
	for _, src := range w.job.Sources {
		in, cleanup, err := wireInput(src)
		if cleanup != nil {
			defer cleanup()
		}
		if err != nil {
			return nil, &engine.InputError{Err: fmt.Errorf("%s: %w", src.Name, err)}
		}
		req.Inputs = append(req.Inputs, in)
	}
	resp, err := r.c.Ask(ctx, req)
	if err != nil {
		if daemon.IsInput(err) {
			return nil, &engine.InputError{Err: err}
		}
		return nil, err
	}
	answers := map[string]any{}
	if err := json.Unmarshal(resp.Answers, &answers); err != nil {
		return nil, fmt.Errorf("the daemon's answers: %w", err)
	}
	res := &engine.Result{Answers: answers, InputTokens: resp.InputTokens, Seconds: resp.Seconds, Device: resp.Device, Fallback: resp.Fallback}
	for _, q := range w.job.Questions {
		res.Names = append(res.Names, q.Name)
	}
	return res, nil
}

// wireInput is a source as the daemon is sent it. A file goes by its
// absolute path, since the daemon has another working folder; bytes go
// along, except a video's, which are spooled to a private temporary file
// the daemon reads (cleanup removes it): a video can be hundreds of
// megabytes.
func wireInput(src input.Source) (daemon.Input, func(), error) {
	in := daemon.Input{Name: src.Name, Kind: string(src.Kind)}
	if src.Path != "" {
		abs, err := filepath.Abs(src.Path)
		if err != nil {
			return in, nil, err
		}
		st, err := os.Stat(abs)
		if err != nil {
			return in, nil, err
		}
		if st.IsDir() {
			return in, nil, fmt.Errorf("%s is a folder", src.Path)
		}
		in.Path = abs
		return in, nil, nil
	}
	kind := src.Kind
	if kind == "" || kind == input.Auto {
		if k, err := input.Sniff(src.Data); err == nil {
			kind = k
		}
	}
	// Videos and sound go by a file, not in the request: the daemon seeks
	// in them, and they can be large.
	if kind != input.Video && kind != input.Audio {
		in.Data = src.Data
		if in.Data == nil {
			in.Data = []byte{}
		}
		return in, nil, nil
	}
	f, err := os.CreateTemp("", "dcide-*.media")
	if err != nil {
		return in, nil, err
	}
	cleanup := func() { _ = os.Remove(f.Name()) }
	_, err = f.Write(src.Data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return in, cleanup, err
	}
	// The kind stays as given: an .m4a sniffs as video, and only its
	// tracks tell, which the daemon reads.
	in.Path = f.Name()
	return in, cleanup, nil
}

// Daemon modes.
const (
	daemonAuto  = "auto"
	daemonNever = "never"
)

// chooseAsker picks the daemon when one is running and can serve this
// call, and a model of this process's own when none is. A daemon that is
// running but cannot serve the call - another device, another model,
// another protocol - is an error: quietly loading a second copy of the
// model beside it is what the daemon exists to avoid.
func chooseAsker(ctx context.Context, env Env, o *options, fs *pflag.FlagSet) (asker, error) {
	dopts := o.model.apply(fs, d1.OptionsFromEnv())
	so := o.model.speech(fs, dopts, env)
	if err := so.Check(); err != nil {
		return nil, usageError{err}
	}
	local := newLocalAsker(env, dopts, so, o.model.verbose)
	if o.model.verbose {
		local.opts.Log = func(format string, args ...any) {
			_, _ = fmt.Fprintf(env.Stderr, "dcide: "+format+"\n", args...)
		}
	}
	mode := o.daemon
	if o.noDaemon {
		mode = daemonNever
	}
	switch mode {
	case daemonNever:
		return local, nil
	case daemonAuto:
	default:
		return nil, usagef("--daemon is auto or never, not %q", mode)
	}
	paths, err := daemon.Resolve(o.socket)
	if err != nil {
		if o.socket != "" {
			return nil, err
		}
		return local, nil // nowhere a daemon could be listening
	}
	c := daemon.NewClient(paths)
	st, err := c.Status(ctx)
	if errors.Is(err, daemon.ErrNotRunning) {
		c.Close()
		return local, nil
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	if err := compatible(st, local.opts, fs); err != nil {
		c.Close()
		return nil, err
	}
	if o.model.verbose {
		dev := st.Options.Device
		if st.Info != nil {
			dev = st.Info.Device
		}
		_, _ = fmt.Fprintf(env.Stderr, "dcide: asking the loaded model (pid %d, %s)\n", st.PID, dev)
		for _, name := range []string{"threads", "max-tokens", "gpu-id", "cache-dir", "offline", "fetch-gpu"} {
			if f := fs.Lookup(name); f != nil && f.Changed {
				_, _ = fmt.Fprintf(env.Stderr, "dcide: --%s is set when the model loads; the loaded model ignores it\n", name)
			}
		}
	}
	return &remoteAsker{c: c, st: st}, nil
}

// compatible refuses a daemon that cannot answer as this call asked.
func compatible(st *daemon.Status, want d1.Options, fs *pflag.FlagSet) error {
	hint := "`dcide unload` to load another, or --no-daemon to load one just for this call"
	if st.Protocol != daemon.ProtocolVersion {
		return fmt.Errorf("the loaded model is served by dcide %s, which speaks protocol %d, not %d; `dcide unload && dcide load` to restart it with this dcide", st.Version, st.Protocol, daemon.ProtocolVersion)
	}
	if st.State == daemon.StateError {
		return fmt.Errorf("the dcide daemon could not load the model: %s; `dcide unload`, then `dcide load` again", st.Error)
	}
	if st.State == daemon.StateStopping {
		return errors.New("the loaded model is unloading; try again in a moment, or use --no-daemon")
	}
	changed := func(name string) bool { f := fs.Lookup(name); return f != nil && f.Changed }
	if changed("device") && normDevice(want.Device) != normDevice(st.Options.Device) {
		return fmt.Errorf("the loaded model runs with --device %s, not %s; %s", normDevice(st.Options.Device), normDevice(want.Device), hint)
	}
	if changed("model-dir") && samePath(want.ModelDir) != samePath(st.Options.ModelDir) {
		return fmt.Errorf("the loaded model is from %q, not %q; %s", st.Options.ModelDir, want.ModelDir, hint)
	}
	if changed("ort-lib") && samePath(want.ORTLib) != samePath(st.Options.ORTLib) {
		return fmt.Errorf("the loaded model runs on ONNX Runtime %q, not %q; %s", st.Options.ORTLib, want.ORTLib, hint)
	}
	return nil
}

func normDevice(d string) string {
	switch d = strings.ToLower(strings.TrimSpace(d)); d {
	case "":
		return d1.Auto
	case "cuda":
		return d1.GPU
	}
	return d
}

func samePath(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		return filepath.Clean(abs)
	}
	return p
}

// schemaJSON is the question object as the daemon is sent it, key order
// kept.
func schemaJSON(o prompt.Object) ([]byte, error) {
	s, err := prompt.PythonJSON(o, -1)
	return []byte(s), err
}
