package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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

// Case is one test: inputs (paths relative to the suite file) and the
// ending expected.
type Case struct {
	Name   string  `json:"name"`
	Inputs []Input `json:"inputs"`
	Expect string  `json:"expect"`
}

// LoadSuite reads a suite file.
func LoadSuite(path string) (*Suite, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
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
		if len(c.Inputs) == 0 {
			return fmt.Errorf("case %s has no inputs", c.Name)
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
	Case   string   `json:"case"`
	Expect string   `json:"expect"`
	Got    string   `json:"got"`
	Pass   bool     `json:"pass"`
	Error  string   `json:"error,omitempty"`
	RunID  string   `json:"run,omitempty"`
	Path   []string `json:"path,omitempty"`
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
			runner.OnStep, runner.OnOwnStep, runner.Script = nil, nil, nil
			var run *Run
			res := Result{Case: c.Name, Expect: c.Expect}
			if ctx.Err() != nil {
				res.Got, res.Error = "stopped", ctx.Err().Error()
			} else {
				if jobs == 1 {
					mu.Lock()
					progress.Count(ctx, "case", finished, len(s.Cases), c.Name)
					mu.Unlock()
				}
				run = safeRun(caseCtx, runner, f, flowPath, absInputs(ResolveInputs(c.Inputs, dir)))
				run.Test = c.Name
				res.Got, res.Error, res.RunID, res.Path = run.Outcome(), run.Error, run.ID, run.PathIDs()
			}
			res.Pass = res.Error == "" && strings.EqualFold(res.Got, c.Expect)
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
