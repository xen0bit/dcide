// Package service serves the harness over HTTP, beside the daemon's System
// One API: POST /v1/runs starts a run of a domain over case folders on this
// machine, GET /v1/runs lists the runs it started, and GET /v1/runs/{id}
// is one run's progress and, once it is over, its report.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/xen0bit/dcide/internal/harness/deciders"
	"github.com/xen0bit/dcide/internal/harness/domains"
	"github.com/xen0bit/dcide/internal/harness/eval"
	"github.com/xen0bit/dcide/internal/harness/runs"
)

// Request is POST /v1/runs's body.
type Request struct {
	Domain string            `json:"domain"`
	Flags  map[string]string `json:"flags,omitempty"`
	// Cases are case folders, or folders of them; Set is an eval set file.
	Cases []string `json:"cases,omitempty"`
	Set   string   `json:"set,omitempty"`
	// Model is a model spec, as dcide run --model takes it; local when "".
	Model  string  `json:"model,omitempty"`
	Out    string  `json:"out,omitempty"`
	Jobs   int     `json:"jobs,omitempty"`
	Rerun  bool    `json:"rerun,omitempty"`
	Budget float64 `json:"budget,omitempty"`
}

// Run is one run the service started.
type Run struct {
	ID       string       `json:"id"`
	Request  Request      `json:"request"`
	Out      string       `json:"out"`
	State    string       `json:"state"` // running, done, failed, stopped
	Error    string       `json:"error,omitempty"`
	Started  time.Time    `json:"started"`
	Finished *time.Time   `json:"finished,omitempty"`
	Cases    int          `json:"cases"`
	Done     int          `json:"done"`
	Report   *eval.Report `json:"report,omitempty"`

	cancel context.CancelFunc
}

// Service runs the harness for HTTP callers.
type Service struct {
	// Env opens the models runs name.
	Env deciders.Env
	// Root is where runs without an out folder go, and the folder every
	// path of a request must lie under; the working folder when "".
	Root string
	// Version is dcide's, for run records.
	Version string

	mu   sync.Mutex
	runs map[string]*Run
	next int
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, format string, args ...any) {
	writeJSON(w, code, map[string]any{"error": map[string]any{"code": code, "message": fmt.Sprintf(format, args...)}})
}

func (s *Service) root() string {
	if s.Root != "" {
		return s.Root
	}
	wd, _ := os.Getwd()
	return wd
}

// inside resolves p under the root, refusing paths outside it.
func (s *Service) inside(p string) (string, error) {
	root, err := filepath.Abs(s.root())
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	p = filepath.Clean(p)
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == ".." || (len(rel) > 2 && rel[:3] == ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside %s, the folder runs may use", p, root)
	}
	return p, nil
}

// Handler serves /v1/runs.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/runs", s.start)
	mux.HandleFunc("GET /v1/runs", s.list)
	mux.HandleFunc("GET /v1/runs/{id}", s.get)
	mux.HandleFunc("DELETE /v1/runs/{id}", s.stop)
	return mux
}

func (s *Service) start(w http.ResponseWriter, r *http.Request) {
	var req Request
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "the body: %v", err)
		return
	}
	run, err := s.Start(req)
	if err != nil {
		fail(w, http.StatusBadRequest, "%v", err)
		return
	}
	writeJSON(w, http.StatusAccepted, s.view(run))
}

// Start checks a request and starts its run in the background.
func (s *Service) Start(req Request) (*Run, error) {
	var folders []string
	var set *runs.Set
	if req.Set != "" {
		p, err := s.inside(req.Set)
		if err != nil {
			return nil, err
		}
		if set, err = runs.LoadSet(p); err != nil {
			return nil, err
		}
		folders = append(folders, set.Folders...)
	}
	for _, c := range req.Cases {
		p, err := s.inside(c)
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(filepath.Join(p, "case.json")); err == nil {
			folders = append(folders, p)
		} else if found := runs.CaseFolders(p); len(found) > 0 {
			folders = append(folders, found...)
		} else {
			return nil, fmt.Errorf("%s holds no case folders", c)
		}
	}
	if len(folders) == 0 {
		return nil, errors.New("a run names cases or a set")
	}
	if req.Domain == "" {
		req.Domain = domains.DomainOfCase(folders[0])
	}
	runner, err := domains.Runner(req.Domain, req.Flags)
	if err != nil {
		return nil, err
	}
	spec, err := deciders.ParseSpec(req.Model)
	if err != nil {
		return nil, err
	}
	if spec.Kind == deciders.KindHuman {
		return nil, errors.New("a run over HTTP has no person to answer: name a model")
	}
	out := req.Out
	if out == "" {
		out = filepath.Join("runs", req.Domain+"-"+time.Now().Format("20060102-150405.000"))
	}
	if out, err = s.inside(out); err != nil {
		return nil, err
	}
	d, closeFn, err := deciders.Open(spec, s.Env)
	if err != nil {
		return nil, err
	}
	if req.Budget > 0 {
		d = &deciders.Budget{Decider: d, USD: req.Budget}
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	if s.runs == nil {
		s.runs = map[string]*Run{}
	}
	s.next++
	run := &Run{ID: strconv.Itoa(s.next), Request: req, Out: out, State: "running", Started: time.Now(), Cases: len(folders), cancel: cancel}
	s.runs[run.ID] = run
	s.mu.Unlock()
	var setRef *runs.SetRef
	if set != nil {
		setRef = &runs.SetRef{Name: set.Name, File: set.File}
	}
	go func() {
		defer closeFn()
		jobs := req.Jobs
		if jobs <= 0 {
			jobs = 2
		}
		err := runs.RunCases(ctx, runner, folders, d, runs.Options{
			Out: out, Concurrency: jobs, Set: setRef, Flags: req.Flags, Rerun: req.Rerun,
			Source: runs.Source{Version: "dcide " + s.Version},
			Progress: func(e runs.Event) {
				if e.Kind != runs.EventStarted {
					s.mu.Lock()
					run.Done++
					s.mu.Unlock()
				}
			},
		})
		rep, rerr := eval.Evaluate(out, set)
		now := time.Now()
		s.mu.Lock()
		defer s.mu.Unlock()
		run.Finished = &now
		switch {
		case ctx.Err() != nil:
			run.State = "stopped"
		case err != nil:
			run.State, run.Error = "failed", err.Error()
		default:
			run.State = "done"
		}
		if rerr == nil {
			run.Report = &rep
		}
	}()
	return run, nil
}

func (s *Service) view(r *Run) Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := *r
	v.cancel = nil
	return v
}

func (s *Service) list(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	all := make([]*Run, 0, len(s.runs))
	for _, r := range s.runs {
		all = append(all, r)
	}
	s.mu.Unlock()
	sort.Slice(all, func(i, j int) bool { return all[i].Started.Before(all[j].Started) })
	out := make([]Run, len(all))
	for i, r := range all {
		out[i] = s.view(r)
		out[i].Report = nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": out})
}

func (s *Service) find(w http.ResponseWriter, r *http.Request) *Run {
	s.mu.Lock()
	run := s.runs[r.PathValue("id")]
	s.mu.Unlock()
	if run == nil {
		fail(w, http.StatusNotFound, "no run %s", r.PathValue("id"))
	}
	return run
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) {
	if run := s.find(w, r); run != nil {
		writeJSON(w, http.StatusOK, s.view(run))
	}
}

func (s *Service) stop(w http.ResponseWriter, r *http.Request) {
	if run := s.find(w, r); run != nil {
		run.cancel()
		writeJSON(w, http.StatusAccepted, s.view(run))
	}
}

// Wait waits for a run to end, for tests and callers in this process.
func (s *Service) Wait(ctx context.Context, id string) (Run, error) {
	for {
		s.mu.Lock()
		r := s.runs[id]
		s.mu.Unlock()
		if r == nil {
			return Run{}, fmt.Errorf("no run %s", id)
		}
		if v := s.view(r); v.State != "running" {
			return v, nil
		}
		select {
		case <-ctx.Done():
			return Run{}, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}
