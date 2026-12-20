package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xen0bit/dcide/internal/harness/domains"
	_ "github.com/xen0bit/dcide/internal/harness/domains/all"
)

func TestRunsOverHTTP(t *testing.T) {
	dir := t.TempDir()
	s0, _ := domains.Get("flow")
	if _, err := s0.CopyExamples(dir); err != nil {
		t.Fatal(err)
	}
	svc := &Service{Root: dir, Version: "test"}
	srv := httptest.NewServer(svc.Handler())
	defer srv.Close()
	body := `{"set": "sets/flow-triage.json", "flags": {"flow": "triage"}, "model": "fake/yes", "out": "run"}`
	resp, err := http.Post(srv.URL+"/v1/runs", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var started Run
	_ = json.NewDecoder(resp.Body).Decode(&started)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted || started.ID == "" || started.Out != filepath.Join(dir, "run") {
		t.Fatalf("%d %+v", resp.StatusCode, started)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	done, err := svc.Wait(ctx, started.ID)
	if err != nil || done.State != "done" || done.Report == nil || done.Report.Matched != 1 || done.Done != 2 {
		t.Fatalf("%+v %v", done, err)
	}
	resp, err = http.Get(srv.URL + "/v1/runs/" + started.ID)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("%v %v", resp, err)
	}
	_ = resp.Body.Close()
	for _, bad := range []string{`{"cases": ["../elsewhere"], "model": "fake/yes"}`, `{"set": "sets/flow-triage.json", "flags": {"flow": "triage"}, "model": "human"}`, `{"nope": 1}`} {
		resp, err := http.Post(srv.URL+"/v1/runs", "application/json", strings.NewReader(bad))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, resp.StatusCode)
		}
	}
}
