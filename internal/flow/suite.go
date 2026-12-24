package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/xen0bit/dcide/internal/progress"
)

// Suite is a test set, NAME.tests.json: saved inputs, each with the ending
// its run should reach, so a changed flow or model can be checked.
type Suite struct {
	// Flow is the flow file the cases run through, relative to the suite.
	Flow  string `json:"flow"`
	Cases []Case `json:"cases"`
}

// Case is one test: inputs (paths relative to the suite file) and what is
// expected of the run. All that is given must hold.
type Case struct {
	Name   string  `json:"name"`
	Inputs []Input `json:"inputs"`
	// Expect is the ending the run should reach.
	Expect string `json:"expect,omitempty"`
	// ExpectError is part of the error the run should stop with.
	ExpectError string `json:"expect_error,omitempty"`
	// Assert are expressions that should be true of the run, once it is
	// over: over its vars, answers, path, ending, result, outputs, error,
	// and runs("node") for what an each or sub-flow node's runs did.
	Assert []string `json:"assert,omitempty"`
	// Vars are the flow's params.
	Vars map[string]any `json:"vars,omitempty"`
	// Answers are used instead of asking the model: see Runner.Fixed.
	Answers map[string]any `json:"answers,omitempty"`
	// Tags pick cases to run.
	Tags []string `json:"tags,omitempty"`
}

// Pick is the suite with only the cases that have one of tags and whose
// name contains name (none, or "": any).
func (s *Suite) Pick(tags []string, name string) *Suite {
	out := &Suite{Flow: s.Flow}
	for _, c := range s.Cases {
		tagged := len(tags) == 0 || slices.ContainsFunc(tags, func(t string) bool { return containsFold(c.Tags, t) })
		if tagged && strings.Contains(strings.ToLower(c.Name), strings.ToLower(name)) {
			out.Cases = append(out.Cases, c)
		}
	}
	return out
}

// LoadSuite reads a suite file, or the tests that a flow file holds.
func LoadSuite(path string) (*Suite, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(path, ".flow.json") {
		f, err := Parse(b)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if len(f.Tests) == 0 {
			return nil, fmt.Errorf("%s holds no tests: give its test set, NAME.tests.json", path)
		}
		s := &Suite{Flow: filepath.Base(path), Cases: f.Tests}
		return s, s.check()
	}
	var s Suite
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &s, s.check()
}

func (s *Suite) check() error {
	names := map[string]bool{}
	for i, c := range s.Cases {
		if c.Name == "" {
			return fmt.Errorf("case %d has no name", i+1)
		}
		if names[c.Name] {
			return fmt.Errorf("two cases are named %q", c.Name)
		}
		names[c.Name] = true
		if len(c.Inputs) == 0 && len(c.Answers) == 0 {
			return fmt.Errorf("case %s has no inputs, nor answers to do without", c.Name)
		}
		if c.Expect != "" && c.ExpectError != "" {
			return fmt.Errorf("case %s expects both an ending and an error", c.Name)
		}
		e := newEvaluator(context.Background())
		for _, a := range c.Assert {
			if _, err := e.compile(a, testNames...); err != nil {
				return fmt.Errorf("case %s: assert %w", c.Name, err)
			}
		}
	}
	return nil
}

// Save writes the suite.
func (s *Suite) Save(path string) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// FlowPath is the suite's flow file, from the suite file's path.
func (s *Suite) FlowPath(suitePath string) string {
	if filepath.IsAbs(s.Flow) {
		return s.Flow
	}
	return filepath.Join(filepath.Dir(suitePath), s.Flow)
}

// AddCase adds a case, or replaces the one of the same name; inputs' paths
// are kept relative to the suite file where they can be.
func (s *Suite) AddCase(suitePath string, c Case) {
	dir, _ := filepath.Abs(filepath.Dir(suitePath))
	for i, in := range c.Inputs {
		if in.Path == "" {
			continue
		}
		if abs, err := filepath.Abs(in.Path); err == nil {
			if rel, err := filepath.Rel(dir, abs); err == nil && !strings.HasPrefix(rel, "..") {
				c.Inputs[i].Path = filepath.ToSlash(rel)
			} else {
				c.Inputs[i].Path = abs
			}
		}
	}
	for i := range s.Cases {
		if s.Cases[i].Name == c.Name {
			s.Cases[i] = c
			return
		}
	}
	s.Cases = append(s.Cases, c)
}

// Result is one case's.
type Result struct {
	Case   string `json:"case"`
	Expect string `json:"expect"`
	Got    string `json:"got"`
	Pass   bool   `json:"pass"`
	Error  string `json:"error,omitempty"`
	// Failures are what did not hold: the ending, each assertion, with
	// what there was instead.
	Failures []string `json:"failures,omitempty"`
	// Warnings are the run's: a case can pass with some.
	Warnings []string `json:"warnings,omitempty"`
	RunID    string   `json:"run,omitempty"`
	Path     []string `json:"path,omitempty"`
}

// Report is a suite's results.
type Report struct {
	Suite   string    `json:"suite"`
	Flow    string    `json:"flow"`
	Model   string    `json:"model,omitempty"`
	Started time.Time `json:"started"`
	Passed  int       `json:"passed"`
	Failed  int       `json:"failed"`
	Results []Result  `json:"results"`
}

// RunSuite runs every case through f (read from flowPath), jobs at a time,
// calling done with each case's result and run as it finishes, one call at
// a time; results keep the suite's order.
func RunSuite(ctx context.Context, s *Suite, suitePath string, f *Flow, flowPath string, r Runner, jobs int, done func(Result, *Run)) *Report {
	rep := &Report{Suite: suitePath, Flow: flowPath, Model: r.Model, Started: time.Now(), Results: make([]Result, len(s.Cases))}
	dir := filepath.Dir(suitePath)
	jobs = max(1, jobs)
	sem := make(chan struct{}, jobs)
	var wg sync.WaitGroup
	var mu sync.Mutex
	// Progress: a loop of cases; one at a time, each case's run inside it.
	finished := 0
	progress.Count(ctx, "case", 0, len(s.Cases), "")
	caseCtx := progress.Inside(ctx)
	if jobs > 1 {
		caseCtx = progress.Detach(ctx)
	}
	for i, c := range s.Cases {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			runner := r
			runner.OnStep, runner.OnOwnStep, runner.OnCheckpoint, runner.Script = nil, nil, nil, nil
			runner.Vars, runner.Fixed = c.Vars, c.Answers
			if runner.Base == "" && suitePath != "" {
				runner.Base, _ = filepath.Abs(dir)
			}
			var run *Run
			res := Result{Case: c.Name, Expect: c.Expect}
			if ctx.Err() != nil {
				res.Got, res.Error = "stopped", ctx.Err().Error()
				res.Failures = []string{"stopped before it ran"}
			} else {
				if jobs == 1 {
					mu.Lock()
					progress.Count(ctx, "case", finished, len(s.Cases), c.Name)
					mu.Unlock()
				}
				run = safeRun(caseCtx, runner, f, flowPath, absInputs(ResolveInputs(c.Inputs, dir)))
				run.Test = c.Name
				res.Got, res.Error, res.RunID, res.Path = run.Outcome(), run.Error, run.ID, run.PathIDs()
				res.Failures, res.Warnings = c.judge(ctx, run), run.Warnings
			}
			res.Pass = len(res.Failures) == 0
			mu.Lock()
			defer mu.Unlock()
			rep.Results[i] = res
			finished++
			progress.Count(ctx, "case", finished, len(s.Cases), "")
			if done != nil {
				done(res, run)
			}
		}()
	}
	wg.Wait()
	for _, res := range rep.Results {
		if res.Pass {
			rep.Passed++
		} else {
			rep.Failed++
		}
	}
	return rep
}

// judge is what c expects of run that is not so.
func (c Case) judge(ctx context.Context, run *Run) []string {
	var out []string
	got := run.Outcome()
	switch {
	case c.ExpectError != "":
		if run.Error == "" {
			out = append(out, fmt.Sprintf("expected an error with %q, got the ending %s", c.ExpectError, got))
		} else if !strings.Contains(strings.ToLower(run.Error), strings.ToLower(c.ExpectError)) {
			out = append(out, fmt.Sprintf("expected an error with %q, got: %s", c.ExpectError, run.Error))
		}
	case run.Error != "":
		return []string{got + ": " + run.Error}
	case c.Expect != "" || len(c.Assert) == 0:
		if !strings.EqualFold(got, c.Expect) {
			out = append(out, fmt.Sprintf("expected %s, got %s", orNone(c.Expect), got))
		}
	}
	e := newEvaluator(ctx)
	k := run.facts()
	e.runs = func(node string) []any {
		out := []any{}
		for _, s := range run.Steps {
			if s.Node != node {
				continue
			}
			if s.Sub != nil {
				out = append(out, s.Sub.record())
			}
			for _, r := range s.Runs {
				out = append(out, r.record())
			}
		}
		return out
	}
	for _, a := range c.Assert {
		v, err := e.eval(a, k, k.more)
		if err != nil {
			out = append(out, "assert "+err.Error())
			continue
		}
		if ok, isBool := v.(bool); isBool && ok {
			continue
		}
		msg := "not so: " + a
		if _, isBool := v.(bool); !isBool {
			msg = "not true or false, but " + clipText(orNil(v), 80) + ": " + a
		}
		if vals := exprValues(e, a, k); vals != "" {
			msg += " (" + vals + ")"
		}
		out = append(out, msg)
	}
	return out
}

func orNone(s string) string {
	if s == "" {
		return "nothing (the case has no expect)"
	}
	return s
}

// facts are what a run that is over knew at its end, for assertions.
func (r *Run) facts() facts {
	k := facts{answers: map[string]map[string]any{}, vars: r.Vars, path: r.PathIDs(), ending: r.Ending, inputs: inputRecords(r.Inputs, r.Base)}
	for _, s := range r.Steps {
		if m := s.AnswerMap(); m != nil {
			k.answers[s.Node] = m
		}
	}
	outputs := map[string]any{}
	for n, s := range r.Outputs {
		outputs[n] = s
	}
	k.more = map[string]any{"result": r.Result, "outputs": outputs, "error": r.Error}
	return k
}

// record is a run as runs("node") gives it.
func (r *Run) record() map[string]any {
	k := r.facts()
	env := k.env()
	delete(env, "inputs")
	delete(env, "outputs")
	env["item"] = r.Item
	return env
}

// safeRun is r.Run, with a panic in it this case's error rather than the
// program's end: the cases run on goroutines of their own.
func safeRun(ctx context.Context, r Runner, f *Flow, flowPath string, ins []Input) (run *Run) {
	defer func() {
		if p := recover(); p != nil {
			run = &Run{Kind: RunFlow, Name: f.Name, Path: flowPath, Flow: f, Inputs: ins, Error: fmt.Sprintf("the run failed: %v", p)}
		}
	}()
	return r.Run(ctx, f, flowPath, ins)
}

func absInputs(ins []Input) []Input {
	for i := range ins {
		if ins[i].Path != "" {
			if abs, err := filepath.Abs(ins[i].Path); err == nil {
				ins[i].Path = abs
			}
		}
	}
	return ins
}

// Change is a case whose result differs from the last report's.
type Change struct {
	Case       string `json:"case"`
	Was, Now   string
	Fixed      bool `json:"fixed"`  // failed then, passes now
	Broke      bool `json:"broken"` // passed then, fails now
	WasMissing bool `json:"new"`    // not in the last report
}

// Changes are the cases of cur whose ending or pass differs from prev's.
func Changes(prev, cur *Report) []Change {
	if prev == nil || cur == nil {
		return nil
	}
	was := map[string]Result{}
	for _, r := range prev.Results {
		was[r.Case] = r
	}
	var out []Change
	for _, r := range cur.Results {
		p, ok := was[r.Case]
		switch {
		case !ok:
			out = append(out, Change{Case: r.Case, Now: r.Got, WasMissing: true})
		case p.Got != r.Got || p.Pass != r.Pass:
			out = append(out, Change{Case: r.Case, Was: p.Got, Now: r.Got, Fixed: !p.Pass && r.Pass, Broke: p.Pass && !r.Pass})
		}
	}
	return out
}

// AbsInputs are inputs with absolute paths, as runs record them.
func AbsInputs(ins []Input) []Input { return absInputs(append([]Input(nil), ins...)) }
