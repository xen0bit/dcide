package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xen0bit/dcide/internal/activity"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/progress"
)

// Config is one daemon.
type Config struct {
	Paths   Paths
	Options d1.Options
	Open    func(ctx context.Context, o d1.Options) (engine.Model, error)
	// OpenASR loads the speech model, on the first request with sound;
	// nil refuses sound.
	OpenASR func(ctx context.Context) (engine.Transcriber, error)
	// ASRModel names the speech model OpenASR loads, for the status.
	ASRModel string
	// HTTP, when set, also serves the System One API on a TCP port.
	HTTP *HTTPConfig
	// IdleTimeout unloads after this long without a request; 0 never does.
	IdleTimeout time.Duration
	// MaxConcurrent bounds the requests decoding or running at once, and so
	// the memory their pictures and videos take (default 4). The model runs
	// one forward pass at a time whatever this is.
	MaxConcurrent int
	Version       string
	// Logger is where the daemon logs, structured: what it does, and a
	// line for each HTTP request. Nil logs to Log, as plain lines.
	Logger *slog.Logger
	// Log, when Logger is nil, is given each line the daemon logs.
	Log func(format string, args ...any)
	// Listening, when set, is called once the socket accepts connections.
	Listening func()
	// MCP, when set, serves the Model Context Protocol at /mcp of the HTTP
	// listener: it is given the loaded model and returns the endpoint,
	// which the System One API's guards wrap.
	MCP func(MCPModel) http.Handler
	// Web, when set, serves the web page at WebPrefix of the HTTP
	// listener, behind the same guards.
	Web func(WebModel) http.Handler
}

// MCPModel is the loaded model as the MCP endpoint asks it.
type MCPModel struct {
	// Ask answers a job, waiting for the model to load.
	Ask func(ctx context.Context, job engine.Job) (*engine.Result, error)
	// Status is the daemon's status, without its paths: an HTTP client
	// may be elsewhere, and this machine's folders are none of its
	// business.
	Status func() Status
	// Model is the loaded model's name.
	Model func() string
	// Activity is told what agents ask, for the window and the web page.
	Activity activity.Sink
}

// ErrRunning is Serve finding another daemon holding the lock.
var ErrRunning = errors.New("a dcide daemon is already running")

// lingerOnError is how long a daemon whose model failed to load keeps
// answering /v1/status, so the `dcide load` that started it can read why.
var lingerOnError = 3 * time.Second

type server struct {
	cfg      Config
	started  time.Time
	httpAddr string // the TCP address, once listening

	mu    sync.Mutex
	state string
	err   string
	fetch *Fetch
	model engine.Model
	info  *d1.Info
	// speech is opened by the first request with sound, and kept.
	speech *engine.Speech

	ready chan struct{} // closed when loading ends, either way
	// use is held for reading while a request uses the model, and for
	// writing while a reload closes it.
	use sync.RWMutex
	// baseCtx is what a reload's load runs in; cancelLoad stops it.
	baseCtx    context.Context
	cancelLoad context.CancelFunc
	// webUI is the web page's handler, closed when the daemon stops.
	webUI http.Handler
	// scrub takes this machine's folders out of what HTTP clients are told.
	scrub *scrubber
	// activity is what agents have done over MCP lately.
	activity *activity.Feed
	stop     chan string // why to stop
	sem      chan struct{}
	waiting  atomic.Int64 // HTTP requests waiting for sem
	requests atomic.Int64
	inFlight atomic.Int64
	lastUsed atomic.Int64 // unix nanoseconds
}

func (s *server) logf(format string, args ...any) {
	s.logger().Info(fmt.Sprintf(format, args...))
}

// logger is the daemon's structured log: Config.Logger, else one writing
// Config.Log's plain lines, else none.
func (s *server) logger() *slog.Logger {
	if s.cfg.Logger != nil {
		return s.cfg.Logger
	}
	if s.cfg.Log != nil {
		return slog.New(lineHandler{s.cfg.Log})
	}
	return slog.New(slog.DiscardHandler)
}

// lineHandler logs to a func(format, args) as one line a record: its
// message, then its attributes as key=value.
type lineHandler struct{ log func(string, ...any) }

func (h lineHandler) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelInfo }
func (h lineHandler) WithAttrs([]slog.Attr) slog.Handler           { return h }
func (h lineHandler) WithGroup(string) slog.Handler                { return h }
func (h lineHandler) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder
	b.WriteString(r.Message)
	r.Attrs(func(a slog.Attr) bool {
		fmt.Fprintf(&b, " %s=%v", a.Key, a.Value)
		return true
	})
	h.log("%s", b.String())
	return nil
}

// Serve runs a daemon until ctx ends, a client asks it to unload, or it has
// been idle for its IdleTimeout. It returns ErrRunning when another daemon
// holds the paths, and the model's error when the model could not load.
func Serve(ctx context.Context, cfg Config) error {
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 4
	}
	if err := cfg.Paths.Ensure(); err != nil {
		return err
	}
	unlock, held, err := tryLock(cfg.Paths.Lock)
	if err != nil {
		return fmt.Errorf("locking %s: %w", cfg.Paths.Lock, err)
	}
	if held {
		return ErrRunning
	}
	defer unlock()
	// The lock is ours, so a socket left behind is a dead daemon's.
	_ = os.Remove(cfg.Paths.Socket)
	if err := os.WriteFile(cfg.Paths.PID, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		return err
	}
	defer func() { _ = os.Remove(cfg.Paths.PID) }()

	ln, err := net.Listen("unix", cfg.Paths.Socket)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", cfg.Paths.Socket, err)
	}
	_ = os.Chmod(cfg.Paths.Socket, 0o600)
	defer func() { _ = os.Remove(cfg.Paths.Socket) }()
	var tcp net.Listener
	if cfg.HTTP != nil {
		if tcp, err = listenHTTP(cfg.HTTP); err != nil {
			_ = ln.Close()
			return err
		}
	}

	s := &server{
		cfg: cfg, started: time.Now(), state: StateLoading,
		ready: make(chan struct{}), stop: make(chan string, 1), sem: make(chan struct{}, cfg.MaxConcurrent),
		activity: activity.NewFeed(),
	}
	if cfg.OpenASR != nil {
		s.speech = &engine.Speech{Open: func(ctx context.Context) (engine.Transcriber, error) {
			// Loaded for one request, kept for all: not tied to the
			// request that happened to load it.
			t, err := cfg.OpenASR(context.WithoutCancel(ctx))
			if err == nil {
				info := t.Info()
				s.logf("speech model (%s) on %s, loaded in %.1fs%s", info.Source, info.Device, info.LoadSeconds, info.FallbackNote())
			}
			return t, err
		}}
	}
	s.lastUsed.Store(time.Now().UnixNano())

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", s.handleStatus)
	mux.HandleFunc("POST /v1/ask", s.handleAsk)
	mux.HandleFunc("POST /v1/unload", s.handleUnload)
	s.activityRoutes(mux)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	var web *http.Server
	if tcp != nil {
		s.httpAddr = tcp.Addr().String()
		web = &http.Server{
			Handler: s.systemOne(cfg.HTTP), ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10,
			ErrorLog: slog.NewLogLogger(s.logger().Handler(), slog.LevelDebug),
		}
		go func() { served <- web.Serve(tcp) }()
	}
	if cfg.Listening != nil {
		cfg.Listening()
	}
	s.logf("pid %d listening on %s", os.Getpid(), cfg.Paths.Socket)
	if web != nil {
		auth := "API key required"
		switch {
		case cfg.HTTP.Public:
			auth = "public: anyone who can reach it may ask, without a key"
		case len(cfg.HTTP.APIKeys) == 0:
			auth = "no API key: any program on this machine may ask"
		}
		s.logf("serving the System One API on http://%s/v1/systemone (%s)", s.httpAddr, auth)
		if cfg.Web != nil {
			s.logf("serving the web page on http://%s%s", s.httpAddr, WebPrefix)
		}
		h := cfg.HTTP
		rate := 0
		if h.Public {
			rate = max(0, h.RatePerMinute)
		}
		s.logger().Info("http limits", "public", h.Public, "max_queue", max(0, h.MaxQueue), "request_timeout", h.RequestTimeout.String(),
			"rate_per_minute", rate, "model_changes", h.AllowModelChanges, "converters", h.AllowConverters, "trust_proxy", h.TrustProxy)
	}

	loadCtx, cancelLoad := context.WithCancel(ctx)
	defer cancelLoad()
	s.mu.Lock()
	s.baseCtx = loadCtx
	s.mu.Unlock()
	loadErr := make(chan error, 1)
	go func() { loadErr <- s.load(loadCtx) }()

	var idle <-chan time.Time
	if cfg.IdleTimeout > 0 {
		t := time.NewTicker(min(cfg.IdleTimeout/4, time.Second))
		defer t.Stop()
		idle = t.C
	}

	var why string
	var failed error
wait:
	for {
		select {
		case <-ctx.Done():
			why = "signalled"
			break wait
		case why = <-s.stop:
			break wait
		case err := <-served:
			failed, why = err, "the server failed"
			break wait
		case err := <-loadErr:
			loadErr = nil // received: nothing left to wait for at shutdown
			if err != nil {
				failed = err
				s.logf("loading failed: %v", err)
				select { // linger so `dcide load` can read the error
				case <-time.After(lingerOnError):
				case <-ctx.Done():
				case <-s.stop:
				}
				why = "the model did not load"
				break wait
			}
		case <-idle:
			last := time.Unix(0, s.lastUsed.Load())
			if s.currentState() == StateReady && s.inFlight.Load() == 0 && time.Since(last) >= cfg.IdleTimeout {
				why = fmt.Sprintf("idle for %s", cfg.IdleTimeout)
				break wait
			}
		}
	}

	s.logf("unloading: %s", why)
	s.setState(StateStopping, "")
	cancelLoad()
	// Shutdown stops accepting and waits for the requests in flight: the
	// questions being answered, but not whoever watches agents work.
	s.activity.Close()
	_ = srv.Shutdown(context.Background())
	if web != nil {
		_ = web.Shutdown(context.Background())
	}
	if c, ok := s.webUI.(io.Closer); ok {
		_ = c.Close()
	}
	if loadErr != nil {
		<-loadErr // the load goroutine has seen cancelLoad
	}
	s.mu.Lock()
	m := s.model
	s.model = nil
	s.mu.Unlock()
	if m != nil {
		m.Close()
	}
	if s.speech != nil {
		s.speech.Close()
	}
	s.logf("unloaded")
	if failed != nil && !errors.Is(failed, http.ErrServerClosed) {
		return failed
	}
	return nil
}

func (s *server) load(ctx context.Context) error {
	s.mu.Lock()
	ready, opts := s.ready, s.cfg.Options
	s.mu.Unlock()
	defer close(ready)
	stopWatch := d1.Watch(func(st d1.Status) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if st.State == d1.StateFetching {
			s.fetch = &Fetch{File: st.File, Done: st.Done, Total: st.Total}
		} else {
			s.fetch = nil
		}
	})
	defer stopWatch()
	m, err := s.cfg.Open(ctx, opts)
	if err != nil {
		s.setState(StateError, err.Error())
		return err
	}
	info := m.Info()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == StateStopping { // unloaded while it loaded
		m.Close()
		return nil
	}
	s.model, s.info, s.state, s.fetch = m, &info, StateReady, nil
	// Idle time counts from when the model could first be used, not from
	// the start of a load that may have spent minutes downloading.
	s.lastUsed.Store(time.Now().UnixNano())
	s.logf("%s %s loaded on %s in %.1fs", info.Model, info.Variant, info.Device, info.LoadSeconds)
	if info.Fallback != "" {
		s.logf("not on the GPU: %s", info.Fallback)
	}
	return nil
}

func (s *server) setState(state, err string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == StateStopping {
		return
	}
	s.state, s.err = state, err
}

func (s *server) currentState() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

func (s *server) status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	opts := OptionsOf(s.cfg.Options)
	opts.ASRModel = s.cfg.ASRModel
	st := Status{
		Version: s.cfg.Version, Protocol: ProtocolVersion, PID: os.Getpid(),
		State: s.state, Error: s.err, Fetch: s.fetch, Options: opts, Info: s.info,
		Started: s.started, LastUsed: time.Unix(0, s.lastUsed.Load()),
		Requests: s.requests.Load(), InFlight: s.inFlight.Load(), Paths: s.cfg.Paths, HTTP: s.httpAddr,
		MCP: s.httpAddr != "" && s.cfg.MCP != nil,
		Web: s.httpAddr != "" && s.cfg.Web != nil,

		WebActivity: s.httpAddr != "" && s.cfg.Web != nil && s.cfg.HTTP.Activity,
	}
	if s.cfg.IdleTimeout > 0 {
		st.IdleTimeout = s.cfg.IdleTimeout.String()
	}
	if s.speech != nil {
		if t, ok := s.speech.Loaded(); ok {
			info := t.Info()
			st.ASR = &info
		}
	}
	return st
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, code int, e *Error) {
	if e != nil && e.Code == CodeBusy {
		w.Header().Set("Retry-After", "5")
	}
	writeJSON(w, code, errorBody{Error: e})
}

func (s *server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.status())
}

func (s *server) handleUnload(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusAccepted, map[string]string{"state": StateStopping})
	select {
	case s.stop <- "a client asked":
	default: // already stopping
	}
}

func (s *server) handleAsk(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if s.currentState() == StateStopping {
		writeError(w, http.StatusServiceUnavailable, errorf(CodeStopping, "the model is unloading"))
		return
	}
	var req AskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, errorf(CodeBadRequest, "reading the request: %v", err))
		return
	}
	job, bad := jobOf(req)
	if bad != nil {
		writeError(w, http.StatusBadRequest, bad)
		return
	}
	if req.Progress {
		s.askStreaming(ctx, w, job)
		return
	}
	res, code, e := s.run(ctx, job)
	if e != nil {
		if code != 0 {
			writeError(w, code, e)
		}
		return
	}
	answers, err := res.MarshalAnswers()
	if err != nil {
		writeError(w, http.StatusInternalServerError, errorf(CodeModel, "%v", err))
		return
	}
	writeJSON(w, http.StatusOK, AskResponse{Answers: answers, InputTokens: res.InputTokens, Seconds: res.Seconds, Device: res.Device, Fallback: res.Fallback, Segments: res.Segments})
}

// askStreaming answers an ask that asked for progress: its events a line
// each as they come, then its result or error.
func (s *server) askStreaming(ctx context.Context, w http.ResponseWriter, job engine.Job) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	var mu sync.Mutex
	enc := json.NewEncoder(w)
	send := func(l AskLine) {
		mu.Lock()
		defer mu.Unlock()
		_ = enc.Encode(l)
		if flusher != nil {
			flusher.Flush()
		}
	}
	if flusher != nil {
		flusher.Flush()
	}
	ctx = progress.With(ctx, func(e progress.Event) { send(AskLine{Progress: &e}) })
	res, code, e := s.run(ctx, job)
	if e != nil {
		if code != 0 {
			send(AskLine{Error: e})
		}
		return
	}
	answers, err := res.MarshalAnswers()
	if err != nil {
		send(AskLine{Error: errorf(CodeModel, "%v", err)})
		return
	}
	send(AskLine{Result: &AskResponse{Answers: answers, InputTokens: res.InputTokens, Seconds: res.Seconds, Device: res.Device, Fallback: res.Fallback, Segments: res.Segments}})
}

// run asks the loaded model a job, waiting for it to load and for a free
// slot. A failure is its status and error; a status of 0 means the client
// went away, and nothing is to be written.
func (s *server) run(ctx context.Context, job engine.Job) (*engine.Result, int, *Error) {
	if s.currentState() == StateStopping {
		return nil, http.StatusServiceUnavailable, errorf(CodeStopping, "the model is unloading")
	}
	// A request made while the model loads waits for it; one made while
	// another model loads in its place waits for that one.
	var m engine.Model
	for {
		s.mu.Lock()
		ready := s.ready
		s.mu.Unlock()
		select {
		case <-ready:
		default:
			progress.Stage(ctx, progress.Loading)
		}
		select {
		case <-ready:
		case <-ctx.Done():
			return nil, 0, errorf(CodeCanceled, "canceled")
		}
		s.use.RLock()
		s.mu.Lock()
		var state, loadErr string
		m, state, loadErr = s.model, s.state, s.err
		s.mu.Unlock()
		switch {
		case state == StateLoading:
			s.use.RUnlock()
			continue
		case state == StateError:
			s.use.RUnlock()
			return nil, http.StatusServiceUnavailable, errorf(CodeModel, "the model did not load: %s", loadErr)
		case m == nil:
			s.use.RUnlock()
			return nil, http.StatusServiceUnavailable, errorf(CodeStopping, "the model is unloading")
		}
		break
	}
	defer s.use.RUnlock()

	hr := httpRequestOf(ctx)
	queuedAt := time.Now()
	select {
	case s.sem <- struct{}{}:
	default:
		if hr != nil && s.cfg.HTTP != nil && s.cfg.HTTP.MaxQueue > 0 {
			if n := s.waiting.Add(1); n > int64(s.cfg.HTTP.MaxQueue) {
				s.waiting.Add(-1)
				hr.refused()
				return nil, http.StatusServiceUnavailable, errorf(CodeBusy, "dcide is busy: %d requests wait for the model already; try again shortly", n-1)
			}
			defer s.waiting.Add(-1)
		}
		progress.Stage(ctx, progress.Queued)
		select {
		case s.sem <- struct{}{}:
		case <-ctx.Done():
			return nil, 0, errorf(CodeCanceled, "canceled")
		}
	}
	defer func() { <-s.sem }()
	ranAt := time.Now()
	defer func() { hr.add(ranAt.Sub(queuedAt), time.Since(ranAt)) }()
	s.inFlight.Add(1)
	s.requests.Add(1)
	defer func() {
		s.inFlight.Add(-1)
		s.lastUsed.Store(time.Now().UnixNano())
	}()

	job.Input.Transcribe = s.speech.Func(ctx)
	info := m.Info()
	job.Input.Model, job.Input.Hear, job.Input.Blind, job.Input.NoVideo = info.Model, info.Reads(assets.Audio), !info.Reads(assets.Image), !info.Reads(assets.Video)
	job.Input.Video = d1.VideoRules(info.Family)
	if hr != nil && s.cfg.HTTP != nil && !s.cfg.HTTP.AllowConverters {
		job.Input.NoConverters = "the server's --http-allow-converters"
	}
	res, err := s.runSafely(ctx, m, job)
	if err != nil {
		var ie *engine.InputError
		switch {
		case ctx.Err() != nil:
			return nil, 0, errorf(CodeCanceled, "canceled") // the client is gone
		case errors.As(err, &ie), errors.Is(err, d1.ErrUnsupported), errors.Is(err, d1.ErrTooLong):
			return nil, http.StatusUnprocessableEntity, errorf(CodeInput, "%v", err).because(err)
		default:
			return nil, http.StatusInternalServerError, errorf(CodeModel, "%v", err).because(err)
		}
	}
	return res, 0, nil
}

// runSafely is engine.Run, with a panic in it - a decoder meeting a file it
// was not written for - the request's error rather than the daemon's end.
func (s *server) runSafely(ctx context.Context, m engine.Model, job engine.Job) (res *engine.Result, err error) {
	defer func() {
		if p := recover(); p != nil {
			s.logger().Error("panic answering a request", "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			res, err = nil, fmt.Errorf("dcide failed reading this request (%v); its log says more", p)
		}
	}()
	return engine.Run(ctx, m, job)
}

// jobOf checks a request and turns it into a job.
func jobOf(req AskRequest) (engine.Job, *Error) {
	var job engine.Job
	if len(req.Questions) == 0 {
		return job, errorf(CodeBadRequest, "no questions")
	}
	v, err := prompt.DecodeOrdered(req.Questions)
	if err != nil {
		return job, errorf(CodeBadRequest, "questions: %v", err)
	}
	qs, err := prompt.ParseQuestions(v)
	if err != nil {
		return job, errorf(CodeBadRequest, "%v", err)
	}
	job.Questions = qs
	for i, in := range req.Inputs {
		kind, err := input.ParseKind(in.Kind)
		if err != nil {
			return job, errorf(CodeBadRequest, "input %d: %v", i, err)
		}
		src := input.Source{Name: in.Name, Kind: kind}
		switch {
		case in.Path != "" && in.Data != nil:
			return job, errorf(CodeBadRequest, "input %d has both a path and data", i)
		case in.Path != "":
			// The daemon's working folder is not the client's.
			if !filepath.IsAbs(in.Path) {
				return job, errorf(CodeBadRequest, "input %d: %q is not an absolute path", i, in.Path)
			}
			src.Path = in.Path
		default:
			src.Data = in.Data
			if src.Data == nil {
				src.Data = []byte{}
			}
		}
		if src.Name == "" {
			src.Name = fmt.Sprintf("input %d", i+1)
		}
		job.Sources = append(job.Sources, src)
	}
	seg, err := input.ParseSegment(req.Segment)
	if err != nil {
		return job, errorf(CodeBadRequest, "%v", err)
	}
	if req.MinFrameSide < 0 {
		return job, errorf(CodeBadRequest, "min_frame_side is a positive number of pixels, not %d", req.MinFrameSide)
	}
	job.Input = input.Options{Start: req.Start, End: req.End, NoAudio: req.NoAudio, Segment: seg, MinFrameSide: req.MinFrameSide}
	job.Options = req.Options
	return job, nil
}
