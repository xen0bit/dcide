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
	fs.StringVar(&f.httpAddr, "http", "", "also serve the System One API (POST /v1/systemone, as llama-server) on this address, e.g. 127.0.0.1:8080 (default $DCIDE_HTTP; none)")
	fs.StringVar(&f.apiKeyFile, "api-key-file", "", "a file of API keys, one a line, that HTTP requests must carry as Authorization: Bearer KEY (else $DCIDE_API_KEY, comma-separated); needed beyond 127.0.0.1")
	fs.StringSliceVar(&f.httpOrigins, "http-allow-origin", nil, "a web page's origin allowed to call the HTTP API, e.g. https://app.example (repeat; * is any)")
	fs.BoolVar(&f.mcp, "mcp", false, "with --http, also serve dcide's MCP tools (dcide mcp) at /mcp, for agents elsewhere; behind the same API keys")
	fs.BoolVar(&f.noWeb, "no-web", false, "with --http, leave out the web page served at /ui/ (default $DCIDE_WEB=0 leaves it out too)")
	fs.Int64Var(&f.httpMaxBody, "http-max-body", daemon.DefaultMaxBody>>20, "the largest HTTP request taken, in MiB")
	fs.BoolVarP(&f.help, "help", "h", false, "show this help")
	return fs, f
}

const loadUsage = `Usage: dcide load [flags]

Loads the decision model (d1-2B unless --model names another) into a
background process that keeps it, so later dcide calls skip loading it.
They use it on their own; --no-daemon opts a call out.
'dcide unload' frees it. The model stays loaded until then, unless
--idle-timeout says otherwise. --http 127.0.0.1:8080 also serves it as a
System One API, POST /v1/systemone, and a web page at /ui/ for asking it
in a browser (see dcide serve --help).

`

const serveUsage = `Usage: dcide serve [flags]

Runs the process 'dcide load' starts, in the foreground: for systemd,
launchd, or a terminal. SIGINT or SIGTERM, or 'dcide unload', unloads it.

--http ADDR also serves the System One API over HTTP, as llama-server does
for decision models: POST /v1/systemone, GET /v1/models, GET /health. The
TypeSafe SDKs reach it with TYPESAFE_BASE_URL=http://ADDR. Beyond
127.0.0.1 it needs an API key (DCIDE_API_KEY or --api-key-file), sent as
Authorization: Bearer KEY.

It serves a web page at http://ADDR/ui/ too (/ redirects there), which
does everything dcide gui does, in a browser, with the model this process
holds: ask, flows, batches, transcripts, and loading another model in
place. What the page makes (flows, tests, history) is kept in the browser.
With API keys the page asks for one (or takes ?key=KEY once). --no-web,
or DCIDE_WEB=0, leaves the page out.

With --mcp it also serves dcide's MCP tools (dcide mcp --help) at /mcp,
over streamable HTTP, for agents on other machines: inputs come in the
request (text, base64), never by path. It is behind the same API keys.

It also serves POST /v1/flows/run: {"flow": FLOW, "inputs": [{"text": ...}
or {"data": BASE64, "kind": "image"}], "subflows": {"file.flow.json": FLOW}}
runs a flow (dcide help flow) with the loaded model and answers with the
run: each step, its answers, the branch taken, and the ending.

`

func logTo(w io.Writer) func(string, ...any) {
	return func(format string, args ...any) {
		_, _ = fmt.Fprintf(w, "%s dcide: %s\n", time.Now().Format(time.RFC3339), fmt.Sprintf(format, args...))
	}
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
	log := logTo(env.Stderr)
	if f.model.verbose {
		o.Log = log
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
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
		openASR = func(ctx context.Context) (engine.Transcriber, error) { return env.OpenASR(ctx, so) }
	}
	hc, err := f.http()
	if err != nil {
		return usageError{Err: err}
	}
	cfg := daemon.Config{
		Paths: paths, Options: o, Open: env.Open, OpenASR: openASR, ASRModel: asrModel, HTTP: hc,
		IdleTimeout: f.idleTimeout, MaxConcurrent: f.maxConcurrent,
		Version: env.Version, Log: log,
	}
	if f.mcp {
		cfg.MCP = mcpHandler(env.Version, f.model.verbose)
	}
	if hc != nil && hc.Web {
		cfg.Web = webHandler(env.Version, hc, log)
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
	return nil
}

// webHandler serves the web page at /ui/ of the daemon's HTTP listener,
// with the model the daemon holds.
func webHandler(version string, hc *daemon.HTTPConfig, log func(string, ...any)) func(daemon.WebModel) http.Handler {
	return func(m daemon.WebModel) http.Handler {
		maxBody := hc.MaxBody
		if maxBody <= 0 {
			maxBody = daemon.DefaultMaxBody
		}
		return webui.New(webui.Options{
			Version: version, Model: m, MaxBody: maxBody, Auth: len(hc.APIKeys) > 0,
			Files: web.Files(), Log: log,
		})
	}
}

// mcpHandler serves the MCP tools at /mcp of the daemon's HTTP listener,
// with the model the daemon holds.
func mcpHandler(version string, verbose bool) func(daemon.MCPModel) http.Handler {
	return func(m daemon.MCPModel) http.Handler {
		level := slog.LevelWarn
		if verbose {
			level = slog.LevelInfo
		}
		return mcpserver.Handler(mcpserver.Options{
			Version: version, Logger: mcpserver.NewLogger(level),
			Backend: mcpserver.FuncBackend{
				AskFunc:    m.Ask,
				StatusFunc: func(context.Context) (any, error) { return m.Status(), nil },
				ModelFunc:  m.Model,
			},
		})
	}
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
			_, _ = fmt.Fprint(env.Stderr, "loading d1-2B...")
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
	name := st.Options.Model
	if st.Info != nil && st.Info.Model != "" {
		name = st.Info.Model
	}
	if name == "" {
		name = assets.DefaultDecision()
	}
	_, _ = fmt.Fprintf(env.Stderr, "dcide: %s loaded on %s (pid %d); `dcide unload` frees it\n", name, dev, st.PID)
	if st.HTTP != "" {
		_, _ = fmt.Fprintf(env.Stderr, "dcide: the System One API is served on http://%s/v1/systemone\n", st.HTTP)
		if st.MCP {
			_, _ = fmt.Fprintf(env.Stderr, "dcide: MCP is served on http://%s/mcp\n", st.HTTP)
		}
		if st.Web {
			_, _ = fmt.Fprintf(env.Stderr, "dcide: the web page is served on http://%s%s\n", st.HTTP, daemon.WebPrefix)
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
		if f.apiKeyFile != "" || len(f.httpOrigins) > 0 || f.mcp || f.noWeb {
			return nil, errors.New("--api-key-file, --http-allow-origin, --mcp and --no-web go with --http")
		}
		return nil, nil
	}
	withWeb := !f.noWeb
	switch strings.ToLower(strings.TrimSpace(os.Getenv("DCIDE_WEB"))) {
	case "0", "false", "no", "off":
		withWeb = false
	}
	c := &daemon.HTTPConfig{Addr: addr, AllowOrigins: f.httpOrigins, MaxBody: f.httpMaxBody << 20, MCP: f.mcp, Web: withWeb}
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
