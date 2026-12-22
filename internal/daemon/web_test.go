package daemon

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/fakemodel"
)

// webServer is a daemon serving a stand-in web page, which keeps the
// WebModel it was given.
type webServer struct {
	*running
	base string
	mu   sync.Mutex
	m    WebModel
	// opened are the fakes Open made, in order.
	opened []*fakemodel.Model
}

func startWeb(t *testing.T, c HTTPConfig, delay time.Duration) *webServer {
	t.Helper()
	ws := &webServer{}
	c.Addr = "127.0.0.1:0"
	c.Web = true
	r := start(t, func(cfg *Config, _ *fakemodel.Model) {
		cfg.HTTP = &c
		cfg.Open = func(ctx context.Context, o d1.Options) (engine.Model, error) {
			f, err := fakemodel.Open(ctx, o)
			if err != nil {
				return nil, err
			}
			f.Delay = delay
			ws.mu.Lock()
			ws.opened = append(ws.opened, f)
			ws.mu.Unlock()
			return f, nil
		}
		cfg.Web = func(m WebModel) http.Handler {
			ws.mu.Lock()
			ws.m = m
			ws.mu.Unlock()
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte("page " + r.URL.Path))
			})
		}
	})
	st := r.waitReady(t)
	if !st.Web {
		t.Fatalf("status says no web page: %+v", st)
	}
	ws.running, ws.base = r, "http://"+st.HTTP
	return ws
}

func TestWebPage(t *testing.T) {
	ws := startWeb(t, HTTPConfig{}, 0)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(ws.base + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 3 || resp.Header.Get("Location") != WebPrefix {
		t.Errorf("/: %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if got := call(t, "GET", ws.base+"/ui/flows", nil, nil); got.code != 200 || got.raw != "page /ui/flows" {
		t.Errorf("/ui/flows: %d %q", got.code, got.raw)
	}
	// The daemon's status over HTTP, without where it keeps its files.
	st := call(t, "GET", ws.base+"/v1/status", nil, nil)
	if st.code != 200 || st.body["state"] != "ready" || st.body["web"] != true {
		t.Errorf("/v1/status: %d %s", st.code, st.raw)
	}
	if strings.Contains(st.raw, ws.paths.Socket) {
		t.Errorf("/v1/status shows the socket's path: %s", st.raw)
	}
}

func TestWebPageSameOrigin(t *testing.T) {
	ws := startWeb(t, HTTPConfig{}, 0)
	// The page calls the API from its own origin.
	if got := systemone(t, ws.base, billing, map[string]string{"Origin": ws.base}); got.code != http.StatusOK {
		t.Errorf("the page's own origin: %d %s", got.code, got.raw)
	}
	// Another page may not, nor one that names this host under another
	// scheme.
	for _, o := range []string{"https://evil.example", "ftp://" + strings.TrimPrefix(ws.base, "http://")} {
		if got := systemone(t, ws.base, billing, map[string]string{"Origin": o}); got.code != http.StatusForbidden {
			t.Errorf("origin %s: %d", o, got.code)
		}
	}
	// Without the page, the same origin is another page like any.
	_, base := startHTTP(t, HTTPConfig{})
	if got := systemone(t, base, billing, map[string]string{"Origin": base}); got.code != http.StatusForbidden {
		t.Errorf("same origin without the page: %d", got.code)
	}
	if got := call(t, "GET", base+"/ui/", nil, nil); got.code != http.StatusNotFound {
		t.Errorf("/ui/ without the page: %d", got.code)
	}
}

func TestWebPageKeys(t *testing.T) {
	ws := startWeb(t, HTTPConfig{APIKeys: []string{"k1"}}, 0)
	// The page itself is no secret: it asks for the key.
	for _, p := range []string{"/ui/", "/ui/index-abcdefgh.js", "/ui"} {
		if got := call(t, "GET", ws.base+p, nil, nil); got.code == http.StatusUnauthorized {
			t.Errorf("%s needs a key", p)
		}
	}
	// Its API is behind the key, as the rest.
	if got := call(t, "GET", ws.base+"/ui/api/info", nil, nil); got.code != http.StatusUnauthorized {
		t.Errorf("/ui/api/info without a key: %d", got.code)
	}
	if got := call(t, "GET", ws.base+"/ui/api/info", nil, map[string]string{"Authorization": "Bearer k1"}); got.code != http.StatusOK {
		t.Errorf("/ui/api/info with the key: %d", got.code)
	}
	if got := call(t, "GET", ws.base+"/v1/status", nil, nil); got.code != http.StatusUnauthorized {
		t.Errorf("/v1/status without a key: %d", got.code)
	}
}

func TestWebNoModelChangesByDefault(t *testing.T) {
	ws := startWeb(t, HTTPConfig{}, 0)
	ws.mu.Lock()
	m := ws.m
	ws.mu.Unlock()
	if m.Load != nil || m.CancelLoad != nil {
		t.Error("the web page may load models without --http-allow-model-changes")
	}
}

func TestWebReload(t *testing.T) {
	ws := startWeb(t, HTTPConfig{AllowModelChanges: true}, 200*time.Millisecond)
	ws.mu.Lock()
	m := ws.m
	ws.mu.Unlock()
	if m.Model() != "d1-2B" {
		t.Fatalf("model %q", m.Model())
	}
	if err := m.Load("no-such-model", ""); err == nil {
		t.Error("loaded a model that does not exist")
	}
	if err := m.Load("d1-2B", "abacus"); err == nil {
		t.Error("loaded on a device that does not exist")
	}

	// A question asked as the load starts is answered, by one model or
	// the other, never failed.
	asked := make(chan error, 1)
	go func() {
		got := systemone(t, ws.base, billing, nil)
		if got.code != http.StatusOK {
			asked <- &Error{Message: got.raw}
			return
		}
		asked <- nil
	}()
	time.Sleep(20 * time.Millisecond)
	if err := m.Load("d1-3B", "cpu"); err != nil {
		t.Fatal(err)
	}
	if err := m.Load("d1-2B", ""); err == nil {
		t.Error("a second load started while the first ran")
	}
	if err := <-asked; err != nil {
		t.Errorf("a question during the load: %v", err)
	}
	st := ws.waitReady(t)
	if st.Options.Model != "d1-3B" || st.Options.Device != "cpu" || m.Model() != "d1-3B" {
		t.Errorf("after the load: %+v, model %q", st.Options, m.Model())
	}
	ws.mu.Lock()
	opened := append([]*fakemodel.Model(nil), ws.opened...)
	ws.mu.Unlock()
	if len(opened) != 2 || !opened[0].Stats().Closed || opened[1].Stats().Closed {
		t.Fatalf("opened %d models; the first closed: %v", len(opened), len(opened) > 0 && opened[0].Stats().Closed)
	}
	if got := systemone(t, ws.base, billing, nil); got.code != http.StatusOK || opened[1].Stats().Asks == 0 {
		t.Errorf("a question after the load: %d, asks %d", got.code, opened[1].Stats().Asks)
	}
}
