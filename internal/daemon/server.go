package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/input"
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
	// HTTP, when set, also serves the API on a TCP port.
	HTTP *HTTPConfig
	// IdleTimeout unloads after this long without a request; 0 never does.
	IdleTimeout time.Duration
	// MaxConcurrent bounds the requests decoding or running at once, and so
	// the memory their pictures and videos take (default 4). The model runs
	// one forward pass at a time whatever this is.
	MaxConcurrent int
	Version       string
	Log           func(format string, args ...any)
	// Listening, when set, is called once the socket accepts connections.
	Listening func()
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

	ready    chan struct{} // closed when loading ends, either way
	stop     chan string   // why to stop
	sem      chan struct{}
	requests atomic.Int64
	inFlight atomic.Int64
	lastUsed atomic.Int64 // unix nanoseconds
}

func (s *server) logf(format string, args ...any) {
	if s.cfg.Log != nil {
		s.cfg.Log(format, args...)
	}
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
	mux.HandleFunc("POST /v1/ask", func(w http.ResponseWriter, r *http.Request) { s.ask(w, r, true) })
	mux.HandleFunc("POST /v1/unload", s.handleUnload)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	var web *http.Server
	if tcp != nil {
		s.httpAddr = tcp.Addr().String()
		web = &http.Server{Handler: s.remote(cfg.HTTP), ReadHeaderTimeout: 10 * time.Second}
		go func() { served <- web.Serve(tcp) }()
	}
	if cfg.Listening != nil {
		cfg.Listening()
	}
	s.logf("pid %d listening on %s", os.Getpid(), cfg.Paths.Socket)
	if web != nil {
		auth := "a token"
		if cfg.HTTP.Token == "" {
			auth = "no token: any program on this machine may ask"
		}
		s.logf("serving HTTP on http://%s (%s)", s.httpAddr, auth)
	}

	loadCtx, cancelLoad := context.WithCancel(ctx)
	defer cancelLoad()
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
	// Shutdown stops accepting and waits for the requests in flight.
	_ = srv.Shutdown(context.Background())
	if web != nil {
		_ = web.Shutdown(context.Background())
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
	defer close(s.ready)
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
	m, err := s.cfg.Open(ctx, s.cfg.Options)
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
	s.logf("d1-2B %s loaded on %s in %.1fs", info.Variant, info.Device, info.LoadSeconds)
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

// ask is POST /v1/ask; paths says whether an input may name a file on this
// machine (the socket's callers are this user; a port's may not be).
func (s *server) ask(w http.ResponseWriter, r *http.Request, paths bool) {
	ctx := r.Context()
	if s.currentState() == StateStopping {
		writeError(w, http.StatusServiceUnavailable, errorf(CodeStopping, "the model is unloading"))
		return
	}
	var req AskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		if tooLarge(err) {
			writeError(w, http.StatusRequestEntityTooLarge, errorf(CodeBadRequest, "the request is larger than this server takes (--http-max-body)"))
			return
		}
		writeError(w, http.StatusBadRequest, errorf(CodeBadRequest, "reading the request: %v", err))
		return
	}
	job, bad := jobOf(req, paths)
	if bad != nil {
		writeError(w, http.StatusBadRequest, bad)
		return
	}

	// A request made while the model loads waits for it.
	select {
	case <-s.ready:
	case <-ctx.Done():
		return
	}
	s.mu.Lock()
	m, state, loadErr := s.model, s.state, s.err
	s.mu.Unlock()
	switch {
	case state == StateError:
		writeError(w, http.StatusServiceUnavailable, errorf(CodeModel, "the model did not load: %s", loadErr))
		return
	case m == nil:
		writeError(w, http.StatusServiceUnavailable, errorf(CodeStopping, "the model is unloading"))
		return
	}

	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return
	}
	defer func() { <-s.sem }()
	s.inFlight.Add(1)
	s.requests.Add(1)
	defer func() {
		s.inFlight.Add(-1)
		s.lastUsed.Store(time.Now().UnixNano())
	}()

	job.Input.Transcribe = s.speech.Func(ctx)
	res, err := engine.Run(ctx, m, job)
	if err != nil {
		var ie *engine.InputError
		switch {
		case ctx.Err() != nil:
			return // the client is gone
		case errors.As(err, &ie):
			writeError(w, http.StatusUnprocessableEntity, errorf(CodeInput, "%v", err))
		default:
			writeError(w, http.StatusInternalServerError, errorf(CodeModel, "%v", err))
		}
		return
	}
	answers, err := res.MarshalAnswers()
	if err != nil {
		writeError(w, http.StatusInternalServerError, errorf(CodeModel, "%v", err))
		return
	}
	writeJSON(w, http.StatusOK, AskResponse{Answers: answers, InputTokens: res.InputTokens, Seconds: res.Seconds, Device: res.Device, Fallback: res.Fallback})
}

// jobOf checks a request and turns it into a job.
func jobOf(req AskRequest, paths bool) (engine.Job, *Error) {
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
		given := 0
		for _, set := range []bool{in.Path != "", in.Data != nil, in.Text != nil} {
			if set {
				given++
			}
		}
		switch {
		case given > 1:
			return job, errorf(CodeBadRequest, "input %d has more than one of path, data and text", i)
		case in.Path != "" && !paths:
			return job, errorf(CodeBadRequest, "input %d: over HTTP, send an input's bytes (\"data\", base64) or \"text\", not a path on the server", i)
		case in.Text != nil:
			src.Data = []byte(*in.Text)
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
	job.Input = input.Options{Start: req.Start, End: req.End, NoAudio: req.NoAudio}
	job.Options = req.Options
	return job, nil
}
