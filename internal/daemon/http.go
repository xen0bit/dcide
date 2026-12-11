package daemon

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
)

// HTTPConfig is a TCP listener beside the socket, for programs on other
// machines, in containers, or in languages without a Unix socket client.
//
// It serves the socket's API with three differences, because what reaches
// a port is not what reaches a file only this user can open:
//   - inputs are sent along ("data" or "text"): an input's "path" names a
//     file on this machine, which a remote caller has no business reading;
//   - POST /v1/unload needs the token, so with none it is refused;
//   - with a token, every request carries it (Authorization: Bearer).
//
// Browsers are refused unless their page's origin is allowed, and without a
// token the Host must be this machine's, so a web page cannot reach a
// loopback port through a name it controls (DNS rebinding).
type HTTPConfig struct {
	Addr         string   // host:port; ":0" picks a port
	Token        string   // "": none, which only a loopback address may go without
	AllowOrigins []string // web pages allowed to call it (CORS); "*" is any
	MaxBody      int64    // a request's bytes, at most (default 256 MiB)
}

// DefaultMaxBody is HTTPConfig.MaxBody's default: pictures, sounds and
// short videos sent along, base64-encoded.
const DefaultMaxBody = 256 << 20

// Check refuses an address without a token that other machines could
// reach.
func (c *HTTPConfig) Check() error {
	host, _, err := net.SplitHostPort(c.Addr)
	if err != nil {
		return fmt.Errorf("--http %q: want host:port, e.g. 127.0.0.1:8080: %w", c.Addr, err)
	}
	if c.Token == "" && !isLoopback(host) {
		return fmt.Errorf("--http %s can be reached from other machines: set a token (DCIDE_HTTP_TOKEN or --http-token-file), or listen on 127.0.0.1", c.Addr)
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

// remote serves the API to TCP callers, as HTTPConfig describes.
func (s *server) remote(c *HTTPConfig) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		st := s.status()
		st.Paths = Paths{} // this machine's folders: not the caller's business
		writeJSON(w, http.StatusOK, st)
	})
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, _ *http.Request) {
		state := s.currentState()
		code := http.StatusOK
		if state != StateReady {
			code = http.StatusServiceUnavailable
		}
		writeJSON(w, code, map[string]string{"state": state})
	})
	mux.HandleFunc("POST /v1/ask", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, c.MaxBody)
		s.ask(w, r, false)
	})
	mux.HandleFunc("POST /v1/unload", func(w http.ResponseWriter, r *http.Request) {
		if c.Token == "" {
			writeError(w, http.StatusForbidden, errorf(CodeForbidden, "unloading over HTTP needs a token; dcide unload on this machine frees it"))
			return
		}
		s.handleUnload(w, r)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" {
			if !slices.Contains(c.AllowOrigins, "*") && !slices.Contains(c.AllowOrigins, origin) {
				writeError(w, http.StatusForbidden, errorf(CodeForbidden, "web pages from %s may not call dcide; --http-allow-origin allows one", origin))
				return
			}
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Add("Vary", "Origin")
			if r.Method == http.MethodOptions {
				h.Set("Access-Control-Allow-Methods", "GET, POST")
				h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
				h.Set("Access-Control-Max-Age", "600")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		if c.Token == "" {
			if host, _, err := net.SplitHostPort(r.Host); (err == nil && !isLoopback(host)) || (err != nil && !isLoopback(r.Host)) {
				writeError(w, http.StatusForbidden, errorf(CodeForbidden, "without a token, dcide answers only requests addressed to localhost, not %q", r.Host))
				return
			}
		} else if !bearer(r, c.Token) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="dcide"`)
			writeError(w, http.StatusUnauthorized, errorf(CodeForbidden, "missing or wrong token: send Authorization: Bearer TOKEN"))
			return
		}
		if r.Method == http.MethodPost && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			writeError(w, http.StatusUnsupportedMediaType, errorf(CodeBadRequest, "send the request as JSON (Content-Type: application/json)"))
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// bearer reports whether r carries the token, compared in constant time.
func bearer(r *http.Request, token string) bool {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && subtle.ConstantTimeCompare([]byte(got), []byte(token)) == 1
}

// listenHTTP opens c's port.
func listenHTTP(c *HTTPConfig) (net.Listener, error) {
	if c.MaxBody <= 0 {
		c.MaxBody = DefaultMaxBody
	}
	if err := c.Check(); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", c.Addr)
	if err != nil {
		return nil, fmt.Errorf("listening on %s: %w", c.Addr, err)
	}
	return ln, nil
}

// errTooLarge is how a request over MaxBody reads.
func tooLarge(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}
