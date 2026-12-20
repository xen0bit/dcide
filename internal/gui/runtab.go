package gui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/harness/deciders"
	"github.com/xen0bit/dcide/internal/harness/domains"
	"github.com/xen0bit/dcide/internal/harness/eval"
	"github.com/xen0bit/dcide/internal/harness/runs"
)

// runView is `dcide run`: a domain run over cases or a set, by a model,
// into a run folder, with each case's progress as it goes and the run's
// report once it is over.
type runView struct {
	w     *window
	frame *tk.TFrameWidget

	domain  *tk.TComboboxWidget
	summary *tk.TLabelWidget
	flagsF  *tk.TFrameWidget
	flags   map[string]*tk.TEntryWidget
	cases   *tk.TEntryWidget
	set     *tk.TEntryWidget
	model   *tk.TComboboxWidget
	out     *tk.TEntryWidget
	jobs    *tk.TSpinboxWidget
	rerun   *tk.TCheckbuttonWidget
	budget  *tk.TEntryWidget

	runBtn    *tk.TButtonWidget
	stopBtn   *tk.TButtonWidget
	progress  *tk.TProgressbarWidget
	note      *tk.TLabelWidget
	list      *tree
	report    *textBox
	cancelRun context.CancelFunc

	// lastOut is the folder of the last run started here; last its
	// report.
	lastOut string
	last    *eval.Report
	lastErr error
}

func newRunView(w *window, parent *tk.Window) *runView {
	r := &runView{w: w, frame: parent.TFrame(), flags: map[string]*tk.TEntryWidget{}}
	pw := r.frame.TPanedwindow(tk.Orient("horizontal"))
	left := pw.TFrame(tk.Padding("1m"))
	right := pw.TFrame(tk.Padding("1m"))
	pw.Add(left.Window, tk.Weight(2))
	pw.Add(right.Window, tk.Weight(5))
	tk.Grid(pw, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(r.frame, 0, tk.Weight(1))
	tk.GridColumnConfigure(r.frame, 0, tk.Weight(1))

	l := left.Window
	row := 0
	put := func(wd tk.Widget, opts ...tk.Opt) {
		tk.Grid(wd, append([]tk.Opt{tk.Row(row), tk.Column(0), tk.Columnspan(3), tk.Sticky("we"), tk.Pady("0.5m")}, opts...)...)
		row++
	}
	put(label(l, "Run a domain", "Heading"))
	put(label(l, "A decision model works through cases, step by step: each step's questions, answers and state are kept in the run folder, to replay, fork, score and compare. dcide run does the same.", "Muted", tk.Wraplength("80m"), tk.Justify("left")))

	field := func(name, help string, wd tk.Widget, browse func()) {
		lb := label(l, name, "")
		tk.Grid(lb, tk.Row(row), tk.Column(0), tk.Sticky("w"), tk.Padx("0 1m"))
		tk.Grid(wd, tk.Row(row), tk.Column(1), tk.Sticky("we"), tk.Pady("0.3m"))
		if browse != nil {
			tk.Grid(l.TButton(tk.Txt("…"), tk.Width(2), tk.Command(browse)), tk.Row(row), tk.Column(2), tk.Padx("0.5m 0"))
		}
		if help != "" {
			tip(lb, help)
			tip(wd, help)
		}
		row++
	}
	names := domainNames()
	first := ""
	if len(names) > 0 {
		first = names[0]
	}
	r.domain = combo(l, first, 24, names...)
	tk.Bind(r.domain, "<<ComboboxSelected>>", tk.Command(func() { r.domainChanged() }))
	field("Domain", "the domain the cases are of (--domain); a case's own domain when its case.json names one", r.domain, nil)
	r.summary = label(l, "", "Muted", tk.Wraplength("80m"), tk.Justify("left"))
	put(r.summary)
	r.flagsF = l.TFrame()
	put(r.flagsF)
	r.cases = entry(l, "", 30)
	field("Cases", "case folders, or a folder of them, separated by ; (dcide run CASE...)", r.cases, func() {
		chooseFolder("Case folder", func(p string) { r.cases.Configure(tk.Textvariable(p)) })
	})
	r.set = entry(l, "", 30)
	field("Set", "an eval set file: its cases, and their expected outcomes to score against (--set)", r.set, func() {
		openFiles("Eval set", false, jsonFilters, func(p []string) { r.set.Configure(tk.Textvariable(p[0])) })
	})
	r.model = l.TCombobox(tk.Values(tclList(modelSpecs)), tk.Textvariable("local"), tk.Width(24))
	field("Model", "local, human, fake/yes, typesafe/<id> or http://host:port (--model)", r.model, nil)
	keyBtn := l.TButton(tk.Txt("API key…"), tk.Command(func() { r.editKey() }))
	tip(keyBtn, "the API key of a typesafe/ or http:// model, kept in the system's keyring rather than in a file")
	tk.Grid(keyBtn, tk.Row(row-1), tk.Column(2), tk.Padx("0.5m 0"))
	r.out = entry(l, "", 30)
	field("Run folder", "where the run is written (--out); a new folder under runs/ when empty", r.out, func() {
		chooseFolder("Run folder", func(p string) { r.out.Configure(tk.Textvariable(p)) })
	})
	r.jobs = l.TSpinbox(tk.From(1), tk.To(64), tk.Width(5), tk.Textvariable("2"))
	field("Jobs", "requests in flight and cases run at once (--jobs)", r.jobs, nil)
	r.budget = entry(l, "", 8)
	field("Budget $", "stop when a remote model's cost reaches this many dollars (--budget)", r.budget, nil)
	r.rerun = l.TCheckbutton(tk.Txt("Run again cases already done (--rerun)"), tk.Variable(false))
	put(r.rerun)
	tk.GridColumnConfigure(l, 1, tk.Weight(1))

	bar := l.TFrame()
	r.runBtn = bar.TButton(tk.Txt("Run"), tk.Style("Accent.TButton"), tk.Command(func() { r.run() }))
	r.stopBtn = bar.TButton(tk.Txt("Stop"), tk.State("disabled"), tk.Command(func() { r.cancel() }))
	est := bar.TButton(tk.Txt("Estimate"), tk.Command(func() { r.estimate() }))
	tip(est, "count the requests and tokens the run would take, with a fake model in the real one's window (--estimate)")
	cmd := bar.TButton(tk.Txt("Copy command"), tk.Command(func() { r.copyCommand() }))
	for _, b := range []*tk.TButtonWidget{r.runBtn, r.stopBtn, est, cmd} {
		tk.Pack(b, tk.Side("left"), tk.Padx("0 1m"))
	}
	put(bar)

	// Right: the cases as they run, and the report.
	rt := right.Window
	head := rt.TFrame()
	r.note = label(head.Window, "No run yet.", "Muted")
	open := head.TButton(tk.Txt("Open run…"), tk.Command(func() {
		chooseFolder("Run folder", func(p string) { r.show(p) })
	}))
	trace := head.TButton(tk.Txt("Trace"), tk.Command(func() { r.openTrace() }))
	tip(trace, "step through the selected case in the Trace tab (double-click a case)")
	report := head.TButton(tk.Txt("Report…"), tk.Command(func() { r.saveReport() }))
	tip(report, "save the run's report as HTML or Markdown (dcide runs report)")
	folder := head.TButton(tk.Txt("Show folder"), tk.Command(func() {
		if r.lastOut != "" {
			if err := openFolder(r.lastOut); err != nil {
				w.errorf("%v", err)
			}
		}
	}))
	tk.Pack(r.note, tk.Side("left"), tk.Fill("x"), tk.Expand(true))
	for _, b := range []*tk.TButtonWidget{folder, report, trace, open} {
		tk.Pack(b, tk.Side("right"), tk.Padx("0.5m"))
	}
	tk.Grid(head, tk.Row(0), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	r.progress = rt.TProgressbar(tk.Mode("determinate"), tk.Maximum(1), tk.Value(0))
	tk.Grid(r.progress, tk.Row(1), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	r.list = newTree(rt, "case", []string{"status", "steps", "outcome"}, []int{180, 90, 60, 500})
	tk.Bind(r.list.tv, "<Double-1>", tk.Command(func() { r.openTrace() }))
	tk.Grid(r.list.frame, tk.Row(2), tk.Column(0), tk.Sticky("news"))
	r.report = newTextBox(rt, 12, tk.Font("TkFixedFont"), tk.Wrap("none")).readOnly()
	tk.Grid(r.report.frame, tk.Row(3), tk.Column(0), tk.Sticky("news"), tk.Pady("0.5m"))
	tk.GridRowConfigure(rt, 2, tk.Weight(3))
	tk.GridRowConfigure(rt, 3, tk.Weight(2))
	tk.GridColumnConfigure(rt, 0, tk.Weight(1))
	r.domainChanged()
	return r
}

// domainChanged shows the domain's summary and its flags.
func (r *runView) domainChanged() {
	for _, c := range tk.WinfoChildren(r.flagsF.Window) {
		tk.Destroy(c)
	}
	r.flags = map[string]*tk.TEntryWidget{}
	s, err := domains.Get(r.domain.Textvariable())
	if err != nil {
		r.summary.Configure(tk.Txt(err.Error()))
		return
	}
	text := s.Summary
	if s.Network {
		text += " (reads the network)"
	}
	r.summary.Configure(tk.Txt(text))
	for i, f := range s.Flags {
		lb := label(r.flagsF.Window, "--"+f.Name, "")
		e := entry(r.flagsF.Window, f.Default, 26)
		tip(lb, f.Usage)
		tip(e, f.Usage)
		tk.Grid(lb, tk.Row(i), tk.Column(0), tk.Sticky("w"), tk.Padx("0 1m"))
		tk.Grid(e, tk.Row(i), tk.Column(1), tk.Sticky("we"), tk.Pady("0.3m"))
		r.flags[f.Name] = e
	}
	tk.GridColumnConfigure(r.flagsF, 1, tk.Weight(1))
}

// setDomain picks a domain and fills its flags, as a case or run names
// them.
func (r *runView) setDomain(name string, flags map[string]string) {
	if name != "" {
		r.domain.Configure(tk.Textvariable(name))
		r.domainChanged()
	}
	for k, v := range flags {
		if e := r.flags[k]; e != nil {
			e.Configure(tk.Textvariable(v))
		}
	}
}

func (r *runView) flagValues() map[string]string {
	out := map[string]string{}
	for k, e := range r.flags {
		if v := strings.TrimSpace(e.Textvariable()); v != "" {
			out[k] = v
		}
	}
	return out
}

// plan is what a run is of: its folders, set and runner.
type runPlan struct {
	domain  string
	flags   map[string]string
	folders []string
	set     *runs.Set
	runner  harness.Runner
}

func (r *runView) plan() (*runPlan, error) {
	p := &runPlan{domain: r.domain.Textvariable(), flags: r.flagValues()}
	if f := strings.TrimSpace(r.set.Textvariable()); f != "" {
		s, err := runs.LoadSet(f)
		if err != nil {
			return nil, err
		}
		if m := s.Missing(); len(m) > 0 {
			return nil, fmt.Errorf("the set's cases %s are missing", strings.Join(m, ", "))
		}
		p.set, p.folders = s, s.Folders
	}
	var paths []string
	for _, c := range strings.Split(r.cases.Textvariable(), ";") {
		if c = strings.TrimSpace(c); c != "" {
			paths = append(paths, c)
		}
	}
	more, err := runs.ExpandCases(paths)
	if err != nil {
		return nil, err
	}
	p.folders = append(p.folders, more...)
	if len(p.folders) == 0 {
		return nil, fmt.Errorf("name case folders or a set")
	}
	if d := domains.DomainOfCase(p.folders[0]); d != "" && d != p.domain {
		p.domain = d
		r.setDomain(d, p.flags)
		p.flags = r.flagValues()
	}
	if p.runner, err = domains.Runner(p.domain, p.flags); err != nil {
		return nil, err
	}
	return p, nil
}

func (r *runView) outFolder(domain string) string {
	if o := strings.TrimSpace(r.out.Textvariable()); o != "" {
		return o
	}
	return filepath.Join("runs", domain+"-"+time.Now().Format("20060102-150405"))
}

func (r *runView) run() {
	if r.cancelRun != nil {
		return
	}
	p, err := r.plan()
	if err != nil {
		r.fail(err)
		return
	}
	out := r.outFolder(p.domain)
	if abs, err := filepath.Abs(out); err == nil {
		out = abs
	}
	r.out.Configure(tk.Textvariable(out))
	spec := r.model.Textvariable()
	jobs := max(atoi(r.jobs.Textvariable()), 1)
	rerun := checked(r.rerun.Variable())
	budget, _ := atof(r.budget.Textvariable())
	ctx, cancel := context.WithCancel(context.Background())
	r.cancelRun, r.lastOut, r.last, r.lastErr = cancel, out, nil, nil
	r.runBtn.Configure(tk.State("disabled"))
	r.stopBtn.Configure(tk.State("normal"))
	r.list.clear()
	for _, f := range p.folders {
		id, err := domains.CaseIDFromJSON(f)
		if err != nil {
			id = filepath.Base(f)
		}
		if !r.list.has(id) {
			r.list.add("", id, id, []string{"waiting", "", ""}, "dim")
		}
	}
	r.progress.Configure(tk.Maximum(len(p.folders)), tk.Value(0))
	r.note.Configure(tk.Txt(fmt.Sprintf("Running %d cases of %s with %s into %s", len(p.folders), p.domain, spec, out)))
	r.report.set("")
	r.w.statusRunf("Run: %s, %d cases", p.domain, len(p.folders))
	var setRef *runs.SetRef
	if p.set != nil {
		setRef = &runs.SetRef{Name: p.set.Name, File: p.set.File}
	}
	go func() {
		err := func() error {
			d, closeFn, err := r.w.openDecider(ctx, spec)
			if err != nil {
				return err
			}
			defer closeFn()
			if budget > 0 {
				d = &deciders.Budget{Decider: d, USD: budget}
			}
			done := 0
			return runs.RunCases(ctx, p.runner, p.folders, d, runs.Options{
				Out: out, Concurrency: jobs, Set: setRef, Flags: p.flags, Rerun: rerun,
				Source: runs.Source{Version: "dcide " + r.w.app.Version},
				Progress: func(e runs.Event) {
					if e.Kind != runs.EventStarted {
						done++
					}
					n := done
					post(func() { r.event(e, n) })
				},
			})
		}()
		stopped := ctx.Err() != nil
		rep, rerr := eval.Evaluate(out, p.set)
		post(func() {
			r.cancelRun = nil
			cancel()
			r.runBtn.Configure(tk.State("normal"))
			r.stopBtn.Configure(tk.State("disabled"))
			if rerr == nil {
				r.last = &rep
				r.report.set(rep.Text())
			}
			switch {
			case stopped:
				r.note.Configure(tk.Txt("Stopped; Run again goes on where it stopped."))
			case err != nil:
				r.fail(err)
			default:
				r.note.Configure(tk.Txt("Done: " + out))
				r.w.statusRunf("Run done: %s", filepath.Base(out))
			}
			r.w.cases.refreshRuns()
		})
	}()
}

// event shows one case's progress.
func (r *runView) event(e runs.Event, done int) {
	id := e.Case
	if id == "" {
		id = filepath.Base(e.Folder)
	}
	if !r.list.has(id) {
		r.list.add("", id, id, []string{"", "", ""})
	}
	switch {
	case e.Err != nil:
		r.list.update(id, id, []string{"could not run", "", e.Err.Error()}, "failed")
		r.w.warnf("%s: %v", id, e.Err)
	case e.Kind == runs.EventStarted:
		r.list.update(id, id, []string{"running", "", ""})
	case e.Result != nil:
		res := e.Result
		status, tag := "done", "ok"
		if e.Kind == runs.EventSkipped {
			status = "already done"
		}
		if res.Ended != nil && *res.Ended != "" {
			status = string(*res.Ended)
		}
		if res.Failed() {
			status, tag = "failed", "failed"
		}
		outcome := strings.ReplaceAll(string(res.Outcome), "\n", " ")
		if f := res.Failure(); f != "" {
			outcome = f
		}
		r.list.update(id, id, []string{status, fmt.Sprint(res.Steps), clip(outcome, 300)}, tag)
	}
	r.progress.Configure(tk.Value(done))
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func (r *runView) fail(err error) {
	r.lastErr = err
	r.note.Configure(tk.Txt(err.Error()), tk.Style("Error.TLabel"))
	r.w.errorf("run: %v", err)
	tk.TclAfter(6*time.Second, func() { r.note.Configure(tk.Style("Muted.TLabel")) })
}

func (r *runView) cancel() {
	if r.cancelRun != nil {
		r.cancelRun()
	}
}

// show loads a run folder that exists: its cases and report.
func (r *runView) show(out string) {
	rec, err := runs.ReadRecord(out)
	if err != nil {
		r.fail(err)
		return
	}
	r.lastOut = out
	r.out.Configure(tk.Textvariable(out))
	r.setDomain(rec.Domain, rec.Flags)
	if rec.Set != nil && rec.Set.File != "" {
		r.set.Configure(tk.Textvariable(rec.Set.File))
	}
	if rec.Model != "" {
		r.model.Configure(tk.Textvariable(rec.Model))
	}
	r.list.clear()
	results, _ := runs.ReadResults(out)
	for i := range results {
		res := results[i]
		r.list.add("", res.Case, res.Case, []string{"", "", ""})
		r.event(runs.Event{Kind: runs.EventDone, Case: res.Case, Result: &res}, i+1)
	}
	set, _ := runs.SetOfRun("", out)
	if rep, err := eval.Evaluate(out, set); err == nil {
		r.last = &rep
		r.report.set(rep.Text())
	}
	r.note.Configure(tk.Txt(fmt.Sprintf("%s: %d cases", out, len(results))))
}

func (r *runView) openTrace() {
	id := r.list.selected()
	if id == "" || r.lastOut == "" {
		return
	}
	r.w.trace.open(r.lastOut, id)
	r.w.selectView(r.w.trace.frame)
}

func (r *runView) estimate() {
	p, err := r.plan()
	if err != nil {
		r.fail(err)
		return
	}
	spec := r.model.Textvariable()
	r.note.Configure(tk.Txt("Estimating…"))
	go func() {
		ctx := context.Background()
		var est eval.Estimate
		err := func() error {
			d, closeFn, err := r.w.openDecider(ctx, spec)
			if err != nil {
				return err
			}
			window, cpt := d.Window(), d.CharsPerToken()
			closeFn()
			est, err = eval.EstimateRun(ctx, p.runner, p.folders, window, cpt, 0)
			return err
		}()
		post(func() {
			if err != nil {
				r.fail(err)
				return
			}
			r.note.Configure(tk.Txt(fmt.Sprintf("%s would ask %d requests, %d input tokens, over %d cases (%d failed)", spec, est.Requests, est.InputTokens, est.Cases, est.Failed)))
		})
	}()
}

// command is the run as a dcide command.
func (r *runView) command() string {
	parts := []string{"dcide", "run"}
	for _, c := range strings.Split(r.cases.Textvariable(), ";") {
		if c = strings.TrimSpace(c); c != "" {
			parts = append(parts, shellQuote(c))
		}
	}
	parts = append(parts, "--domain", r.domain.Textvariable())
	for k, v := range r.flagValues() {
		parts = append(parts, "--"+k, shellQuote(v))
	}
	if s := strings.TrimSpace(r.set.Textvariable()); s != "" {
		parts = append(parts, "--set", shellQuote(s))
	}
	parts = append(parts, "--model", shellQuote(r.model.Textvariable()))
	if o := strings.TrimSpace(r.out.Textvariable()); o != "" {
		parts = append(parts, "--out", shellQuote(o))
	}
	parts = append(parts, "--jobs", fmt.Sprint(max(atoi(r.jobs.Textvariable()), 1)))
	if checked(r.rerun.Variable()) {
		parts = append(parts, "--rerun")
	}
	if b := strings.TrimSpace(r.budget.Textvariable()); b != "" {
		parts = append(parts, "--budget", b)
	}
	return strings.Join(parts, " ")
}

func (r *runView) copyCommand() {
	cmd := r.command()
	tk.ClipboardClear()
	tk.ClipboardAppend(cmd)
	r.w.infof("copied: %s", cmd)
}

func (r *runView) saveReport() {
	if r.last == nil {
		return
	}
	rep := *r.last
	saveFile("Save the report", filepath.Base(r.lastOut)+".html", func(p string) {
		var text string
		var err error
		if strings.EqualFold(filepath.Ext(p), ".md") {
			text = rep.Markdown()
		} else {
			text, err = rep.HTML()
		}
		if err == nil {
			err = os.WriteFile(p, []byte(text), 0o644)
		}
		if err != nil {
			r.w.errorf("report: %v", err)
			return
		}
		r.w.infof("saved the report to %s", p)
	})
}

// editKey asks for the API key of the model spec, kept in the keyring.
func (r *runView) editKey() {
	spec, err := deciders.ParseSpec(r.model.Textvariable())
	if err != nil || !spec.Remote() {
		r.fail(fmt.Errorf("only typesafe/ and http:// models take an API key"))
		return
	}
	top := tk.Toplevel()
	top.WmTitle("API key")
	tk.WmTransient(top.Window, tk.App)
	f := top.TFrame(tk.Padding("3m"))
	tk.Grid(f, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.Grid(label(f.Window, "The API key of "+spec.String()+", kept in the system's keyring. Empty removes it; the environment's key is used then.", "", tk.Wraplength("90m")), tk.Row(0), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
	e := f.TEntry(tk.Textvariable(savedKey(spec)), tk.Width(48), tk.Show("•"))
	tk.Grid(e, tk.Row(1), tk.Column(0), tk.Columnspan(2), tk.Sticky("we"), tk.Pady("1m"))
	save := f.TButton(tk.Txt("Save"), tk.Command(func() {
		if err := saveKey(spec, strings.TrimSpace(e.Textvariable())); err != nil {
			r.w.errorf("keyring: %v", err)
		} else {
			r.w.infof("saved the API key of %s in the keyring", spec)
		}
		tk.Destroy(top)
	}))
	tk.Grid(save, tk.Row(2), tk.Column(1), tk.Sticky("e"))
	tk.Focus(e)
}

// resultLine is a case's result as one line of JSON, for the log.
func resultLine(res runs.CaseResult) string {
	b, _ := json.Marshal(res)
	return string(b)
}
