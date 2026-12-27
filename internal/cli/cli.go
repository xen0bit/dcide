// Package cli is dcide's command line: typed questions about text, pictures,
// video and sound, answered by LiquidAI's d1-2B decision model on this
// machine (sound written down first by a speech model).
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"

	"github.com/spf13/pflag"

	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/session"
)

// Exit statuses, as grep has them: --exit-code's yes and no, and trouble.
const (
	ExitOK    = 0
	ExitNo    = 1
	ExitError = 2
)

// Model is what dcide asks: a loaded d1.Model, or a fake in tests.
type Model = engine.Model

// Opener loads a model.
type Opener = session.Opener

// OpenD1 loads d1-2B, downloading it on first use.
func OpenD1(ctx context.Context, o d1.Options) (Model, error) {
	m, err := d1.Open(ctx, o)
	if err != nil {
		return nil, err
	}
	return m, nil
}

// SpeechOpener loads a speech model.
type SpeechOpener = session.SpeechOpener

// OpenASR loads the speech model, downloading it on first use.
func OpenASR(ctx context.Context, o asr.Options) (engine.Transcriber, error) {
	m, err := asr.Open(ctx, o)
	if err != nil {
		return nil, err
	}
	return m, nil
}

// Env is the world a run sees.
type Env struct {
	Stdin     io.Reader
	Stdout    io.Writer
	Stderr    io.Writer
	StdinTTY  bool // stdin is a terminal: nothing was piped in
	StdoutTTY bool
	StderrTTY bool
	Open      Opener
	// OpenASR loads the speech model sound is written down with; nil
	// refuses sound.
	OpenASR SpeechOpener
	Version string
	// Exe is this program, which `dcide load` starts again as the daemon.
	Exe string
	// GUI runs `dcide gui`; nil in a dcide built without it (-tags nogui).
	GUI func(args []string, app session.App) error
}

// SystemEnv is the process's own stdin, stdout and stderr.
func SystemEnv(version string) Env {
	return Env{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		StdinTTY: isTerminal(os.Stdin), StdoutTTY: isTerminal(os.Stdout), StderrTTY: isTerminal(os.Stderr),
		Open: OpenD1, OpenASR: OpenASR, Version: version, Exe: executable(),
	}
}

func executable() string {
	exe, err := os.Executable()
	if err != nil {
		return os.Args[0]
	}
	return exe
}

func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// warnTo reports on stderr what an input was read without.
func warnTo(env Env) func(string, ...any) {
	return func(format string, args ...any) {
		_, _ = fmt.Fprintf(env.Stderr, "dcide: "+format+"\n", args...)
	}
}

// usageError is a mistake on the command line: it is reported with a
// pointer to --help.
type usageError = session.UsageError

func usagef(format string, args ...any) error { return session.Usagef(format, args...) }

// Main runs dcide with args (without the program name) and returns its exit
// status.
func Main(args []string, env Env) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	code, err := run(ctx, args, env)
	if err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return ExitOK
		}
		_, _ = fmt.Fprintf(env.Stderr, "dcide: %v\n", err)
		var ue usageError
		if errors.As(err, &ue) {
			_, _ = fmt.Fprintln(env.Stderr, "Run 'dcide --help' for usage.")
		}
		return ExitError
	}
	return code
}

func run(ctx context.Context, args []string, env Env) (int, error) {
	if len(args) > 0 {
		switch args[0] {
		case "fetch":
			return ExitOK, runFetch(ctx, args[1:], env)
		case "transcribe":
			return ExitOK, runTranscribe(ctx, args[1:], env)
		case "status":
			return ExitOK, runStatus(ctx, args[1:], env)
		case "models":
			return ExitOK, runModels(ctx, args[1:], env)
		case "load":
			return ExitOK, runLoad(ctx, args[1:], env)
		case "unload":
			return ExitOK, runUnload(ctx, args[1:], env)
		case "serve":
			return ExitOK, runServe(ctx, args[1:], env)
		case "gui", "--gui":
			if env.GUI == nil {
				return ExitError, errors.New("this dcide was built without its GUI (-tags nogui, or FreeBSD without cgo); the command line does everything the GUI does: dcide --help")
			}
			return ExitOK, env.GUI(args[1:], session.App{Version: env.Version, Exe: env.Exe, Openers: session.Openers{Open: env.Open, OpenASR: env.OpenASR}})
		case "flow":
			return runFlow(ctx, args[1:], env)
		case "mcp":
			return ExitOK, runMCP(ctx, args[1:], env)
		case "skill":
			return ExitOK, runSkill(args[1:], env)
		case "version":
			_, _ = fmt.Fprintf(env.Stdout, "dcide %s\n", env.Version)
			return ExitOK, nil
		case "help":
			if len(args) > 1 {
				switch cmd := args[1]; cmd {
				case "fetch", "transcribe", "status", "models", "load", "unload", "serve", "gui", "flow", "mcp", "skill":
					return run(ctx, []string{cmd, "--help"}, env)
				case "version":
					_, _ = fmt.Fprint(env.Stdout, "Usage: dcide version\n\nPrints this dcide's version, as dcide --version does.\n")
					return ExitOK, nil
				default:
					return ExitError, usagef("no command %q: dcide --help lists them", cmd)
				}
			}
			_, _ = fmt.Fprint(env.Stdout, usage)
			return ExitOK, nil
		}
	}
	return ask(ctx, args, env)
}

// options are the flags of an ask.
type options struct {
	qs     questions
	schema string

	files    []string
	state    string
	hasState bool
	kind     string
	start    float64
	end      float64
	noAudio  bool
	segment  string
	minSide  int

	daemon   string
	noDaemon bool
	socket   string

	each      string
	null      bool
	jobs      int
	unordered bool
	failFast  bool
	invert    bool

	raw       bool
	answer    bool
	exitCode  bool
	threshold float64

	model        modelFlags
	setSize      int
	uncalibrated bool
	scoreReadout string
	abstainBelow float64

	help, version bool
}

// modelFlags say where the model comes from and what it runs on; unset, the
// DCIDE_* environment decides.
type modelFlags struct {
	model                              string
	device, modelDir, cacheDir, ortLib string
	asrDir, asrModel, asrDevice        string
	language                           string
	threads, gpuID, maxTokens          int
	offline, fetchGPU, verbose         bool
}

func (m *modelFlags) register(fs *pflag.FlagSet) {
	fs.StringVarP(&m.model, "model", "m", "", "the decision model, by name: "+strings.Join(assets.DecisionVariants(), ", ")+" (default $DCIDE_MODEL, else the one dcide models use saved, else "+assets.DefaultDecision()+"); dcide models lists them")
	fs.StringVar(&m.device, "device", "", "auto, cpu, gpu (the best GPU), cuda (NVIDIA), webgpu (any GPU) or coreml (default $DCIDE_DEVICE, else auto)")
	fs.IntVar(&m.threads, "threads", 0, "CPU threads for inference (default: ONNX Runtime's choice)")
	fs.IntVar(&m.gpuID, "gpu-id", 0, "which CUDA device to use (CUDA only)")
	fs.StringVar(&m.modelDir, "model-dir", "", "a folder holding the decision model's ONNX files, used as is (read as --model's layout)")
	fs.StringVar(&m.cacheDir, "cache-dir", "", "where downloads are kept (default $DCIDE_CACHE_DIR, else the user cache)")
	fs.StringVar(&m.ortLib, "ort-lib", "", "an onnxruntime library to load instead of the pinned one")
	fs.StringVar(&m.asrDir, "asr-dir", "", "a folder holding the speech model's ONNX files, used as is")
	fs.StringVar(&m.asrModel, "asr-model", "", "the speech model, by name: "+strings.Join(assets.ASRVariants(), " or ")+" (default $DCIDE_ASR_MODEL, else the one dcide models use saved, else the first)")
	fs.StringVar(&m.asrDevice, "asr-device", "", "what the speech model runs on: auto (the GPU when d1 is on it), cpu, gpu, cuda or webgpu (default $DCIDE_ASR_DEVICE, else auto)")
	fs.StringVar(&m.language, "language", "", "the language spoken, "+strings.Join(asr.Languages, ", ")+" (default $DCIDE_ASR_LANGUAGE, else detected)")
	fs.IntVar(&m.maxTokens, "max-tokens", 0, "refuse requests longer than this many tokens")
	fs.BoolVar(&m.offline, "offline", false, "never download; fail if the model is not cached")
	fs.BoolVar(&m.fetchGPU, "fetch-gpu", false, "let --device auto download what the GPU needs: the CUDA stack (several GB) or the WebGPU plugin")
	fs.BoolVarP(&m.verbose, "verbose", "v", false, "say what is loaded and where it runs, on stderr")
}

// apply lays the flags that were given over the environment's options.
func (m *modelFlags) apply(fs *pflag.FlagSet, o d1.Options) d1.Options {
	set := func(name string) bool { f := fs.Lookup(name); return f != nil && f.Changed }
	if set("model") {
		o.Model = m.model
	}
	if set("device") {
		o.Device = m.device
	}
	if set("threads") {
		o.Threads = m.threads
	}
	if set("gpu-id") {
		o.GPUID = m.gpuID
	}
	if set("model-dir") {
		o.ModelDir = m.modelDir
	}
	if set("cache-dir") {
		o.CacheDir = m.cacheDir
	}
	if set("ort-lib") {
		o.ORTLib = m.ortLib
	}
	if set("max-tokens") {
		o.MaxTokens = m.maxTokens
	}
	if m.offline {
		o.Offline = true
	}
	if m.fetchGPU {
		o.FetchGPU = true
	}
	return o
}

// speech is the speech model's options: the environment's, with the
// flags given, and the d1 options o this run settled on (cache, runtime,
// threads, offline).
func (m *modelFlags) speech(fs *pflag.FlagSet, o d1.Options, env Env) asr.Options {
	a := asr.OptionsFromEnv()
	set := func(name string) bool { f := fs.Lookup(name); return f != nil && f.Changed }
	if set("asr-dir") {
		a.Dir = m.asrDir
	}
	if set("asr-model") {
		a.Model = m.asrModel
	}
	if set("asr-device") {
		a.Device = m.asrDevice
	}
	if set("language") {
		a.Language = m.language
	}
	a.CacheDir, a.ORTLib, a.Threads, a.Offline, a.Verbose = o.CacheDir, o.ORTLib, o.Threads, o.Offline, m.verbose
	a.GPUID = o.GPUID
	if env.StderrTTY || m.verbose {
		p := &progress{w: env.Stderr, tty: env.StderrTTY}
		a.Progress = p.asset
	}
	if m.verbose {
		a.Log = func(format string, args ...any) {
			_, _ = fmt.Fprintf(env.Stderr, "dcide: "+format+"\n", args...)
		}
	}
	return a
}

// funcValue is a flag whose every use calls set: how question flags keep
// the order they were given in.
type funcValue struct {
	set func(string) error
	typ string
}

func (f funcValue) String() string     { return "" }
func (f funcValue) Set(s string) error { return f.set(s) }
func (f funcValue) Type() string       { return f.typ }

func newFlags(o *options) *pflag.FlagSet {
	fs := pflag.NewFlagSet("dcide", pflag.ContinueOnError)
	fs.SetInterspersed(true)
	fs.SortFlags = false
	fs.Usage = func() {}

	question := func(name, short, typ, help string) {
		fs.VarP(funcValue{func(v string) error { o.qs.add("--"+name, typ, v); return nil }, "question"}, name, short, help)
	}
	question("noul", "q", prompt.Noul, "a yes-or-no question: answers the probability of yes")
	question("choice", "c", prompt.Choice, "pick one of the --option values that follow it")
	question("score", "", prompt.Score, "rate on the --levels that follow it, lowest first")
	question("number", "n", prompt.Number, "read a number from the input (or estimate one with --range)")
	question("text", "", prompt.Text, "read a span of text from the input")
	question("date", "", prompt.Date, "read a date from the input")
	question("box", "", prompt.Box, "locate one thing in the picture")
	question("boxes", "", prompt.Boxes, "locate every such thing in the picture")

	modifier := func(name, short, typ, help string, f func(*spec, string) error) *pflag.Flag {
		return fs.VarPF(funcValue{func(v string) error {
			return o.qs.modify(func(s *spec) error { return f(s, v) })
		}, typ}, name, short, help)
	}
	modifier("option", "o", "name[=desc]", "a --choice option, with what it means", addOption)
	modifier("options", "", "a,b,c", "several --choice options at once", func(s *spec, v string) error {
		for _, name := range splitList(v) {
			if err := addOption(s, name); err != nil {
				return err
			}
		}
		return nil
	})
	modifier("multiple", "", "bool", "the --choice may pick any number of its options", func(s *spec, v string) error {
		if err := needType("--multiple", s, prompt.Choice); err != nil {
			return err
		}
		s.Multiple = v != "false"
		return nil
	}).NoOptDefVal = "true"
	modifier("levels", "", "a,b,c", "a --score's levels, lowest first", func(s *spec, v string) error {
		if err := needType("--levels", s, prompt.Score); err != nil {
			return err
		}
		s.Levels = append(s.Levels, splitList(v)...)
		return nil
	})
	modifier("level", "", "text", "one --score level (repeat, lowest first)", func(s *spec, v string) error {
		if err := needType("--level", s, prompt.Score); err != nil {
			return err
		}
		s.Levels = append(s.Levels, v)
		return nil
	})
	modifier("if-yes", "", "text", "what yes means, for a --noul", func(s *spec, v string) error {
		if err := needType("--if-yes", s, prompt.Noul); err != nil {
			return err
		}
		s.IfYes = &v
		return nil
	})
	modifier("if-no", "", "text", "what no means, for a --noul", func(s *spec, v string) error {
		if err := needType("--if-no", s, prompt.Noul); err != nil {
			return err
		}
		s.IfNo = &v
		return nil
	})
	modifier("unit", "", "unit", "a --number's unit", func(s *spec, v string) error {
		if err := needType("--unit", s, prompt.Number); err != nil {
			return err
		}
		s.Unit = &v
		return nil
	})
	modifier("range", "", "low,high", "estimate a --number between these bounds", setRange)
	modifier("step", "", "number", "an estimate's step within its --range", func(s *spec, v string) error {
		if err := needType("--step", s, prompt.Number); err != nil {
			return err
		}
		f, err := parseNumber("--step", v)
		s.Step = f
		return err
	})
	modifier("max", "", "n", "the most --boxes to find (1-16)", func(s *spec, v string) error {
		if err := needType("--max", s, prompt.Boxes); err != nil {
			return err
		}
		// A whole number, kept an int: sent to a daemon as 3.0, a float
		// would not read back as one.
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return fmt.Errorf("--max is a whole number, not %q", v)
		}
		s.Max = n
		return nil
	})

	fs.StringVarP(&o.schema, "schema", "s", "", "questions as JSON: inline, a file, or - for stdin")

	fs.StringArrayVarP(&o.files, "file", "f", nil, "an input file: text, JSON, a picture, a video or a sound (repeat; - is stdin)")
	fs.VarP(funcValue{func(v string) error { o.state, o.hasState = v, true; return nil }, "text"}, "state", "", "the text to ask about, given inline")
	fs.StringVarP(&o.kind, "type", "t", "auto", "what stdin is: auto, text, json, image, video or audio")
	fs.Float64Var(&o.start, "start", 0, "read videos and sound from this many seconds in")
	fs.Float64Var(&o.end, "end", 0, "read videos and sound up to this many seconds in (0: the end)")
	fs.BoolVar(&o.noAudio, "no-audio", false, "leave videos' sound tracks unread (sound files are still read)")
	fs.StringVar(&o.segment, "segment", "auto", "how a long video is read: auto (in segments whose frames keep --min-frame-side), whole (or 0: one pass), or seconds a segment")
	fs.IntVar(&o.minSide, "min-frame-side", 0, "the short side, in pixels, auto segments keep each frame at (default $DCIDE_MIN_FRAME_SIDE, else 360)")

	fs.BoolVar(&o.raw, "raw", false, "print only the answers object")
	fs.BoolVarP(&o.answer, "answer", "a", false, "print each answer's bare value, one a line")
	fs.BoolVarP(&o.exitCode, "exit-code", "e", false, "one noul question: exit 0 for yes, 1 for no, and print nothing unless asked")
	fs.Float64Var(&o.threshold, "threshold", 0.5, "the probability of yes --exit-code counts as yes")

	fs.IntVar(&o.setSize, "set-size", 0, "questions read together in one pass (default 16, as trained)")
	fs.BoolVar(&o.uncalibrated, "uncalibrated", false, "skip the model's calibration")
	fs.StringVar(&o.scoreReadout, "score-readout", "", "how a score reads its level: median (default), mean or argmax")
	fs.Float64Var(&o.abstainBelow, "abstain-below", 0, "pick a choice's \"I don't know\" option below this confidence")
	o.model.register(fs)

	defDaemon := os.Getenv("DCIDE_DAEMON")
	if defDaemon == "" {
		defDaemon = daemonAuto
	}
	fs.StringVar(&o.daemon, "daemon", defDaemon, "auto: use the loaded model when there is one; never: always load one for this call")
	fs.BoolVar(&o.noDaemon, "no-daemon", false, "same as --daemon never")
	fs.StringVar(&o.socket, "socket", "", "the loaded model's socket (default $DCIDE_SOCKET, else the runtime folder)")

	fs.StringVar(&o.each, "each", "", "ask of many inputs: paths, lines or jsonl from stdin, or files (each -f)")
	fs.BoolVarP(&o.null, "null", "0", false, "with --each, stdin items end in NUL, as find -print0 writes them")
	fs.IntVarP(&o.jobs, "jobs", "j", 2, "with --each, items in flight at once")
	fs.BoolVar(&o.unordered, "unordered", false, "with --each, print results as they finish rather than in input order")
	fs.BoolVar(&o.failFast, "fail-fast", false, "with --each, stop at the first item that fails")
	fs.BoolVar(&o.invert, "invert-match", false, "with --each and --exit-code, list the inputs that are no")

	fs.BoolVarP(&o.help, "help", "h", false, "show this help")
	fs.BoolVarP(&o.version, "version", "V", false, "print the version")
	return fs
}

// stdinReader reads stdin once, however many things want it.
type stdinReader struct {
	r    io.Reader
	once sync.Once
	data []byte
	err  error
	used string // what read it, so a second use can be refused
}

func (s *stdinReader) read(by string) ([]byte, error) {
	if s.used != "" && s.used != by {
		return nil, usagef("stdin is already %s; it can be only one thing", s.used)
	}
	s.used = by
	s.once.Do(func() { s.data, s.err = io.ReadAll(s.r) })
	return s.data, s.err
}

func ask(ctx context.Context, args []string, env Env) (int, error) {
	var o options
	fs := newFlags(&o)
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			_, _ = fmt.Fprint(env.Stdout, usage)
			return ExitOK, err
		}
		return ExitError, usageError{Err: err}
	}
	if o.help {
		_, _ = fmt.Fprint(env.Stdout, usage)
		return ExitOK, nil
	}
	if o.version {
		_, _ = fmt.Fprintf(env.Stdout, "dcide %s\n", env.Version)
		return ExitOK, nil
	}
	for _, a := range fs.Args() {
		o.qs.addPositional(a)
	}
	stdin := &stdinReader{r: env.Stdin}

	// Questions.
	var sc *session.Schema
	if o.schema != "" {
		var err error
		if sc, err = session.ReadSchema(o.schema, func() ([]byte, error) { return stdin.read("the --schema") }); err != nil {
			return ExitError, err
		}
	}
	qs, schemaObj, err := o.qs.build(sc)
	if err != nil {
		return ExitError, usageError{Err: err}
	}
	if len(qs) == 0 {
		return ExitError, usagef("no question: give one as an argument, or with --choice, --score, ... or --schema")
	}
	if o.exitCode && (len(qs) != 1 || qs[0].Question.Type != prompt.Noul) {
		return ExitError, usageError{Err: session.ErrExitCode}
	}
	if o.raw && o.answer {
		return ExitError, usagef("--raw and --answer are two different outputs; pick one")
	}
	schemaRaw, err := session.SchemaJSON(schemaObj)
	if err != nil {
		return ExitError, err
	}
	kind, err := input.ParseKind(o.kind)
	if err != nil {
		return ExitError, usageError{Err: err}
	}
	segment, err := input.ParseSegment(o.segment)
	if err != nil {
		return ExitError, usageError{Err: fmt.Errorf("--segment: %w", err)}
	}
	if o.minSide < 0 {
		return ExitError, usagef("--min-frame-side is a positive number of pixels, not %d", o.minSide)
	}
	jobOf := func(sources []input.Source) work {
		j := engine.Job{Questions: qs, Sources: sources,
			Input:   input.Options{Start: o.start, End: o.end, NoAudio: o.noAudio, Segment: segment, MinFrameSide: o.minSide, Warn: warnTo(env)},
			Options: engine.Options{SetSize: o.setSize, Uncalibrated: o.uncalibrated, ScoreReadout: o.scoreReadout}}
		if fs.Lookup("abstain-below").Changed {
			j.Options.AbstainBelow = &o.abstainBelow
		}
		return work{Job: j, Schema: schemaRaw}
	}
	if o.each != "" {
		return runBatch(ctx, env, &o, fs, stdin, kind, jobOf)
	}

	// Inputs: stdin when it was piped and nothing else names an input, the
	// files in order, and --state.
	var sources []input.Source
	explicitStdin := false
	for _, f := range o.files {
		if f == "-" {
			explicitStdin = true
		}
	}
	if !explicitStdin && len(o.files) == 0 && !o.hasState && !env.StdinTTY && stdin.used == "" {
		data, err := stdin.read("the input")
		if err != nil {
			return ExitError, fmt.Errorf("reading stdin: %w", err)
		}
		if len(strings.TrimSpace(string(data))) > 0 {
			sources = append(sources, input.Source{Name: "stdin", Data: data, Kind: kind})
		}
	}
	for _, f := range o.files {
		if f == "-" {
			data, err := stdin.read("the input")
			if err != nil {
				return ExitError, err
			}
			sources = append(sources, input.Source{Name: "stdin", Data: data, Kind: kind})
			continue
		}
		sources = append(sources, input.Source{Name: f, Path: f})
	}
	if o.hasState {
		sources = append(sources, input.Source{Name: "--state", Data: []byte(o.state)})
	}
	if len(sources) == 0 {
		return ExitError, usagef("nothing to ask about: pipe text, a picture, a video or a sound into dcide, or give -f FILE or --state TEXT")
	}

	// The model: the loaded one, or one of this call's own.
	a, err := chooseAsker(ctx, env, &o, fs)
	if err != nil {
		return ExitError, err
	}
	defer a.Close()
	res, err := a.Ask(ctx, jobOf(sources))
	if err != nil {
		var ie *engine.InputError
		if errors.As(err, &ie) && errors.Is(err, engine.ErrNothingToAsk) {
			return ExitError, usageError{Err: err}
		}
		return ExitError, err
	}
	answers, err := res.MarshalAnswers()
	if err != nil {
		return ExitError, err
	}

	switch {
	case o.answer:
		for _, n := range res.Names {
			s, err := session.Scalar(res.Answers[n])
			if err != nil {
				return ExitError, fmt.Errorf("answer %q: %w", n, err)
			}
			_, _ = fmt.Fprintln(env.Stdout, s)
		}
	case o.raw:
		if err := writeJSON(env.Stdout, json.RawMessage(answers), env.StdoutTTY); err != nil {
			return ExitError, err
		}
	case o.exitCode:
		// grep -q: the status is the answer.
	default:
		out := session.Envelope{Answers: answers, InputTokens: res.InputTokens, Seconds: res.Seconds, Device: res.Device, Fallback: res.Fallback, Segments: res.Segments}
		if err := writeJSON(env.Stdout, out, env.StdoutTTY); err != nil {
			return ExitError, err
		}
	}
	if o.exitCode {
		return verdict(res.Answers[res.Names[0]], o.threshold)
	}
	return ExitOK, nil
}
