package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/spf13/pflag"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/daemon"
)

// Adapted from pwrq's `--d1 fetch|fetch-gpu|info`.

func subFlags(name string) (*pflag.FlagSet, *modelFlags) {
	fs := pflag.NewFlagSet("dcide "+name, pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	m := &modelFlags{}
	m.register(fs)
	return fs, m
}

func (m *modelFlags) assetOptions(o d1.Options, env Env) assets.Options {
	p := &progress{w: env.Stderr, tty: env.StderrTTY}
	ao := assets.Options{CacheDir: o.CacheDir, Offline: o.Offline, Progress: p.asset}
	if m.verbose {
		ao.Log = func(format string, args ...any) {
			p.done()
			_, _ = fmt.Fprintf(env.Stderr, "dcide: "+format+"\n", args...)
		}
	}
	return ao
}

// runFetch is `dcide fetch [--gpu] [--audio]`: the model and ONNX Runtime
// downloaded ahead of the first question, with --gpu the CUDA stack too,
// and with --audio the speech model.
func runFetch(ctx context.Context, args []string, env Env) error {
	fs, m := subFlags("fetch")
	gpu := fs.Bool("gpu", false, "also fetch the CUDA 13 / cuDNN 9 libraries and the GPU decoder (several GB)")
	speech := fs.Bool("audio", false, "also fetch the speech model sound is written down with, Cohere Transcribe 2 (about 2.3 GB)")
	help := fs.BoolP("help", "h", false, "show this help")
	if err := fs.Parse(args); err != nil {
		return usageError{err}
	}
	if *help {
		_, _ = fmt.Fprintf(env.Stdout, "Usage: dcide fetch [--gpu] [--audio] [--cache-dir DIR] [-v]\n\nDownloads d1-2B (about 2 GB) and ONNX Runtime ahead of the first question,\nand with --audio the speech model questions about sound need.\n\n%s", fs.FlagUsages())
		return nil
	}
	if fs.NArg() > 0 {
		return usagef("fetch takes no arguments, not %q", fs.Arg(0))
	}
	o := m.apply(fs, d1.OptionsFromEnv())
	if o.Offline {
		return errors.New("fetch downloads; it cannot run offline")
	}
	ao := m.assetOptions(o, env)
	defer (&progress{w: env.Stderr, tty: env.StderrTTY}).done()
	if _, err := assets.ResolveRuntime(ctx, assets.RuntimeOptions{Options: ao, Lib: o.ORTLib, Fetch: true}); err != nil {
		return err
	}
	if _, err := assets.ResolveModel(ctx, assets.ModelOptions{Options: ao, Dir: o.ModelDir, Fetch: true}); err != nil {
		return err
	}
	if env.StderrTTY {
		_, _ = fmt.Fprint(env.Stderr, "\r\033[K")
	}
	_, _ = fmt.Fprintf(env.Stderr, "dcide: d1-2B and ONNX Runtime are ready (cache %s)\n", ao.Cache())
	if *speech {
		if _, err := assets.ResolveASR(ctx, assets.ASROptions{Options: ao, Dir: m.asrDir, Fetch: true}); err != nil {
			return err
		}
		if env.StderrTTY {
			_, _ = fmt.Fprint(env.Stderr, "\r\033[K")
		}
		_, _ = fmt.Fprintf(env.Stderr, "dcide: the speech model is ready (cache %s)\n", ao.Cache())
	}
	if !*gpu {
		return nil
	}
	g := assets.FindGPU(&ao)
	if g.Driver == "" || !assets.CUDAPlatform() {
		return errors.New(g.Why())
	}
	if err := assets.FetchGPU(ctx, &ao); err != nil {
		return err
	}
	if g = assets.FindGPU(&ao); !g.Usable() {
		return fmt.Errorf("fetched, but the GPU is still unusable: %s", g.Why())
	}
	if env.StderrTTY {
		_, _ = fmt.Fprint(env.Stderr, "\r\033[K")
	}
	_, _ = fmt.Fprintf(env.Stderr, "dcide: the CUDA stack and the q4f16 decoder are ready (cache %s)\n", ao.Cache())
	return nil
}

// runStatus is `dcide status`: the pins, what is cached, the GPU, and the
// model loaded - never downloading - with its device or why it cannot load.
func runStatus(ctx context.Context, args []string, env Env) error {
	fs, m := subFlags("status")
	socket := fs.String("socket", "", "the loaded model's socket (default $DCIDE_SOCKET, else the runtime folder)")
	help := fs.BoolP("help", "h", false, "show this help")
	if err := fs.Parse(args); err != nil {
		return usageError{err}
	}
	if *help {
		_, _ = fmt.Fprintf(env.Stdout, "Usage: dcide status [--cache-dir DIR] [--device D]\n\nReports the loaded model, if any; what is cached; and where d1-2B would run,\nwithout downloading.\n\n%s", fs.FlagUsages())
		return nil
	}
	o := m.apply(fs, d1.OptionsFromEnv())
	o.Offline = true
	ao := assets.Options{CacheDir: o.CacheDir, Offline: true}
	l, err := assets.Locked()
	if err != nil {
		return err
	}
	g := assets.FindGPU(&ao)
	cached := func(gpu bool) bool {
		_, err := assets.ResolveModel(ctx, assets.ModelOptions{Options: ao, GPU: gpu})
		return err == nil
	}
	_, asrErr := assets.ResolveASR(ctx, assets.ASROptions{Options: ao})
	missing := slices.Clone(g.Missing)
	slices.Sort(missing)
	out := map[string]any{
		"version":     env.Version,
		"model":       map[string]any{"repo": l.Model.Repo, "revision": l.Model.Revision},
		"asr":         map[string]any{"repo": l.ASR.Repo, "revision": l.ASR.Revision},
		"onnxruntime": l.ONNXRuntime.Version,
		"platform":    assets.Platform(),
		"cache":       ao.Cache(),
		"cached":      map[string]any{"cpu": cached(false), "gpu": cached(true), "asr": asrErr == nil},
		"gpu":         map[string]any{"driver": g.Driver, "usable": g.Usable(), "why": g.Why(), "missing": missing},
	}
	if lc := ao.LegacyCache(); lc != "" {
		out["pwrq_cache"] = lc
	}
	// The loaded model, when `dcide load` has one up.
	out["daemon"] = nil
	daemonReady := false
	if paths, err := daemon.Resolve(*socket); err != nil {
		out["daemon_error"] = err.Error()
	} else {
		c := daemon.NewClient(paths)
		st, err := c.Status(ctx)
		c.Close()
		switch {
		case err == nil:
			out["daemon"] = st
			daemonReady = st.State == daemon.StateReady
		case !errors.Is(err, daemon.ErrNotRunning):
			out["daemon_error"] = err.Error()
		}
	}
	// What a call of this process's own would load. Skipped beside a loaded
	// model: on a GPU the trial could run out of memory the daemon holds.
	switch {
	case daemonReady:
		out["local"] = map[string]any{"skipped": "a model is loaded; calls use it"}
	default:
		if mdl, err := env.Open(ctx, o); err == nil {
			out["local"] = map[string]any{"info": mdl.Info()}
			mdl.Close()
		} else {
			out["local"] = map[string]any{"error": err.Error()}
		}
	}
	return writeJSON(env.Stdout, out, true)
}

const usage = `dcide asks LiquidAI's d1-2B decision model typed questions about text,
pictures, video and sound, on this machine, and prints calibrated answers.

Usage:
  <input> | dcide [flags] [QUESTION...]
  dcide -f FILE [-f FILE...] [flags] [QUESTION...]
  <list> | dcide --each paths|lines|jsonl [flags] [QUESTION...]
  dcide load               keep the model loaded for the calls that follow
  dcide unload             free it
  dcide fetch [--gpu] [--audio]  download the models ahead of the first question
  dcide transcribe [FILE...]     write down what a sound or a video says
  dcide status             the loaded model, the cache, where the model would run
  dcide version

Input (stdin is read when piped and no -f or --state is given):
  -f, --file FILE          text, JSON, a picture (PNG, JPEG, GIF, WebP, BMP), a
                           video (MP4, MOV, MKV, WebM) or a sound (WAV, AIFF,
                           FLAC, MP3, Ogg, Opus, AAC, M4A); repeat, - is stdin
      --state TEXT         the text to ask about, given inline
  -t, --type KIND          what stdin is: auto (default), text, json, image,
                           video, audio
      --start S, --end S   the seconds of each video and sound to read
      --no-audio           leave videos' sound tracks unread
      --language L         the language spoken (default: detected)
      --asr-device D       auto (default: the GPU when d1 is on it), cpu or gpu
  Sound, and a video's sound track, is written down by a speech model
  (Cohere Transcribe 2: ar de el en es fr it ja ko nl pl pt vi zh; about
  2.3 GB, downloaded on first use) and asked about as text.

Batches (one model for every item; results stream out as items finish):
      --each MODE          paths: each stdin line is a file; lines: each line is
                           text; jsonl: each line is JSON; files: each -f FILE.
                           -f files and --state given beside it go with every item
  -0, --null               stdin items end in NUL (find -print0)
  -j, --jobs N             items in flight (2)
      --unordered          print results as they finish, not in input order
      --fail-fast          stop at the first item that fails
      --invert-match       with -e, list the items that are no
  Output is one JSON line per item ({"input", "answers", ...} or {"input",
  "error"}); -a prints input<TAB>answer...; -e prints the inputs that are yes.

Questions (each bare QUESTION is a yes-or-no; prefix NAME= to name one):
  -q, --noul Q             yes or no: the probability of yes
      --if-yes T, --if-no T   what yes and no mean
  -c, --choice Q           pick one option
  -o, --option NAME[=DESC]    an option (repeat), or --options a,b,c
      --multiple              any number of the options
      --score Q            rate on a scale
      --levels a,b,c          its levels, lowest first (or repeat --level)
  -n, --number Q           read a number from the input
      --unit U                its unit
      --range LO,HI           estimate it instead, with an optional --step
      --text Q, --date Q   read a span of text, or a date
      --box Q, --boxes Q   locate one thing, or all of them, in one picture
      --max N                 the most boxes (1-16)
  -s, --schema JSON|FILE|- questions as d1 / TypeSafe JSON, name to question:
                           {"urgent": {"type": "noul", "instructions": "Is it urgent?"}}

Output (default: {"answers": {...}, "input_tokens", "seconds", "device"}):
      --raw                only the answers object
  -a, --answer             each answer's bare value, one a line
  -e, --exit-code          one yes-or-no: exit 0 for yes, 1 for no (2 on error);
                           prints nothing unless --raw or --answer is given
      --threshold P        the probability --exit-code counts as yes (0.5)

Model:
      --device D           auto (default), cpu, gpu (CUDA) or coreml
      --threads N, --gpu-id N, --max-tokens N, --set-size N
      --model-dir DIR, --asr-dir DIR, --cache-dir DIR, --ort-lib PATH
      --offline            never download
      --fetch-gpu          let --device auto download the CUDA stack
      --uncalibrated, --score-readout median|mean|argmax, --abstain-below P
  -v, --verbose            report loading and the device on stderr
      --daemon auto|never  use the loaded model when there is one (auto), or
                           load one for this call (never; also --no-daemon)
      --socket PATH        the loaded model's socket

The loaded model (dcide load [--device D] [--idle-timeout 30m], dcide unload):
  'dcide load' starts a background process holding the model; later calls
  use it on their own and skip loading, so a call takes a fraction of a
  second. It stays until 'dcide unload' (or --idle-timeout). A call that
  asks for another --device or --model-dir than the loaded one is refused.

Environment: DCIDE_DEVICE, DCIDE_MODEL_DIR, DCIDE_ASR_DIR, DCIDE_ASR_DEVICE,
DCIDE_ASR_LANGUAGE, DCIDE_CACHE_DIR,
DCIDE_ORT_LIB, DCIDE_OFFLINE, DCIDE_THREADS, DCIDE_GPU_ID, DCIDE_MAX_TOKENS,
DCIDE_CUDA_PATH (pwrq's PWRQ_D1_* names work too), DCIDE_DAEMON,
DCIDE_SOCKET, DCIDE_RUNTIME_DIR, HF_ENDPOINT, HF_TOKEN.

Examples:
  echo "I was charged twice" | dcide "Is this a billing issue?"
  dcide -f photo.jpg -c "Which animal?" --options cat,dog,bird -a
  cat clip.mp4 | dcide "Is it outdoors?" "Is anyone running?"
  dcide -f call.mp3 -c "Which team?" --options billing,shipping,other -a
  if git log -1 --format=%B | dcide -e "Does this fix a bug?"; then ...; fi
  dcide load && find photos -name '*.jpg' | dcide --each paths -e "Is there a dog?"
  tail -f app.log | dcide --each lines -e "Is this an error worth paging for?"
`
