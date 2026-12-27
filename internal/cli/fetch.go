package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/pflag"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/session"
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
	ao := assets.Options{Model: o.Model, CacheDir: o.CacheDir, Offline: o.Offline, Progress: p.asset}
	if m.verbose {
		ao.Log = func(format string, args ...any) {
			p.done()
			_, _ = fmt.Fprintf(env.Stderr, "dcide: "+format+"\n", args...)
		}
	}
	return ao
}

// runFetch is `dcide fetch [--gpu] [--audio]`: the model and ONNX Runtime
// downloaded ahead of the first question, with --gpu what this machine's
// GPU runs on (the CUDA stack on NVIDIA, else the WebGPU plugin), and with
// --audio the speech model.
func runFetch(ctx context.Context, args []string, env Env) error {
	fs, m := subFlags("fetch")
	gpu := fs.Bool("gpu", false, "also fetch what the GPU runs on: the CUDA 13 / cuDNN 9 libraries and the q4f16 decoder on NVIDIA (several GB), else the WebGPU plugin of ONNX Runtime (5 to 19 MB)")
	backend := fs.String("gpu-backend", "", "with --gpu, the GPU build to fetch instead of this machine's: cuda or webgpu")
	speech := fs.Bool("audio", false, "also fetch the speech model sound is written down with: Cohere Transcribe 2 (2.3 GB), or the one --asr-model names")
	help := fs.BoolP("help", "h", false, "show this help")
	if err := fs.Parse(args); err != nil {
		return usageError{Err: err}
	}
	if *help {
		_, _ = fmt.Fprintf(env.Stdout, "Usage: dcide fetch [--gpu [--gpu-backend cuda|webgpu]] [--audio] [--cache-dir DIR] [-v]\n\nDownloads the decision model (d1-2B unless --model names another, about 2 GB)\nand ONNX Runtime ahead of the first question,\nand with --audio the speech model questions about sound need.\n\n%s", fs.FlagUsages())
		return nil
	}
	if fs.NArg() > 0 {
		return usagef("fetch takes no arguments, not %q", fs.Arg(0))
	}
	if *backend != "" && !*gpu {
		return usagef("--gpu-backend goes with --gpu")
	}
	if fs.Changed("asr-model") {
		*speech = true
	}
	o := m.apply(fs, d1.OptionsFromEnv())
	a := m.speech(fs, o, env)
	if err := a.Check(); err != nil {
		return usageError{Err: err}
	}
	ao := m.assetOptions(o, env)
	defer (&progress{w: env.Stderr, tty: env.StderrTTY}).done()
	return session.Fetch(ctx, o, a, ao, session.FetchSpec{GPU: *gpu, Backend: strings.ToLower(*backend), Audio: *speech}, func(stage string) {
		if env.StderrTTY {
			_, _ = fmt.Fprint(env.Stderr, "\r\033[K")
		}
		switch stage {
		case session.FetchedModel:
			name, _, _ := assets.DecisionVariantOf(o.Model)
			_, _ = fmt.Fprintf(env.Stderr, "dcide: %s and ONNX Runtime are ready (cache %s)\n", name, ao.Cache())
		case session.FetchedSpeech:
			name, _, _ := assets.ASRVariantOf(a.Model)
			_, _ = fmt.Fprintf(env.Stderr, "dcide: the speech model %s is ready (cache %s)\n", name, ao.Cache())
		case session.FetchedGPU:
			_, _ = fmt.Fprintf(env.Stderr, "dcide: the CUDA stack and the q4f16 decoder are ready (cache %s)\n", ao.Cache())
		case session.FetchedWebGPU:
			_, _ = fmt.Fprintf(env.Stderr, "dcide: the WebGPU plugin of ONNX Runtime is ready (cache %s)\n", ao.Cache())
		}
	})
}

// runStatus is `dcide status`: the pins, what is cached, the GPU, and the
// model loaded - never downloading - with its device or why it cannot load.
func runStatus(ctx context.Context, args []string, env Env) error {
	fs, m := subFlags("status")
	socket := fs.String("socket", "", "the loaded model's socket (default $DCIDE_SOCKET, else the runtime folder)")
	help := fs.BoolP("help", "h", false, "show this help")
	if err := fs.Parse(args); err != nil {
		return usageError{Err: err}
	}
	if *help {
		_, _ = fmt.Fprintf(env.Stdout, "Usage: dcide status [--cache-dir DIR] [--device D]\n\nReports the loaded model, if any; what is cached; and where the decision model would run,\nwithout downloading.\n\n%s", fs.FlagUsages())
		return nil
	}
	o := m.apply(fs, d1.OptionsFromEnv())
	r, err := session.Status(ctx, o, m.speech(fs, o, env), *socket, env.Version, env.Open, true)
	if err != nil {
		return err
	}
	return writeJSON(env.Stdout, r.JSON(), true)
}

const usage = `dcide asks a decision model - LiquidAI's d1-2B unless another is chosen -
typed questions about text, pictures, video and sound, on this machine, and
prints calibrated answers.

Usage: ask (or name a command below)
  <input> | dcide [flags] [QUESTION...]
  dcide -f FILE [-f FILE...] [flags] [QUESTION...]
  <list> | dcide --each paths|lines|jsonl [flags] [QUESTION...]

Serve it: an HTTP API, a web page and MCP (dcide serve --help says more):
  dcide load --http 127.0.0.1:8080
                           keep the model loaded in the background, and serve
                           the System One API (POST /v1/systemone), a web page
                           doing all the window does at http://127.0.0.1:8080/ui/,
                           and with --mcp, MCP for agents at /mcp
  dcide serve --http 0.0.0.0:8080 --http-public
                           the same in the foreground (systemd, a container),
                           for anyone to ask: rate-limited, queued, the model
                           fixed, nothing on this machine readable
  dcide unload             stop it, freeing the model

Commands (dcide help COMMAND, or dcide COMMAND --help, for each one's flags):
  dcide gui [FILE...]      everything here, in a window
  dcide load               keep the model loaded for the calls that follow
  dcide fetch [--gpu] [--audio]  download the models ahead of the first question
                           (--gpu: CUDA on NVIDIA, else WebGPU for any GPU)
  dcide models [use NAME]  the decision and speech models to choose from; set
                           the default
  dcide transcribe [FILE...]     write down what a sound or a video says
  dcide status             the loaded model, the cache, where the model would run
  dcide flow run FLOW [FILE...]  ask questions that branch on their answers;
                           dcide help flow lists test, check, show, new,
                           export, history, replay and examples
  dcide mcp                serve dcide to an agent (MCP on stdio); dcide mcp
                           install claude|opencode registers it, with its skill
  dcide skill install      the agent skill, for Claude Code and opencode
  dcide version, dcide --version
  dcide help [COMMAND]     this (or -h, --help), or a command's own help

Input (stdin is read when piped and no -f or --state is given):
  -f, --file FILE          text, JSON, a picture (PNG, JPEG, GIF, WebP, BMP), a
                           video (MP4, MOV, MKV, WebM), a sound (WAV, AIFF,
                           FLAC, MP3, Ogg, Opus, AAC, M4A) or a document read
                           as its text (Word, PowerPoint, Excel, .eml, and PDF
                           with pdftotext); repeat, - is stdin
      --state TEXT         the text to ask about, given inline
  -t, --type KIND          what stdin is: auto (default), text, json, image,
                           video, audio
      --start S, --end S   the seconds of each video and sound to read
      --no-audio           leave videos' sound tracks unread
      --segment S          how a long video is read: auto (default: in equal
                           segments, one pass each, so frames stay sharp;
                           answers then carry .segments), whole (or 0: one
                           pass), or seconds a segment
      --min-frame-side PX  the short side auto keeps each frame at (default
                           $DCIDE_MIN_FRAME_SIDE, else 360)
      --language L         the language spoken (default: detected)
      --asr-device D       auto (default: the GPU when d1 is on it), cpu, gpu,
                           cuda or webgpu
      --asr-model NAME     cohere-transcribe-2 (default) or
                           cohere-transcribe-2-nano; see dcide models
  Sound, and a video's sound track, is heard directly by a model that reads
  audio (d1-omni-2B); for one that does not, it is written down by a speech
  model (Cohere Transcribe 2: ar de el en es fr it ja ko nl pl pt vi zh;
  2.3 GB, or its 0.5 GB Nano; downloaded on first use) and asked about as
  text. A model that reads text only refuses pictures, and reads a video as
  its sound track.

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
  -m, --model NAME         the decision model: d1-2B (default), d1-omni-2B
                           (hears sound itself), d1-3B, clef-flash (9B),
                           clef-2 (35B, a 38 GB download), the quick text-only
                           kev, julia and gliner models, and more; dcide
                           models lists them all
      --device D           auto (default), cpu, gpu (the best GPU), cuda
                           (NVIDIA), webgpu (AMD, Intel, any GPU) or coreml
      --threads N, --gpu-id N, --max-tokens N, --set-size N
      --model-dir DIR, --asr-dir DIR, --cache-dir DIR, --ort-lib PATH
      --offline            never download
      --fetch-gpu          let --device auto download what the GPU needs
      --uncalibrated, --score-readout median|mean|argmax, --abstain-below P
  -v, --verbose            report loading and the device on stderr
      --daemon auto|never  use the loaded model when there is one (auto), or
                           load one for this call (never; also --no-daemon)
      --socket PATH        the loaded model's socket

The loaded model (dcide load [--device D] [--idle-timeout 30m], dcide unload):
  'dcide load' starts a background process holding the model; later calls
  use it on their own and skip loading, so a call takes a fraction of a
  second. It stays until 'dcide unload' (or --idle-timeout). A call that
  asks for another --model, --device or --model-dir than the loaded one is
  refused. With --http ADDR it is served over HTTP too: the System One API
  (the TypeSafe SDKs reach it with TYPESAFE_BASE_URL=http://ADDR), the web
  page at /ui/, and MCP at /mcp with --mcp. Beyond 127.0.0.1 it needs an
  API key (DCIDE_API_KEY, --api-key-file) or --http-public.

Environment: DCIDE_MODEL, DCIDE_DEVICE, DCIDE_MODEL_DIR, DCIDE_ASR_DIR, DCIDE_ASR_MODEL,
DCIDE_ASR_DEVICE, DCIDE_ASR_LANGUAGE, DCIDE_CACHE_DIR, DCIDE_CONFIG,
DCIDE_ORT_LIB, DCIDE_OFFLINE, DCIDE_THREADS, DCIDE_GPU_ID, DCIDE_MAX_TOKENS,
DCIDE_CUDA_PATH (pwrq's PWRQ_D1_* names work too), DCIDE_DAEMON,
DCIDE_SOCKET, DCIDE_RUNTIME_DIR, DCIDE_HTTP, DCIDE_API_KEY, DCIDE_WEB,
DCIDE_HTTP_MODEL_CHANGES, DCIDE_HTTP_ACTIVITY, DCIDE_HISTORY, HF_ENDPOINT, HF_TOKEN.

Examples:
  echo "I was charged twice" | dcide "Is this a billing issue?"
  dcide -f photo.jpg -c "Which animal?" --options cat,dog,bird -a
  cat clip.mp4 | dcide "Is it outdoors?" "Is anyone running?"
  dcide -f call.mp3 -c "Which team?" --options billing,shipping,other -a
  if git log -1 --format=%B | dcide -e "Does this fix a bug?"; then ...; fi
  dcide load && find photos -name '*.jpg' | dcide --each paths -e "Is there a dog?"
  dcide load --http 127.0.0.1:8080   # then open http://127.0.0.1:8080/ui/
  tail -f app.log | dcide --each lines -e "Is this an error worth paging for?"
`
