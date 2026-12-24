package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/spf13/pflag"

	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/flow"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/session"
)

const flowUsage = `Flows: questions that branch on their answers.

A flow is a graph whose ask nodes are what dcide asks: typed questions of any
kind about the run's inputs. Each node's branches test its answers, earlier
ones, or variables, and pick the node that runs next; rule, set, sub-flow and
end nodes run between them, and each nodes run a flow over every file or
finding. A run ends at an end node, with its ending, and can make files:
reports. dcide flow guide says how to write one.

Usage:
  dcide flow run FLOW [FILE|FOLDER...] [flags]   run a flow over files, or
                           over those in a folder (or --state TEXT, or stdin);
                           prints each step and the ending
  dcide flow run FLOW --each FILE... [flags]   run it once for each file, on
                           its own, and count the endings
  dcide flow test TESTS [flags]   run a test set (NAME.tests.json, or a flow
                           file that holds its tests): each case's
                           inputs and the ending expected; exits 1 if any fail
  dcide flow check FLOW... check flows; exits 1 if one would not run
  dcide flow show FLOW     the flow as an outline: nodes, questions, branches
  dcide flow new FILE [--name NAME]   a flow to start from
  dcide flow export FLOW [--format svg|dot] [-o FILE]   draw it
  dcide flow export FLOW --bundle [--tests] [-o FILE]   one file that needs no
                           other: with the flows it runs, its sample inputs and
                           (--tests) its test set in it
  dcide flow history [--flow FLOW] [-n N] [--json]   past runs, newest first
  dcide flow history show ID [--json]   one run, step by step
  dcide flow history rm ID
  dcide flow replay ID [--fork N [--answers JSON|@FILE]] [--flow FLOW]
                           run a past run again: its answers replayed up to
                           step N, asked from there (all replayed without
                           --fork); --answers changes step N's answers first;
                           --flow runs them through another version of the flow.
                           A run that stopped or failed goes on from there
  dcide flow guide [SECTION]   how to write flows: flows, questions, conditions,
                           expressions, collections, tests, outputs, schema
  dcide flow examples [DIR]   copy the built-in example flows, their inputs
                           and test sets into DIR (default ./dcide-examples)

Run and test flags:
  -f, --file FILE          an input (repeat); NAME=FILE names it, for ask nodes
                           that read only some inputs
      --state TEXT         text to ask about, given inline
      --each               a run for each file, with --state's text in every
                           one; ask nodes can call the file "item". Without
                           it, one run reads all the files
      --include PATTERN    of a folder, only these files (repeat): "*.c",
                           "src/**/*.py"; in place of the flow's own patterns.
                           Without any, every text file, but those git ignores,
                           and none in dot folders, node_modules and vendor
      --exclude PATTERN    of a folder, not these files (repeat): "test"
      --var NAME=VALUE     a param the flow is given (repeat): JSON, or text
      --out DIR            write the files the flow makes into DIR
      --why                say why each branch that was not taken was not
      --expect ENDING      exit 1 unless the run ends so
      --json               print the run (or the test report) as JSON; with
                           --each, a run a line
      --no-history         keep no record in the history
  -j, --jobs N             test cases at once (2)
      --tag TAG            only the test cases with this tag (repeat)
      --name TEXT          only the test cases with TEXT in their names
  Model flags are those of an ask: -m, --device, --daemon, --set-size, ...

Runs are kept in the history (DCIDE_HISTORY, else history/ in dcide's config
folder), which the window's Flows tab shows, beside the Ask tab's.
`

func runFlow(ctx context.Context, args []string, env Env) (int, error) {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, _ = fmt.Fprint(env.Stdout, flowUsage)
		return ExitOK, nil
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "run":
		return flowRun(ctx, rest, env)
	case "test":
		return flowTest(ctx, rest, env)
	case "replay":
		return flowReplay(ctx, rest, env)
	case "check":
		return flowCheck(rest, env)
	case "show":
		return flowShow(rest, env)
	case "new":
		return ExitOK, flowNew(rest, env)
	case "export":
		return ExitOK, flowExport(rest, env)
	case "history":
		return flowHistory(rest, env)
	case "examples":
		return ExitOK, flowExamples(rest, env)
	case "guide":
		return ExitOK, flowGuide(rest, env)
	}
	return ExitError, usagef("dcide flow has no %q; dcide flow --help lists run, test, check, show, new, export, history, replay, guide, examples", sub)
}

// flowFlags are a flow run's: an ask's model and knobs, inputs, output.
type flowFlags struct {
	o         options
	files     []string
	state     string
	hasState  bool
	jsonOut   bool
	noHistory bool
	expect    string
	jobs      int
	each      bool
	vars      []string
	out       string
	why       bool
	tags      []string
	name      string
	include   []string
	exclude   []string
	// replay
	fork    int
	answers string
	flow    string
}

func newFlowFlags(name string, f *flowFlags) *pflag.FlagSet {
	fs := pflag.NewFlagSet("dcide flow "+name, pflag.ContinueOnError)
	fs.SetInterspersed(true)
	fs.SetOutput(io.Discard)
	fs.StringArrayVarP(&f.files, "file", "f", nil, "an input file (repeat); NAME=FILE names it")
	fs.Var(funcValue{func(v string) error { f.state, f.hasState = v, true; return nil }, "text"}, "state", "text to ask about")
	fs.BoolVar(&f.jsonOut, "json", false, "print JSON")
	fs.BoolVar(&f.noHistory, "no-history", false, "keep no record")
	fs.StringVar(&f.expect, "expect", "", "exit 1 unless the run ends so")
	fs.BoolVar(&f.each, "each", false, "a run for each file")
	fs.StringArrayVar(&f.vars, "var", nil, "NAME=VALUE: a param the flow is given (repeat)")
	fs.StringVar(&f.out, "out", "", "write the files the flow makes into this folder")
	fs.BoolVar(&f.why, "why", false, "say why branches were not taken")
	fs.StringArrayVar(&f.tags, "tag", nil, "only test cases with this tag (repeat)")
	fs.StringVar(&f.name, "name", "", "only test cases with this in their names")
	fs.StringArrayVar(&f.include, "include", nil, "of a folder, only the files this pattern takes (repeat)")
	fs.StringArrayVar(&f.exclude, "exclude", nil, "of a folder, not the files this pattern takes (repeat)")
	fs.IntVarP(&f.jobs, "jobs", "j", 2, "test cases at once")
	fs.IntVar(&f.fork, "fork", 0, "replay: ask from this step on")
	fs.StringVar(&f.answers, "answers", "", "replay: step --fork's answers instead, JSON or @FILE")
	fs.StringVar(&f.flow, "flow", "", "replay: run through this flow file")
	fs.IntVar(&f.o.setSize, "set-size", 0, "questions read together in one pass")
	fs.BoolVar(&f.o.uncalibrated, "uncalibrated", false, "skip the model's calibration")
	fs.StringVar(&f.o.scoreReadout, "score-readout", "", "median, mean or argmax")
	fs.Float64Var(&f.o.abstainBelow, "abstain-below", 0, "a choice's \"I don't know\" below this confidence")
	f.o.model.register(fs)
	defDaemon := os.Getenv("DCIDE_DAEMON")
	if defDaemon == "" {
		defDaemon = daemonAuto
	}
	fs.StringVar(&f.o.daemon, "daemon", defDaemon, "auto or never")
	fs.BoolVar(&f.o.noDaemon, "no-daemon", false, "same as --daemon never")
	fs.StringVar(&f.o.socket, "socket", "", "the loaded model's socket")
	return fs
}

func parseFlowFlags(name string, args []string) (*flowFlags, *pflag.FlagSet, error) {
	f := &flowFlags{}
	fs := newFlowFlags(name, f)
	if err := fs.Parse(args); err != nil {
		return nil, nil, usageError{Err: err}
	}
	return f, fs, nil
}

// runner is a flow runner asking the model the flags choose; close frees
// it.
func (f *flowFlags) runner(ctx context.Context, env Env, fs *pflag.FlagSet) (flow.Runner, func(), error) {
	s := settings(env, &f.o, fs)
	a, err := session.NewAsker(ctx, s, session.Openers{Open: env.Open, OpenASR: env.OpenASR}, hooks(env, f.o.model.verbose))
	if err != nil {
		return flow.Runner{}, nil, err
	}
	opts := engine.Options{SetSize: f.o.setSize, Uncalibrated: f.o.uncalibrated, ScoreReadout: f.o.scoreReadout}
	if fs.Lookup("abstain-below").Changed {
		opts.AbstainBelow = &f.o.abstainBelow
	}
	r := flow.Runner{Ask: session.FlowAsk(a, opts, input.Options{Warn: warnTo(env)}), Model: session.AskerModel(a, s)}
	f.finishRunner(&r)
	return r, a.Close, nil
}

// finishRunner gives a runner what does not depend on who answers.
func (f *flowFlags) finishRunner(r *flow.Runner) {
	r.Base, _ = os.Getwd()
	r.Answers, r.Tokens = assets.AnswersOf(r.Model), assets.TokensOf(r.Model)
	if !f.noHistory {
		r.OnCheckpoint = func(run *flow.Run) { _ = flow.DefaultHistory().Save(run) }
	}
}

// params are the variables --var gives.
func (f *flowFlags) params() (map[string]any, error) {
	if len(f.vars) == 0 {
		return nil, nil
	}
	out := map[string]any{}
	for _, s := range f.vars {
		name, val, ok := strings.Cut(s, "=")
		if !ok || name == "" {
			return nil, usagef("--var takes NAME=VALUE, not %q", s)
		}
		var v any
		if json.Unmarshal([]byte(val), &v) != nil {
			v = val
		}
		out[name] = v
	}
	return out, nil
}

// lazyRunner is runner, with the model opened when it is first asked: a
// test set whose answers are all fixed needs none.
func (f *flowFlags) lazyRunner(ctx context.Context, env Env, fs *pflag.FlagSet) (flow.Runner, func()) {
	var once sync.Once
	var ask flow.AskFunc
	var openErr error
	closeFn := func() {}
	r := flow.Runner{Model: session.WouldAsk(ctx, settings(env, &f.o, fs))}
	f.finishRunner(&r)
	r.Ask = func(c context.Context, q flow.Request) (*engine.Result, error) {
		once.Do(func() {
			var opened flow.Runner
			var cl func()
			if opened, cl, openErr = f.runner(ctx, env, fs); openErr == nil {
				ask, closeFn = opened.Ask, cl
			}
		})
		if openErr != nil {
			return nil, openErr
		}
		return ask(c, q)
	}
	return r, func() { closeFn() }
}

// inputs are the run's inputs: the files, --state, positional files, else
// stdin when it is piped.
func (f *flowFlags) inputs(env Env, positional []string) ([]flow.Input, error) {
	stdin := &stdinReader{r: env.Stdin}
	read := func() ([]byte, error) { return stdin.read("an input") }
	ins, err := flow.InputsFromArgs(append(append([]string(nil), f.files...), positional...), read)
	if err != nil {
		return nil, err
	}
	if f.hasState {
		ins = append(ins, flow.Input{Name: "text", Text: f.state})
	}
	if len(ins) == 0 && !env.StdinTTY {
		b, err := read()
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(string(b)) != "" {
			ins = append(ins, flow.Input{Name: "stdin", Text: string(b)})
		}
	}
	return flow.AbsInputs(ins), nil
}

func flowRun(ctx context.Context, args []string, env Env) (int, error) {
	f, fs, err := parseFlowFlags("run", args)
	if err != nil {
		return ExitError, err
	}
	pos := fs.Args()
	if len(pos) == 0 {
		return ExitError, usagef("dcide flow run FLOW [FILE...]: which flow?")
	}
	path, _ := filepath.Abs(pos[0])
	fl, err := flow.LoadChecked(path)
	if err != nil {
		return ExitError, err
	}
	ins, err := f.inputs(env, pos[1:])
	if err != nil {
		return ExitError, err
	}
	if len(ins) == 0 {
		ins = flow.AbsInputs(flow.ResolveInputs(fl.Inputs, filepath.Dir(path)))
		if len(ins) == 0 {
			return ExitError, usagef("nothing to run the flow on: give files, --state TEXT, or pipe text in")
		}
		if !f.jsonOut {
			_, _ = fmt.Fprintf(env.Stderr, "dcide: no inputs given; running on the flow's sample inputs\n")
		}
	}
	ins, took, err := fl.TakeFolders(ins, f.include, f.exclude)
	if err != nil {
		return ExitError, err
	}
	for _, s := range took {
		_, _ = fmt.Fprintf(env.Stderr, "dcide: %s\n", s)
	}
	var each [][]flow.Input
	if f.each {
		if each = flow.Each(ins); each == nil {
			return ExitError, usagef("--each runs the flow over files: name some")
		}
	}
	r, closeFn, err := f.runner(ctx, env, fs)
	if err != nil {
		return ExitError, err
	}
	defer closeFn()
	if r.Vars, err = f.params(); err != nil {
		return ExitError, err
	}
	if !f.jsonOut {
		r.OnStep = func(s flow.Step) { printStep(env.Stdout, s, "", f.why) }
	}
	if f.each && f.out != "" {
		return ExitError, usagef("--out takes one run's files; --each makes a run a file (an each node in the flow makes one report of them all)")
	}
	if f.each {
		return flowRunEach(ctx, env, f, r, fl, path, each)
	}
	run := r.Run(ctx, fl, path, ins)
	return finishRun(env, f, run)
}

// flowRunEach runs the flow over each file's inputs in turn. A file that
// fails does not stop the others.
func flowRunEach(ctx context.Context, env Env, f *flowFlags, r flow.Runner, fl *flow.Flow, path string, each [][]flow.Input) (int, error) {
	batch := flow.NewID(time.Now())
	status, failed := ExitOK, 0
	ended := map[string]int{}
	for i, ins := range each {
		if !f.jsonOut {
			if i > 0 {
				_, _ = fmt.Fprintln(env.Stdout)
			}
			_, _ = fmt.Fprintf(env.Stdout, "%s\n", ins[0].Label())
		}
		run := r.Run(ctx, fl, path, ins)
		run.Batch = batch
		code, err := finishRun(env, f, run)
		if ctx.Err() != nil {
			return ExitError, ctx.Err()
		}
		if err != nil {
			failed++
			_, _ = fmt.Fprintf(env.Stderr, "dcide: %s: %v\n", ins[0].Label(), err)
			continue
		}
		ended[run.Ending]++
		if code != ExitOK {
			status = code
		}
	}
	if !f.jsonOut {
		var parts []string
		for _, e := range fl.Endings() {
			if ended[e] > 0 {
				parts = append(parts, fmt.Sprintf("%s %d", e, ended[e]))
			}
		}
		if failed > 0 {
			parts = append(parts, fmt.Sprintf("failed %d", failed))
		}
		_, _ = fmt.Fprintf(env.Stdout, "\n%d files: %s\n", len(each), strings.Join(parts, ", "))
	}
	if failed > 0 {
		return ExitError, fmt.Errorf("%d of %d files failed", failed, len(each))
	}
	return status, nil
}

// finishRun keeps and prints a run, and says how it ended.
func finishRun(env Env, f *flowFlags, run *flow.Run) (int, error) {
	if !f.noHistory {
		if err := flow.DefaultHistory().Save(run); err != nil {
			_, _ = fmt.Fprintf(env.Stderr, "dcide: the run was not kept: %v\n", err)
		} else if n := len(run.Steps); run.Error != "" && n > 0 && run.Steps[n-1].Error != "" {
			_, _ = fmt.Fprintf(env.Stderr, "dcide: what it did is kept: dcide flow replay %s goes on from there\n", run.ID)
		}
	}
	if run.Error == "" {
		for _, w := range run.Warnings {
			_, _ = fmt.Fprintf(env.Stderr, "dcide: warning: %s\n", w)
		}
	}
	if f.out != "" && run.Error == "" {
		written, err := flow.WriteOutputs(run, f.out)
		if err != nil {
			return ExitError, err
		}
		for _, p := range written {
			_, _ = fmt.Fprintf(env.Stderr, "dcide: wrote %s\n", p)
		}
	}
	if f.jsonOut {
		if err := writeJSON(env.Stdout, run, !f.each); err != nil {
			return ExitError, err
		}
	} else if run.Error == "" {
		ending := run.Ending
		if len(run.Warnings) > 0 {
			ending += " ⚠"
		}
		_, _ = fmt.Fprintf(env.Stdout, "ending: %s  (%d steps, %.1f s, run %s)\n", ending, len(run.Steps), run.Seconds, run.ID)
		if len(run.Outputs) > 0 && f.out == "" {
			_, _ = fmt.Fprintf(env.Stdout, "outputs: %s  (--out DIR writes them)\n", strings.Join(slices.Sorted(maps.Keys(run.Outputs)), ", "))
		}
	}
	if run.Error != "" {
		return ExitError, errors.New(run.Error)
	}
	if f.expect != "" && !strings.EqualFold(f.expect, run.Ending) {
		if !f.jsonOut {
			_, _ = fmt.Fprintf(env.Stderr, "dcide: the run ended %s, not %s\n", run.Ending, f.expect)
		}
		return ExitNo, nil
	}
	return ExitOK, nil
}

// printStep prints a step as a line, and an ask's answers beneath it.
func printStep(w io.Writer, s flow.Step, indent string, why bool) {
	line := fmt.Sprintf("%s%-6s %s", indent, s.Kind, s.Node)
	if s.Title != "" {
		line += " (" + s.Title + ")"
	}
	switch {
	case s.Kind == flow.KindEnd:
		line += "  ⇒ " + s.Ending
	case s.Next != "":
		line += "  → " + s.Next
		if s.Took != "next" {
			line += "  [" + s.Took
			if s.Prob != nil {
				line += fmt.Sprintf(", p=%.2f", *s.Prob)
			}
			line += "]"
		}
	}
	if s.Replayed {
		line += "  (replayed)"
	}
	if s.Edited {
		line += "  (edited)"
	}
	if s.Error != "" {
		line += "  stopped"
	}
	_, _ = fmt.Fprintln(w, line)
	if s.Kind == flow.KindAsk {
		answers := s.AnswerMap()
		for _, name := range s.AnswerNames() {
			v, err := session.Scalar(answers[name])
			if err != nil {
				v = "?"
			}
			_, _ = fmt.Fprintf(w, "%s         %s: %s\n", indent, name, v)
		}
	}
	for i, r := range s.Runs {
		how := r.Outcome()
		if r.Error != "" {
			how += ": " + r.Error
		}
		_, _ = fmt.Fprintf(w, "%s         %d. %s ⇒ %s\n", indent, i+1, r.ItemName(), how)
	}
	for _, name := range sortedNames(s.Set) {
		_, _ = fmt.Fprintf(w, "%s         %s = %s\n", indent, name, session.VarText(s.Set[name]))
	}
	if why {
		for _, m := range s.Missed {
			_, _ = fmt.Fprintf(w, "%s         not %s: %s (%s)\n", indent, m.To, m.Cond, m.Got)
		}
	}
	if s.Sub != nil {
		for _, ss := range s.Sub.Steps {
			printStep(w, ss, indent+"    ", why)
		}
	}
}

func sortedNames(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func flowTest(ctx context.Context, args []string, env Env) (int, error) {
	f, fs, err := parseFlowFlags("test", args)
	if err != nil {
		return ExitError, err
	}
	if len(fs.Args()) != 1 {
		return ExitError, usagef("dcide flow test TESTS: one test set (NAME.tests.json)")
	}
	sp, _ := filepath.Abs(fs.Args()[0])
	suite, err := flow.LoadSuite(sp)
	if err != nil {
		return ExitError, err
	}
	fp := suite.FlowPath(sp)
	fl, err := flow.LoadChecked(fp)
	if err != nil {
		return ExitError, err
	}
	picked := len(f.tags) > 0 || f.name != ""
	if picked {
		if suite = suite.Pick(f.tags, f.name); len(suite.Cases) == 0 {
			return ExitError, usagef("no case of %s has that tag or name", filepath.Base(sp))
		}
	}
	r, closeFn := f.lazyRunner(ctx, env, fs)
	r.Base = "" // files are named from the test set
	defer closeFn()
	h := flow.DefaultHistory()
	prev, _ := h.LastReport(sp)
	tw := tabwriter.NewWriter(env.Stdout, 0, 2, 2, ' ', 0)
	if !f.jsonOut {
		_, _ = fmt.Fprintf(env.Stdout, "%s: %d cases through %s\n", filepath.Base(sp), len(suite.Cases), fl.Name)
	}
	rep := flow.RunSuite(ctx, suite, sp, fl, fp, r, f.jobs, func(res flow.Result, run *flow.Run) {
		if run != nil && !f.noHistory {
			_ = h.Save(run)
		}
	})
	if !f.noHistory && !picked {
		_ = h.SaveReport(sp, rep)
	}
	if f.jsonOut {
		out := struct {
			*flow.Report
			Changes []flow.Change `json:"changes,omitempty"`
		}{rep, flow.Changes(prev, rep)}
		if err := writeJSON(env.Stdout, out, true); err != nil {
			return ExitError, err
		}
	} else {
		_, _ = fmt.Fprintln(tw, "\tcase\texpected\tgot\tpath")
		for _, res := range rep.Results {
			mark := "✓"
			if !res.Pass {
				mark = "✗"
			}
			got := res.Got
			if res.Error != "" {
				got += ": " + res.Error
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", mark, res.Case, res.Expect, got, strings.Join(res.Path, " → "))
		}
		_ = tw.Flush()
		for _, res := range rep.Results {
			for _, why := range res.Failures {
				_, _ = fmt.Fprintf(env.Stdout, "  %s: %s\n", res.Case, why)
			}
			for _, w := range res.Warnings {
				_, _ = fmt.Fprintf(env.Stdout, "  %s: warning: %s\n", res.Case, w)
			}
		}
		_, _ = fmt.Fprintf(env.Stdout, "%d passed, %d failed\n", rep.Passed, rep.Failed)
		for _, c := range flow.Changes(prev, rep) {
			switch {
			case c.WasMissing:
				_, _ = fmt.Fprintf(env.Stdout, "  new: %s ends %s\n", c.Case, c.Now)
			case c.Fixed:
				_, _ = fmt.Fprintf(env.Stdout, "  fixed since the last test: %s (%s, was %s)\n", c.Case, c.Now, c.Was)
			case c.Broke:
				_, _ = fmt.Fprintf(env.Stdout, "  broken since the last test: %s (%s, was %s)\n", c.Case, c.Now, c.Was)
			default:
				_, _ = fmt.Fprintf(env.Stdout, "  changed: %s (%s, was %s)\n", c.Case, c.Now, c.Was)
			}
		}
	}
	if ctx.Err() != nil {
		return ExitError, ctx.Err()
	}
	if rep.Failed > 0 {
		return ExitNo, nil
	}
	return ExitOK, nil
}

func flowReplay(ctx context.Context, args []string, env Env) (int, error) {
	f, fs, err := parseFlowFlags("replay", args)
	if err != nil {
		return ExitError, err
	}
	if len(fs.Args()) != 1 {
		return ExitError, usagef("dcide flow replay ID: which run? dcide flow history lists them")
	}
	h := flow.DefaultHistory()
	old, err := h.Load(fs.Args()[0])
	if err != nil {
		return ExitError, err
	}
	fl, path := old.Flow, old.Path
	if f.flow != "" {
		path, _ = filepath.Abs(f.flow)
		if fl, err = flow.LoadChecked(path); err != nil {
			return ExitError, err
		}
	} else if fl == nil {
		return ExitError, fmt.Errorf("run %s has no flow recorded; give --flow FILE", old.ID)
	}
	var script []flow.Step
	switch {
	case f.fork > 0:
		var answers json.RawMessage
		if f.answers != "" {
			raw := f.answers
			if strings.HasPrefix(raw, "@") {
				b, err := os.ReadFile(raw[1:])
				if err != nil {
					return ExitError, err
				}
				raw = string(b)
			}
			answers = json.RawMessage(raw)
		}
		if script, err = flow.Fork(old, f.fork, answers); err != nil {
			return ExitError, usageError{Err: err}
		}
	case f.answers != "":
		return ExitError, usagef("--answers changes the answers of step --fork N; give --fork too")
	default:
		script = old.Steps
	}
	// A replay that asks nothing loads no model: one that does gets one.
	r, closeFn := f.lazyRunner(ctx, env, fs)
	defer closeFn()
	if replaysWhole(fl, script, old) {
		r.Model = old.Model
	}
	r.Script = script
	r.Vars = old.Given
	if old.Base != "" {
		r.Base = old.Base
	}
	if len(f.vars) > 0 {
		if r.Vars, err = f.params(); err != nil {
			return ExitError, err
		}
	}
	if !f.jsonOut {
		r.OnStep = func(s flow.Step) { printStep(env.Stdout, s, "", f.why) }
	}
	ins := old.Inputs
	run := r.Run(ctx, fl, path, ins)
	run.Parent, run.ForkStep = old.ID, f.fork
	return finishRun(env, f, run)
}

// replaysWhole reports whether replaying script through fl gives old again,
// asking nothing: the same flow, over a run that ended, not forked.
func replaysWhole(fl *flow.Flow, script []flow.Step, old *flow.Run) bool {
	if len(script) < len(old.Steps) || old.Error != "" {
		return false
	}
	return fl.Recorded(old.Flow)
}

func flowCheck(args []string, env Env) (int, error) {
	if len(args) == 0 {
		return ExitError, usagef("dcide flow check FLOW...: which flows?")
	}
	code := ExitOK
	for _, p := range args {
		fl, err := flow.Load(p)
		if err != nil {
			_, _ = fmt.Fprintf(env.Stdout, "%s: %v\n", p, err)
			code = ExitNo
			continue
		}
		abs, _ := filepath.Abs(p)
		issues := fl.CheckFiles(abs, nil)
		bad := false
		for _, is := range issues {
			_, _ = fmt.Fprintf(env.Stdout, "%s: %s\n", p, is)
			bad = bad || !is.Warning
		}
		if bad {
			code = ExitNo
		} else if len(issues) == 0 {
			_, _ = fmt.Fprintf(env.Stdout, "%s: ok, %d nodes, endings %s\n", p, len(fl.Nodes), strings.Join(fl.Endings(), ", "))
		}
	}
	return code, nil
}

func flowShow(args []string, env Env) (int, error) {
	if len(args) != 1 {
		return ExitError, usagef("dcide flow show FLOW")
	}
	fl, err := flow.Load(args[0])
	if err != nil {
		return ExitError, err
	}
	_, _ = fmt.Fprint(env.Stdout, fl.Text())
	return ExitOK, nil
}

func flowNew(args []string, env Env) error {
	fs := pflag.NewFlagSet("dcide flow new", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	name := fs.String("name", "", "the flow's name (default: the file's)")
	if err := fs.Parse(args); err != nil {
		return usageError{Err: err}
	}
	if fs.NArg() != 1 {
		return usagef("dcide flow new FILE")
	}
	p := fs.Arg(0)
	if _, err := os.Stat(p); err == nil {
		return fmt.Errorf("%s is there already", p)
	}
	n := *name
	if n == "" {
		n = strings.TrimSuffix(strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)), ".flow")
	}
	if err := flow.New(n).Save(p); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(env.Stdout, "wrote %s; open it in the window's Flows tab (dcide gui %s), or run it: dcide flow run %s FILE\n", p, p, p)
	return nil
}

func flowExport(args []string, env Env) error {
	fs := pflag.NewFlagSet("dcide flow export", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	format := fs.String("format", "svg", "svg or dot")
	out := fs.StringP("output", "o", "", "the file (default stdout)")
	bundle := fs.Bool("bundle", false, "one file that needs no other")
	tests := fs.Bool("tests", false, "with --bundle, the test set beside the flow too")
	if err := fs.Parse(args); err != nil {
		return usageError{Err: err}
	}
	if fs.NArg() != 1 {
		return usagef("dcide flow export FLOW [--format svg|dot | --bundle [--tests]] [-o FILE]")
	}
	if *tests && !*bundle {
		return usagef("--tests goes with --bundle")
	}
	if *bundle {
		if fs.Changed("format") {
			return usagef("--bundle writes a flow file, not a drawing: leave --format out")
		}
		return exportBundle(fs.Arg(0), *tests, *out, env)
	}
	fl, err := flow.Load(fs.Arg(0))
	if err != nil {
		return err
	}
	var text string
	switch *format {
	case "svg":
		text = fl.SVG(nil)
	case "dot":
		text = fl.DOT()
	default:
		return usagef("--format is svg or dot, not %q", *format)
	}
	if *out == "" {
		_, err = io.WriteString(env.Stdout, text)
		return err
	}
	return os.WriteFile(*out, []byte(text), 0o644)
}

// exportBundle writes the flow file at p, and all it needs, as one file.
func exportBundle(p string, tests bool, out string, env Env) error {
	p, _ = filepath.Abs(p)
	if abs, _ := filepath.Abs(out); out != "" && abs == p {
		return usagef("-o is the flow itself: write the bundle to another file")
	}
	sp := ""
	if tests {
		sp = strings.TrimSuffix(strings.TrimSuffix(p, ".json"), ".flow") + ".tests.json"
	}
	b, notes, err := flow.BundleFile(p, sp)
	if err != nil {
		return err
	}
	for _, n := range notes {
		_, _ = fmt.Fprintf(env.Stderr, "dcide: %s\n", n)
	}
	if out != "" {
		return b.Save(out)
	}
	text, err := b.Marshal()
	if err != nil {
		return err
	}
	_, err = env.Stdout.Write(text)
	return err
}

func flowHistory(args []string, env Env) (int, error) {
	h := flow.DefaultHistory()
	if len(args) > 0 && (args[0] == "show" || args[0] == "rm") {
		fs := pflag.NewFlagSet("dcide flow history", pflag.ContinueOnError)
		fs.SetOutput(io.Discard)
		js := fs.Bool("json", false, "print JSON")
		why := fs.Bool("why", false, "say why branches were not taken")
		if err := fs.Parse(args[1:]); err != nil {
			return ExitError, usageError{Err: err}
		}
		if fs.NArg() != 1 {
			return ExitError, usagef("dcide flow history %s ID", args[0])
		}
		if args[0] == "rm" {
			return ExitOK, h.Delete(fs.Arg(0))
		}
		run, err := h.Load(fs.Arg(0))
		if err != nil {
			return ExitError, err
		}
		if *js {
			return ExitOK, writeJSON(env.Stdout, run, true)
		}
		names := make([]string, len(run.Inputs))
		for i, in := range run.Inputs {
			names[i] = in.Label()
		}
		_, _ = fmt.Fprintf(env.Stdout, "%s: %s over %s, %s, %s\n", run.ID, run.Name, strings.Join(names, ", "), run.Started.Format(time.DateTime), run.Model)
		for _, s := range run.Steps {
			printStep(env.Stdout, s, "", *why)
		}
		_, _ = fmt.Fprintf(env.Stdout, "outcome: %s", run.Outcome())
		if run.Error != "" {
			_, _ = fmt.Fprintf(env.Stdout, ": %s", run.Error)
		}
		_, _ = fmt.Fprintln(env.Stdout)
		for _, w := range run.Warnings {
			_, _ = fmt.Fprintf(env.Stdout, "warning: %s\n", w)
		}
		return ExitOK, nil
	}
	if len(args) > 0 && args[0] == "list" {
		args = args[1:]
	}
	fs := pflag.NewFlagSet("dcide flow history", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	of := fs.String("flow", "", "only this flow file's runs")
	n := fs.IntP("number", "n", 20, "at most this many (0: all)")
	js := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return ExitError, usageError{Err: err}
	}
	var keep func(flow.Summary) bool
	if *of != "" {
		keep = flow.OfFlow(*of, "")
	}
	list, err := h.List(keep, *n)
	if err != nil {
		return ExitError, err
	}
	if *js {
		return ExitOK, writeJSON(env.Stdout, list, true)
	}
	if len(list) == 0 {
		_, _ = fmt.Fprintf(env.Stdout, "no runs in %s yet\n", h.Dir)
		return ExitOK, nil
	}
	tw := tabwriter.NewWriter(env.Stdout, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "id\tflow\tinputs\toutcome\tsteps\tstarted")
	for _, s := range list {
		name := s.Name
		if s.Kind == flow.RunAsk {
			name = "(ask) " + name
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\n", s.ID, name, clipText(s.Inputs, 40), s.Ended(), s.Steps, s.Started.Local().Format(time.DateTime))
	}
	return ExitOK, tw.Flush()
}

func clipText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func flowGuide(args []string, env Env) error {
	if len(args) > 1 {
		return usagef("dcide flow guide [SECTION]; the sections are %s", strings.Join(flow.GuideSections, ", "))
	}
	section := ""
	if len(args) == 1 {
		section = args[0]
	}
	text, err := flow.Guide(section)
	if err != nil {
		return usageError{Err: err}
	}
	_, err = io.WriteString(env.Stdout, text)
	return err
}

func flowExamples(args []string, env Env) error {
	dir := "dcide-examples"
	if len(args) > 1 {
		return usagef("dcide flow examples [DIR]")
	}
	if len(args) == 1 {
		dir = args[0]
	}
	for _, ex := range flow.Examples() {
		p, err := flow.CopyExample(ex.Name, dir, false)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(env.Stdout, "%s\n  %s\n  test it: dcide flow test %s\n", p, ex.Summary, filepath.Join(filepath.Dir(p), ex.Tests))
	}
	return nil
}
