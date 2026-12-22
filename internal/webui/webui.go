// Package webui is the web page `dcide serve --http` serves at /ui/, and
// the API it calls under /ui/api/: everything `dcide gui` does, asked of
// the model the daemon holds.
//
// The page is a client of this server only. It keeps what it makes - flows,
// test sets, saved asks, the history - in the browser, and sends the files
// it asks about with each request (uploaded once, and kept for this
// server's life in a private temporary folder): the server reads nothing of
// its own disk for a caller.
//
// Where the window and the page do the same thing, they call the same code
// (internal/session, internal/flow), so they cannot drift apart.
package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/progress"
)

// Options configure the page and its API.
type Options struct {
	Version string
	Model   daemon.WebModel
	// MaxBody bounds a request's bytes, and an uploaded file's.
	MaxBody int64
	// MaxMedia bounds the uploaded files kept at once, in bytes (default
	// 4 GiB); the least recently used go first.
	MaxMedia int64
	// MaxFiles bounds how many uploaded files are kept at once (default
	// 1000), and MediaTTL how long one is kept unused (default 1h); the
	// least recently used go first.
	MaxFiles int
	MediaTTL time.Duration
	// MaxItems bounds a batch's items and a test set's cases (default
	// 10000).
	MaxItems int
	// Auth says the API wants a key, as a copied curl command must send.
	Auth bool
	// Public says anyone may ask, without a key.
	Public bool
	// Converters says uploaded PDFs and old Office files may be read by
	// pdftotext and LibreOffice (the server's --http-allow-converters).
	Converters bool
	// Files is the page: index.html and what it loads. Nil serves a note
	// saying how to build a dcide with it.
	Files fs.FS
	// Log says what the operator should know, as the daemon logs.
	Log func(format string, args ...any)
}

// Handler is the page and its API, mounted at daemon.WebPrefix. Close it
// when the server stops, to remove the uploaded files.
type Handler struct {
	o     Options
	mux   *http.ServeMux
	media *mediaStore
	files fs.FS
}

// New makes the handler.
func New(o Options) *Handler {
	if o.MaxBody <= 0 {
		o.MaxBody = daemon.DefaultMaxBody
	}
	if o.MaxMedia <= 0 {
		o.MaxMedia = 4 << 30
	}
	if o.MaxFiles <= 0 {
		o.MaxFiles = 1000
	}
	if o.MediaTTL <= 0 {
		o.MediaTTL = time.Hour
	}
	if o.MaxItems <= 0 {
		o.MaxItems = 10000
	}
	h := &Handler{o: o, mux: http.NewServeMux(), files: o.Files}
	h.media = newMediaStore(o.MaxMedia)
	h.media.maxFiles, h.media.ttl = o.MaxFiles, o.MediaTTL
	if o.Files == nil {
		h.logf("this dcide was built without its web page: %s says how to get one (make build-web)", daemon.WebPrefix)
	}
	p := strings.TrimSuffix(daemon.WebPrefix, "/")
	api := p + "/api/"
	h.mux.HandleFunc("GET "+api+"info", h.info)
	h.mux.HandleFunc("GET "+api+"status", h.status)
	h.mux.HandleFunc("GET "+api+"models", h.models)
	h.mux.HandleFunc("POST "+api+"models/load", h.loadModel)
	h.mux.HandleFunc("POST "+api+"models/cancel", h.cancelLoad)
	h.mux.HandleFunc("POST "+api+"media", h.upload)
	h.mux.HandleFunc("GET "+api+"media/{id}", h.mediaInfo)
	h.mux.HandleFunc("GET "+api+"media/{id}/text", h.mediaText)
	h.mux.HandleFunc("DELETE "+api+"media/{id}", h.forget)
	h.mux.HandleFunc("POST "+api+"questions/check", h.checkQuestions)
	h.mux.HandleFunc("POST "+api+"ask", h.ask)
	h.mux.HandleFunc("POST "+api+"command", h.command)
	h.mux.HandleFunc("POST "+api+"batch", h.batch)
	h.mux.HandleFunc("POST "+api+"transcribe", h.transcribe)
	h.mux.HandleFunc("POST "+api+"frames/plan", h.framePlan)
	h.mux.HandleFunc("POST "+api+"frames/pass", h.framePass)
	h.mux.HandleFunc("GET "+api+"examples", h.examples)
	h.mux.HandleFunc("GET "+api+"examples/{file...}", h.exampleFile)
	h.mux.HandleFunc("POST "+api+"flows/check", h.flowCheck)
	h.mux.HandleFunc("POST "+api+"flows/layout", h.flowLayout)
	h.mux.HandleFunc("POST "+api+"flows/export", h.flowExport)
	h.mux.HandleFunc("POST "+api+"flows/from-questions", h.flowFromQuestions)
	h.mux.HandleFunc("POST "+api+"flows/run", h.flowRun)
	h.mux.HandleFunc("POST "+api+"flows/fork", h.flowFork)
	h.mux.HandleFunc("POST "+api+"flows/edit", h.flowEdit)
	h.mux.HandleFunc("POST "+api+"flows/test", h.flowTest)
	h.mux.HandleFunc("POST "+api+"runs/compare", h.compareRuns)
	h.mux.HandleFunc("GET "+api+"activity", h.activityWatch)
	h.mux.HandleFunc("POST "+api+"activity/clear", h.activityClear)
	h.mux.HandleFunc("GET "+api+"activity/{call}/{input}", h.activityInput)
	h.mux.HandleFunc(api, func(w http.ResponseWriter, r *http.Request) {
		fail(w, http.StatusNotFound, "%s %s: no such call", r.Method, r.URL.Path)
	})
	h.mux.HandleFunc(daemon.WebPrefix, h.page)
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("X-Frame-Options", "DENY")
	h.mux.ServeHTTP(w, r)
}

// Close removes the uploaded files.
func (h *Handler) Close() error { return h.media.close() }

func (h *Handler) logf(format string, args ...any) {
	if h.o.Log != nil {
		h.o.Log(format, args...)
	}
}

// csp lets the page load only itself: its scripts and styles from this
// server, pictures and sounds from it and from the files the user picked.
const csp = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; connect-src 'self'; font-src 'self'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// page serves the page's files: the hashed bundles cached for good, the
// rest checked each time.
func (h *Handler) page(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		fail(w, http.StatusMethodNotAllowed, "%s %s: the page is read with GET", r.Method, r.URL.Path)
		return
	}
	w.Header().Set("Content-Security-Policy", csp)
	name := strings.TrimPrefix(r.URL.Path, daemon.WebPrefix)
	if name == "" {
		name = "index.html"
	}
	if h.files == nil {
		if name != "index.html" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = io.WriteString(w, notBuilt)
		return
	}
	name = path.Clean(name)
	data, err := fs.ReadFile(h.files, name)
	if err != nil {
		// Paths the page routes itself fall back to it.
		if path.Ext(name) != "" {
			http.NotFound(w, r)
			return
		}
		name = "index.html"
		if data, err = fs.ReadFile(h.files, name); err != nil {
			http.NotFound(w, r)
			return
		}
	}
	ct := mime.TypeByExtension(path.Ext(name))
	if ct == "" {
		ct = http.DetectContentType(data)
	}
	w.Header().Set("Content-Type", ct)
	if hashed(name) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(data)
}

// hashed reports whether a file's name carries its content's hash, as the
// bundler names what it writes (main-a1b2c3d4.js).
func hashed(name string) bool {
	base := strings.TrimSuffix(path.Base(name), path.Ext(name))
	i := strings.LastIndexByte(base, '-')
	if i < 0 || len(base)-i-1 < 8 {
		return false
	}
	for _, c := range base[i+1:] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z') {
			return false
		}
	}
	return true
}

// notBuilt is the page of a dcide built without it.
const notBuilt = `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>dcide</title></head>
<body>
<h1>dcide</h1>
<p>This dcide was built without its web page. Build one with it:
<code>make build-web</code> (it needs <a href="https://bun.sh">bun</a>), or install a
release. The System One API is served here all the same: <code>POST /v1/systemone</code>.</p>
<p>Run <code>dcide serve --http ADDR --no-web</code> to leave this page out.</p>
</body></html>
`

// apiError is an error as the page reads it.
type apiError struct {
	Error string `json:"error"`
	// Input says the input was at fault, not the server.
	Input bool `json:"input,omitempty"`
}

func fail(w http.ResponseWriter, code int, format string, args ...any) {
	writeJSON(w, code, apiError{Error: fmt.Sprintf(format, args...)})
}

// failErr writes err with the status it calls for.
func failErr(w http.ResponseWriter, err error) {
	code, e := errorOf(err)
	if isBusy(err) {
		w.Header().Set("Retry-After", "5")
	}
	writeJSON(w, code, e)
}

// isBusy reports whether err is the daemon refusing a request because too
// many wait already.
func isBusy(err error) bool {
	var de *daemon.Error
	return errors.As(err, &de) && de.Code == daemon.CodeBusy
}

// errorOf is err as the page is told it, and the status it calls for.
func errorOf(err error) (int, apiError) {
	var ie *engine.InputError
	var de *daemon.Error
	switch {
	case errors.As(err, &ie):
		return http.StatusUnprocessableEntity, apiError{Error: err.Error(), Input: true}
	case errors.As(err, &de) && de.Code == daemon.CodeCanceled:
		return http.StatusRequestTimeout, apiError{Error: "cancelled"}
	case errors.As(err, &de) && (de.Code == daemon.CodeStopping || de.Code == daemon.CodeModel || de.Code == daemon.CodeBusy):
		return http.StatusServiceUnavailable, apiError{Error: de.Message}
	case errors.As(err, &de) && de.Code == daemon.CodeBadRequest:
		return http.StatusBadRequest, apiError{Error: de.Message}
	default:
		return http.StatusInternalServerError, apiError{Error: err.Error()}
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// readJSON decodes a request's JSON body into v, held to MaxBody.
func (h *Handler) readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		fail(w, http.StatusUnsupportedMediaType, "send JSON (Content-Type: application/json), not %q", r.Header.Get("Content-Type"))
		return false
	}
	body := http.MaxBytesReader(w, r.Body, h.o.MaxBody)
	if err := json.NewDecoder(body).Decode(v); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			fail(w, http.StatusRequestEntityTooLarge, "the request is larger than this server takes (--http-max-body)")
			return false
		}
		fail(w, http.StatusBadRequest, "reading the request: %v", err)
		return false
	}
	return true
}

// stream writes newline-delimited JSON, flushed a line at a time, so the
// page sees each step, row or transcript as it comes.
type stream struct {
	mu  sync.Mutex
	w   http.ResponseWriter
	enc *json.Encoder
	f   http.Flusher
}

func newStream(w http.ResponseWriter) *stream {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	f, _ := w.(http.Flusher)
	s := &stream{w: w, enc: enc, f: f}
	if f != nil {
		f.Flush()
	}
	return s
}

// meter is ctx with what work under it reports sent on s, as
// {"progress": progress.Snapshot} lines; stop sends the last (done) one.
// It is safe to call stop more than once.
func (s *stream) meter(ctx context.Context) (_ context.Context, stop func()) {
	m := progress.NewMeter(func(p progress.Snapshot) { s.send(map[string]any{"progress": p}) })
	m.Every = 200 * time.Millisecond
	return progress.With(ctx, m.Event), m.Close
}

func (s *stream) send(v any) { _ = s.sendErr(v) }

// sendErr is send, saying when the page has gone.
func (s *stream) sendErr(v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.enc.Encode(v)
	if s.f != nil {
		s.f.Flush()
	}
	return err
}
