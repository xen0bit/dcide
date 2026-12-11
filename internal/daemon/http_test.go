package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/xen0bit/dcide/internal/fakemodel"
)

// startHTTP runs a daemon serving HTTP on a free loopback port too.
func startHTTP(t *testing.T, c HTTPConfig) (*running, string) {
	t.Helper()
	c.Addr = "127.0.0.1:0"
	r := start(t, func(cfg *Config, _ *fakemodel.Model) { cfg.HTTP = &c })
	st := r.waitReady(t)
	if st.HTTP == "" || strings.HasSuffix(st.HTTP, ":0") {
		t.Fatalf("status http %q", st.HTTP)
	}
	return r, "http://" + st.HTTP
}

type reply struct {
	code int
	body map[string]any
	hdr  http.Header
}

func call(t *testing.T, method, url, body string, hdr map[string]string) reply {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	out := reply{code: resp.StatusCode, hdr: resp.Header}
	_ = json.Unmarshal(raw, &out.body)
	return out
}

const askText = `{"questions": {"q": {"type": "noul", "instructions": "Is it urgent?"}}, "inputs": [{"name": "t", "text": "The server is down."}]}`

func TestHTTPAsk(t *testing.T) {
	r, base := startHTTP(t, HTTPConfig{})
	got := call(t, "POST", base+"/v1/ask", askText, nil)
	if got.code != http.StatusOK || got.body["answers"] == nil {
		t.Fatalf("ask: %d %v", got.code, got.body)
	}
	if n := r.fake.Stats().Asks; n != 1 {
		t.Errorf("the model was asked %d times", n)
	}
	st := call(t, "GET", base+"/v1/status", "", nil)
	if st.code != http.StatusOK || st.body["state"] != StateReady {
		t.Errorf("status: %d %v", st.code, st.body)
	}
	if p, _ := st.body["paths"].(map[string]any); p["socket"] != "" && p["socket"] != nil {
		t.Errorf("the status gives this machine's folders away: %v", p)
	}
	if h := call(t, "GET", base+"/v1/health", "", nil); h.code != http.StatusOK || h.body["state"] != StateReady {
		t.Errorf("health: %d %v", h.code, h.body)
	}
}

func TestHTTPRefuses(t *testing.T) {
	_, base := startHTTP(t, HTTPConfig{AllowOrigins: []string{"https://app.example"}, MaxBody: 4 << 10})
	path := `{"questions": {"q": {"type": "noul", "instructions": "?"}}, "inputs": [{"path": "/etc/passwd"}]}`
	for _, c := range []struct {
		name, method, url, body string
		hdr                     map[string]string
		code                    int
	}{
		{"a path on the server", "POST", "/v1/ask", path, nil, http.StatusBadRequest},
		{"unload without a token", "POST", "/v1/unload", "{}", nil, http.StatusForbidden},
		{"another web page", "POST", "/v1/ask", askText, map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		{"a name pointing here (rebinding)", "GET", "/v1/status", "", map[string]string{"Host": "evil.example:80"}, http.StatusForbidden},
		{"a form post", "POST", "/v1/ask", askText, map[string]string{"Content-Type": "text/plain"}, http.StatusUnsupportedMediaType},
		{"too large", "POST", "/v1/ask", strings.Replace(askText, "The server is down.", strings.Repeat("x", 8<<10), 1), nil, http.StatusRequestEntityTooLarge},
	} {
		if got := call(t, c.method, base+c.url, c.body, c.hdr); got.code != c.code {
			t.Errorf("%s: %d %v, want %d", c.name, got.code, got.body, c.code)
		}
	}
	// An allowed page: answered, with CORS headers, and its preflight too.
	got := call(t, "POST", base+"/v1/ask", askText, map[string]string{"Origin": "https://app.example"})
	if got.code != http.StatusOK || got.hdr.Get("Access-Control-Allow-Origin") != "https://app.example" {
		t.Errorf("allowed origin: %d %v", got.code, got.hdr)
	}
	pre := call(t, "OPTIONS", base+"/v1/ask", "", map[string]string{"Origin": "https://app.example", "Access-Control-Request-Method": "POST"})
	if pre.code != http.StatusNoContent || !strings.Contains(pre.hdr.Get("Access-Control-Allow-Headers"), "Authorization") {
		t.Errorf("preflight: %d %v", pre.code, pre.hdr)
	}
}

func TestHTTPToken(t *testing.T) {
	r, base := startHTTP(t, HTTPConfig{Token: "s3cret"})
	for _, auth := range []string{"", "Bearer wrong", "s3cret"} {
		got := call(t, "POST", base+"/v1/ask", askText, map[string]string{"Authorization": auth})
		if got.code != http.StatusUnauthorized || got.hdr.Get("WWW-Authenticate") == "" {
			t.Errorf("auth %q: %d", auth, got.code)
		}
	}
	ok := map[string]string{"Authorization": "Bearer s3cret"}
	// With a token, any Host will do: the token is what keeps others out.
	ok["Host"] = "dcide.internal:8080"
	if got := call(t, "POST", base+"/v1/ask", askText, ok); got.code != http.StatusOK {
		t.Errorf("with the token: %d %v", got.code, got.body)
	}
	if got := call(t, "POST", base+"/v1/unload", "{}", ok); got.code != http.StatusAccepted {
		t.Errorf("unload with the token: %d %v", got.code, got.body)
	}
	select {
	case err := <-r.done:
		r.done <- err // for the cleanup
	case <-time.After(5 * time.Second):
		t.Error("unload over HTTP did not stop the daemon")
	}
}

func TestHTTPCheck(t *testing.T) {
	for _, c := range []struct {
		cfg HTTPConfig
		ok  bool
	}{
		{HTTPConfig{Addr: "127.0.0.1:8080"}, true},
		{HTTPConfig{Addr: "localhost:8080"}, true},
		{HTTPConfig{Addr: "[::1]:8080"}, true},
		{HTTPConfig{Addr: ":8080"}, false},
		{HTTPConfig{Addr: "0.0.0.0:8080"}, false},
		{HTTPConfig{Addr: "0.0.0.0:8080", Token: "t"}, true},
		{HTTPConfig{Addr: "8080"}, false},
		{HTTPConfig{Addr: "127.0.0.1:8080", AllowOrigins: []string{"example.com"}}, false},
		{HTTPConfig{Addr: "127.0.0.1:8080", AllowOrigins: []string{"*", "http://localhost:3000"}}, true},
	} {
		if err := c.cfg.Check(); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.cfg, err)
		}
	}
}

func TestHTTPInputs(t *testing.T) {
	text := "hello"
	for _, c := range []struct {
		in    Input
		paths bool
		ok    bool
	}{
		{Input{Text: &text}, false, true},
		{Input{Data: []byte("x")}, false, true},
		{Input{Path: "/tmp/x"}, true, true},
		{Input{Path: "/tmp/x"}, false, false},
		{Input{Text: &text, Data: []byte("x")}, true, false},
	} {
		req := AskRequest{Questions: json.RawMessage(`{"q": {"type": "noul", "instructions": "?"}}`), Inputs: []Input{c.in}}
		job, bad := jobOf(req, c.paths)
		if (bad == nil) != c.ok {
			t.Errorf("%+v (paths %v): %v", c.in, c.paths, bad)
		}
		if bad == nil && c.in.Text != nil && !bytes.Equal(job.Sources[0].Data, []byte(text)) {
			t.Errorf("text read as %q", job.Sources[0].Data)
		}
	}
}
