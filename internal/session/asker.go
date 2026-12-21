package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/progress"
)

// Work is one request: the job, and its questions as written, which is
// what a daemon is sent.
type Work struct {
	Job    engine.Job
	Schema []byte
}

// Asker answers requests: with a model this process loads, or through the
// daemon holding one.
type Asker interface {
	Ask(ctx context.Context, w Work) (*engine.Result, error)
	Close()
	// Daemon is the loaded model's status when requests go to the daemon,
	// nil when this process answers them itself.
	Daemon() *daemon.Status
}

// localAsker loads the model on its first request, after that request's
// inputs have been read, so bad input is refused before a 2 GB load.
type localAsker struct {
	open    Opener
	opts    d1.Options
	hooks   Hooks
	verbose bool
	// speech writes sound down; it is opened only for a request with sound,
	// after d1-2B, so the two share one ONNX Runtime.
	speech *engine.Speech

	mu  sync.Mutex
	m   engine.Model
	err error
}

func newLocalAsker(s Settings, op Openers, h Hooks) *localAsker {
	l := &localAsker{open: op.Open, opts: s.D1, hooks: h, verbose: s.Verbose}
	if s.Verbose && h.Log != nil {
		l.opts.Log = h.Log
	}
	if op.OpenASR != nil {
		so := s.ASR
		l.speech = &engine.Speech{Open: func(ctx context.Context) (engine.Transcriber, error) {
			if _, err := l.model(ctx); err != nil {
				return nil, err
			}
			t, err := op.OpenASR(ctx, so)
			if err != nil {
				return nil, fmt.Errorf("loading the speech model: %w", err)
			}
			if s.Verbose {
				info := t.Info()
				h.logf("speech model (%s) on %s, loaded in %.1fs%s", info.Source, info.Device, info.LoadSeconds, info.FallbackNote())
			}
			return t, nil
		}}
	}
	return l
}

func (l *localAsker) model(ctx context.Context) (engine.Model, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m != nil || l.err != nil {
		return l.m, l.err
	}
	progress.Stage(ctx, progress.Loading)
	var stop func()
	if l.hooks.WatchModel != nil {
		stop = l.hooks.WatchModel()
	}
	l.m, l.err = l.open(ctx, l.opts)
	if stop != nil {
		stop()
	}
	if l.err != nil {
		l.err = fmt.Errorf("loading %s: %w", modelName(l.opts.Model), l.err)
		return nil, l.err
	}
	if l.verbose {
		info := l.m.Info()
		l.hooks.logf("%s %s (%s) on %s, loaded in %.1fs", modelName(l.opts.Model), info.Variant, info.ModelSource, info.Device, info.LoadSeconds)
		if info.Fallback != "" {
			l.hooks.logf("not on the GPU: %s", info.Fallback)
		}
	}
	return l.m, nil
}

func (l *localAsker) Ask(ctx context.Context, w Work) (*engine.Result, error) {
	w.Job.Input.Transcribe = l.speech.Func(ctx)
	ReadAs(&w.Job.Input, l.opts.Model)
	progress.Stage(ctx, progress.Reading)
	req, err := engine.PrepareCached(ctx, w.Job)
	if err != nil {
		return nil, err
	}
	defer req.Close()
	m, err := l.model(ctx)
	if err != nil {
		return nil, err
	}
	return engine.Ask(ctx, m, req)
}

func (l *localAsker) Close() {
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

func (l *localAsker) Daemon() *daemon.Status { return nil }

// remoteAsker sends requests to the daemon.
type remoteAsker struct {
	c  *daemon.Client
	st *daemon.Status
}

func (r *remoteAsker) Close()                 { r.c.Close() }
func (r *remoteAsker) Daemon() *daemon.Status { return r.st }

func (r *remoteAsker) Ask(ctx context.Context, w Work) (*engine.Result, error) {
	req := daemon.AskRequest{Questions: w.Schema, Start: w.Job.Input.Start, End: w.Job.Input.End, NoAudio: w.Job.Input.NoAudio,
		MinFrameSide: w.Job.Input.MinFrameSide, Options: w.Job.Options}
	if w.Job.Input.Segment != input.SegmentAuto {
		req.Segment = input.FormatSegment(w.Job.Input.Segment)
	}
	for _, src := range w.Job.Sources {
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
	res := &engine.Result{Answers: answers, InputTokens: resp.InputTokens, Seconds: resp.Seconds, Device: resp.Device, Fallback: resp.Fallback, Segments: resp.Segments}
	for _, q := range w.Job.Questions {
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

// NewAsker picks the daemon when one is running and can serve these
// settings, and a model of this process's own when none is. A daemon that
// is running but cannot serve them - another device, another model,
// another protocol - is an error: quietly loading a second copy of the
// model beside it is what the daemon exists to avoid.
func NewAsker(ctx context.Context, s Settings, op Openers, h Hooks) (Asker, error) {
	if err := s.ASR.Check(); err != nil {
		return nil, UsageError{err}
	}
	local := newLocalAsker(s, op, h)
	switch s.Daemon {
	case DaemonNever:
		return local, nil
	case DaemonAuto, "":
	default:
		return nil, Usagef("--daemon is auto or never, not %q", s.Daemon)
	}
	paths, err := daemon.Resolve(s.Socket)
	if err != nil {
		if s.Socket != "" {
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
	if err := Compatible(st, local.opts, s.Explicit); err != nil {
		c.Close()
		return nil, err
	}
	if err := CompatibleASR(st, s.ASR, s.Explicit); err != nil {
		c.Close()
		return nil, err
	}
	if s.Verbose {
		dev := st.Options.Device
		if st.Info != nil {
			dev = st.Info.Device
		}
		h.logf("asking the loaded model (pid %d, %s)", st.PID, dev)
		for _, name := range LoadTimeSettings {
			if s.Set(name) {
				h.logf("--%s is set when the model loads; the loaded model ignores it", name)
			}
		}
	}
	return &remoteAsker{c: c, st: st}, nil
}

// LoadTimeSettings are the settings a loaded model was started with, which
// a request to it cannot change.
var LoadTimeSettings = []string{"model", "threads", "max-tokens", "gpu-id", "cache-dir", "offline", "fetch-gpu"}

// Compatible refuses a daemon that cannot answer as want asks: another
// protocol, a failed or stopping daemon, or an explicitly chosen device,
// model folder or runtime that differs from its own.
func Compatible(st *daemon.Status, want d1.Options, explicit map[string]bool) error {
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
	if explicit["device"] && NormDevice(want.Device) != NormDevice(st.Options.Device) && !runsOn(st, want.Device) {
		return fmt.Errorf("the loaded model runs with --device %s, not %s; %s", NormDevice(st.Options.Device), NormDevice(want.Device), hint)
	}
	if explicit["model"] {
		want, _, err := assets.DecisionVariantOf(want.Model)
		if err != nil {
			return err
		}
		held := st.Options.Model
		if held == "" {
			held = assets.DefaultDecision() // an older daemon held d1-2B
		}
		if held != want {
			return fmt.Errorf("the loaded model is %s, not %s; %s", held, want, hint)
		}
	}
	if explicit["model-dir"] && SamePath(want.ModelDir) != SamePath(st.Options.ModelDir) {
		return fmt.Errorf("the loaded model is from %q, not %q; %s", st.Options.ModelDir, want.ModelDir, hint)
	}
	if explicit["ort-lib"] && SamePath(want.ORTLib) != SamePath(st.Options.ORTLib) {
		return fmt.Errorf("the loaded model runs on ONNX Runtime %q, not %q; %s", st.Options.ORTLib, want.ORTLib, hint)
	}
	return nil
}

// CompatibleASR refuses a daemon holding another speech model than an
// explicit --asr-model or --asr-dir names. A daemon that does not say which
// it holds (an older one, or one given a folder) is taken at its word only
// for a folder.
func CompatibleASR(st *daemon.Status, want asr.Options, explicit map[string]bool) error {
	if !explicit["asr-model"] || want.Dir != "" {
		return nil
	}
	name, _, err := assets.ASRVariantOf(want.Model)
	if err != nil {
		return err
	}
	if held := st.Options.ASRModel; held != name {
		if held == "" {
			held = "a speech model it does not name"
		}
		return fmt.Errorf("the loaded model writes sound down with %s, not %s; `dcide unload` to load another, or --no-daemon to load one just for this call", held, name)
	}
	return nil
}

// NormDevice is a device as compared: lower case, "" as auto.
func NormDevice(d string) string {
	if d = strings.ToLower(strings.TrimSpace(d)); d == "" {
		return d1.Auto
	}
	return d
}

// runsOn reports whether a loaded model already runs where device asks,
// whatever it was loaded asking for: a model loaded with auto that is on
// CUDA serves --device gpu and --device cuda.
func runsOn(st *daemon.Status, device string) bool {
	if st.Info == nil {
		return false
	}
	on := st.Info.Device // "gpu" is CUDA
	switch NormDevice(device) {
	case d1.GPU:
		return on == d1.GPU || on == d1.WebGPU
	case d1.CUDA:
		return on == d1.GPU
	case d1.WebGPU:
		return on == d1.WebGPU
	case d1.CPU:
		return on == d1.CPU
	}
	return false
}

// SamePath is a path as compared: absolute and clean.
func SamePath(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		return filepath.Clean(abs)
	}
	return p
}

// SchemaJSON is the question object as the daemon is sent it, key order
// kept.
func SchemaJSON(o prompt.Object) ([]byte, error) {
	s, err := prompt.PythonJSON(o, -1)
	return []byte(s), err
}

// ReadAs sets how inputs are read for the decision model named: sound heard
// by one that hears it, pictures refused by one that sees none.
func ReadAs(o *input.Options, model string) {
	name, v, err := assets.DecisionVariantOf(model)
	if err != nil {
		return // the load that follows says why
	}
	o.Model, o.Hear, o.Blind, o.NoVideo = name, v.Reads(assets.Audio), !v.Reads(assets.Image), !v.Reads(assets.Video)
	o.Video = d1.VideoRules(v.Family)
}

// modelName is a decision model's name for messages.
func modelName(model string) string {
	if name, _, err := assets.DecisionVariantOf(model); err == nil {
		return name
	}
	return model
}
