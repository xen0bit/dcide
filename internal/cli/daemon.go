package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/pflag"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/mcpserver"
	"github.com/xen0bit/dcide/internal/session"
	"github.com/xen0bit/dcide/internal/web"
	"github.com/xen0bit/dcide/internal/webui"
)

// serveFlags are the flags `load` and `serve` share: the model's, and the
// daemon's own.
type serveFlags struct {
	model         modelFlags
	idleTimeout   time.Duration
	maxConcurrent int
	socket        string
	help          bool

	mcp, noWeb           bool
	httpAddr, apiKeyFile string
	httpOrigins          []string
	httpMaxBody          int64

	public, modelChanges, converters, trustProxy, activity bool
	maxQueue, rate                                         int
	requestTimeout                                         time.Duration
	maxMedia                                               int64

	logFormat, logLevel string
}

func newServeFlags(name string) (*pflag.FlagSet, *serveFlags) {
	fs := pflag.NewFlagSet("dcide "+name, pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	fs.SortFlags = false
	f := &serveFlags{}
	f.model.register(fs)
	fs.DurationVar(&f.idleTimeout, "idle-timeout", 0, "unload after this long without a question, e.g. 30m (default: never)")
	fs.IntVar(&f.maxConcurrent, "max-concurrent", 4, "requests read and answered at once; the model itself runs one at a time")
	fs.StringVar(&f.socket, "socket", "", "the socket to listen on (default $DCIDE_SOCKET, else the runtime folder)")
	fs.StringVar(&f.httpAddr, "http", "", "also serve over HTTP on this address, e.g. 127.0.0.1:8080: the System One API (POST /v1/systemone), the web page at /ui/, and MCP with --mcp (default $DCIDE_HTTP; none)")
	fs.StringVar(&f.apiKeyFile, "api-key-file", "", "a file of API keys, one a line, that HTTP requests must carry as Authorization: Bearer KEY (else $DCIDE_API_KEY, comma-separated); needed beyond 127.0.0.1 unless --http-public")
	fs.StringSliceVar(&f.httpOrigins, "http-allow-origin", nil, "a web page's origin allowed to call the HTTP API, e.g. https://app.example (repeat; * is any)")
	fs.BoolVar(&f.mcp, "mcp", false, "with --http, also serve dcide's MCP tools (dcide mcp) at /mcp, for agents elsewhere; behind the same API keys")
	fs.BoolVar(&f.noWeb, "no-web", false, "with --http, leave out the web page served at /ui/ (default $DCIDE_WEB=0 leaves it out too)")
	fs.Int64Var(&f.httpMaxBody, "http-max-body", daemon.DefaultMaxBody>>20, "the largest HTTP request taken, in MiB")
	fs.BoolVar(&f.public, "http-public", false, "let anyone who can reach --http ask the model, without an API key (keys, if set, then skip the rate limit; MCP still needs one)")
	fs.BoolVar(&f.modelChanges, "http-allow-model-changes", false, "let the web page load (and download) another model in place of this one, and requests download the speech model (default $DCIDE_HTTP_MODEL_CHANGES; off)")
	fs.BoolVar(&f.activity, "http-activity", false, "let the web page show what agents ask over MCP, as they do: their questions, inputs and answers, to anyone who may use the page (default $DCIDE_HTTP_ACTIVITY; off; never with --http-public)")
	fs.BoolVar(&f.converters, "http-allow-converters", false, "let HTTP requests' PDFs and old Office files be read by pdftotext and LibreOffice (default: refused)")
	fs.IntVar(&f.maxQueue, "http-max-queue", daemon.DefaultMaxQueue, "HTTP requests that may wait for the model; more are refused with 503 (0: no bound)")
	fs.DurationVar(&f.requestTimeout, "http-request-timeout", 0, "the longest one HTTP request may take, e.g. 5m (default: 10m with --http-public, else none)")
	fs.IntVar(&f.rate, "http-rate", daemon.DefaultPublicRate, "with --http-public, requests a minute each address may make to ask or upload without a key (0: no bound)")
	fs.BoolVar(&f.trustProxy, "http-trust-proxy", false, "read the client's address from X-Forwarded-For, as a reverse proxy in front sets it")
	fs.Int64Var(&f.maxMedia, "http-max-media", 4096, "the web page's uploaded files kept at once, in MiB (least recently used go first)")
	fs.StringVar(&f.logFormat, "log-format", "text", "the daemon's log: text (key=value) or json, a line an event")
	fs.StringVar(&f.logLevel, "log-level", "info", "debug, info, warn or error (debug adds the page's files and /health)")
	fs.BoolVarP(&f.help, "help", "h", false, "show this help")
	return fs, f
}

const loadUsage = `Usage: dcide load [flags]

Loads the decision model (--model's, else the default: dcide models) into a
background process that keeps it, so later dcide calls skip loading it.
They use it on their own; --no-daemon opts a call out. 'dcide unload'
frees it. The model stays loaded until then, unless --idle-timeout says
otherwise.

  dcide load --http 127.0.0.1:8080
      also serves it over HTTP: the System One API (POST /v1/systemone),
      and a web page at http://127.0.0.1:8080/ui/ for asking it in a
      browser; --mcp adds MCP at /mcp. dcide serve --help says more.

--foreground runs it in this terminal instead, as dcide serve does.

`

const serveUsage = `Usage: dcide serve [flags]

Runs the process 'dcide load' starts, in the foreground: for systemd,
launchd, a container, or a terminal. SIGINT or SIGTERM, or 'dcide
unload', unloads it.

Over HTTP (--http ADDR):
  POST /v1/systemone   the System One API, as llama-server serves it for
                       decision models; the TypeSafe SDKs reach it with
                       TYPESAFE_BASE_URL=http://ADDR
  POST /v1/flows/run   {"flow": FLOW, "inputs": [{"text": ...} or {"data":
                       BASE64, "kind": "image"}]} runs a flow (dcide help
                       flow) and answers with the run; the flows it runs
                       are in it (dcide flow export --bundle), or beside it
                       in "subflows": {NAME: FLOW}
  GET  /v1/models, /v1/status, /health
  /ui/                 a web page doing what dcide gui does, in a browser:
                       ask, flows, batches, transcripts (--no-web, or
                       DCIDE_WEB=0, leaves it out); what it makes is kept in
                       the browser
  /mcp                 with --mcp, dcide's MCP tools (dcide mcp --help) over
                       streamable HTTP, for agents on other machines

Who may call it:
  On 127.0.0.1, any program on this machine. Beyond it, an API key is
  needed (DCIDE_API_KEY, comma-separated, or --api-key-file), sent as
  Authorization: Bearer KEY; the page asks for one (or takes ?key=KEY
  once). --http-public lets anyone ask without one, for a server on the
  internet: then keys, if any, skip the rate limit, and MCP is served only
  to a caller with one.

Watching agents work:
  dcide gui's Agent tab shows what agents ask over MCP as they ask it, on
  this machine. The page has the tab too, with --http-activity: whoever may
  use the page then sees the agents' questions, inputs and answers. It is
  refused with --http-public.

What a caller can do, whoever it is:
  Ask the model held, with the files it sends. It cannot name a file on
  this machine; it cannot load, change or download a model (unless
  --http-allow-model-changes); and its PDFs and old Office files are not
  opened by pdftotext or LibreOffice (unless --http-allow-converters).
  Requests wait in a queue of --http-max-queue for the model, which runs
  one at a time; with --http-public each takes at most
  --http-request-timeout (10m), and an address without a key may make
  --http-rate requests a minute that ask or upload. Errors name no folder
  of this machine.

  dcide serve --http 0.0.0.0:8080 --http-public --log-format json

serves anyone, logging a JSON line for each request (its client, status,
time queued and asking; never its content or key). Put TLS in front with
a reverse proxy, and pass --http-trust-proxy so the client's address is
the one it forwards.

`

// logger is the daemon's structured log on w, as --log-format and
// --log-level ask.
func (f *serveFlags) logger(w io.Writer) (*slog.Logger, error) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(f.logLevel)); err != nil {
		return nil, fmt.Errorf("--log-level %q: debug, info, warn or error", f.logLevel)
	}
	ho := &slog.HandlerOptions{Level: level}
	switch strings.ToLower(f.logFormat) {
	case "text", "":
		return slog.New(slog.NewTextHandler(w, ho)), nil
	case "json":
		return slog.New(slog.NewJSONHandler(w, ho)), nil
	}
	return nil, fmt.Errorf("--log-format %q: text or json", f.logFormat)
}

// logfOf is l as a printf-style log, for what logs lines.
func logfOf(l *slog.Logger) func(string, ...any) {
	return func(format string, args ...any) { l.Info(fmt.Sprintf(format, args...)) }
}

// runServe is `dcide serve`: the daemon itself.
func runServe(ctx context.Context, args []string, env Env) error {
	fs, f := newServeFlags("serve")
	if err := fs.Parse(args); err != nil {
		return usageError{Err: err}
	}
	if f.help {
		_, _ = fmt.Fprint(env.Stdout, serveUsage+fs.FlagUsages())
		return nil
	}
	if fs.NArg() > 0 {
		return usagef("serve takes no arguments, not %q", fs.Arg(0))
	}
	paths, err := daemon.Resolve(f.socket)
	if err != nil {
		return err
	}
	o := f.model.apply(fs, d1.OptionsFromEnv())
	logger, err := f.logger(env.Stderr)
	if err != nil {
		return usageError{Err: err}
	}
	log := logfOf(logger)
	if f.model.verbose {
		o.Log = log
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	hc, err := f.http()
	if err != nil {
		return usageError{Err: err}
	}
	var openASR func(context.Context) (engine.Transcriber, error)
	var asrModel string
	if env.OpenASR != nil {
		so := f.model.speech(fs, o, Env{Stderr: env.Stderr})
		if err := so.Check(); err != nil {
			return usageError{Err: err}
		}
		if f.model.verbose {
			so.Log = log
		}
		so.Progress = nil
		if so.Dir == "" {
			asrModel, _, _ = assets.ASRVariantOf(so.Model)
		}
		openASR = func(ctx context.Context) (engine.Transcriber, error) {
			o := so
			// A caller over HTTP uses the speech model if it is here; it
			// does not have this machine download one.
			if hc != nil && !hc.AllowModelChanges && daemon.FromHTTP(ctx) {
				o.Offline = true
			}
			return env.OpenASR(ctx, o)
		}
	}
	cfg := daemon.Config{
		Paths: paths, Options: o, Open: env.Open, OpenASR: openASR, ASRModel: asrModel, HTTP: hc,
		IdleTimeout: f.idleTimeout, MaxConcurrent: f.maxConcurrent,
		Version: env.Version, Logger: logger,
	}
	if f.mcp {
		cfg.MCP = mcpHandler(env.Version, hc, f.model.verbose)
	}
	if hc != nil && hc.Web {
		cfg.Web = webHandler(env.Version, hc, f.maxMedia<<20, log)
	}
	err = daemon.Serve(ctx, cfg)
	if errors.Is(err, daemon.ErrRunning) {
		c := daemon.NewClient(paths)
		if pid, perr := c.PID(); perr == nil {
			return fmt.Errorf("%w (pid %d); `dcide status` shows it, `dcide unload` stops it", err, pid)
		}
	}
	return err
}

// runLoad is `dcide load`: start the daemon, wait until its model is
// loaded, and print its status.
func runLoad(ctx context.Context, args []string, env Env) error {
	fs, f := newServeFlags("load")
	foreground := fs.Bool("foreground", false, "run in this terminal instead of the background (as dcide serve)")
	if err := fs.Parse(args); err != nil {
		return usageError{Err: err}
	}
	if f.help {
		_, _ = fmt.Fprint(env.Stdout, loadUsage+fs.FlagUsages())
		return nil
	}
	if fs.NArg() > 0 {
		return usagef("load takes no arguments, not %q", fs.Arg(0))
	}
	if *foreground {
		return runServe(ctx, withoutFlag(args, "--foreground"), env)
	}
	hc, err := f.http()
	if err != nil {
		return usageError{Err: err}
	}
	want := f.model.apply(fs, d1.OptionsFromEnv())
	ls, err := session.StartDaemon(ctx, f.socket, want, env.Exe, args)
	if err != nil {
		return err
	}
	defer ls.Client.Close()
	if ls.Ready != nil {
		if err := sameHTTP(ls.Ready, hc); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(env.Stderr, "dcide: already loaded (pid %d)\n", ls.Ready.PID)
		return writeJSON(env.Stdout, ls.Ready, env.StdoutTTY)
	}
	return waitLoaded(ctx, env, ls, hc)
}

// sameHTTP refuses a running daemon that does not serve HTTP as asked.
func sameHTTP(st *daemon.Status, hc *daemon.HTTPConfig) error {
	if hc == nil {
		return nil
	}
	if st.HTTP == "" {
		return fmt.Errorf("a model is already loaded (pid %d) without --http; `dcide unload` first to serve it over HTTP", st.PID)
	}
	if hc.MCP && !st.MCP {
		return fmt.Errorf("a model is already loaded (pid %d) without --mcp; `dcide unload` first to serve MCP at /mcp", st.PID)
	}
	if hc.Web && !st.Web {
		return fmt.Errorf("a model is already loaded (pid %d) without the web page; `dcide unload` first to serve it at /ui/", st.PID)
	}
	if hc.Activity && !st.WebActivity {
		return fmt.Errorf("a model is already loaded (pid %d) without --http-activity; `dcide unload` first to show agents' work on the web page", st.PID)
	}
	return nil
}

// webHandler serves the web page at /ui/ of the daemon's HTTP listener,
// with the model the daemon holds.
func webHandler(version string, hc *daemon.HTTPConfig, maxMedia int64, log func(string, ...any)) func(daemon.WebModel) http.Handler {
	return func(m daemon.WebModel) http.Handler {
		maxBody := hc.MaxBody
		if maxBody <= 0 {
			maxBody = daemon.DefaultMaxBody
		}
		return webui.New(webui.Options{
			Version: version, Model: m, MaxBody: maxBody, MaxMedia: maxMedia,
			Auth: len(hc.APIKeys) > 0 && !hc.Public, Public: hc.Public, Converters: hc.AllowConverters,
			Files: web.Files(), Log: log,
		})
	}
}

// mcpHandler serves the MCP tools at /mcp of the daemon's HTTP listener,
// with the model the daemon holds.
func mcpHandler(version string, hc *daemon.HTTPConfig, verbose bool) func(daemon.MCPModel) http.Handler {
	return func(m daemon.MCPModel) http.Handler {
		level := slog.LevelWarn
		if verbose {
			level = slog.LevelInfo
		}
		convert := ""
		if hc == nil || !hc.AllowConverters {
			convert = "the server's --http-allow-converters"
		}
		return mcpserver.Handler(mcpserver.Options{
			Version: version, Logger: mcpserver.NewLogger(level), NoConverters: convert,
			Backend: mcpserver.FuncBackend{
				AskFunc: m.Ask,
				StatusFunc: func(context.Context) (any, error) {
					st := m.Status()
					return struct {
						daemon.Status
						Watch mcpserver.Watch `json:"watch"`
					}{st, mcpserver.WatchOf(&st)}, nil
				},
				ModelFunc: m.Model,
			},
			Activity: m.Activity,
		})
	}
}

// heldModel names the model that a daemon holds, or is loading.
func heldModel(st *daemon.Status) string {
	switch {
	case st.Info != nil && st.Info.Model != "":
		return st.Info.Model
	case st.Options.Model != "":
		return st.Options.Model
	}
	return assets.DefaultDecision()
}

// waitLoaded waits for the daemon's model, drawing its downloads, and
// prints its status once it is loaded.
func waitLoaded(ctx context.Context, env Env, ls *session.LoadStart, hc *daemon.HTTPConfig) error {
	p := &progress{w: env.Stderr, tty: env.StderrTTY}
	defer p.done()
	shown := false
	st, err := session.WaitLoaded(ctx, ls.Client, ls.Exited, func(st *daemon.Status) {
		if st.Fetch != nil {
			p.asset(assets.Event{Step: "fetching", Name: st.Fetch.File, Done: st.Fetch.Done, Total: st.Fetch.Total})
		} else if !shown && env.StderrTTY {
			p.done()
			_, _ = fmt.Fprintf(env.Stderr, "loading %s...", heldModel(st))
			p.open, shown = true, true
		}
	})
	p.done()
	if err != nil {
		return err
	}
	dev := st.Options.Device
	if st.Info != nil {
		dev = st.Info.Device
	}
	if err := sameHTTP(st, hc); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(env.Stderr, "dcide: %s loaded on %s (pid %d); `dcide unload` frees it\n", heldModel(st), dev, st.PID)
	if st.HTTP != "" {
		_, _ = fmt.Fprintf(env.Stderr, "dcide: the System One API is served on http://%s/v1/systemone\n", st.HTTP)
		if st.MCP {
			_, _ = fmt.Fprintf(env.Stderr, "dcide: MCP is served on http://%s/mcp\n", st.HTTP)
		}
		if st.Web {
			_, _ = fmt.Fprintf(env.Stderr, "dcide: the web page is served on http://%s%s\n", st.HTTP, daemon.WebPrefix)
			if st.WebActivity {
				_, _ = fmt.Fprintf(env.Stderr, "dcide: watch agents work on http://%s%s#agent\n", st.HTTP, daemon.WebPrefix)
			}
		}
	}
	return writeJSON(env.Stdout, st, env.StdoutTTY)
}

// http is the HTTP listener the flags and environment ask for, nil for
// none. The token is read from a file or the environment, never a flag, so
// it is not on the command line a spawned daemon shows in ps: the keys come
// from a file or the environment, never a flag.
func (f *serveFlags) http() (*daemon.HTTPConfig, error) {
	addr := f.httpAddr
	if addr == "" {
		addr = os.Getenv("DCIDE_HTTP")
	}
	if addr == "" {
		if f.apiKeyFile != "" || len(f.httpOrigins) > 0 || f.mcp || f.noWeb || f.public || f.modelChanges || f.converters || f.trustProxy || f.activity {
			return nil, errors.New("--api-key-file, --http-allow-origin, --mcp, --no-web and the --http-* flags go with --http ADDR")
		}
		return nil, nil
	}
	withWeb := !f.noWeb
	switch strings.ToLower(strings.TrimSpace(os.Getenv("DCIDE_WEB"))) {
	case "0", "false", "no", "off":
		withWeb = false
	}
	modelChanges := f.modelChanges
	switch strings.ToLower(strings.TrimSpace(os.Getenv("DCIDE_HTTP_MODEL_CHANGES"))) {
	case "1", "true", "yes", "on":
		modelChanges = true
	}
	if f.maxMedia <= 0 {
		return nil, fmt.Errorf("--http-max-media is a positive number of MiB, not %d", f.maxMedia)
	}
	c := &daemon.HTTPConfig{
		Addr: addr, AllowOrigins: f.httpOrigins, MaxBody: f.httpMaxBody << 20, MCP: f.mcp, Web: withWeb,
		Public: f.public, AllowModelChanges: modelChanges, AllowConverters: f.converters,
		MaxQueue: f.maxQueue, RequestTimeout: f.requestTimeout, RatePerMinute: f.rate, TrustProxy: f.trustProxy,
		Activity: f.activity,
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("DCIDE_HTTP_ACTIVITY"))) {
	case "1", "true", "yes", "on":
		// A default, which a server for anyone, or without the page, is
		// not held to; the flag is refused there.
		if withWeb && !f.public {
			c.Activity = true
		}
	}
	if c.RatePerMinute <= 0 {
		c.RatePerMinute = -1
	}
	if c.MaxQueue <= 0 {
		c.MaxQueue = -1 // no bound (HTTPConfig reads 0 as its default)
	}
	c.APIKeys = apiKeys(os.Getenv("DCIDE_API_KEY"), ",")
	if f.apiKeyFile != "" {
		raw, err := os.ReadFile(f.apiKeyFile)
		if err != nil {
			return nil, fmt.Errorf("--api-key-file: %w", err)
		}
		if c.APIKeys = apiKeys(string(raw), "\n"); len(c.APIKeys) == 0 {
			return nil, fmt.Errorf("--api-key-file %s holds no key", f.apiKeyFile)
		}
	}
	if f.httpMaxBody <= 0 {
		return nil, fmt.Errorf("--http-max-body is a positive number of MiB, not %d", f.httpMaxBody)
	}
	return c, c.Check()
}

// apiKeys are the keys in s, split at sep, blank ones and # comments left
// out, as llama-server reads --api-key and --api-key-file.
func apiKeys(s, sep string) []string {
	var out []string
	for _, k := range strings.Split(s, sep) {
		if k = strings.TrimSpace(k); k != "" && !strings.HasPrefix(k, "#") {
			out = append(out, k)
		}
	}
	return out
}

// withoutFlag is args without a boolean flag.
func withoutFlag(args []string, flag string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if a != flag && a != flag+"=true" {
			out = append(out, a)
		}
	}
	return out
}

// runUnload is `dcide unload`: stop the daemon, freeing its model.
func runUnload(ctx context.Context, args []string, env Env) error {
	fs := pflag.NewFlagSet("dcide unload", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	socket := fs.String("socket", "", "the daemon's socket (default $DCIDE_SOCKET, else the runtime folder)")
	force := fs.Bool("force", false, "kill the daemon if it has not unloaded within --timeout")
	timeout := fs.Duration("timeout", time.Minute, "how long to wait for questions in flight to finish")
	help := fs.BoolP("help", "h", false, "show this help")
	if err := fs.Parse(args); err != nil {
		return usageError{Err: err}
	}
	if *help {
		_, _ = fmt.Fprint(env.Stdout, "Usage: dcide unload [--force] [--timeout D]\n\nStops the daemon `dcide load` started, freeing the model's memory. Questions\nalready being answered finish first.\n\n"+fs.FlagUsages())
		return nil
	}
	what, pid, err := session.Unload(ctx, *socket, *force, *timeout)
	if err != nil {
		return err
	}
	switch what {
	case session.NothingLoaded:
		_, _ = fmt.Fprintln(env.Stderr, "dcide: nothing loaded")
	default:
		_, _ = fmt.Fprintf(env.Stderr, "dcide: %s (pid %d)\n", what, pid)
	}
	return nil
}
