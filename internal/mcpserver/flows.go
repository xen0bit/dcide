package mcpserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xen0bit/dcide/internal/activity"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/files"
	"github.com/xen0bit/dcide/internal/flow"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/session"
)

type flowInputArg struct {
	Name   string `json:"name,omitempty" jsonschema:"how ask nodes' inputs lists name it"`
	Path   string `json:"path,omitempty" jsonschema:"a file, by path"`
	Text   string `json:"text,omitempty" jsonschema:"text given inline"`
	Base64 string `json:"base64,omitempty" jsonschema:"bytes given whole, base64-encoded (a picture, a sound)"`
	Kind   string `json:"kind,omitempty" jsonschema:"auto (default), text, json, image, video or audio"`
}

type flowRunArgs struct {
	Flow     string         `json:"flow,omitempty" jsonschema:"the flow file (NAME.flow.json), by path"`
	FlowJSON any            `json:"flow_json,omitempty" jsonschema:"the flow itself, as a flow file holds it, instead of a path"`
	Subflows any            `json:"subflows,omitempty" jsonschema:"with flow_json: the flows its sub-flow nodes run, by the file name they give, unless they are in it under subflows"`
	Files    []string       `json:"files,omitempty" jsonschema:"inputs: files by path or glob, or a folder: of one, the flow's files patterns say what is read, else every text file, but what git ignores, dot folders, node_modules and vendor"`
	Include  []string       `json:"include,omitempty" jsonschema:"of a folder, only the files these patterns take, in place of the flow's own: *.c, src/**/*.py"`
	Exclude  []string       `json:"exclude,omitempty" jsonschema:"of a folder, not the files these patterns take, in place of the flow's own: test, *.min.js"`
	Text     string         `json:"text,omitempty" jsonschema:"an input: text given inline"`
	Inputs   []flowInputArg `json:"inputs,omitempty" jsonschema:"inputs, named: for flows whose ask nodes read only some of them"`
	Vars     map[string]any `json:"vars,omitempty" jsonschema:"the flow's params, by name"`
	OutDir   string         `json:"out_dir,omitempty" jsonschema:"write the files the flow makes (its outputs) into this folder, and return their paths rather than their text"`
	Resume   string         `json:"resume,omitempty" jsonschema:"the id of a run that failed or was stopped (or any run in the history): run it again over the same inputs, using the answers it got, and ask from there on; flow is only needed to run it through another version"`
	Full     bool           `json:"full,omitempty" jsonschema:"return the whole run record, with every answer object, rather than the brief one"`
	History  *bool          `json:"history,omitempty" jsonschema:"keep the run in dcide's history, where dcide flow history and the window show it (default true)"`
	knobArgs
}

type flowCheckArgs struct {
	Paths    []string `json:"paths,omitempty" jsonschema:"flow files, by path or glob"`
	FlowJSON any      `json:"flow_json,omitempty" jsonschema:"a flow itself, instead of paths"`
	Subflows any      `json:"subflows,omitempty" jsonschema:"with flow_json: the flows its nodes run, by the file name they give, unless they are in it under subflows"`
}

type flowShowArgs struct {
	Flow     string `json:"flow,omitempty" jsonschema:"the flow file, by path"`
	FlowJSON any    `json:"flow_json,omitempty" jsonschema:"the flow itself, instead of a path"`
}

type flowTestArgs struct {
	Paths   []string `json:"paths" jsonschema:"test sets (NAME.tests.json), by path or glob, e.g. flows/**/*.tests.json"`
	Tags    []string `json:"tags,omitempty" jsonschema:"only the cases with one of these tags"`
	Name    string   `json:"name,omitempty" jsonschema:"only the cases with this in their names"`
	Jobs    int      `json:"jobs,omitempty" jsonschema:"cases at once (default 2, at most 8)"`
	History *bool    `json:"history,omitempty" jsonschema:"keep the runs and the report, so the next test can say what changed (default true)"`
	knobArgs
}

type flowBundleArgs struct {
	Flow      string `json:"flow" jsonschema:"the flow file (NAME.flow.json), by path"`
	Out       string `json:"out" jsonschema:"the file to write, e.g. shared/NAME.flow.json"`
	Tests     string `json:"tests,omitempty" jsonschema:"a test set (NAME.tests.json) to put in it too"`
	Overwrite bool   `json:"overwrite,omitempty" jsonschema:"replace out if it is there"`
}

type guideArgs struct {
	Section string `json:"section,omitempty" jsonschema:"flows, questions, conditions, expressions, collections, tests, outputs, schema or all"`
}

func mustGuide(section string) string {
	g, _ := flow.Guide(section)
	return g
}

type flowExamplesArgs struct {
	Name   string `json:"name,omitempty" jsonschema:"an example's name: return its flow and test set rather than the list"`
	CopyTo string `json:"copy_to,omitempty" jsonschema:"copy every example (flows, inputs, test sets) into this folder, to run and change; files already there are kept"`
}

func (t *tools) registerFlows(s *mcp.Server) {
	where := "by path or "
	if !t.opts.Local {
		where = ""
	}
	addTool(s, t, &mcp.Tool{
		Name:        "flow_run",
		Description: "Run a flow - typed questions drawn as a graph, whose answers pick the next question and finally an ending - over inputs, and return the ending and the path taken: each node, its answers (brief) and the branch it took; what its each nodes ran over; and the files it makes. Give the flow " + where + "as flow_json (the guide tool describes the format), and inputs as files, text or inputs. A flow given by path with no inputs runs on its own sample inputs.",
		Annotations: writes("Run a flow"),
	}, func(ctx context.Context, req *mcp.CallToolRequest, a flowRunArgs) ([]mcp.Content, error) {
		return t.flowRun(ctx, req, a)
	})

	addTool(s, t, &mcp.Tool{
		Name:        "flow_check",
		Description: "Check flows without running them: what would stop each running (a missing node, a branch testing a question its node does not ask, an ending nobody reaches), as errors and warnings; or ok, with its endings. Give flows " + where + "as flow_json. Check a flow after writing or changing it.",
		Annotations: readOnly("Check flows"),
	}, func(ctx context.Context, req *mcp.CallToolRequest, a flowCheckArgs) ([]mcp.Content, error) {
		return t.flowCheck(ctx, req, a)
	})

	addTool(s, t, &mcp.Tool{
		Name:        "flow_show",
		Description: "A flow as an outline: its nodes, each ask node's questions, and their branches. Cheaper to read than the flow's JSON.",
		Annotations: readOnly("Show a flow"),
	}, func(ctx context.Context, req *mcp.CallToolRequest, a flowShowArgs) ([]mcp.Content, error) {
		fl, _, err := t.loadFlow(req, a.Flow, "flow_json")
		if err != nil {
			return nil, err
		}
		return text(fl.Text()), nil
	})

	addTool(s, t, &mcp.Tool{
		Name:        "flow_examples",
		Description: "dcide's built-in example flows (support-triage, grade-memo, check-receipt, review-code, review-repo, review-repo-bundle): the list, one example's flows and test set (name), or every example copied into a folder to run and change (copy_to). A good start for writing a flow of your own.",
		Annotations: writes("Flow examples"),
	}, func(ctx context.Context, req *mcp.CallToolRequest, a flowExamplesArgs) ([]mcp.Content, error) {
		return t.flowExamples(a)
	})

	addTool(s, t, &mcp.Tool{
		Name:        "guide",
		Description: "How to write dcide flows and test sets. Without a section: the list of them. Sections: flows (node kinds), questions, conditions, expressions (functions, templates), collections (running a flow over many files, windows of them, or findings), tests (assertions, fixed answers), outputs (reports), schema (JSON Schemas of both files), or all. Read what you need before writing a flow file.",
		Annotations: readOnly("Guide"),
	}, func(_ context.Context, _ *mcp.CallToolRequest, a guideArgs) ([]mcp.Content, error) {
		switch a.Section {
		case "":
			return text("Sections of the guide to flows: " + strings.Join(flow.GuideSections, ", ") + "; all, for every one but schema.\n\n" + mustGuide("flows")), nil
		case "all":
			a.Section = ""
		}
		g, err := flow.Guide(a.Section)
		if err != nil {
			return nil, err
		}
		return text(g), nil
	})

	if !t.opts.Local {
		return
	}
	addTool(s, t, &mcp.Tool{
		Name:        "flow_bundle",
		Description: "Make one file of a flow (by path) that needs no other: the flows its nodes run, its sample inputs, and with tests its test set, are put in it. Share or open that file anywhere: flow_run, flow_check, flow_test, the window and the web page take it as it is. Writes to out, a new file unless overwrite is set.",
		Annotations: writes("Bundle a flow"),
	}, func(_ context.Context, _ *mcp.CallToolRequest, a flowBundleArgs) ([]mcp.Content, error) {
		return t.flowBundle(a)
	})

	addTool(s, t, &mcp.Tool{
		Name:        "flow_test",
		Description: "Run test sets (NAME.tests.json: inputs, each with the ending its run should reach, and expressions that should be true of it) through their flows, and say which cases pass, which fail (with the path taken and what did not hold), and what changed since the last test. Give test sets by path or glob, e.g. **/*.tests.json. Run it after changing a flow.",
		Annotations: writes("Test flows"),
	}, func(ctx context.Context, req *mcp.CallToolRequest, a flowTestArgs) ([]mcp.Content, error) {
		return t.flowTest(ctx, req, a)
	})
}

// rawArg is one argument as it was sent, keys in their order.
func rawArg(req *mcp.CallToolRequest, field string) json.RawMessage {
	if req == nil || req.Params == nil {
		return nil
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(req.Params.Arguments, &m) != nil {
		return nil
	}
	raw := m[field]
	if string(raw) == "null" {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil { // sent as a JSON string
		raw = json.RawMessage(s)
	}
	return raw
}

// loadFlow is the flow a call names: by path (a client on this machine) or
// whole, in field. path is "" for a flow given whole.
func (t *tools) loadFlow(req *mcp.CallToolRequest, p, field string) (*flow.Flow, string, error) {
	raw := rawArg(req, field)
	switch {
	case p != "" && raw != nil:
		return nil, "", fmt.Errorf("give the flow by path or as %s, not both", field)
	case raw != nil:
		fl, err := flow.Parse(raw)
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", field, err)
		}
		return fl, "", nil
	case p == "":
		return nil, "", fmt.Errorf("which flow? give its path (flow) or the flow itself (%s)", field)
	case !t.opts.Local:
		return nil, "", fmt.Errorf("over HTTP, give the flow itself as %s: this server reads nothing of its disk for a caller", field)
	}
	abs := absUnder(p, t.opts.Base)
	fl, err := flow.Load(abs)
	return fl, abs, err
}

// withSubflows is a flow given whole with the call's subflows in it.
func withSubflows(req *mcp.CallToolRequest, fl *flow.Flow) (*flow.Flow, error) {
	raw := rawArg(req, "subflows")
	if raw == nil {
		return fl, nil
	}
	var given map[string]json.RawMessage
	if err := json.Unmarshal(raw, &given); err != nil {
		return nil, fmt.Errorf("subflows: %w", err)
	}
	subs := map[string]*flow.Flow{}
	for name, b := range given {
		sub, err := flow.Parse(b)
		if err != nil {
			return nil, fmt.Errorf("subflows: %s: %w", name, err)
		}
		subs[name] = sub
	}
	return fl.With(subs), nil
}

// flowAsk answers a run's ask nodes with the backend, one at a time.
func (t *tools) flowAsk(opts engine.Options, progress Progress, warn func(string, ...any)) flow.AskFunc {
	var mu sync.Mutex
	return func(ctx context.Context, r flow.Request) (*engine.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		job := engine.Job{Questions: r.Questions, Sources: r.Sources, Options: opts, Input: input.Options{Warn: warn}}
		return t.opts.Backend.Ask(ctx, session.Work{Job: job, Schema: r.Schema}, progress)
	}
}

// flowRunner is a runner asking the backend, within what this server lets
// a caller do.
func (t *tools) flowRunner(opts engine.Options, progress Progress, warn func(string, ...any)) flow.Runner {
	r := flow.Runner{Ask: t.flowAsk(opts, progress, warn), Model: t.opts.Backend.Model(), Input: input.Options{NoConverters: t.opts.NoConverters}}
	r.Answers, r.Tokens = assets.AnswersOf(r.Model), assets.TokensOf(r.Model)
	if t.opts.Local {
		r.Base = t.opts.Base
	} else {
		r.MaxItems = maxRemoteItems
	}
	return r
}

// maxRemoteItems bounds what an each node runs over for a caller over HTTP.
const maxRemoteItems = 10000

func (t *tools) flowInputs(a flowRunArgs) ([]flow.Input, error) {
	var ins []flow.Input
	var named []string
	for _, f := range a.Files {
		if t.opts.Local {
			p := absUnder(strings.TrimSpace(f), t.opts.Base)
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				ins = append(ins, flow.Input{Path: p}) // the flow says which of its files
				continue
			}
		}
		named = append(named, f)
	}
	paths, err := t.paths("files", named, nil)
	if err != nil {
		return nil, err
	}
	for _, f := range paths {
		ins = append(ins, flow.Input{Path: f})
	}
	for i, in := range a.Inputs {
		fi := flow.Input{Name: in.Name, Text: in.Text, Kind: in.Kind}
		n := 0
		if in.Path != "" {
			n++
			if !t.opts.Local {
				return nil, fmt.Errorf("input %d: over HTTP, inputs are given whole (text, base64), not by path", i+1)
			}
			fi.Path = absUnder(in.Path, t.opts.Base)
			if _, err := os.Stat(fi.Path); err != nil {
				return nil, fmt.Errorf("input %d: %w", i+1, err)
			}
		}
		if in.Base64 != "" {
			n++
			if fi.Data, err = base64.StdEncoding.DecodeString(strings.TrimSpace(in.Base64)); err != nil {
				return nil, fmt.Errorf("input %d: not base64: %w", i+1, err)
			}
		}
		if in.Text != "" {
			n++
		}
		if n != 1 {
			return nil, fmt.Errorf("input %d: give exactly one of path, text and base64", i+1)
		}
		ins = append(ins, fi)
	}
	if a.Text != "" {
		ins = append(ins, flow.Input{Name: "text", Text: a.Text})
	}
	return ins, nil
}

func (t *tools) flowRun(ctx context.Context, req *mcp.CallToolRequest, a flowRunArgs) ([]mcp.Content, error) {
	if !t.opts.Local && (a.Resume != "" || a.OutDir != "") {
		return nil, errors.New("over HTTP this server keeps no runs and writes no files: resume and out_dir are for a client on its machine")
	}
	var old *flow.Run
	var fl *flow.Flow
	var fp string
	var err error
	if a.Resume != "" {
		if old, err = t.opts.History.Load(a.Resume); err != nil {
			return nil, err
		}
		if old.Kind == flow.RunAsk || old.Flow == nil {
			return nil, fmt.Errorf("run %s was not of a flow", a.Resume)
		}
		if len(a.Files) > 0 || len(a.Inputs) > 0 || a.Text != "" {
			return nil, errors.New("resume runs over the inputs the run had: give none")
		}
	}
	if old != nil && a.Flow == "" && rawArg(req, "flow_json") == nil {
		fl, fp = old.Flow, old.Path
	} else if fl, fp, err = t.loadFlow(req, a.Flow, "flow_json"); err != nil {
		return nil, err
	}
	if fp == "" {
		if fl, err = withSubflows(req, fl); err != nil {
			return nil, err
		}
	}
	tr := trackerOf(ctx)
	if err := fl.Err(); err != nil {
		if tr != nil {
			tr.start(activity.Call{Flows: []activity.Flow{flowDoc(fl, fp)}})
		}
		return nil, fmt.Errorf("the flow would not run: %w (flow_check lists every issue)", err)
	}
	ins, err := t.flowInputs(a)
	if err != nil {
		return nil, err
	}
	sample := false
	if old != nil {
		ins = old.Inputs
	} else if len(ins) == 0 && fp != "" {
		ins, sample = flow.AbsInputs(flow.ResolveInputs(fl.Inputs, filepath.Dir(fp))), true
	}
	if len(ins) == 0 {
		return nil, errors.New("nothing to run the flow on: give files, text or inputs")
	}
	var took []string
	if t.opts.Local && old == nil {
		if ins, took, err = fl.TakeFolders(ins, a.Include, a.Exclude); err != nil {
			return nil, err
		}
	}
	var warn warnings
	r := t.flowRunner(a.options(), tr.progress(progressOf(ctx, req)), warn.add)
	r.Vars = a.Vars
	if old != nil {
		r.Script = old.Steps
		if old.Base != "" {
			r.Base = old.Base
		}
		if r.Vars == nil {
			r.Vars = old.Given
		}
	}
	keep := t.opts.Local && (a.History == nil || *a.History)
	if keep {
		r.OnCheckpoint = func(run *flow.Run) { _ = t.opts.History.Save(run) }
	}
	if fp == "" {
		r.Load = flow.NotGiven
	}
	if tr != nil {
		tr.start(activity.Call{Flows: []activity.Flow{flowDoc(fl, fp)}, Inputs: runInputs(ins), Items: []activity.Item{{State: activity.Running, Inputs: upto(0, len(ins))}}})
		r.OnOwnStep = func(s flow.Step) { tr.publish(activity.Update{Step: &activity.StepAt{Step: s}}) }
	}
	run := r.Run(tr.context(ctx), fl, fp, ins)
	if old != nil {
		run.Parent, run.ForkStep = old.ID, len(old.Steps)
	}
	tr.model()
	tr.ran(0, run, nil, false)
	if keep {
		if err := t.opts.History.Save(run); err != nil {
			warn.add("the run was not kept in the history: %v", err)
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	for i := range run.Inputs {
		run.Inputs[i].Data = nil
	}
	if run.Error != "" {
		at := "the start"
		if n := len(run.Steps); n > 0 {
			at = "node " + run.Steps[n-1].Node
		}
		again := ""
		if keep && len(run.Steps) > 0 && run.Steps[len(run.Steps)-1].Error != "" {
			again = fmt.Sprintf(" (what it did is kept: flow_run with resume %s goes on from there)", run.ID)
		}
		return nil, fmt.Errorf("the run stopped at %s: %s%s", at, run.Error, again)
	}
	var wrote []string
	if a.OutDir != "" {
		if wrote, err = flow.WriteOutputs(run, absUnder(a.OutDir, t.opts.Base)); err != nil {
			return nil, err
		}
	}
	if a.Full {
		return jsonText(run)
	}
	out := briefRun(run)
	out.Wrote, out.Outputs = wrote, run.Outputs
	if wrote != nil {
		out.Outputs = nil
	}
	if !keep {
		out.ID = ""
	}
	out.Warnings = append(out.Warnings, warn.get()...)
	if sample {
		out.Note = "no inputs were given: the flow ran on its own sample inputs"
	}
	out.Took = took
	return jsonText(out)
}

type briefStep struct {
	Node    string            `json:"node"`
	Kind    string            `json:"kind"`
	Title   string            `json:"title,omitempty"`
	Answers map[string]string `json:"answers,omitempty"`
	Set     map[string]any    `json:"set,omitempty"`
	Took    string            `json:"took,omitempty"`
	Prob    *float64          `json:"prob,omitempty"`
	Next    string            `json:"next,omitempty"`
	Ending  string            `json:"ending,omitempty"`
	Sub     *briefRunOut      `json:"sub,omitempty"`
	Runs    []briefItem       `json:"runs,omitempty"`
	// Missed says why each branch before the one taken was not.
	Missed []string `json:"missed,omitempty"`
}

// briefItem is a run an each node made.
type briefItem struct {
	Item   string `json:"item"`
	Ending string `json:"ending,omitempty"`
	Error  string `json:"error,omitempty"`
}

type briefRunOut struct {
	ID      string      `json:"run,omitempty"`
	Flow    string      `json:"flow"`
	Outcome string      `json:"outcome"`
	Error   string      `json:"error,omitempty"`
	Seconds float64     `json:"seconds"`
	Tokens  int         `json:"input_tokens"`
	Steps   []briefStep `json:"steps"`
	Vars    any         `json:"vars,omitempty"`
	Result  any         `json:"result,omitempty"`
	// Outputs are the files the flow made, or Wrote where they went.
	Outputs map[string]string `json:"outputs,omitempty"`
	Wrote   []string          `json:"wrote,omitempty"`
	// Took says which files folders gave.
	Took     []string `json:"took,omitempty"`
	Note     string   `json:"note,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

// briefRun is a run as an agent reads it: the outcome, and each step's
// bare answers and branch.
func briefRun(run *flow.Run) *briefRunOut {
	out := &briefRunOut{ID: run.ID, Flow: run.Name, Outcome: run.Outcome(), Error: run.Error, Warnings: run.Warnings, Seconds: run.Seconds, Tokens: run.Tokens(), Steps: []briefStep{}, Result: run.Result}
	if len(run.Vars) > 0 {
		out.Vars = run.Vars
	}
	for _, s := range run.Steps {
		b := briefStep{Node: s.Node, Kind: s.Kind, Title: s.Title, Set: briefVars(s.Set), Took: s.Took, Prob: s.Prob, Next: s.Next, Ending: s.Ending}
		if s.Took == "next" {
			b.Took = ""
		}
		if s.Kind == flow.KindAsk {
			answers := s.AnswerMap()
			b.Answers = map[string]string{}
			for _, n := range s.AnswerNames() {
				b.Answers[n] = briefValue(answers[n])
			}
		}
		if s.Sub != nil {
			b.Sub = briefRun(s.Sub)
			b.Sub.ID, b.Sub.Warnings = "", nil // the run's own say them
		}
		for _, r := range s.Runs {
			b.Runs = append(b.Runs, briefItem{Item: r.ItemName(), Ending: r.Ending, Error: r.Error})
		}
		for _, m := range s.Missed {
			b.Missed = append(b.Missed, fmt.Sprintf("%s: %s (%s)", m.To, m.Cond, m.Got))
		}
		out.Steps = append(out.Steps, b)
	}
	return out
}

// briefVars are a step's variables, lists by their length: the run's own
// variables have them whole, once.
func briefVars(set map[string]any) map[string]any {
	if len(set) == 0 {
		return nil
	}
	out := map[string]any{}
	for k, v := range set {
		if _, ok := v.([]any); ok {
			v = session.VarText(v)
		}
		out[k] = v
	}
	return out
}

type checkOut struct {
	Flow    string   `json:"flow"`
	OK      bool     `json:"ok"`
	Nodes   int      `json:"nodes,omitempty"`
	Endings []string `json:"endings,omitempty"`
	Issues  []string `json:"issues,omitempty"`
	// Needs are the other files the flow runs, and Note what of it.
	Needs []string `json:"needs_files,omitempty"`
	Note  string   `json:"note,omitempty"`
}

func (t *tools) checkFlow(name string, fl *flow.Flow, p string, load func(string) (*flow.Flow, error)) checkOut {
	c := checkOut{Flow: name, OK: true, Nodes: len(fl.Nodes), Endings: fl.Endings()}
	issues := fl.CheckFiles(p, load)
	for _, n := range fl.Needs(p, load) {
		if n.Err == nil && !n.Embedded {
			c.Needs = append(c.Needs, files.Shown(n.Path, t.opts.Base))
		}
	}
	if len(c.Needs) > 0 {
		c.Note = "it runs these files: whoever it is given to, or opens it in the web page, needs them too, or one file made by flow_bundle"
	}
	for _, is := range issues {
		c.Issues = append(c.Issues, is.String())
		if !is.Warning {
			c.OK = false
		}
	}
	return c
}

func (t *tools) flowCheck(ctx context.Context, req *mcp.CallToolRequest, a flowCheckArgs) ([]mcp.Content, error) {
	var out []checkOut
	var docs []activity.Flow
	defer func() {
		if len(docs) > 0 {
			trackerOf(ctx).start(activity.Call{Flows: docs})
		}
	}()
	if raw := rawArg(req, "flow_json"); raw != nil {
		fl, err := flow.Parse(raw)
		if err != nil {
			out = append(out, checkOut{Flow: "flow_json", Issues: []string{err.Error()}})
			docs = append(docs, activity.Flow{Name: "flow_json", Error: err.Error()})
		} else if fl, err = withSubflows(req, fl); err != nil {
			return nil, err
		} else {
			docs = append(docs, flowDoc(fl, ""))
			out = append(out, t.checkFlow(fl.Name, fl, "", flow.NotGiven))
		}
	}
	paths, err := t.paths("paths", a.Paths, nil)
	if err != nil {
		return nil, err
	}
	for _, p := range paths {
		name := files.Shown(p, t.opts.Base)
		fl, err := flow.Load(p)
		if err != nil {
			out = append(out, checkOut{Flow: name, Issues: []string{err.Error()}})
			docs = append(docs, activity.Flow{Name: name, Path: p, Error: err.Error()})
			continue
		}
		docs = append(docs, flowDoc(fl, p))
		out = append(out, t.checkFlow(name, fl, p, nil))
	}
	if len(out) == 0 {
		return nil, errors.New("which flows? give paths (globs) or flow_json")
	}
	return jsonText(out)
}

func (t *tools) flowBundle(a flowBundleArgs) ([]mcp.Content, error) {
	if a.Flow == "" || a.Out == "" {
		return nil, errors.New("give flow, the flow file, and out, the file to write")
	}
	p, out, sp := absUnder(a.Flow, t.opts.Base), absUnder(a.Out, t.opts.Base), ""
	if out == p {
		return nil, errors.New("out is the flow itself: write the bundle to another file")
	}
	if _, err := os.Stat(out); err == nil && !a.Overwrite {
		return nil, fmt.Errorf("%s is there already: set overwrite to replace it", a.Out)
	}
	if a.Tests != "" {
		sp = absUnder(a.Tests, t.opts.Base)
	}
	b, notes, err := flow.BundleFile(p, sp)
	if err != nil {
		return nil, err
	}
	if err := b.Save(out); err != nil {
		return nil, err
	}
	return jsonText(map[string]any{"wrote": files.Shown(out, t.opts.Base), "subflows": slices.Sorted(maps.Keys(b.Subflows)), "inputs": len(b.Inputs), "tests": len(b.Tests), "notes": notes})
}

type suiteOut struct {
	Suite    string        `json:"suite"`
	Flow     string        `json:"flow"`
	Passed   int           `json:"passed"`
	Failed   int           `json:"failed"`
	Failures []flow.Result `json:"failures,omitempty"`
	Changes  []flow.Change `json:"changes,omitempty"`
	Error    string        `json:"error,omitempty"`
}

// trackSuites publishes a test call: every case of every set, waiting. It
// returns each case's place, by its set and name.
func (t *tools) trackSuites(tr *tracker, suites []string, a flowTestArgs) map[string]int {
	if tr == nil {
		return nil
	}
	var c activity.Call
	places := map[string]int{}
	for _, sp := range suites {
		suite, err := flow.LoadSuite(sp)
		if err != nil {
			c.Flows = append(c.Flows, activity.Flow{Name: files.Shown(sp, t.opts.Base), Error: err.Error()})
			continue
		}
		if suite = suite.Pick(a.Tags, a.Name); len(suite.Cases) == 0 {
			continue
		}
		fp := suite.FlowPath(sp)
		fl, err := flow.Load(fp)
		if err != nil {
			c.Flows = append(c.Flows, activity.Flow{Name: files.Shown(fp, t.opts.Base), Path: fp, Error: err.Error()})
			continue
		}
		c.Flows = append(c.Flows, flowDoc(fl, fp))
		if fl.Err() != nil {
			continue // its cases do not run
		}
		for _, cs := range suite.Cases {
			ins := flow.AbsInputs(flow.ResolveInputs(cs.Inputs, filepath.Dir(sp)))
			from := len(c.Inputs)
			c.Inputs = append(c.Inputs, runInputs(ins)...)
			places[sp+"\x00"+cs.Name] = len(c.Items)
			c.Items = append(c.Items, activity.Item{I: len(c.Items), Name: cs.Name, Expect: cs.Expect, State: activity.Waiting, Flow: len(c.Flows) - 1, Inputs: upto(from, len(c.Inputs))})
		}
	}
	tr.start(c)
	return places
}

func (t *tools) flowTest(ctx context.Context, req *mcp.CallToolRequest, a flowTestArgs) ([]mcp.Content, error) {
	suites, err := t.paths("paths", a.Paths, nil)
	if err != nil {
		return nil, err
	}
	if len(suites) == 0 {
		return nil, errors.New("which test sets? give paths, e.g. **/*.tests.json")
	}
	jobs := a.Jobs
	if jobs <= 0 {
		jobs = defaultJobs
	}
	jobs = min(jobs, maxJobs)
	keep := a.History == nil || *a.History
	tr := trackerOf(ctx)
	progress := tr.progress(progressOf(ctx, req))
	var warn warnings
	places := t.trackSuites(tr, suites, a)
	r := t.flowRunner(a.options(), progress, warn.add)
	r.Base = "" // files are named from the test set
	picked := len(a.Tags) > 0 || a.Name != ""
	h := t.opts.History
	var out []suiteOut
	passed, failed := 0, 0
	for _, sp := range suites {
		so := suiteOut{Suite: files.Shown(sp, t.opts.Base)}
		suite, err := flow.LoadSuite(sp)
		if err != nil {
			so.Error = err.Error()
			out = append(out, so)
			continue
		}
		if suite = suite.Pick(a.Tags, a.Name); len(suite.Cases) == 0 {
			continue
		}
		fp := suite.FlowPath(sp)
		so.Flow = files.Shown(fp, t.opts.Base)
		fl, err := flow.LoadChecked(fp)
		if err != nil {
			so.Error = err.Error()
			out = append(out, so)
			continue
		}
		prev, _ := h.LastReport(sp)
		rep := flow.RunSuite(ctx, suite, sp, fl, fp, r, jobs, func(res flow.Result, run *flow.Run) {
			if i, ok := places[sp+"\x00"+res.Case]; ok {
				tr.ran(i, run, &res, true)
			}
			if run != nil && keep {
				_ = h.Save(run)
			}
		})
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if keep && !picked {
			_ = h.SaveReport(sp, rep)
		}
		so.Passed, so.Failed = rep.Passed, rep.Failed
		for _, res := range rep.Results {
			if !res.Pass {
				so.Failures = append(so.Failures, res)
			}
		}
		so.Changes = flow.Changes(prev, rep)
		passed += rep.Passed
		failed += rep.Failed
		out = append(out, so)
	}
	if len(out) == 0 {
		return nil, errors.New("no case has that tag or name")
	}
	tr.model()
	return jsonText(struct {
		Suites   []suiteOut `json:"suites"`
		Passed   int        `json:"passed"`
		Failed   int        `json:"failed"`
		Warnings []string   `json:"warnings,omitempty"`
	}{out, passed, failed, warn.get()})
}

func (t *tools) flowExamples(a flowExamplesArgs) ([]mcp.Content, error) {
	if a.CopyTo != "" {
		if !t.opts.Local {
			return nil, errors.New("over HTTP, examples are not copied onto this server's disk: read them with name")
		}
		dir := absUnder(a.CopyTo, t.opts.Base)
		var copied []map[string]string
		for _, ex := range flow.Examples() {
			p, err := flow.CopyExample(ex.Name, dir, false)
			if err != nil {
				return nil, err
			}
			copied = append(copied, map[string]string{"flow": p, "tests": filepath.Join(filepath.Dir(p), ex.Tests)})
		}
		return jsonText(map[string]any{"copied": copied})
	}
	if a.Name != "" {
		for _, ex := range flow.Examples() {
			if ex.Name != a.Name {
				continue
			}
			texts, err := exampleFiles(ex)
			if err != nil {
				return nil, err
			}
			var b strings.Builder
			for _, f := range texts {
				fmt.Fprintf(&b, "// %s\n%s\n", f.name, f.text)
			}
			return text(b.String()), nil
		}
		return nil, fmt.Errorf("no example %q; flow_examples without a name lists them", a.Name)
	}
	var list []map[string]string
	for _, ex := range flow.Examples() {
		list = append(list, map[string]string{"name": ex.Name, "summary": ex.Summary, "flow": ex.Flow, "tests": ex.Tests})
	}
	return jsonText(list)
}

type exampleFile struct{ name, text string }

// exampleFiles are an example's flow, the flows it runs, and its test set,
// as written.
func exampleFiles(ex flow.Example) ([]exampleFile, error) {
	efs := flow.ExamplesFS()
	names := []string{ex.Flow}
	des, err := fs.ReadDir(efs, ex.Name)
	if err != nil {
		return nil, err
	}
	for _, d := range des {
		if strings.HasSuffix(d.Name(), ".flow.json") && d.Name() != ex.Flow {
			names = append(names, d.Name())
		}
	}
	var out []exampleFile
	if ex.Tests != ex.Flow {
		names = append(names, ex.Tests)
	}
	for _, n := range names {
		b, err := fs.ReadFile(efs, path.Join(ex.Name, n))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, exampleFile{n, string(b)})
	}
	return out, nil
}
