package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/fakemodel"
	"github.com/xen0bit/dcide/internal/input"
)

// startGuarded runs a daemon serving HTTP as c says, with the fake model set
// up by edit and the daemon's config by cfgEdit, logging JSON to the
// returned buffer.
func startGuarded(t *testing.T, c HTTPConfig, edit func(*Config, *fakemodel.Model)) (string, *syncBuffer) {
	t.Helper()
	c.Addr = "127.0.0.1:0"
	logs := &syncBuffer{}
	r := start(t, func(cfg *Config, f *fakemodel.Model) {
		cfg.HTTP = &c
		cfg.Logger = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		if edit != nil {
			edit(cfg, f)
		}
	})
	st := r.waitReady(t)
	return "http://" + st.HTTP, logs
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) lines() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, l := range strings.Split(s.b.String(), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

func TestPublicNeedsNoKey(t *testing.T) {
	mcpServed := false
	base, _ := startGuarded(t, HTTPConfig{Public: true, APIKeys: []string{"k1"}, MCP: true}, func(cfg *Config, _ *fakemodel.Model) {
		cfg.MCP = func(MCPModel) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				mcpServed = true
				w.WriteHeader(http.StatusOK)
			})
		}
	})
	// Anyone may ask, whatever host they reached it by.
	if got := systemone(t, base, billing, map[string]string{"Host": "dcide.example.com"}); got.code != http.StatusOK {
		t.Errorf("a public ask without a key: %d %s", got.code, got.raw)
	}
	// A key that is wrong is still refused.
	if got := systemone(t, base, billing, map[string]string{"Authorization": "Bearer nope"}); got.code != http.StatusUnauthorized {
		t.Errorf("a wrong key: %d", got.code)
	}
	if got := systemone(t, base, billing, map[string]string{"Authorization": "Bearer k1"}); got.code != http.StatusOK {
		t.Errorf("the key: %d", got.code)
	}
	// MCP needs the key, public or not.
	if got := call(t, "POST", base+"/mcp", []byte(`{}`), nil); got.code != http.StatusUnauthorized || mcpServed {
		t.Errorf("MCP without a key: %d, served %v", got.code, mcpServed)
	}
	if got := call(t, "POST", base+"/mcp", []byte(`{}`), map[string]string{"Authorization": "Bearer k1"}); got.code != http.StatusOK || !mcpServed {
		t.Errorf("MCP with the key: %d, served %v", got.code, mcpServed)
	}
}

func TestPublicCheck(t *testing.T) {
	for _, c := range []struct {
		cfg HTTPConfig
		ok  bool
	}{
		{HTTPConfig{Addr: "0.0.0.0:8080", Public: true}, true},
		{HTTPConfig{Addr: "0.0.0.0:8080", Public: true, MCP: true}, false},
		{HTTPConfig{Addr: "0.0.0.0:8080", Public: true, MCP: true, APIKeys: []string{"k"}}, true},
		{HTTPConfig{Addr: "127.0.0.1:8080", RequestTimeout: -time.Second}, false},
	} {
		if err := c.cfg.Check(); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.cfg, err)
		}
	}
}

func TestPublicRateLimit(t *testing.T) {
	base, logs := startGuarded(t, HTTPConfig{Public: true, RatePerMinute: 2, APIKeys: []string{"k1"}}, nil)
	for i := range 2 {
		if got := systemone(t, base, billing, nil); got.code != http.StatusOK {
			t.Fatalf("ask %d: %d %s", i+1, got.code, got.raw)
		}
	}
	got := systemone(t, base, billing, nil)
	if e, _ := got.body["error"].(map[string]any); got.code != http.StatusTooManyRequests || got.hdr.Get("Retry-After") == "" || e["type"] != "rate_limit_error" {
		t.Errorf("a third ask: %d %v %s", got.code, got.hdr, got.raw)
	}
	// Reading is free, and a key skips the limit.
	if got := call(t, "GET", base+"/v1/models", nil, nil); got.code != http.StatusOK {
		t.Errorf("models after the limit: %d", got.code)
	}
	if got := systemone(t, base, billing, map[string]string{"Authorization": "Bearer k1"}); got.code != http.StatusOK {
		t.Errorf("an ask with a key after the limit: %d", got.code)
	}
	found := false
	for _, l := range logs.lines() {
		if l["msg"] == "http" && l["event"] == "rate_limited" {
			found = true
		}
	}
	if !found {
		t.Error("the rate limit is not logged")
	}
}

func TestLimiterRefills(t *testing.T) {
	l := newLimiter(60) // one a second
	now := time.Now()
	for range 60 {
		if ok, _ := l.allow("a", now); !ok {
			t.Fatal("refused within the burst")
		}
	}
	if ok, wait := l.allow("a", now); ok || wait <= 0 || wait > time.Second {
		t.Errorf("past the burst: %v %s", ok, wait)
	}
	if ok, _ := l.allow("b", now); !ok {
		t.Error("another address shares the bucket")
	}
	if ok, _ := l.allow("a", now.Add(1100*time.Millisecond)); !ok {
		t.Error("no refill after a second")
	}
}

func TestClientIP(t *testing.T) {
	r, _ := http.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.1:5555"
	r.Header.Set("X-Forwarded-For", "6.6.6.6, 203.0.113.9")
	if ip := clientIP(r, false); ip != "10.0.0.1" {
		t.Errorf("without trust: %s", ip)
	}
	if ip := clientIP(r, true); ip != "203.0.113.9" {
		t.Errorf("with trust: %s", ip)
	}
}

func TestQueueIsBounded(t *testing.T) {
	base, logs := startGuarded(t, HTTPConfig{MaxQueue: 1}, func(cfg *Config, f *fakemodel.Model) {
		cfg.MaxConcurrent = 1
		f.Delay = 300 * time.Millisecond
	})
	codes := make(chan reply, 3)
	for range 3 {
		go func() { codes <- systemone(t, base, billing, nil) }()
		time.Sleep(30 * time.Millisecond)
	}
	var ok, busy int
	defer func() {
		n := 0
		for _, l := range logs.lines() {
			if l["event"] == "queue_full" {
				n++
			}
		}
		if n != busy {
			t.Errorf("%d queue_full events logged, %d refused", n, busy)
		}
	}()
	for range 3 {
		got := <-codes
		switch got.code {
		case http.StatusOK:
			ok++
		case http.StatusServiceUnavailable:
			busy++
			if got.hdr.Get("Retry-After") == "" {
				t.Error("busy without Retry-After")
			}
		default:
			t.Errorf("%d %s", got.code, got.raw)
		}
	}
	if ok != 2 || busy != 1 {
		t.Errorf("%d answered, %d refused: want 2 and 1", ok, busy)
	}
	var asked bool
	for _, l := range logs.lines() {
		if l["msg"] == "http" && l["path"] == "/v1/systemone" && l["status"] == float64(200) {
			if _, ok := l["queued_ms"]; ok {
				asked = true
			}
		}
	}
	if !asked {
		t.Error("the access log does not say how long a request queued")
	}
}

func TestRequestTimeout(t *testing.T) {
	base, _ := startGuarded(t, HTTPConfig{RequestTimeout: 100 * time.Millisecond}, func(_ *Config, f *fakemodel.Model) {
		f.Delay = time.Second
	})
	if got := systemone(t, base, billing, nil); got.code != http.StatusGatewayTimeout {
		t.Errorf("a request past the timeout: %d %s", got.code, got.raw)
	}
}

func TestAccessLogShape(t *testing.T) {
	base, logs := startGuarded(t, HTTPConfig{APIKeys: []string{"secret-key"}}, nil)
	_ = systemone(t, base, billing, map[string]string{"Authorization": "Bearer secret-key"})
	_ = systemone(t, base, billing, map[string]string{"Authorization": "Bearer wrong"})
	var ok, refused map[string]any
	for _, l := range logs.lines() {
		if l["msg"] != "http" {
			continue
		}
		switch l["status"] {
		case float64(200):
			ok = l
		case float64(401):
			refused = l
		}
	}
	if ok == nil || refused == nil {
		t.Fatalf("access lines missing: %v", logs.lines())
	}
	for _, k := range []string{"method", "path", "status", "bytes", "ms", "client", "key", "asks", "model_ms"} {
		if _, has := ok[k]; !has {
			t.Errorf("the access line has no %q: %v", k, ok)
		}
	}
	if ok["key"] != true || refused["key"] != false || refused["event"] != "auth_failed" {
		t.Errorf("ok %v, refused %v", ok, refused)
	}
	logs.mu.Lock()
	all := logs.b.String()
	logs.mu.Unlock()
	if strings.Contains(all, "secret-key") || strings.Contains(all, "charged twice") {
		t.Error("the log holds the key or the request's content")
	}
}

func TestScrubber(t *testing.T) {
	tmp := filepath.Clean(os.TempDir())
	home, _ := os.UserHomeDir()
	modelDir, _ := filepath.Abs(filepath.FromSlash("/srv/models/d1"))
	s := newScrubber(map[string]string{modelDir: "$MODEL_DIR"})
	upload := filepath.Join(tmp, "dcide-web-123", "0123456789abcdef01234567", "receipt.png")
	sep := string(filepath.Separator)
	for in, want := range map[string]string{
		"reading " + upload + ": bad":                  "reading receipt.png: bad",
		"loading " + filepath.Join(modelDir, "m.onnx"): "loading $MODEL_DIR" + sep + "m.onnx",
		"writing " + filepath.Join(tmp, "x.probe"):     "writing $TMPDIR" + sep + "x.probe",
		`{"error":"` + jsonInner(upload) + ` failed"}`: `{"error":"receipt.png failed"}`,
		`{"error":"` + jsonInner(modelDir) + `"}`:      `{"error":"$MODEL_DIR"}`,
	} {
		if got := s.String(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if home != "" && strings.Contains(s.String("at "+filepath.Join(home, "x")), home) {
		t.Error("the home folder is shown")
	}
	if !s.applies("application/json; charset=utf-8") || s.applies("image/png") {
		t.Error("applies to the wrong kinds")
	}
}

func TestHTTPStatusHidesPaths(t *testing.T) {
	base, _ := startGuarded(t, HTTPConfig{}, func(cfg *Config, _ *fakemodel.Model) {
		cfg.Options.ModelDir = "/srv/secret/models"
	})
	got := call(t, "GET", base+"/v1/status", nil, nil)
	if got.code != 200 || strings.Contains(got.raw, "/srv/secret") {
		t.Errorf("/v1/status: %d %s", got.code, got.raw)
	}
}

func TestFromHTTP(t *testing.T) {
	if FromHTTP(context.Background()) || !FromHTTP(WithHTTP(context.Background())) {
		t.Error("FromHTTP")
	}
}

func TestHTTPRequestsGetNoConverters(t *testing.T) {
	for _, allow := range []bool{false, true} {
		ws := startWeb(t, HTTPConfig{AllowConverters: allow}, 0)
		ws.mu.Lock()
		m := ws.m
		ws.mu.Unlock()
		qs, err := prompt.ParseQuestions(mustOrdered(t, `{"q": {"type": "noul", "instructions": "Q?"}}`))
		if err != nil {
			t.Fatal(err)
		}
		job := engine.Job{Questions: qs, Sources: []input.Source{{Name: "report.pdf", Data: []byte("%PDF-1.4 not really")}}}
		_, err = m.Ask(WithHTTP(context.Background()), job)
		refused := err != nil && strings.Contains(err.Error(), "--http-allow-converters")
		if refused == allow {
			t.Errorf("converters allowed %v: %v", allow, err)
		}
	}
}

func mustOrdered(t *testing.T, s string) any {
	t.Helper()
	v, err := prompt.DecodeOrdered([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v
}
