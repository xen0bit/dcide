package daemon

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/input"
)

// HTTPConfig is a TCP listener serving the System One API: TypeSafe's
// POST /v1/systemone, as llama.cpp's llama-server serves it for decision
// models, so their clients (the TypeSafe SDKs with TYPESAFE_BASE_URL, or
// anything written against llama-server) can use the loaded d1-2B.
//
// A port is not a socket only this user can open: with API keys every
// request but /health carries one (Authorization: Bearer KEY); without any,
// only loopback addresses may be listened on and only requests addressed to
// this machine are answered (against DNS rebinding), unless Public says
// anyone may ask; and a web page is refused unless its origin is allowed.
//
// Whoever calls it, a caller over HTTP can ask the model and nothing more
// unless the operator says so: it cannot load or download another model
// (AllowModelChanges), nor have an uploaded PDF or old Office file opened
// by pdftotext or LibreOffice (AllowConverters), nor name a file on this
// machine (never).
type HTTPConfig struct {
	Addr         string   // host:port; ":0" picks a port
	APIKeys      []string // any of them is accepted; none: loopback only, unless Public
	AllowOrigins []string // web pages allowed to call it (CORS); "*" is any
	MaxBody      int64    // a request's bytes, at most, after decompression (default 256 MiB)
	// Public lets anyone who can reach the address ask the model, without
	// a key: for a server on the internet. Keys, if any, are then
	// optional: a caller with one skips the rate limit, and only a caller
	// with one may use MCP.
	Public bool
	// AllowModelChanges lets the web page load another decision model in
	// place of the one held, downloading it if need be, and lets a request
	// download the speech model on first use. Off, a caller asks the
	// models already here and no request downloads anything.
	AllowModelChanges bool
	// AllowConverters lets a request's PDF be read by Poppler's pdftotext,
	// and its .doc, .xls, .ppt, .rtf or OpenDocument file by LibreOffice:
	// programs outside dcide, run on a stranger's file. Off, those are
	// refused over HTTP (Word, Excel and PowerPoint's current formats are
	// read by dcide itself, and are always taken).
	AllowConverters bool
	// MaxQueue bounds the HTTP requests waiting for the model; past it a
	// request is refused with 503 and Retry-After (0: DefaultMaxQueue,
	// below 0: unbounded).
	MaxQueue int
	// RequestTimeout bounds one request, from its first byte to its last
	// (0: none, or DefaultPublicTimeout when Public).
	RequestTimeout time.Duration
	// RatePerMinute bounds, when Public, the requests a minute that ask
	// the model or keep a file, per client address, for callers without a
	// key (0: DefaultPublicRate, below 0: unbounded).
	RatePerMinute int
	// TrustProxy reads the client's address from X-Forwarded-For, as a
	// reverse proxy in front sets it, for the rate limit and the log.
	TrustProxy bool
	// MCP says Config.MCP is to be served at /mcp: what `load --mcp`
	// asked, so a running daemon that does not can be told apart.
	MCP bool
	// Web says Config.Web is to be served at /ui/, as it is unless
	// --no-web: what `load` asked, for the same reason.
	Web bool
	// Activity lets the web page show what agents do over MCP: their
	// questions, the inputs asked about, and the answers. Whoever may use
	// the page then sees them, so it is never on with Public.
	Activity bool
}

// DefaultMaxBody is HTTPConfig.MaxBody's default: pictures, sounds and
// short videos sent along, base64-encoded.
const DefaultMaxBody = 256 << 20

// ModelID is the name the System One API gives the default model; a daemon
// holding another gives that one's name in the lock.
const ModelID = "d1-2B"

// Check refuses an address without an API key that other machines could
// reach.
func (c *HTTPConfig) Check() error {
	host, _, err := net.SplitHostPort(c.Addr)
	if err != nil {
		return fmt.Errorf("--http %q: want host:port, e.g. 127.0.0.1:8080: %w", c.Addr, err)
	}
	if len(c.APIKeys) == 0 && !c.Public && !isLoopback(host) {
		return fmt.Errorf("--http %s can be reached from other machines: set an API key (DCIDE_API_KEY or --api-key-file), --http-public to let anyone ask, or listen on 127.0.0.1", c.Addr)
	}
	if c.Public && c.MCP && len(c.APIKeys) == 0 {
		return errors.New("--mcp with --http-public needs an API key: MCP is never served to anyone without one")
	}
	if c.Activity && c.Public {
		return errors.New("--http-activity with --http-public would show anyone what your agents ask, and of which files; leave one out")
	}
	if c.Activity && !c.Web {
		return errors.New("--http-activity shows agents' work on the web page, which --no-web leaves out")
	}
	if c.RequestTimeout < 0 {
		return fmt.Errorf("--http-request-timeout %s: want a positive time, or 0", c.RequestTimeout)
	}
	for _, o := range c.AllowOrigins {
		if o != "*" && !strings.Contains(o, "://") {
			return fmt.Errorf("--http-allow-origin %q: want an origin such as https://example.com, or *", o)
		}
	}
	return nil
}

// isLoopback reports whether host names this machine only.
func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// defaults fills in c's unset limits.
func (c *HTTPConfig) defaults() {
	if c.MaxBody <= 0 {
		c.MaxBody = DefaultMaxBody
	}
	if c.MaxQueue == 0 {
		c.MaxQueue = DefaultMaxQueue
	}
	if c.Public {
		if c.RequestTimeout == 0 {
			c.RequestTimeout = DefaultPublicTimeout
		}
		if c.RatePerMinute == 0 {
			c.RatePerMinute = DefaultPublicRate
		}
	}
}

// listenHTTP opens c's port.
func listenHTTP(c *HTTPConfig) (net.Listener, error) {
	c.defaults()
	if err := c.Check(); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", c.Addr)
	if err != nil {
		return nil, fmt.Errorf("listening on %s: %w", c.Addr, err)
	}
	return ln, nil
}

// apiError is an error as both kinds of client read it: llama-server's
// OpenAI-style {"error": {"code", "message", "type"}}, and the TypeSafe
// API's {"detail": "..."}.
type apiError struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
	Detail string `json:"detail"`
}

func fail(w http.ResponseWriter, code int, format string, args ...any) {
	var e apiError
	e.Error.Code, e.Error.Message = code, fmt.Sprintf(format, args...)
	e.Detail = e.Error.Message
	switch code {
	case http.StatusUnauthorized:
		e.Error.Type = "authentication_error"
	case http.StatusForbidden:
		e.Error.Type = "permission_error"
	case http.StatusTooManyRequests:
		e.Error.Type = "rate_limit_error"
	case http.StatusServiceUnavailable:
		e.Error.Type = "unavailable_error"
		if w.Header().Get("Retry-After") == "" {
			w.Header().Set("Retry-After", "5")
		}
	case http.StatusNotImplemented:
		e.Error.Type = "not_supported_error"
	case http.StatusInternalServerError:
		e.Error.Type = "server_error"
	default:
		e.Error.Type = "invalid_request_error"
	}
	writeJSON(w, code, e)
}

// systemOne serves the System One API.
func (s *server) systemOne(c *HTTPConfig) http.Handler {
	mux := http.NewServeMux()
	health := func(w http.ResponseWriter, _ *http.Request) {
		switch s.currentState() {
		case StateReady:
			writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		case StateError:
			fail(w, http.StatusServiceUnavailable, "the model did not load")
		default:
			fail(w, http.StatusServiceUnavailable, "Loading model")
		}
	}
	mux.HandleFunc("GET /health", health)
	mux.HandleFunc("GET /v1/health", health)
	mux.HandleFunc("GET /v1/models", s.handleModels)
	mux.HandleFunc("GET /models", s.handleModels)
	mux.HandleFunc("POST /v1/systemone", func(w http.ResponseWriter, r *http.Request) { s.handleSystemOne(w, r, c.MaxBody) })
	mux.HandleFunc("POST /v1/flows/run", func(w http.ResponseWriter, r *http.Request) { s.handleFlowRun(w, r, c.MaxBody) })
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.httpStatus())
	})
	served := []string{"POST /v1/systemone", "POST /v1/flows/run", "GET /v1/models", "GET /v1/status", "GET /health"}
	if s.cfg.MCP != nil {
		mcp := http.MaxBytesHandler(s.cfg.MCP(s.mcpModel()), c.MaxBody)
		if c.Public {
			// Anyone may ask; only a caller with a key may use MCP.
			inner := mcp
			mcp = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !hasKey(r, c.APIKeys) {
					w.Header().Set("WWW-Authenticate", `Bearer realm="dcide"`)
					fail(w, http.StatusUnauthorized, "MCP needs an API key")
					return
				}
				inner.ServeHTTP(w, r)
			})
		}
		mux.Handle("/mcp", mcp)
		served = append(served, "MCP at /mcp")
	}
	web := s.cfg.Web != nil
	if web {
		s.webUI = s.cfg.Web(s.webModel())
		mux.Handle(WebPrefix, s.webUI)
		mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, WebPrefix, http.StatusFound)
		})
		served = append(served, "the web page at "+WebPrefix)
	}
	servedText := strings.Join(served[:len(served)-1], ", ") + " and " + served[len(served)-1]
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fail(w, http.StatusNotFound, "%s %s: dcide serves %s", r.Method, r.URL.Path, servedText)
	})
	return s.guard(c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The web page's own requests come from its own origin, which needs
		// no allowing; without the page, none is allowed unasked.
		if origin := r.Header.Get("Origin"); origin != "" && !(web && sameOrigin(origin, r)) {
			if !slices.Contains(c.AllowOrigins, "*") && !slices.Contains(c.AllowOrigins, origin) {
				fail(w, http.StatusForbidden, "web pages from %s may not call dcide; --http-allow-origin allows one", origin)
				return
			}
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Add("Vary", "Origin")
			h.Set("Access-Control-Expose-Headers", "Mcp-Session-Id")
			if r.Method == http.MethodOptions {
				h.Set("Access-Control-Allow-Methods", "GET, POST, DELETE")
				// The TypeSafe SDKs' own headers too, or a page using one is
				// refused before it asks.
				h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Content-Encoding, TypeSafe-Danger-Zone-Images, TypeSafe-Danger-Zone-Long-Context, X-TypeSafe-SDK, X-TypeSafe-Runtime, X-TypeSafe-Retry-Count, Mcp-Session-Id, Mcp-Protocol-Version, Last-Event-ID")
				h.Set("Access-Control-Max-Age", "600")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		switch {
		case c.Public:
			// A key is optional, but a wrong one is refused: it is a
			// mistake its sender should hear of.
			if auth := r.Header.Get("Authorization"); auth != "" && len(c.APIKeys) > 0 && !hasKey(r, c.APIKeys) {
				w.Header().Set("WWW-Authenticate", `Bearer realm="dcide"`)
				fail(w, http.StatusUnauthorized, "Invalid API Key")
				return
			}
		case len(c.APIKeys) == 0:
			host := r.Host
			if h, _, err := net.SplitHostPort(r.Host); err == nil {
				host = h
			}
			if !isLoopback(host) {
				fail(w, http.StatusForbidden, "without an API key, dcide answers only requests addressed to localhost, not %q", r.Host)
				return
			}
		default:
			if p := r.URL.Path; p != "/health" && p != "/v1/health" && !(web && webPublic(p)) && !hasKey(r, c.APIKeys) {
				w.Header().Set("WWW-Authenticate", `Bearer realm="dcide"`)
				fail(w, http.StatusUnauthorized, "Invalid API Key")
				return
			}
		}
		mux.ServeHTTP(w, r)
	}))
}

// httpStatus is the status as a client elsewhere is told it: without this
// machine's folders, which are none of its business.
func (s *server) httpStatus() Status {
	st := s.status()
	st.Paths = Paths{}
	st.Options.ModelDir, st.Options.ORTLib = "", ""
	if st.Info != nil {
		info := *st.Info
		info.ModelDir = ""
		if info.Runtime != "" {
			info.Runtime = filepath.Base(info.Runtime)
		}
		st.Info = &info
	}
	if s.scrub != nil {
		st.Error = s.scrub.String(st.Error)
	}
	return st
}

// mcpModel is the loaded model for the MCP endpoint.
func (s *server) mcpModel() MCPModel {
	return MCPModel{
		Ask: func(ctx context.Context, job engine.Job) (*engine.Result, error) {
			res, _, e := s.run(ctx, job)
			if e != nil {
				return nil, asInput(e)
			}
			return res, nil
		},
		Status:   s.httpStatus,
		Model:    s.modelID,
		Activity: s.activity,
	}
}

// asInput is e as an engine.InputError when it is the request's input that
// is wrong rather than the model.
func asInput(e *Error) error {
	if e.Code == CodeInput {
		return &engine.InputError{Err: errors.New(e.Message)}
	}
	return e
}

// hasKey reports whether r carries one of the keys, compared in constant
// time.
func hasKey(r *http.Request, keys []string) bool {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return false
	}
	match := 0
	for _, k := range keys {
		match |= subtle.ConstantTimeCompare([]byte(got), []byte(k))
	}
	return match == 1
}

// handleModels is GET /v1/models, in llama-server's shape ("data") and the
// TypeSafe API's ("models") at once.
func (s *server) handleModels(w http.ResponseWriter, _ *http.Request) {
	var meta any
	id := s.modelID()
	inputs := []string{"text", "image", "video"}
	s.mu.Lock()
	info := s.info
	s.mu.Unlock()
	if info != nil {
		inputs = nil
		for _, m := range []string{assets.Text, assets.Image, assets.Video, assets.Audio} {
			if info.Reads(m) || m == assets.Audio && s.speech != nil {
				inputs = append(inputs, m)
			}
		}
		if s.currentState() == StateReady {
			meta = map[string]any{"repo": info.Repo, "revision": info.Revision, "variant": info.Variant, "device": info.Device}
		}
	} else if s.speech != nil {
		inputs = append(inputs, "audio")
	}
	description := "a decision model run by dcide"
	if _, v, err := assets.DecisionVariantOf(id); err == nil {
		description = v.Label + ", run by dcide"
	}
	// Every model this dcide could load, so a client can see what another
	// `dcide load --model` would offer; only the loaded one answers.
	var available []map[string]any
	for _, name := range assets.DecisionVariants() {
		_, v, _ := assets.DecisionVariantOf(name)
		available = append(available, map[string]any{
			"id": name, "label": v.Label, "family": v.Family, "repo": v.Repo,
			"input_modalities": v.Modalities, "loaded": name == id,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data": []any{map[string]any{
			"id": id, "object": "model", "created": s.started.Unix(), "owned_by": "dcide",
			"architecture": map[string]any{"input_modalities": inputs, "output_modalities": []string{"decisions"}},
			"meta":         meta,
		}},
		"models": []any{map[string]any{
			"name": id, "description": description, "release_date": "",
		}},
		"available": available,
	})
}

// modelID is the loaded decision model's name: the one it was loaded as
// until it is loaded, ModelID for an unnamed one.
func (s *server) modelID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.info != nil && s.info.Model != "" {
		return s.info.Model
	}
	if name, _, err := assets.DecisionVariantOf(s.cfg.Options.Model); err == nil {
		return name
	}
	return ModelID
}

// checkModel refuses a request naming another of the lock's decision
// models than the one loaded. Other names - a client's own, such as an SDK's
// default - are taken to mean whatever is loaded, as llama-server takes them.
func (s *server) checkModel(name string) (int, error) {
	if name == "" || !assets.IsDecisionVariant(name) {
		return 0, nil
	}
	want, _, _ := assets.DecisionVariantOf(name)
	if held := s.modelID(); want != held {
		return http.StatusConflict, fmt.Errorf("model %q is not loaded: this dcide holds %s (`dcide unload`, then `dcide load --model %s`)", name, held, want)
	}
	return 0, nil
}

// systemOneRequest is POST /v1/systemone's body: TypeSafe's fields, and
// llama-server's media arrays.
type systemOneRequest struct {
	Model     string           `json:"model"`
	State     json.RawMessage  `json:"state"`
	Questions json.RawMessage  `json:"questions"`
	Assets    map[string]asset `json:"assets"`
	Files     []string         `json:"files"`
	Images    []string         `json:"images"`
	Audio     []string         `json:"audio"`
	// llama-server's optional reading of the answers.
	ScoreReadout string   `json:"score_readout"`
	AbstainBelow *float64 `json:"abstain_below"`
	SetSize      int      `json:"set_size"`
}

// asset is a TypeSafe image asset.
type asset struct {
	Type       string `json:"type"`
	Format     string `json:"format"`
	DataBase64 string `json:"data_base64"`
	Part       string `json:"part"`
}

// systemOneResponse is a successful POST /v1/systemone.
type systemOneResponse struct {
	Model   string          `json:"model"`
	Answers json.RawMessage `json:"answers"`
	Usage   struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

func (s *server) handleSystemOne(w http.ResponseWriter, r *http.Request, maxBody int64) {
	body, parts, code, err := readBody(w, r, maxBody)
	if err != nil {
		fail(w, code, "%v", err)
		return
	}
	var req systemOneRequest
	if err := json.Unmarshal(body, &req); err != nil {
		fail(w, http.StatusBadRequest, "reading the request: %v", err)
		return
	}
	if code, err := s.checkModel(req.Model); err != nil {
		fail(w, code, "%v", err)
		return
	}
	job, err := systemOneJob(req, parts)
	if err != nil {
		fail(w, http.StatusBadRequest, "%v", err)
		return
	}
	res, code, e := s.run(r.Context(), job)
	if e != nil {
		if code != 0 {
			if code == http.StatusUnprocessableEntity {
				code = http.StatusBadRequest // llama-server and TypeSafe: an input it cannot read
			}
			fail(w, code, "%s", e.Message)
		}
		return
	}
	var out systemOneResponse
	out.Model = s.modelID()
	out.Usage.InputTokens = res.InputTokens
	if out.Answers, err = res.MarshalAnswers(); err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// readBody is the request's JSON, decompressed, with a multipart form's
// files by part name. A failure is its status and error.
func readBody(w http.ResponseWriter, r *http.Request, maxBody int64) ([]byte, map[string][]byte, int, error) {
	// The wire bytes and the decompressed ones are each held to maxBody.
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	var rd io.Reader = r.Body
	switch enc := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))); enc {
	case "", "identity":
	case "gzip", "x-gzip":
		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			return nil, nil, http.StatusBadRequest, fmt.Errorf("the gzip body: %w", err)
		}
		defer func() { _ = zr.Close() }()
		rd = zr
	case "zstd":
		zr, err := zstd.NewReader(r.Body, zstd.WithDecoderMaxWindow(8<<20), zstd.WithDecoderMaxMemory(uint64(maxBody)))
		if err != nil {
			return nil, nil, http.StatusBadRequest, fmt.Errorf("the zstd body: %w", err)
		}
		defer zr.Close()
		rd = zr
	default:
		return nil, nil, http.StatusUnsupportedMediaType, fmt.Errorf("Content-Encoding %q: dcide reads gzip and zstd, one layer", enc)
	}
	rd = io.LimitReader(rd, maxBody+1)

	mt, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch mt {
	case "application/json", "":
		raw, err := io.ReadAll(rd)
		if err != nil {
			return nil, nil, bodyStatus(err), fmt.Errorf("reading the request: %w", err)
		}
		if int64(len(raw)) > maxBody {
			return nil, nil, http.StatusRequestEntityTooLarge, errors.New("the request is larger than this server takes (--http-max-body)")
		}
		return raw, nil, 0, nil
	case "multipart/form-data":
		return readMultipart(rd, params["boundary"], maxBody)
	default:
		// A form a web page could post without asking first is refused.
		return nil, nil, http.StatusUnsupportedMediaType, fmt.Errorf("Content-Type %q: send JSON, or a multipart form", mt)
	}
}

func bodyStatus(err error) int {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}

// readMultipart reads TypeSafe's multipart form: the JSON in a part named
// "request", and each image in a part an asset names.
func readMultipart(rd io.Reader, boundary string, maxBody int64) ([]byte, map[string][]byte, int, error) {
	if boundary == "" {
		return nil, nil, http.StatusBadRequest, errors.New("a multipart form without its boundary")
	}
	mr := multipart.NewReader(rd, boundary)
	var body []byte
	files := map[string][]byte{}
	var total int64
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, bodyStatus(err), fmt.Errorf("reading the form: %w", err)
		}
		name := p.FormName()
		data, err := io.ReadAll(p)
		if err != nil {
			return nil, nil, bodyStatus(err), fmt.Errorf("reading the form's %q: %w", name, err)
		}
		if total += int64(len(data)); total > maxBody {
			return nil, nil, http.StatusRequestEntityTooLarge, errors.New("the request is larger than this server takes (--http-max-body)")
		}
		switch {
		case name == "request":
			body = data
		case name == "":
			return nil, nil, http.StatusBadRequest, errors.New("a form part without a name")
		case files[name] != nil:
			return nil, nil, http.StatusBadRequest, fmt.Errorf("two form parts named %q", name)
		default:
			files[name] = data
		}
	}
	if body == nil {
		return nil, nil, http.StatusBadRequest, errors.New(`a multipart form needs the request's JSON in a part named "request"`)
	}
	return body, files, 0, nil
}

// systemOneJob turns a request into a job: its state, its questions, and
// its pictures, sounds and videos as inputs.
func systemOneJob(req systemOneRequest, parts map[string][]byte) (engine.Job, error) {
	var job engine.Job
	if len(bytes.TrimSpace(req.Questions)) == 0 {
		return job, errors.New(`"questions" is required`)
	}
	qv, err := prompt.DecodeOrdered(req.Questions)
	if err != nil {
		return job, fmt.Errorf("questions: %w", err)
	}
	var state any
	if t := bytes.TrimSpace(req.State); len(t) > 0 && !bytes.Equal(t, []byte("null")) {
		if state, err = prompt.DecodeOrdered(t); err != nil {
			return job, fmt.Errorf("state: %w", err)
		}
	}

	// llama-server's chat messages: their pictures and sounds are inputs,
	// and what is left of them is the state.
	var urls []string
	state = takeMessageMedia(state, &urls)
	urls = append(urls, req.Files...)
	urls = append(urls, req.Images...)
	urls = append(urls, req.Audio...)

	// TypeSafe's assets: each is a picture, and each place it is
	// referenced reads as its name.
	media, err := assetSources(req.Assets, parts, &state, &qv)
	if err != nil {
		return job, err
	}
	for i, u := range urls {
		src, err := dataURL(u, fmt.Sprintf("file %d", i+1))
		if err != nil {
			return job, err
		}
		media = append(media, src)
	}
	if job.Questions, err = prompt.ParseQuestions(qv); err != nil {
		return job, err
	}
	job.Sources = media
	// A System One score is the probability-weighted mean of the levels,
	// and a box always has its edges: TypeSafe's SDKs refuse a null one.
	// "found" still says whether it was there, as llama-server gives it.
	job.Options.ScoreReadout = "mean"
	job.Options.BoxAlways = true
	switch req.ScoreReadout {
	case "":
	case prompt.ScoreMean, prompt.ScoreMedian, prompt.ScoreArgmax:
		job.Options.ScoreReadout = req.ScoreReadout
	default:
		return job, fmt.Errorf(`"score_readout" is mean, median or argmax, not %q`, req.ScoreReadout)
	}
	if a := req.AbstainBelow; a != nil {
		if !(*a > 0 && *a <= 1) {
			return job, fmt.Errorf(`"abstain_below" is a share in (0, 1], not %v`, *a)
		}
		job.Options.AbstainBelow = a
	}
	if req.SetSize < 0 {
		return job, fmt.Errorf(`"set_size" is 1 or more, not %d`, req.SetSize)
	}
	job.Options.SetSize = req.SetSize
	switch v := state.(type) {
	case nil:
	case string:
		job.Sources = append(job.Sources, input.Source{Name: "state", Kind: input.Text, Data: []byte(v)})
	default:
		js, err := prompt.PythonJSON(v, 0)
		if err != nil {
			return job, fmt.Errorf("state: %w", err)
		}
		job.Sources = append(job.Sources, input.Source{Name: "state", Kind: input.JSON, Data: []byte(js)})
	}
	if len(job.Sources) == 0 {
		return job, errors.New(`nothing to ask about: give a "state", or pictures`)
	}
	return job, nil
}

// assetSources are the assets as picture inputs, named "image 1", "image
// 2", ... in the order of their names; every place in state or the
// questions that references one reads as its name instead.
func assetSources(assets map[string]asset, parts map[string][]byte, state, questions *any) ([]input.Source, error) {
	if len(assets) == 0 {
		return nil, nil
	}
	refs := make([]string, 0, len(assets))
	for ref := range assets {
		if ref == "" {
			return nil, errors.New("an asset with an empty reference")
		}
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	names := map[string]string{}
	var out []input.Source
	for i, ref := range refs {
		a := assets[ref]
		if a.Type != "" && a.Type != "image" {
			return nil, fmt.Errorf("asset %q: type %q, not image", ref, a.Type)
		}
		var data []byte
		switch {
		case a.Part != "":
			if data = parts[a.Part]; data == nil {
				return nil, fmt.Errorf("asset %q: no form part named %q", ref, a.Part)
			}
		case a.DataBase64 != "":
			switch strings.ToLower(a.Format) {
			case "png", "jpg", "jpeg":
			default:
				return nil, fmt.Errorf("asset %q: format %q, not png or jpeg", ref, a.Format)
			}
			var err error
			if data, err = base64.StdEncoding.DecodeString(a.DataBase64); err != nil {
				return nil, fmt.Errorf("asset %q: data_base64: %w", ref, err)
			}
		default:
			return nil, fmt.Errorf("asset %q has neither data_base64 nor part", ref)
		}
		name := fmt.Sprintf("image %d", i+1)
		names[ref] = name
		out = append(out, input.Source{Name: name, Kind: input.Image, Data: data})
	}
	// Longer references first, so one that contains another is replaced whole.
	order := slices.Clone(refs)
	sort.SliceStable(order, func(i, j int) bool { return len(order[i]) > len(order[j]) })
	used := map[string]bool{}
	replace := func(s string) string {
		if n, ok := names[s]; ok {
			used[s] = true
			return n
		}
		for _, ref := range order {
			if strings.Contains(s, ref) {
				used[ref] = true
				s = strings.ReplaceAll(s, ref, names[ref])
			}
		}
		return s
	}
	*state = rewriteStrings(*state, replace)
	if qs, ok := (*questions).(prompt.Object); ok {
		for i, m := range qs {
			if q, ok := m.Value.(prompt.Object); ok {
				for j, f := range q {
					if f.Key == "instructions" || f.Key == "criteria" {
						q[j].Value = rewriteStrings(f.Value, replace)
					}
				}
				qs[i].Value = q
			}
		}
	}
	for _, ref := range refs {
		if !used[ref] {
			return nil, fmt.Errorf("asset %q is not referenced in the state or the questions", ref)
		}
	}
	return out, nil
}

// rewriteStrings is v with every string value (not key) passed through f.
func rewriteStrings(v any, f func(string) string) any {
	switch t := v.(type) {
	case string:
		return f(t)
	case prompt.Object:
		for i := range t {
			t[i].Value = rewriteStrings(t[i].Value, f)
		}
		return t
	case []any:
		for i := range t {
			t[i] = rewriteStrings(t[i], f)
		}
		return t
	}
	return v
}

// takeMessageMedia takes the pictures and sounds out of chat messages in
// state, as llama-server reads them: a list of messages, or an object with
// "messages", whose content lists image_url and input_audio parts.
func takeMessageMedia(state any, urls *[]string) any {
	msgs := func(list []any) []any {
		for _, m := range list {
			msg, ok := m.(prompt.Object)
			if !ok {
				continue
			}
			for i, f := range msg {
				content, ok := f.Value.([]any)
				if f.Key != "content" || !ok {
					continue
				}
				kept := content[:0:0]
				for _, part := range content {
					if u, ok := mediaPart(part); ok {
						*urls = append(*urls, u)
						continue
					}
					kept = append(kept, part)
				}
				msg[i].Value = kept
			}
		}
		return list
	}
	switch t := state.(type) {
	case []any:
		return msgs(t)
	case prompt.Object:
		for i, m := range t {
			if list, ok := m.Value.([]any); ok && m.Key == "messages" {
				t[i].Value = msgs(list)
			}
		}
	}
	return state
}

// mediaPart is a message part's picture or sound as a data URL.
func mediaPart(part any) (string, bool) {
	p, ok := part.(prompt.Object)
	if !ok {
		return "", false
	}
	get := func(o prompt.Object, k string) any {
		for _, m := range o {
			if m.Key == k {
				return m.Value
			}
		}
		return nil
	}
	switch get(p, "type") {
	case "image_url":
		switch u := get(p, "image_url").(type) {
		case string:
			return u, true
		case prompt.Object:
			if s, ok := get(u, "url").(string); ok {
				return s, true
			}
		}
	case "input_audio":
		if a, ok := get(p, "input_audio").(prompt.Object); ok {
			data, _ := get(a, "data").(string)
			format, _ := get(a, "format").(string)
			return "data:audio/" + firstNonEmptyString(format, "wav") + ";base64," + data, true
		}
	}
	return "", false
}

func firstNonEmptyString(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// dataURL is a data: URL as an input: a picture, a sound or a video, by
// its media type (else by its bytes).
func dataURL(u, name string) (input.Source, error) {
	rest, ok := strings.CutPrefix(u, "data:")
	if !ok {
		return input.Source{}, fmt.Errorf("%s: only data: URLs are read (data:image/png;base64,...), not %.40q", name, u)
	}
	meta, payload, ok := strings.Cut(rest, ",")
	if !ok || !strings.HasSuffix(meta, ";base64") {
		return input.Source{}, fmt.Errorf("%s: a data URL must be base64 (data:TYPE;base64,...)", name)
	}
	data, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return input.Source{}, fmt.Errorf("%s: %w", name, err)
	}
	src := input.Source{Name: name, Data: data}
	switch mt := strings.TrimSuffix(meta, ";base64"); {
	case strings.HasPrefix(mt, "image/"):
		src.Kind = input.Image
	case strings.HasPrefix(mt, "audio/"):
		src.Kind = input.Audio
	case strings.HasPrefix(mt, "video/"):
		src.Kind = input.Video
	}
	return src, nil
}
