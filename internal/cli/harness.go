package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/pflag"

	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/harness/deciders"
	"github.com/xen0bit/dcide/internal/harness/domains"
	_ "github.com/xen0bit/dcide/internal/harness/domains/all" // every domain
	"github.com/xen0bit/dcide/internal/harness/domains/flow"
	"github.com/xen0bit/dcide/internal/harness/domains/judge"
	"github.com/xen0bit/dcide/internal/harness/eval"
	"github.com/xen0bit/dcide/internal/harness/runs"
	"github.com/xen0bit/dcide/internal/session"
)

const harnessUsage = `Harness (multi-step runs of a domain over case folders; switch's format):
  dcide run [CASE|FOLDER...] [flags]   run cases: each step the model answers
                           the domain's questions about its state
  dcide replay RUN CASE [--fork N -m MODEL]   run a case again from its trace,
                           or fork it after N steps under another model
  dcide runs [list] [DIR]  the run folders under DIR (default .)
  dcide runs show RUN [CASE]           a run's cases, or one case's trace
  dcide runs score RUN [--set FILE] [--json]   expected outcomes, labels,
                           calibration
  dcide runs compare RUN... [--set FILE]  runs side by side
  dcide runs report RUN [--format md|html] [-o FILE]
  dcide runs export RUN... [--set FILE --only-matched] [-o FILE]  requests
                           and answers as JSON lines, for training
  dcide domains [list]     the domains and their flags
  dcide domains new DOMAIN FOLDER [--id ID]   a case to start from
  dcide domains examples DOMAIN|all DIR     copy starter cases and sets
  dcide judge ingest INPUT OUTPUT [--id ID]   turn a task's folder (request.md,
                           rubric.json, documents/, answer/) into a case
  dcide flow check|new|svg|dot FILE    check, start, or draw a flow file

Run flags:
  -d, --domain NAME        chess, duplicates, flow, rubric-judge, wikirace
                           (default: the cases' "domain")
      --set FILE           run an eval set's cases ({"name","cases","ids"})
  -o, --out DIR            the run folder (default runs/DOMAIN-TIME); a run
                           that stopped goes on where it was
  -m, --model SPEC         who answers: local or a dcide model (d1-2B),
                           typesafe/ID, http://HOST:PORT[#MODEL], fake/yes|no|
                           first|last|random[-SEED], or human; repeat to run
                           each into OUT/<model> and compare them
  -j, --jobs N             requests in flight and cases at once (2)
      --rerun              run again cases that already have a result
      --budget USD         stop asking once the requests cost this much
      --price USD          the price of a million input tokens, for costs
      --estimate           count the requests and tokens a run would take,
                           with a fake model, and price them; ask nothing
      --window N           the model's window in tokens
      --api-key-env VAR    the variable holding the API key
      --watch              run again into a new folder when a case or the
                           domain's file changes
  Each domain's own flags (--judge, --flow, --stockfish, --texts, --wiki-api)
  are listed by dcide domains.
`

// harnessCommands are the harness's subcommands, by name.
var harnessCommands = map[string]func(ctx context.Context, args []string, env Env) error{
	"run":     runHarness,
	"replay":  runReplay,
	"runs":    runRuns,
	"domains": runDomains,
	"judge":   runJudge,
	"flow":    runFlow,
}

// domainFlagValues are every domain's own flags, registered once.
type domainFlagValues map[string]*string

func registerDomainFlags(fs *pflag.FlagSet) domainFlagValues {
	vals := domainFlagValues{}
	for _, s := range domains.All() {
		for _, f := range s.Flags {
			if _, dup := vals[f.Name]; dup {
				continue
			}
			v := new(string)
			vals[f.Name] = v
			fs.StringVar(v, f.Name, "", fmt.Sprintf("%s: %s", s.Name, f.Usage))
		}
	}
	return vals
}

// forDomain are the domain flags given, refusing those another domain has.
func (v domainFlagValues) forDomain(fs *pflag.FlagSet, name string, base map[string]string) (map[string]string, error) {
	s, err := domains.Get(name)
	if err != nil {
		return nil, err
	}
	own := map[string]bool{}
	for _, f := range s.Flags {
		own[f.Name] = true
	}
	out := map[string]string{}
	for k, val := range base {
		if own[k] {
			out[k] = val
		}
	}
	for k, p := range v {
		if f := fs.Lookup(k); f != nil && f.Changed {
			if !own[k] {
				return nil, usagef("--%s is not a flag of the %s domain", k, name)
			}
			out[k] = *p
		}
	}
	return out, nil
}

// caseFolders are the case folders that args name: a folder holding
// case.json, or a folder of such folders (or its cases/ folder).
func caseFolders(args []string) ([]string, error) {
	var out []string
	for _, a := range args {
		if _, err := os.Stat(filepath.Join(a, "case.json")); err == nil {
			out = append(out, a)
			continue
		}
		st, err := os.Stat(a)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			return nil, fmt.Errorf("%s is not a case folder", a)
		}
		found := runs.CaseFolders(a)
		if len(found) == 0 {
			found = runs.CaseFolders(filepath.Join(a, "cases"))
		}
		if len(found) == 0 {
			return nil, fmt.Errorf("%s holds no case folders (folders with a case.json)", a)
		}
		out = append(out, found...)
	}
	return out, nil
}

// modelEnv opens dcide's own model through the daemon when it is loaded.
type modelEnv struct {
	daemon, socket, device string
	offline, verbose       bool
	apiKeyEnv              string
	window                 int
	price                  float64
}

func (m *modelEnv) register(fs *pflag.FlagSet) {
	fs.StringVar(&m.daemon, "daemon", session.DaemonAuto, "auto: use the loaded model when there is one; never: load one for this run")
	fs.StringVar(&m.socket, "socket", "", "the loaded model's socket")
	fs.StringVar(&m.device, "device", "", "what dcide's own model runs on: auto, cpu, gpu, cuda, webgpu or coreml")
	fs.BoolVar(&m.offline, "offline", false, "never download; fail if the model is not cached")
	fs.BoolVarP(&m.verbose, "verbose", "v", false, "say what is loaded and where it runs")
	fs.StringVar(&m.apiKeyEnv, "api-key-env", "", "the environment variable holding the API key")
	fs.IntVar(&m.window, "window", 0, "the model's window in tokens")
	fs.Float64Var(&m.price, "price", 0, "the price in US dollars of a million input tokens")
}

func (m *modelEnv) env(ctx context.Context, env Env) deciders.Env {
	return deciders.Env{
		LocalAsker: func(model string) (session.Asker, error) {
			o := d1.OptionsFromEnv()
			if model != "" {
				o.Model = model
			}
			if m.device != "" {
				o.Device = m.device
			}
			if m.offline {
				o.Offline = true
			}
			a := asr.OptionsFromEnv()
			a.CacheDir, a.Offline = o.CacheDir, o.Offline
			s := session.Settings{D1: o, ASR: a, Daemon: m.daemon, Socket: m.socket, Verbose: m.verbose, Explicit: map[string]bool{}}
			if model != "" {
				s.Explicit["model"] = true
			}
			if m.device != "" {
				s.Explicit["device"] = true
			}
			return session.NewAsker(ctx, s, session.Openers{Open: env.Open, OpenASR: env.OpenASR}, hooks(env, m.verbose))
		},
		Human:        deciders.Terminal(env.Stdin, env.Stderr),
		APIKeyEnv:    m.apiKeyEnv,
		Window:       m.window,
		PricePerMTok: m.price,
	}
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func slug(s string) string { return strings.Trim(unsafeName.ReplaceAllString(s, "-"), "-") }

func windowOf(spec deciders.Spec, window int) int {
	if window > 0 {
		return window
	}
	switch spec.Kind {
	case deciders.KindLocal:
		return deciders.LocalWindow
	case deciders.KindTypeSafe, deciders.KindHTTP:
		return 32768
	}
	return 64000
}

func runHarness(ctx context.Context, args []string, env Env) error {
	fs := pflag.NewFlagSet("dcide run", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var (
		domain, setFile, out string
		models               []string
		jobs                 int
		rerun, estimate      bool
		watch, help          bool
		budget               float64
		menv                 modelEnv
	)
	fs.StringVarP(&domain, "domain", "d", "", "the domain")
	fs.StringVar(&setFile, "set", "", "an eval set file")
	fs.StringVarP(&out, "out", "o", "", "the run folder")
	fs.StringArrayVarP(&models, "model", "m", nil, "who answers")
	fs.IntVarP(&jobs, "jobs", "j", 2, "requests in flight")
	fs.BoolVar(&rerun, "rerun", false, "run done cases again")
	fs.BoolVar(&estimate, "estimate", false, "count and price the requests only")
	fs.BoolVar(&watch, "watch", false, "run again on change")
	fs.Float64Var(&budget, "budget", 0, "the most US dollars to spend")
	fs.BoolVarP(&help, "help", "h", false, "show this help")
	menv.register(fs)
	dflags := registerDomainFlags(fs)
	if err := fs.Parse(args); err != nil {
		return usagef("%v", err)
	}
	if help {
		_, _ = fmt.Fprint(env.Stdout, harnessUsage)
		return nil
	}
	var set *runs.Set
	var folders []string
	if setFile != "" {
		s, err := runs.LoadSet(setFile)
		if err != nil {
			return err
		}
		if m := s.Missing(); len(m) > 0 {
			return fmt.Errorf("the set's cases %s are missing", strings.Join(m, ", "))
		}
		set, folders = s, s.Folders
	}
	more, err := caseFolders(fs.Args())
	if err != nil {
		return err
	}
	folders = append(folders, more...)
	if len(folders) == 0 {
		return usagef("name the case folders to run, or --set FILE")
	}
	if domain == "" {
		domain = domains.DomainOfCase(folders[0])
		if domain == "" {
			return usagef("the cases name no domain: give --domain (%s)", strings.Join(domains.Names(), ", "))
		}
	}
	flags, err := dflags.forDomain(fs, domain, nil)
	if err != nil {
		return err
	}
	runner, err := domains.Runner(domain, flags)
	if err != nil {
		return err
	}
	if len(models) == 0 {
		models = []string{"local"}
	}
	specs := make([]deciders.Spec, len(models))
	for i, m := range models {
		if specs[i], err = deciders.ParseSpec(m); err != nil {
			return usagef("%v", err)
		}
	}
	if estimate {
		tw := tabwriter.NewWriter(env.Stdout, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "model\tcases\trequests\tinput tokens\tcost")
		for _, s := range specs {
			e, err := eval.EstimateRun(ctx, runner, folders, windowOf(s, menv.window), 3, menv.price)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t$%.4f\n", s, e.Cases, e.Requests, e.InputTokens, e.USD)
		}
		return tw.Flush()
	}
	if out == "" {
		out = filepath.Join("runs", domain+"-"+time.Now().Format("20060102-150405"))
	}
	var setRef *runs.SetRef
	if set != nil {
		setRef = &runs.SetRef{Name: set.Name, File: set.File}
	}
	once := func(out string) ([]string, error) {
		var outs []string
		for _, s := range specs {
			dir := out
			if len(specs) > 1 {
				dir = filepath.Join(out, slug(s.String()))
			}
			d, closeFn, err := deciders.Open(s, menv.env(ctx, env))
			if err != nil {
				return outs, err
			}
			if budget > 0 {
				d = &deciders.Budget{Decider: d, USD: budget}
			}
			_, _ = fmt.Fprintf(env.Stderr, "dcide: running %d cases of %s with %s into %s\n", len(folders), domain, d.Model(), dir)
			err = runs.RunCases(ctx, runner, folders, d, runs.Options{
				Out: dir, Concurrency: jobs, Set: setRef, Flags: flags, Rerun: rerun,
				Source:   runs.Source{Version: "dcide " + env.Version},
				Progress: func(e runs.Event) { _, _ = fmt.Fprintln(env.Stderr, e.Line()) },
			})
			closeFn()
			if err != nil {
				return outs, err
			}
			outs = append(outs, dir)
		}
		return outs, nil
	}
	outs, err := once(out)
	if err != nil {
		return err
	}
	if err := summarize(env, outs, set); err != nil {
		return err
	}
	if !watch {
		return nil
	}
	watched := watchedFiles(folders, flags)
	stamp := stampsOf(watched)
	for n := 2; ; n++ {
		_, _ = fmt.Fprintf(env.Stderr, "dcide: watching %d files; Ctrl-C stops\n", len(watched))
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(time.Second):
			}
			if now := stampsOf(watched); now != stamp {
				stamp = now
				break
			}
		}
		if runner, err = domains.Runner(domain, flags); err != nil {
			_, _ = fmt.Fprintf(env.Stderr, "dcide: %v\n", err)
			continue
		}
		outs, err := once(fmt.Sprintf("%s-%d", out, n))
		if err != nil {
			_, _ = fmt.Fprintf(env.Stderr, "dcide: %v\n", err)
			continue
		}
		_ = summarize(env, outs, set)
	}
}

func watchedFiles(folders []string, flags map[string]string) []string {
	var out []string
	for _, f := range folders {
		out = append(out, filepath.Join(f, "case.json"))
	}
	for _, v := range flags {
		if st, err := os.Stat(v); err == nil && !st.IsDir() {
			out = append(out, v)
		}
	}
	return out
}

func stampsOf(files []string) string {
	var b strings.Builder
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			fmt.Fprintf(&b, "%s:%d:%d;", f, st.ModTime().UnixNano(), st.Size())
		}
	}
	return b.String()
}

func summarize(env Env, outs []string, set *runs.Set) error {
	if len(outs) == 1 {
		r, err := eval.Evaluate(outs[0], set)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(env.Stdout, r.Text())
		return nil
	}
	c, err := eval.Compare(outs, set)
	if err != nil {
		return err
	}
	return writeTable(env.Stdout, c.Text())
}

func writeTable(w io.Writer, text string) error {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, text)
	return tw.Flush()
}

func runReplay(ctx context.Context, args []string, env Env) error {
	fs := pflag.NewFlagSet("dcide replay", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var (
		fork       int
		model, out string
		folder     string
		help       bool
		menv       modelEnv
	)
	fs.IntVar(&fork, "fork", -1, "repeat this many steps, then let --model answer")
	fs.StringVarP(&model, "model", "m", "", "who answers after the fork")
	fs.StringVarP(&out, "out", "o", "", "write the replay to this run folder")
	fs.StringVar(&folder, "case-folder", "", "the case folder, when it moved since the run")
	fs.BoolVarP(&help, "help", "h", false, "show this help")
	menv.register(fs)
	dflags := registerDomainFlags(fs)
	if err := fs.Parse(args); err != nil {
		return usagef("%v", err)
	}
	if help {
		_, _ = fmt.Fprint(env.Stdout, harnessUsage)
		return nil
	}
	if fs.NArg() != 2 {
		return usagef("dcide replay RUN CASE: a run folder and a case id")
	}
	runDir, id := fs.Arg(0), fs.Arg(1)
	rec, err := runs.ReadRecord(runDir)
	if err != nil {
		return err
	}
	res, err := runs.ReadResult(runDir, id)
	if err != nil {
		return err
	}
	if folder == "" {
		folder = res.Folder
	}
	if folder == "" {
		return usagef("the run does not say where case %s's folder is: give --case-folder", id)
	}
	flags, err := dflags.forDomain(fs, rec.Domain, rec.Flags)
	if err != nil {
		return err
	}
	runner, err := domains.Runner(rec.Domain, flags)
	if err != nil {
		return err
	}
	o := runs.ReplayOptions{Out: out, Source: runs.Source{Version: "dcide " + env.Version}}
	if fork >= 0 {
		if model == "" {
			return usagef("a fork needs --model, the model that answers after it")
		}
		spec, err := deciders.ParseSpec(model)
		if err != nil {
			return usagef("%v", err)
		}
		d, closeFn, err := deciders.Open(spec, menv.env(ctx, env))
		if err != nil {
			return err
		}
		defer closeFn()
		o.Fork, o.IsFork, o.Decider = fork, true, d
	}
	got, err := runs.ReplayCase(ctx, runner, folder, runs.CaseFiles(runDir, id).Trace, o)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(got, "", "  ")
	_, _ = fmt.Fprintln(env.Stdout, string(b))
	if got.Thrown != nil {
		return errors.New(*got.Thrown)
	}
	return nil
}

func loadSetFlag(file string) (*runs.Set, error) {
	if file == "" {
		return nil, nil
	}
	return runs.LoadSet(file)
}

// setOfRun is the set named by --set, else the one the run records.
func setOfRun(file, run string) (*runs.Set, error) {
	if file != "" {
		return runs.LoadSet(file)
	}
	rec, err := runs.ReadRecord(run)
	if err != nil || rec.Set == nil || rec.Set.File == "" {
		return nil, err
	}
	if _, err := os.Stat(rec.Set.File); err != nil {
		return nil, nil
	}
	return runs.LoadSet(rec.Set.File)
}

func runRuns(ctx context.Context, args []string, env Env) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		if _, ok := map[string]bool{"list": true, "show": true, "score": true, "compare": true, "report": true, "export": true}[args[0]]; ok {
			sub, args = args[0], args[1:]
		}
	}
	fs := pflag.NewFlagSet("dcide runs "+sub, pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var (
		setFile, out, format string
		asJSON, onlyMatched  bool
		depth                int
		help                 bool
	)
	fs.StringVar(&setFile, "set", "", "the eval set to score against")
	fs.StringVarP(&out, "out", "o", "", "write to this file")
	fs.StringVar(&format, "format", "md", "md or html")
	fs.BoolVar(&asJSON, "json", false, "print JSON")
	fs.BoolVar(&onlyMatched, "only-matched", false, "only the cases whose outcome was expected")
	fs.IntVar(&depth, "depth", 3, "how deep to look for run folders")
	fs.BoolVarP(&help, "help", "h", false, "show this help")
	if err := fs.Parse(args); err != nil {
		return usagef("%v", err)
	}
	if help {
		_, _ = fmt.Fprint(env.Stdout, harnessUsage)
		return nil
	}
	rest := fs.Args()
	writeOut := func(s string) error {
		if out == "" {
			_, err := fmt.Fprint(env.Stdout, s)
			return err
		}
		return os.WriteFile(out, []byte(s), 0o644)
	}
	jsonOut := func(v any) error {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		return writeOut(string(b) + "\n")
	}
	switch sub {
	case "list":
		root := "."
		if len(rest) > 0 {
			root = rest[0]
		}
		found := runs.FindRuns(root, depth)
		if asJSON {
			return jsonOut(found)
		}
		tw := tabwriter.NewWriter(env.Stdout, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "run\tdomain\tdefinition\tmodel\tcases\tfinished")
		for _, s := range found {
			fin := "running or stopped"
			if s.Record.Finished != nil {
				fin = *s.Record.Finished
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d of %d\t%s\n", s.Folder, s.Record.Domain, s.Record.Definition.Name, s.Record.Model, s.Done, s.Cases, fin)
		}
		return tw.Flush()
	case "show":
		if len(rest) == 0 || len(rest) > 2 {
			return usagef("dcide runs show RUN [CASE]")
		}
		if len(rest) == 2 {
			entries, err := runs.ReadTrace(runs.CaseFiles(rest[0], rest[1]).Trace)
			if err != nil {
				return err
			}
			if asJSON {
				return jsonOut(entries)
			}
			return writeOut(traceText(entries))
		}
		r, err := eval.Evaluate(rest[0], nil)
		if err != nil {
			return err
		}
		if asJSON {
			return jsonOut(r)
		}
		return writeOut(r.Text() + "\n")
	case "score", "report":
		if len(rest) != 1 {
			return usagef("dcide runs %s RUN", sub)
		}
		set, err := setOfRun(setFile, rest[0])
		if err != nil {
			return err
		}
		r, err := eval.Evaluate(rest[0], set)
		if err != nil {
			return err
		}
		if sub == "score" {
			if asJSON {
				return jsonOut(r)
			}
			return writeOut(r.Text() + "\n")
		}
		switch format {
		case "md", "markdown":
			return writeOut(r.Markdown())
		case "html":
			h, err := r.HTML()
			if err != nil {
				return err
			}
			return writeOut(h)
		}
		return usagef("--format is md or html, not %q", format)
	case "compare":
		if len(rest) < 2 {
			return usagef("dcide runs compare RUN RUN...")
		}
		set, err := loadSetFlag(setFile)
		if err != nil {
			return err
		}
		c, err := eval.Compare(rest, set)
		if err != nil {
			return err
		}
		if asJSON {
			return jsonOut(c)
		}
		return writeTable(env.Stdout, c.Text())
	case "export":
		if len(rest) == 0 {
			return usagef("dcide runs export RUN...")
		}
		set, err := loadSetFlag(setFile)
		if err != nil {
			return err
		}
		if onlyMatched && set == nil {
			return usagef("--only-matched needs --set, whose expected outcomes say which cases matched")
		}
		w := env.Stdout
		if out != "" {
			f, err := os.Create(out)
			if err != nil {
				return err
			}
			defer f.Close()
			w = f
		}
		n, err := eval.Export(w, rest, eval.ExportOptions{Set: set, OnlyMatched: onlyMatched})
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(env.Stderr, "dcide: %d examples\n", n)
		return nil
	}
	return usagef("no command dcide runs %s", sub)
}

// traceText is a trace as lines a person reads.
func traceText(entries []harness.Entry) string {
	var b strings.Builder
	for _, e := range entries {
		switch e.Type {
		case harness.EntryStart:
			s := e.Start
			fmt.Fprintf(&b, "start: %s %s, case %s, model %s\n", s.Domain, s.Version, s.Case, s.Model)
		case harness.EntryState:
			fmt.Fprintf(&b, "state %d: %s\n", e.Step, clipLine(string(e.State), 300))
		case harness.EntryQuestions:
			fmt.Fprintf(&b, "step %d asks %s\n", e.Step, strings.Join(e.Questions.IDs(), ", "))
		case harness.EntryAnswers:
			ids := make([]string, 0, len(e.Answers))
			for id := range e.Answers {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			for _, id := range ids {
				a := e.Answers[id]
				fmt.Fprintf(&b, "  %s: %s\n", id, answerText(a))
			}
		case harness.EntryEnded:
			fmt.Fprintf(&b, "ended: %s after %d steps %s\n", e.Ended, e.Steps, e.Error)
		case harness.EntryNote:
			fmt.Fprintf(&b, "note: %s\n", e.Message)
		case harness.EntryThrown:
			fmt.Fprintf(&b, "thrown: %s\n", e.Error)
		}
	}
	return b.String()
}

func answerText(a harness.Answer) string {
	switch a.Type {
	case harness.TypeBool:
		return fmt.Sprintf("yes %.3f", a.Probability)
	case harness.TypeChoice:
		return fmt.Sprintf("%s (%.3f)", a.Choice, a.Confidence)
	}
	return fmt.Sprintf("score %.2f", a.Score)
}

func clipLine(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func runDomains(_ context.Context, args []string, env Env) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	fs := pflag.NewFlagSet("dcide domains", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var id string
	var help bool
	fs.StringVar(&id, "id", "", "the new case's id (default: the folder's name)")
	fs.BoolVarP(&help, "help", "h", false, "show this help")
	if err := fs.Parse(args); err != nil {
		return usagef("%v", err)
	}
	if help {
		_, _ = fmt.Fprint(env.Stdout, harnessUsage)
		return nil
	}
	rest := fs.Args()
	switch sub {
	case "list":
		for _, s := range domains.All() {
			net := ""
			if s.Network {
				net = " (reads the network)"
			}
			_, _ = fmt.Fprintf(env.Stdout, "%s: %s%s\n", s.Name, s.Summary, net)
			for _, f := range s.Flags {
				def := ""
				if f.Default != "" {
					def = " (default " + f.Default + ")"
				}
				_, _ = fmt.Fprintf(env.Stdout, "    --%s %s  %s%s\n", f.Name, strings.ToUpper(f.Value), f.Usage, def)
			}
			if ex := s.ExampleCases(); len(ex) > 0 {
				_, _ = fmt.Fprintf(env.Stdout, "    examples: %s\n", strings.Join(ex, ", "))
			}
		}
		return nil
	case "new":
		if len(rest) != 2 {
			return usagef("dcide domains new DOMAIN FOLDER")
		}
		s, err := domains.Get(rest[0])
		if err != nil {
			return err
		}
		if id == "" {
			id = filepath.Base(filepath.Clean(rest[1]))
		}
		file := filepath.Join(rest[1], "case.json")
		if _, err := os.Stat(file); err == nil {
			return fmt.Errorf("%s is there already", file)
		}
		if err := os.MkdirAll(rest[1], 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(file, append(s.NewCase(id), '\n'), 0o644); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(env.Stdout, file)
		return nil
	case "examples":
		if len(rest) != 2 {
			return usagef("dcide domains examples DOMAIN|all DIR")
		}
		list := domains.All()
		if rest[0] != "all" {
			s, err := domains.Get(rest[0])
			if err != nil {
				return err
			}
			list = []domains.Setup{s}
		}
		for _, s := range list {
			written, err := s.CopyExamples(filepath.Join(rest[1], s.Name))
			if err != nil {
				return err
			}
			for _, w := range written {
				_, _ = fmt.Fprintln(env.Stdout, w)
			}
		}
		return nil
	}
	return usagef("no command dcide domains %s", sub)
}

func runJudge(ctx context.Context, args []string, env Env) error {
	if len(args) == 0 {
		return usagef("dcide judge ingest INPUT OUTPUT [--id ID]; score and compare are dcide runs score and dcide runs compare")
	}
	sub, args := args[0], args[1:]
	fs := pflag.NewFlagSet("dcide judge "+sub, pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var id, setFile string
	var asJSON bool
	fs.StringVar(&id, "id", "", "the case's id (default: the input folder's name)")
	fs.StringVar(&setFile, "set", "", "the eval set, with its labels file")
	fs.BoolVar(&asJSON, "json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return usagef("%v", err)
	}
	rest := fs.Args()
	switch sub {
	case "ingest":
		if len(rest) != 2 {
			return usagef("dcide judge ingest INPUT OUTPUT")
		}
		c, err := judge.Ingest(ctx, rest[0], rest[1], judge.IngestOptions{ID: id})
		if err != nil {
			return err
		}
		for _, f := range c.Files {
			state := fmt.Sprintf("%s, %d words, %d pages", f.Format, f.Words, len(f.Pages))
			if f.Error != nil {
				state = "could not be read: " + *f.Error
			}
			_, _ = fmt.Fprintf(env.Stderr, "%s (%s): %s\n", f.Path, f.Role, state)
			for _, w := range f.Warnings {
				_, _ = fmt.Fprintf(env.Stderr, "  warning: %s\n", w)
			}
		}
		_, _ = fmt.Fprintln(env.Stdout, filepath.Join(rest[1], "case.json"))
		return nil
	case "score", "compare":
		if setFile == "" {
			return usagef("dcide judge %s needs --set FILE with its labels", sub)
		}
		set, err := runs.LoadSet(setFile)
		if err != nil {
			return err
		}
		if sub == "score" {
			if len(rest) != 1 {
				return usagef("dcide judge score RUN --set FILE")
			}
			r, err := judge.ScoreRun(rest[0], set)
			if err != nil {
				return err
			}
			if asJSON {
				b, _ := json.MarshalIndent(r, "", "  ")
				_, _ = fmt.Fprintln(env.Stdout, string(b))
				return nil
			}
			_, _ = fmt.Fprintln(env.Stdout, r.Text())
			return nil
		}
		cs, text, err := judge.CompareRuns(rest, set)
		if err != nil {
			return err
		}
		if asJSON {
			b, _ := json.MarshalIndent(cs, "", "  ")
			_, _ = fmt.Fprintln(env.Stdout, string(b))
			return nil
		}
		_, _ = fmt.Fprintln(env.Stdout, text)
		return nil
	}
	return usagef("no command dcide judge %s", sub)
}

func runFlow(_ context.Context, args []string, env Env) error {
	if len(args) != 2 {
		return usagef("dcide flow check|new|svg|dot FILE")
	}
	sub, file := args[0], args[1]
	switch sub {
	case "new":
		if _, err := os.Stat(file); err == nil {
			return fmt.Errorf("%s is there already", file)
		}
		b, err := flow.New(strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))).Marshal()
		if err != nil {
			return err
		}
		return os.WriteFile(file, b, 0o644)
	case "check", "svg", "dot":
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		f, err := flow.Parse(b)
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		issues := f.Check()
		bad := false
		for _, i := range issues {
			bad = bad || !i.Warning
			_, _ = fmt.Fprintln(env.Stderr, i.String())
		}
		if bad {
			return fmt.Errorf("%s does not run", file)
		}
		switch sub {
		case "check":
			_, _ = fmt.Fprintf(env.Stdout, "%s: %d nodes, runs\n", file, len(f.Nodes))
		case "svg":
			_, _ = fmt.Fprint(env.Stdout, f.SVG(nil))
		case "dot":
			_, _ = fmt.Fprint(env.Stdout, f.DOT())
		}
		return nil
	}
	return usagef("no command dcide flow %s", sub)
}
