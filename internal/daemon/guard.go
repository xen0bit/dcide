package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// What the HTTP listener puts around every request: who may call it, how
// often, for how long, and what is logged of it. A request that came in
// over HTTP carries a mark in its context, which is how the model's side
// tells a caller elsewhere from one on this machine's socket: the queue,
// the document converters and the speech model's download go by it.

// Defaults of HTTPConfig's limits.
const (
	DefaultMaxQueue      = 32
	DefaultPublicTimeout = 10 * time.Minute
	DefaultPublicRate    = 30 // requests a minute, per address
)

type httpKey struct{}

// httpRequest is what the model's side records of an HTTP request, for its
// access log line.
type httpRequest struct {
	mu     sync.Mutex
	queued time.Duration
	model  time.Duration
	asks   int
	busy   bool // refused: the queue was full
}

func (h *httpRequest) refused() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.busy = true
	h.mu.Unlock()
}

// ms is d in milliseconds, as the access log gives times.
func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func (h *httpRequest) add(queued, model time.Duration) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.queued += queued
	h.model += model
	h.asks++
	h.mu.Unlock()
}

// FromHTTP reports whether ctx is an HTTP request's, or work done for one
// (a speech model loaded by it, say), rather than a client's on the socket.
func FromHTTP(ctx context.Context) bool {
	_, ok := ctx.Value(httpKey{}).(*httpRequest)
	return ok
}

func httpRequestOf(ctx context.Context) *httpRequest {
	h, _ := ctx.Value(httpKey{}).(*httpRequest)
	return h
}

// WithHTTP marks ctx as an HTTP request's, as the listener does: for tests
// of what depends on FromHTTP.
func WithHTTP(ctx context.Context) context.Context {
	return context.WithValue(ctx, httpKey{}, &httpRequest{})
}

// costly reports whether a request asks the model, or keeps a file: what
// the rate limit counts. Reading the page, the status and the help are
// free.
func costly(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	p := r.URL.Path
	switch p {
	case "/v1/systemone", "/v1/flows/run", "/mcp":
		return true
	}
	rest, ok := strings.CutPrefix(p, WebPrefix+"api/")
	if !ok {
		return false
	}
	switch rest {
	case "ask", "batch", "transcribe", "media", "flows/run", "flows/test", "frames/plan", "frames/pass":
		return true
	}
	return false
}

// limiter is a token bucket per client address: rate a minute, as many at
// once.
type limiter struct {
	rate float64 // tokens a second
	cap  float64

	mu      sync.Mutex
	buckets map[string]*bucket
	swept   time.Time
}

type bucket struct {
	tokens float64
	at     time.Time
}

func newLimiter(perMinute int) *limiter {
	return &limiter{rate: float64(perMinute) / 60, cap: float64(perMinute), buckets: map[string]*bucket{}}
}

// allow takes a token from key's bucket; when there is none it says how
// long until there is.
func (l *limiter) allow(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.swept) > time.Minute {
		// Full buckets are forgotten: a new one starts full too.
		for k, b := range l.buckets {
			if b.tokens+now.Sub(b.at).Seconds()*l.rate >= l.cap {
				delete(l.buckets, k)
			}
		}
		l.swept = now
	}
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.cap, at: now}
		l.buckets[key] = b
	}
	b.tokens = min(l.cap, b.tokens+now.Sub(b.at).Seconds()*l.rate)
	b.at = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	return false, time.Duration((1 - b.tokens) / l.rate * float64(time.Second))
}

// clientIP is the address a request came from: the connection's, or with
// TrustProxy the last address X-Forwarded-For adds (the one the proxy
// itself saw; earlier ones are the client's word).
func clientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
			parts := strings.Split(xff[len(xff)-1], ",")
			if ip := strings.TrimSpace(parts[len(parts)-1]); net.ParseIP(ip) != nil {
				return ip
			}
		}
		if ip := strings.TrimSpace(r.Header.Get("X-Real-Ip")); net.ParseIP(ip) != nil {
			return ip
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// recorder notes what a handler answered, for the access log, and takes
// this machine's folders out of what it answers.
type recorder struct {
	http.ResponseWriter
	code  int
	bytes int64
	scrub *scrubber
}

func (w *recorder) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *recorder) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	if w.scrub != nil && w.scrub.applies(w.Header().Get("Content-Type")) {
		out := w.scrub.bytes(b)
		n, err := w.ResponseWriter.Write(out)
		w.bytes += int64(n)
		if err != nil {
			return 0, err
		}
		return len(b), nil
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

func (w *recorder) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *recorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// scrubber takes this machine's folders out of what an HTTP client is
// told: an error naming an uploaded file names it without the private
// folder it was kept in, and the server's home, temporary folder and
// model cache read as placeholders. Every JSON response passes through it
// (each of its writes is a whole line or document), not pictures or the
// page's files.
type scrubber struct {
	upload *regexp.Regexp // a kept upload's folder: dcide-web-*/ID/
	roots  []root
}

type root struct {
	raw, escaped []byte // as written, and inside a JSON string
	as           []byte
}

func newScrubber(extra map[string]string) *scrubber {
	s := &scrubber{}
	tmp := filepath.Clean(os.TempDir())
	sep := regexp.QuoteMeta(string(filepath.Separator))
	esc := regexp.QuoteMeta(jsonInner(string(filepath.Separator)))
	q := func(p string) string {
		return "(?:" + regexp.QuoteMeta(jsonInner(p)) + "|" + regexp.QuoteMeta(p) + ")"
	}
	// The escaped separator first: on Windows it is two backslashes, of
	// which the plain one would match only the first.
	anySep := "(?:" + esc + "|" + sep + ")"
	s.upload = regexp.MustCompile(q(tmp) + anySep + `dcide-web-[^/\\"]+` + anySep + "[0-9a-f]{24}" + anySep)
	named := map[string]string{tmp: "$TMPDIR"}
	if home, err := os.UserHomeDir(); err == nil && len(home) > 1 {
		named[filepath.Clean(home)] = "~"
	}
	if cache, err := os.UserCacheDir(); err == nil {
		named[filepath.Clean(cache)] = "$CACHE"
	}
	for p, as := range extra {
		if p != "" && filepath.IsAbs(p) {
			named[filepath.Clean(p)] = as
		}
	}
	for p, as := range named {
		if len(p) < 2 {
			continue
		}
		s.roots = append(s.roots, root{raw: []byte(p), escaped: []byte(jsonInner(p)), as: []byte(as)})
	}
	// Longer first: the cache inside the home reads as $CACHE, not ~/...
	sort.Slice(s.roots, func(i, j int) bool { return len(s.roots[i].raw) > len(s.roots[j].raw) })
	return s
}

// jsonInner is s as it reads inside a JSON string.
func jsonInner(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

func (s *scrubber) applies(contentType string) bool {
	ct, _, _ := strings.Cut(contentType, ";")
	switch strings.TrimSpace(ct) {
	case "application/json", "application/x-ndjson", "text/event-stream", "text/plain":
		return true
	}
	return false
}

func (s *scrubber) bytes(b []byte) []byte {
	b = s.upload.ReplaceAll(b, nil)
	for _, r := range s.roots {
		if bytes.Contains(b, r.raw) {
			b = bytes.ReplaceAll(b, r.raw, r.as)
		}
		if !bytes.Equal(r.escaped, r.raw) && bytes.Contains(b, r.escaped) {
			b = bytes.ReplaceAll(b, r.escaped, r.as)
		}
	}
	return b
}

// String is s scrubbed, for an error message built outside a response.
func (s *scrubber) String(msg string) string { return string(s.bytes([]byte(msg))) }

// guard is everything the listener does before and after a handler:
// recovery, deadlines, the rate limit, and the access log. Who may call it
// is decided after it, in systemOne.
func (s *server) guard(c *HTTPConfig, next http.Handler) http.Handler {
	var lim *limiter
	if c.Public && c.RatePerMinute > 0 {
		lim = newLimiter(c.RatePerMinute)
	}
	scrub := newScrubber(map[string]string{s.cfg.Options.ModelDir: "$MODEL_DIR", s.cfg.Options.CacheDir: "$CACHE", s.cfg.Paths.Dir: "$RUNTIME"})
	s.scrub = scrub
	log := s.logger()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ip := clientIP(r, c.TrustProxy)
		rec := &recorder{ResponseWriter: w, scrub: scrub}
		hr := &httpRequest{}
		ctx := context.WithValue(r.Context(), httpKey{}, hr)
		if c.RequestTimeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, c.RequestTimeout)
			defer cancel()
			// A body sent slowly, or an answer read slowly, is held to
			// the same time.
			rc := http.NewResponseController(w)
			_ = rc.SetReadDeadline(start.Add(c.RequestTimeout))
			_ = rc.SetWriteDeadline(start.Add(c.RequestTimeout + 10*time.Second))
		}
		r = r.WithContext(ctx)
		keyed := len(c.APIKeys) > 0 && hasKey(r, c.APIKeys)
		event := ""
		defer func() {
			if p := recover(); p != nil {
				if p == http.ErrAbortHandler {
					panic(p)
				}
				log.Error("panic serving a request", "method", r.Method, "path", r.URL.Path, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
				if rec.code == 0 {
					fail(rec, http.StatusInternalServerError, "dcide failed answering this request; its log says why")
				}
				event = "panic"
			}
			code := rec.code
			if code == 0 {
				code = http.StatusOK
			}
			level := slog.LevelInfo
			switch {
			case event != "" || code >= 500:
				level = slog.LevelWarn
			case r.URL.Path == "/health" || r.URL.Path == "/v1/health" || webPublic(r.URL.Path) && code < 400:
				level = slog.LevelDebug
			}
			attrs := []slog.Attr{
				slog.String("method", r.Method), slog.String("path", r.URL.Path), slog.Int("status", code),
				slog.Int64("bytes", rec.bytes), slog.Float64("ms", ms(time.Since(start))),
				slog.String("client", ip), slog.Bool("key", keyed),
			}
			hr.mu.Lock()
			if hr.asks > 0 {
				attrs = append(attrs, slog.Int("asks", hr.asks), slog.Float64("queued_ms", ms(hr.queued)), slog.Float64("model_ms", ms(hr.model)))
			}
			if hr.busy && event == "" {
				event = "queue_full"
			}
			hr.mu.Unlock()
			if event != "" {
				attrs = append(attrs, slog.String("event", event))
			}
			log.LogAttrs(context.Background(), level, "http", attrs...)
		}()
		if lim != nil && !keyed && costly(r) {
			if ok, wait := lim.allow(ip, start); !ok {
				event = "rate_limited"
				rec.Header().Set("Retry-After", strconv.Itoa(max(1, int(wait.Seconds()+0.999))))
				fail(rec, http.StatusTooManyRequests, "too many requests from %s: wait %s, or use an API key", ip, wait.Round(time.Second))
				return
			}
		}
		next.ServeHTTP(rec, r)
		if rec.code == 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			// The handler gave up without answering: the time ran out,
			// not the client.
			event = "timeout"
			fail(rec, http.StatusGatewayTimeout, "the request took longer than this server allows (%s, --http-request-timeout)", c.RequestTimeout)
			return
		}
		switch rec.code {
		case http.StatusUnauthorized:
			event = "auth_failed"
		case http.StatusForbidden:
			event = "forbidden"
		}
	})
}
