package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"math"
	"mime"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/flow"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/session"
)

// examples is GET /ui/api/examples: the built-in flows, with their files.
func (h *Handler) examples(w http.ResponseWriter, _ *http.Request) {
	efs := flow.ExamplesFS()
	var out []map[string]any
	for _, e := range flow.Examples() {
		var files []string
		_ = fs.WalkDir(efs, e.Name, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				files = append(files, strings.TrimPrefix(p, e.Name+"/"))
			}
			return nil
		})
		out = append(out, map[string]any{"name": e.Name, "summary": e.Summary, "flow": e.Flow, "tests": e.Tests, "files": files})
	}
	writeJSON(w, http.StatusOK, out)
}

// exampleFile is GET /ui/api/examples/NAME/FILE: a built-in flow's file.
func (h *Handler) exampleFile(w http.ResponseWriter, r *http.Request) {
	p := path.Clean(r.PathValue("file"))
	data, err := fs.ReadFile(flow.ExamplesFS(), p)
	if err != nil {
		fail(w, http.StatusNotFound, "no example file %q", p)
		return
	}
	ct := mime.TypeByExtension(path.Ext(p))
	if ct == "" || strings.HasSuffix(p, ".json") {
		ct = http.DetectContentType(data)
		if strings.HasSuffix(p, ".json") {
			ct = "application/json"
		}
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(data)
}

// nodeInfo is what the page needs to edit a node: its questions as
// conditions see them, and its ways out.
type nodeInfo struct {
	Label     string              `json:"label"`
	Questions []flow.QuestionType `json:"questions,omitempty"`
	Ports     []flow.Port         `json:"ports,omitempty"`
	Branches  []string            `json:"branches,omitempty"`
	Error     string              `json:"error,omitempty"`
}

// flowCheck is POST /ui/api/flows/check {"flow", "subflows"}: what would
// stop it running, the flows it runs that did not come with it, and each
// node as the inspector shows it.
func (h *Handler) flowCheck(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Flow     *flow.Flow            `json:"flow"`
		Subflows map[string]*flow.Flow `json:"subflows"`
	}
	if !h.readJSON(w, r, &req) {
		return
	}
	if req.Flow == nil {
		fail(w, http.StatusBadRequest, `the request has no "flow"`)
		return
	}
	f := req.Flow
	whole := f.With(req.Subflows)
	issues := whole.CheckFiles("", flow.NotGiven)
	if issues == nil {
		issues = []flow.Issue{}
	}
	runs := true
	for _, i := range issues {
		if !i.Warning {
			runs = false
		}
	}
	nodes := map[string]nodeInfo{}
	for _, n := range f.Nodes {
		ni := nodeInfo{Label: n.Label(), Ports: n.Ports()}
		if n.Kind == flow.KindAsk {
			ni.Questions = n.QuestionTypes()
			if _, _, err := n.ParsedQuestions(); err != nil {
				ni.Error = err.Error()
			}
		}
		for _, b := range n.Branches {
			ni.Branches = append(ni.Branches, b.Label())
		}
		nodes[n.ID] = ni
	}
	writeJSON(w, http.StatusOK, map[string]any{"issues": issues, "runs": runs, "missing": whole.Missing("", flow.NotGiven), "nodes": nodes, "endings": f.Endings()})
}

// flowLayout is POST /ui/api/flows/layout {"flow", "force"}: the flow with
// its nodes placed.
func (h *Handler) flowLayout(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Flow  *flow.Flow `json:"flow"`
		Force bool       `json:"force"`
	}
	if !h.readJSON(w, r, &req) {
		return
	}
	if req.Flow == nil {
		fail(w, http.StatusBadRequest, `the request has no "flow"`)
		return
	}
	req.Flow.Layout(req.Force)
	writeJSON(w, http.StatusOK, req.Flow)
}

// flowExport is POST /ui/api/flows/export {"flow", "format", "path"}: the
// drawing as SVG or Graphviz DOT, or the flow as text.
func (h *Handler) flowExport(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Flow   *flow.Flow `json:"flow"`
		Format string     `json:"format"`
		Path   []string   `json:"path"`
	}
	if !h.readJSON(w, r, &req) {
		return
	}
	if req.Flow == nil {
		fail(w, http.StatusBadRequest, `the request has no "flow"`)
		return
	}
	f := req.Flow.Clone()
	f.Layout(false)
	var out, ct string
	switch req.Format {
	case "svg":
		out, ct = f.SVG(req.Path), "image/svg+xml"
	case "dot":
		out, ct = f.DOT(), "text/vnd.graphviz; charset=utf-8"
	case "text":
		out, ct = f.Text(), "text/plain; charset=utf-8"
	default:
		fail(w, http.StatusBadRequest, "export as svg, dot or text, not %q", req.Format)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	// An SVG is shown as a picture, never as a page of this origin.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	_, _ = w.Write([]byte(out))
}

// flowFromQuestions is POST /ui/api/flows/from-questions: the Ask tab's
// questions and inputs as a flow of one Ask node, to add branches to.
func (h *Handler) flowFromQuestions(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name      string          `json:"name"`
		Questions json.RawMessage `json:"questions"`
		Inputs    []Input         `json:"inputs"`
	}
	if !h.readJSON(w, r, &req) {
		return
	}
	sc, err := session.ParseSchema(req.Questions)
	if err != nil {
		fail(w, http.StatusBadRequest, "%v", err)
		return
	}
	schema, err := session.SchemaJSON(sc.Object)
	if err != nil {
		fail(w, http.StatusBadRequest, "%v", err)
		return
	}
	name := req.Name
	if name == "" {
		names := make([]string, len(sc.Named))
		for i, q := range sc.Named {
			names[i] = q.Name
		}
		name = "my-flow"
		if len(names) > 0 {
			name = strings.Join(names[:min(len(names), 2)], "-")
		}
	}
	f := flow.FromQuestions(name, schema, recordInputs(req.Inputs, h))
	f.Summary = "Made from the Ask tab's questions: add branches to the Ask node, and an End node for each way it can go."
	writeJSON(w, http.StatusOK, f)
}

// flowRequest is a flow to run, as POST /ui/api/flows/run and
// /flows/test take it.
type flowRequest struct {
	Flow *flow.Flow `json:"flow"`
	// Subflows are flows sub-flow nodes run that are not in the flow, by
	// file name.
	Subflows map[string]*flow.Flow `json:"subflows,omitempty"`
	InputOptions
	Options engine.Options `json:"options,omitzero"`
	// Vars are the flow's params.
	Vars map[string]any `json:"vars,omitempty"`
}

// runner is a runner asking the daemon's model, with the request's
// options.
func (h *Handler) runner(req flowRequest) (flow.Runner, error) {
	io, err := req.options()
	if err != nil {
		return flow.Runner{}, err
	}
	text := io
	if !h.o.Converters {
		text.NoConverters = "the server's --http-allow-converters"
	}
	return flow.Runner{
		Ask:      session.FlowAsk(asker{h.o.Model.Ask}, req.Options, io),
		Model:    h.o.Model.Model(),
		Answers:  assets.AnswersOf(h.o.Model.Model()),
		Tokens:   assets.TokensOf(h.o.Model.Model()),
		Vars:     req.Vars,
		Input:    text,
		MaxItems: h.o.MaxItems,
		Load:     flow.NotGiven,
	}, nil
}

// flowInputs are the page's inputs as a run's, and what to record them as.
func (h *Handler) flowInputs(ins []Input) ([]flow.Input, []flow.Input, error) {
	run := make([]flow.Input, 0, len(ins))
	for i, in := range ins {
		src, err := h.source(in, i)
		if err != nil {
			return nil, nil, err
		}
		fi := flow.Input{Name: src.Name, Path: src.Path, Kind: in.Kind, Item: in.Item}
		if fi.Kind == "auto" {
			fi.Kind = ""
		}
		if src.Path == "" {
			fi.Text = in.Text
			if in.Name == "" {
				fi.Name = ""
			}
		}
		run = append(run, fi)
	}
	return run, recordInputs(ins, h), nil
}

// scrub is a run with its inputs as the page named them, not the folder
// they were uploaded to.
func scrub(run *flow.Run, rec []flow.Input) {
	if run == nil {
		return
	}
	run.Inputs = rec
	for i := range run.Steps {
		scrub(run.Steps[i].Sub, rec)
		for _, r := range run.Steps[i].Runs {
			scrubItem(r)
		}
	}
}

// scrubItem is scrub for a run an each node made, whose inputs are some of
// the run's, by name.
func scrubItem(run *flow.Run) {
	if run == nil {
		return
	}
	for i := range run.Inputs {
		run.Inputs[i].Path = ""
	}
	for i := range run.Steps {
		scrubItem(run.Steps[i].Sub)
		for _, r := range run.Steps[i].Runs {
			scrubItem(r)
		}
	}
}

// errPending stops a run at a question the person answers.
type errPending struct{ req flow.Request }

func (errPending) Error() string { return "waiting for your answers" }

// StopsRun has an each node stop too, rather than go on to its next item.
func (errPending) StopsRun() {}

// pending is a question the person answers, in place of the model.
type pending struct {
	// Node is where it is asked: "sub/scan" in the flow that sub runs.
	Node      string          `json:"node"`
	Title     string          `json:"title,omitempty"`
	Questions json.RawMessage `json:"questions"`
	// About is what the inputs say, for the person answering: texts whole
	// (to a point), other files by name.
	About  string   `json:"about,omitempty"`
	Inputs []string `json:"inputs"`
}

// runRequest is POST /ui/api/flows/run.
type runRequest struct {
	flowRequest
	Inputs []Input `json:"inputs"`
	// Script are steps replayed before asking: a replay, a fork, or the
	// answers given so far when Human.
	Script []flow.Step `json:"script,omitempty"`
	// Human has the person answer each question instead of the model: the
	// run stops at the first ask the script does not answer, with
	// {"pending"}, and is run again with that step's answers added.
	Human bool `json:"human,omitempty"`
	// Parent and ForkStep say what this run was forked from.
	Parent   string `json:"parent,omitempty"`
	ForkStep int    `json:"fork_step,omitempty"`
	// Batch is shared by the runs over each of several files.
	Batch string `json:"batch,omitempty"`
}

// flowRun is POST /ui/api/flows/run, answered as newline-delimited JSON: a
// {"step"} a node as the run takes it, then {"run"}, with {"pending"} too
// when it stopped for the person's answers.
func (h *Handler) flowRun(w http.ResponseWriter, r *http.Request) {
	var req runRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	if req.Flow == nil {
		fail(w, http.StatusBadRequest, `the request has no "flow"`)
		return
	}
	req.Flow = req.Flow.With(req.Subflows)
	if err := req.Flow.Err(); err != nil {
		fail(w, http.StatusBadRequest, "the flow does not run yet: %v", err)
		return
	}
	if len(req.Inputs) == 0 {
		fail(w, http.StatusBadRequest, "add the inputs to run the flow over: files, or text")
		return
	}
	ins, rec, err := h.flowInputs(req.Inputs)
	if err != nil {
		failInputs(w, err)
		return
	}
	runner, err := h.runner(req.flowRequest)
	if err != nil {
		fail(w, http.StatusBadRequest, "%v", err)
		return
	}
	var wait *errPending
	if req.Human {
		runner.Model, runner.Answers = "you", nil
		runner.Ask = func(_ context.Context, q flow.Request) (*engine.Result, error) {
			wait = &errPending{q}
			return nil, wait
		}
	}
	runner.Script = req.Script
	s := newStream(w)
	runner.OnStep = func(st flow.Step) { s.send(map[string]any{"step": st}) }
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	ctx, stop := s.meter(ctx)
	defer stop()
	run := runner.Run(ctx, req.Flow, "", ins)
	stop()
	scrub(run, rec)
	if req.Parent != "" {
		run.Parent, run.ForkStep = req.Parent, req.ForkStep
	}
	run.Batch = req.Batch
	out := map[string]any{"run": run}
	if wait != nil {
		run.Error = ""
		p := pending{Node: wait.req.At, Questions: json.RawMessage(wait.req.Schema)}
		if n := req.Flow.Node(wait.req.At); n != nil {
			p.Title = n.Title
		}
		for _, src := range wait.req.Sources {
			p.Inputs = append(p.Inputs, src.Name)
		}
		p.About = sourcesText(wait.req.Sources)
		out["pending"] = p
	}
	if r.Context().Err() != nil {
		return
	}
	s.send(out)
}

// sourcesText is what the inputs say, for the person answering: texts
// whole (to a point), other files by name, as the window's dialog shows.
func sourcesText(sources []input.Source) string {
	var parts []string
	for _, s := range sources {
		data := s.Data
		if s.Path != "" {
			if input.IsDocument(s.Path) {
				parts = append(parts, s.Name+": a document")
				continue
			}
			b, err := readSmall(s.Path)
			if err != nil {
				parts = append(parts, s.Name+": a file")
				continue
			}
			if k, err := input.Sniff(b); err != nil || (k != input.Text && k != input.JSON) {
				parts = append(parts, s.Name+": "+kindWords(k))
				continue
			}
			data = b
		}
		if len(data) > 0 && !bytes.ContainsRune(data, 0) {
			t := []rune(string(data))
			if len(t) > 8000 {
				t = append(t[:7999], '…')
			}
			parts = append(parts, "── "+s.Name+" ──\n"+string(t))
		}
	}
	return strings.Join(parts, "\n\n")
}

// kindWords is what a file is, for a person.
func kindWords(k input.Kind) string {
	switch k {
	case input.Image:
		return "a picture"
	case input.Video:
		return "a video"
	case input.Audio:
		return "a sound"
	}
	return "a file"
}

// flowFork is POST /ui/api/flows/fork {"run", "step", "answers"}: the
// script that replays run's steps before step and asks from there on, or
// goes on from answers given for it.
func (h *Handler) flowFork(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Run     *flow.Run       `json:"run"`
		Step    int             `json:"step"`
		Answers json.RawMessage `json:"answers,omitempty"`
	}
	if !h.readJSON(w, r, &req) {
		return
	}
	if req.Run == nil {
		fail(w, http.StatusBadRequest, `the request has no "run"`)
		return
	}
	var answers json.RawMessage
	if len(bytes.TrimSpace(req.Answers)) > 0 && !bytes.Equal(bytes.TrimSpace(req.Answers), []byte("null")) {
		answers = req.Answers
	}
	script, err := flow.Fork(req.Run, req.Step, answers)
	if err != nil {
		fail(w, http.StatusBadRequest, "%v", err)
		return
	}
	if script == nil {
		script = []flow.Step{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"script": script})
}

// testCase is a test as the page sends it: inputs given whole.
type testCase struct {
	Name   string  `json:"name"`
	Inputs []Input `json:"inputs"`
	Expect string  `json:"expect"`

	ExpectError string         `json:"expect_error"`
	Assert      []string       `json:"assert"`
	Vars        map[string]any `json:"vars"`
	Answers     map[string]any `json:"answers"`
	Tags        []string       `json:"tags"`
}

// flowTest is POST /ui/api/flows/test, answered as newline-delimited JSON:
// a {"result", "run"} a case as it finishes, then {"report", "changes"}
// against the last report the page sent.
func (h *Handler) flowTest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		flowRequest
		Cases []testCase   `json:"cases"`
		Prev  *flow.Report `json:"prev,omitempty"`
		Jobs  int          `json:"jobs,omitempty"`
	}
	if !h.readJSON(w, r, &req) {
		return
	}
	if req.Flow == nil {
		fail(w, http.StatusBadRequest, `the request has no "flow"`)
		return
	}
	req.Flow = req.Flow.With(req.Subflows)
	if err := req.Flow.Err(); err != nil {
		fail(w, http.StatusBadRequest, "the flow does not run yet: %v", err)
		return
	}
	if len(req.Cases) == 0 {
		fail(w, http.StatusBadRequest, "the test set is empty: Save as test from a run first")
		return
	}
	if len(req.Cases) > h.o.MaxItems {
		fail(w, http.StatusRequestEntityTooLarge, "%d cases: this server takes at most %d in one test set", len(req.Cases), h.o.MaxItems)
		return
	}
	suite := &flow.Suite{Flow: req.Flow.Name}
	recs := map[string][]flow.Input{}
	for _, c := range req.Cases {
		ins, rec, err := h.flowInputs(c.Inputs)
		if err != nil {
			failInputs(w, err)
			return
		}
		suite.Cases = append(suite.Cases, flow.Case{Name: c.Name, Inputs: ins, Expect: c.Expect,
			ExpectError: c.ExpectError, Assert: c.Assert, Vars: c.Vars, Answers: c.Answers, Tags: c.Tags})
		recs[c.Name] = rec
	}
	runner, err := h.runner(req.flowRequest)
	if err != nil {
		fail(w, http.StatusBadRequest, "%v", err)
		return
	}
	s := newStream(w)
	ctx, stop := s.meter(r.Context())
	defer stop()
	rep := flow.RunSuite(ctx, suite, "", req.Flow, "", runner, max(1, min(req.Jobs, 4)), func(res flow.Result, run *flow.Run) {
		if run != nil {
			scrub(run, recs[res.Case])
		}
		s.send(map[string]any{"result": res, "run": run})
	})
	stop()
	if r.Context().Err() != nil {
		return
	}
	rep.Suite, rep.Flow = req.Flow.Name+".tests.json", req.Flow.Name+".flow.json"
	changes := flow.Changes(req.Prev, rep)
	if changes == nil {
		changes = []flow.Change{}
	}
	s.send(map[string]any{"report": rep, "changes": changes})
}

// compareRuns is POST /ui/api/runs/compare {"a", "b"}: b against a, line
// by line, as the window's Compare shows them.
func (h *Handler) compareRuns(w http.ResponseWriter, r *http.Request) {
	var req struct {
		A *flow.Run `json:"a"`
		B *flow.Run `json:"b"`
	}
	if !h.readJSON(w, r, &req) {
		return
	}
	if req.A == nil || req.B == nil {
		fail(w, http.StatusBadRequest, "compare two runs: a and b")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": session.DiffLines(session.RunLines(req.A), session.RunLines(req.B))})
}

// flowEdit is POST /ui/api/flows/edit: a change to a flow that the window
// makes the same way - a new flow, a node added (wired from the one
// selected), renamed or removed - answered with the flow changed.
func (h *Handler) flowEdit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Op   string     `json:"op"`
		Flow *flow.Flow `json:"flow"`
		// Name is a new flow's.
		Name string `json:"name"`
		// ID is the node renamed, removed, or (for add) the one selected.
		ID string `json:"id"`
		To string `json:"to"`
		// Kind and X, Y are an added node's.
		Kind string  `json:"kind"`
		X    float64 `json:"x"`
		Y    float64 `json:"y"`
	}
	if !h.readJSON(w, r, &req) {
		return
	}
	if req.Op == "new" {
		name := req.Name
		if name == "" {
			name = "my-flow"
		}
		writeJSON(w, http.StatusOK, map[string]any{"flow": flow.New(name)})
		return
	}
	f := req.Flow
	if f == nil {
		fail(w, http.StatusBadRequest, `the request has no "flow"`)
		return
	}
	out := map[string]any{"flow": f}
	switch req.Op {
	case "rename":
		to := strings.TrimSpace(req.To)
		if to == "" || strings.ContainsAny(to, ". ") {
			fail(w, http.StatusBadRequest, "a node's id is a word without dots or spaces, not %q", req.To)
			return
		}
		if err := f.Rename(req.ID, to); err != nil {
			fail(w, http.StatusBadRequest, "%v", err)
			return
		}
	case "remove":
		f.Remove(req.ID)
	case "add":
		if !slices.Contains(flow.Kinds, req.Kind) {
			fail(w, http.StatusBadRequest, "no kind of node %q", req.Kind)
			return
		}
		id := f.NewID(req.Kind)
		n := flow.Node{ID: id, Kind: req.Kind, X: math.Round(req.X/10) * 10, Y: math.Round(req.Y/10) * 10}
		switch req.Kind {
		case flow.KindAsk:
			n.Title = "Ask"
			n.Questions = json.RawMessage(`{"q1": {"type": "noul", "instructions": ""}}`)
		case flow.KindRule:
			n.Title = "Rule"
		case flow.KindSet:
			n.Set = map[string]any{"flag": true}
		case flow.KindJQ:
			n.JQ, n.Into = ".vars", "result"
		case flow.KindEach:
			n.Title = "Each"
			n.Over, n.Collect = "inputs", "results"
		case flow.KindEnd:
			n.Ending = id
		}
		if s := f.Node(req.ID); s != nil {
			n.X, n.Y = s.X+flow.NodeWidth+70, s.Y
			for overlaps(f, n) {
				n.Y += flow.NodeHeight + 30
			}
			for _, p := range s.Ports() {
				if p.To == "" {
					s.SetTarget(p.Index, id)
					break
				}
			}
		}
		f.Nodes = append(f.Nodes, n)
		out["id"] = id
	default:
		fail(w, http.StatusBadRequest, "no such change %q: new, add, rename or remove", req.Op)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// nodeHeight is a node's box, tall enough for its ports, as the page and
// the window draw it.
func nodeHeight(n flow.Node) float64 {
	return max(flow.NodeHeight, portTop+float64(len(n.Ports()))*portRow+4)
}

const (
	portTop = 46.0
	portRow = 18.0
)

func overlaps(f *flow.Flow, n flow.Node) bool {
	for _, m := range f.Nodes {
		if n.X < m.X+flow.NodeWidth && m.X < n.X+flow.NodeWidth && n.Y < m.Y+nodeHeight(m) && m.Y < n.Y+flow.NodeHeight {
			return true
		}
	}
	return false
}
