package webui

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/activity"
)

func TestActivityIsOffUnlessAsked(t *testing.T) {
	srv, _ := newTest(t, nil)
	for _, p := range []string{"activity", "activity/c/0"} {
		if r, b := get(t, srv, "/ui/api/"+p); r.StatusCode != http.StatusForbidden || !strings.Contains(string(b), "--http-activity") {
			t.Errorf("%s: %d %s", p, r.StatusCode, b)
		}
	}
	if _, b := get(t, srv, "/ui/api/info"); !strings.Contains(string(b), `"activity":false`) {
		t.Error("the page is not told")
	}
}

func TestActivity(t *testing.T) {
	f := newFake(t)
	m := f.web()
	m.Activity = activity.NewFeed()
	h := New(Options{Version: "test", Model: m, MaxBody: 8 << 20})
	srv := httptest.NewServer(h)
	defer func() { m.Activity.Close(); srv.Close(); _ = h.Close() }()

	page := filepath.Join(t.TempDir(), "page.html")
	if err := os.WriteFile(page, []byte("<html><script>1</script>"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.Activity.Publish(activity.Update{Call: "c", Start: &activity.Call{ID: "c", Tool: "ask", Session: activity.Session{ID: "s"}, Inputs: []activity.Input{
		{Name: "page.html", Path: page}, {Name: "t", Text: "hi"}, {Name: "gone", Path: page + ".gone"}, {Name: "dir", Path: filepath.Dir(page)},
	}}})

	resp, err := http.Get(srv.URL + "/ui/api/activity")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	r := bufio.NewReader(resp.Body)
	next := func() (string, activity.Line) {
		s, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		var l activity.Line
		if err := json.Unmarshal([]byte(s), &l); err != nil {
			t.Fatal(err)
		}
		return s, l
	}
	raw, l := next()
	if l.Snapshot == nil || len(l.Snapshot.Calls) != 1 || strings.Contains(raw, filepath.Dir(page)) {
		t.Errorf("the page was sent %s", raw)
	}

	res, b := get(t, srv, "/ui/api/activity/c/0")
	if res.StatusCode != 200 || !strings.HasPrefix(string(b), "<html>") || res.Header.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(res.Header.Get("X-Dcide-Type"), "text/html") {
		t.Errorf("%d %v %s", res.StatusCode, res.Header, b)
	}
	if _, b := get(t, srv, "/ui/api/activity/c/1"); string(b) != "hi" {
		t.Errorf("%s", b)
	}
	for _, p := range []string{"activity/c/2", "activity/c/3", "activity/c/4", "activity/x/0", "activity/c/-1"} {
		if r, _ := get(t, srv, "/ui/api/"+p); r.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d", p, r.StatusCode)
		}
	}

	// Another site may not watch, whoever may ask the model.
	req, _ := http.NewRequest("GET", srv.URL+"/ui/api/activity", nil)
	req.Header.Set("Origin", "https://elsewhere.example")
	if r, err := http.DefaultClient.Do(req); err != nil || r.StatusCode != http.StatusForbidden {
		t.Errorf("another site: %v %v", r, err)
	} else {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
	}

	m.Activity.Publish(activity.Update{Call: "c", End: &activity.End{State: activity.Done}})
	if _, l = next(); l.Update == nil || l.Update.End == nil {
		t.Errorf("%+v", l)
	}
	if r, b := post(t, srv, "activity/clear", struct{}{}); r.StatusCode != http.StatusNoContent {
		t.Errorf("clear: %d %s", r.StatusCode, b)
	}
	if _, l = next(); l.Snapshot == nil && (l.Update == nil || !l.Update.Gone) {
		t.Errorf("after clearing: %+v", l)
	}
}
