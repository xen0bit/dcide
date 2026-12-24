package gui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/flow"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/progress"
	"github.com/xen0bit/dcide/internal/session"
)

// flowRunner is a runner that asks what the window asks: the model this
// window or the daemon holds, or the person at it.
func (v *flowsView) flowRunner(ctx context.Context, load func(string) (*flow.Flow, error)) (flow.Runner, error) {
	settings := v.w.settingsNow()
	asker, err := v.w.getAsker(ctx, settings)
	if err != nil {
		return flow.Runner{}, err
	}
	model := session.AskerModel(asker, settings)
	answers := assets.AnswersOf(model)
	if _, ok := asker.(humanAsker); ok {
		model, answers = humanDevice, nil
	}
	w := v.w
	in := input.Options{MinFrameSide: w.prefs.minFrameSide(), Warn: func(f string, args ...any) {
		s := fmt.Sprintf(f, args...)
		post(func() { w.warnf("%s", s) })
	}}
	return flow.Runner{Ask: session.FlowAsk(asker, engine.Options{}, in), Model: model, Answers: answers, Tokens: assets.TokensOf(model), Load: load, Input: input.Options{MinFrameSide: in.MinFrameSide}}, nil
}

// run runs the flow over the inputs tab's inputs, lighting the path as it
// goes.
func (v *flowsView) run() {
	if v.in.eachMode() {
		v.runEach()
		return
	}
	v.runScript(nil, nil, nil)
}

// ready reports whether the flow runs, and its inputs when they are the
// inputs tab's; it says what is wrong when not.
func (v *flowsView) ready(inputs bool) bool {
	if v.cancelRun != nil {
		return false
	}
	v.flushEdit()
	if err := v.problem(); err != nil {
		v.showFirstIssue()
		v.w.statusRunf("The flow does not run yet: %v", err)
		return false
	}
	if inputs {
		if msg := v.in.check(); msg != "" {
			v.bottom.Select(v.inTab)
			v.w.statusRunf("%s", msg)
			return false
		}
	}
	return true
}

// runScript runs the flow, replaying script first (a fork or a replay of
// parent); inputs nil are the inputs tab's.
func (v *flowsView) runScript(script []flow.Step, inputs []flow.Input, parent *flow.Run) {
	if !v.ready(inputs == nil) {
		return
	}
	if inputs == nil {
		inputs = v.inputs()
		if each := flow.Each(inputs); len(each) == 1 {
			inputs = each[0] // one file is each file: a node can call it the item
		}
		v.closeChart()
	}
	if len(inputs) == 0 {
		v.bottom.Select(v.inTab)
		v.w.statusRunf("Add the inputs to run the flow over: files, or text")
		return
	}
	root := ""
	if parent == nil {
		root = v.in.root()
	}
	ctx, cancel := context.WithCancel(context.Background())
	v.cancelRun = cancel
	v.busy(true)
	ctx = v.meter.begin(ctx, "starting")
	f, path := v.toRun()
	load := v.loader()
	v.pinned = -1
	v.chart.selectBar(-1)
	v.res.start(f, inputs)
	v.bottom.Select(v.resTab)
	v.clearLit()
	v.draw()
	v.w.statusRunf("Running %s…", f.Name)
	go func() {
		r, err := v.flowRunner(ctx, load)
		var run *flow.Run
		if err == nil {
			r.Script = script
			if path != "" {
				r.Base = filepath.Dir(path)
			}
			if root != "" {
				r.Base = root // a folder's files are named by their paths in it
			}
			if parent != nil {
				r.Vars = parent.Given
				if parent.Base != "" {
					r.Base = parent.Base
				}
			}
			r.OnCheckpoint = func(run *flow.Run) { _ = flow.DefaultHistory().Save(run) }
			r.OnStep = func(s flow.Step) { post(func() { v.onStep(s) }) }
			run = r.Run(ctx, f, path, inputs)
			if parent != nil {
				run.Parent = parent.ID
				run.ForkStep = len(script)
			}
			if serr := flow.DefaultHistory().Save(run); serr != nil {
				post(func() { v.w.warnf("the run was not kept in the history: %v", serr) })
			}
		}
		post(func() {
			v.cancelRun = nil
			cancel()
			v.busy(false)
			v.running = ""
			v.w.refreshStatus()
			if err != nil {
				v.res.failed(err)
				v.w.errorf("flow: %v", err)
				v.draw()
				return
			}
			v.res.show(run)
			v.light(run, 0)
			v.hist.refresh()
			if run.Error != "" {
				v.w.statusRunf("%s stopped: %s", f.Name, run.Error)
				if !run.Stopped {
					v.w.errorf("flow %s: %s", f.Name, run.Error)
				}
				return
			}
			v.w.statusRunf("%s ended %s after %d steps (%.1f s)", f.Name, flow.SummaryOf(run).Ended(), len(run.Steps), run.Seconds)
		})
	}()
}

// onStep shows a step of the run in view as it is taken.
func (v *flowsView) onStep(s flow.Step) {
	v.res.addStep(s)
	v.lit = append(v.lit, s.Node)
	if s.Prob != nil && s.Next != "" {
		v.litProb[s.Node+">"+s.Next] = *s.Prob
	}
	v.running = s.Next
	v.draw()
}

// runEach runs the flow over each file in the inputs tab on its own, a bar
// in the chart and a line in the list as each finishes.
func (v *flowsView) runEach() {
	if !v.ready(true) {
		return
	}
	each := flow.Each(v.inputs())
	ctx, cancel := context.WithCancel(context.Background())
	v.cancelRun = cancel
	v.busy(true)
	ctx = v.meter.begin(ctx, "starting")
	f, path := v.toRun()
	load := v.loader()
	v.pinned = -1
	v.in.clearAnswers()
	v.res.clear()
	v.clearLit()
	v.openChart(f, len(each))
	v.bottom.Select(v.inTab)
	v.draw()
	began := time.Now()
	batch := flow.NewID(began)
	go func() {
		r, err := v.flowRunner(ctx, load)
		failed := 0
		var pace pacer
		for i, ins := range each {
			if err != nil || ctx.Err() != nil {
				break
			}
			name := ins[0].Label()
			progress.Count(ctx, "file", i, len(each), name)
			post(func() {
				v.w.statusRunf("Running %s over %s (%d of %d)…", f.Name, name, i+1, len(each))
				if v.pinned < 0 {
					v.res.start(f, ins)
					v.clearLit()
				}
			})
			r.OnStep = func(s flow.Step) {
				post(func() {
					if v.pinned < 0 {
						v.onStep(s)
					}
				})
			}
			run := r.Run(progress.Inside(ctx), f, path, ins)
			run.Batch = batch
			if serr := flow.DefaultHistory().Save(run); serr != nil {
				post(func() { v.w.warnf("the run was not kept in the history: %v", serr) })
			}
			if run.Stopped {
				break
			}
			if run.Error != "" {
				failed++
			}
			post(func() {
				if run.Error != "" {
					v.w.errorf("%s: %s", name, run.Error)
				}
				v.chart.add(eachItem{ins[0].Path, run})
				v.setEnding(ins[0].Path, run)
			})
			pace.wait(ctx)
		}
		post(func() {
			stopped := ctx.Err() != nil
			v.cancelRun = nil
			cancel()
			v.busy(false)
			v.running = ""
			v.w.refreshStatus()
			v.hist.refresh()
			n := len(v.chart.items)
			v.chart.total = n
			v.chart.draw()
			if n == 0 {
				v.closeChart()
			}
			switch {
			case err != nil:
				v.res.failed(err)
				v.bottom.Select(v.resTab)
				v.w.errorf("flow: %v", err)
			case stopped:
				v.w.statusRunf("Stopped after %d of %d files", n, len(each))
			default:
				msg := fmt.Sprintf("Ran %s over %d files in %.1f s", f.Name, n, time.Since(began).Seconds())
				if failed > 0 {
					msg += fmt.Sprintf("; %d failed (see the log)", failed)
				}
				v.w.statusRunf("%s", msg)
			}
			if v.pinned < 0 && n > 0 {
				i := 0
				if idx := v.in.selectedIndexes(); len(idx) > 0 {
					i = max(v.itemAt(v.in.files[idx[0]].path), 0)
				}
				v.showItem(i)
			}
			v.draw()
		})
	}()
}

// setEnding shows how a file's run ended beside it in the list.
func (v *flowsView) setEnding(path string, run *flow.Run) {
	for i, f := range v.in.files {
		if f.path == path {
			end := flow.SummaryOf(run).Ended()
			if run.Error != "" {
				end = "failed"
			}
			v.in.setAnswer(i, end)
		}
	}
}

// itemAt is the chart's item for the file at path, -1 for none.
func (v *flowsView) itemAt(path string) int {
	return slices.IndexFunc(v.chart.items, func(it eachItem) bool { return path != "" && it.path == path })
}

// showItem shows the run over the chart's file i: its bar, its path on the
// graph, its steps in the Result tab.
func (v *flowsView) showItem(i int) {
	if i < 0 || i >= len(v.chart.items) {
		return
	}
	v.pinned = i
	v.chart.selectBar(i)
	run := v.chart.items[i].run
	v.res.show(run)
	v.light(run, 0)
}

// pickItem is a click on a bar: its run in the Result tab, and its file
// selected in the inputs list, when it is still there.
func (v *flowsView) pickItem(i int) {
	path := v.chart.items[i].path
	if at := slices.IndexFunc(v.in.files, func(f *inputFile) bool { return f.path == path }); at >= 0 {
		id := v.in.tv.Children("")[at]
		v.in.tv.Selection("set", id)
		v.in.tv.See(id)
	}
	v.showItem(i)
	v.bottom.Select(v.resTab)
}

// openChart shows the aggregate results of total runs of f, beside the
// graph.
func (v *flowsView) openChart(f *flow.Flow, total int) {
	v.chart.start(f, total)
	tcl("%s add %s", v.side, v.chart.frame)
	v.side.Select(v.chart.frame)
}

// closeChart puts the aggregate results away, and the endings beside the
// files.
func (v *flowsView) closeChart() {
	v.chart.items, v.pinned = nil, -1
	tcl("%s hide %s", v.side, v.chart.frame)
	v.in.clearAnswers()
}

// showBatch shows a kept run among those made with it.
func (v *flowsView) showBatch(run *flow.Run) {
	h := flow.DefaultHistory()
	list, err := h.List(flow.InBatch(run.Batch), 0)
	if err != nil {
		v.w.errorf("%v", err)
		return
	}
	slices.SortFunc(list, func(a, b flow.Summary) int { return a.Started.Compare(b.Started) })
	var items []eachItem
	at := 0
	for _, s := range list {
		r, err := h.Load(s.ID)
		if err != nil || len(r.Inputs) == 0 {
			continue
		}
		if r.ID == run.ID {
			at = len(items)
		}
		items = append(items, eachItem{r.Inputs[0].Path, r})
	}
	v.openChart(v.f, len(items))
	v.chart.items = items
	v.showItem(at)
}

func (v *flowsView) busy(on bool) {
	if on {
		v.runBtn.Configure(tk.State("disabled"))
		v.stop.Configure(tk.State("normal"))
		v.tests.runBtn.Configure(tk.State("disabled"))
		tk.Grid(v.meter.frame)
		return
	}
	v.meter.end()
	tk.GridRemove(v.meter.frame.Window)
	v.runBtn.Configure(tk.State("normal"))
	v.stop.Configure(tk.State("disabled"))
	v.tests.runBtn.Configure(tk.State("normal"))
}

func (v *flowsView) cancel() {
	if v.cancelRun != nil {
		v.cancelRun()
	}
}

// runPane is the Result tab: a run's steps, and the selected step's
// answers drawn as the Ask tab draws them.
type runPane struct {
	w *window
	v *flowsView // whose run it is; nil for an agent's, which is only watched
	// light lights a run's path up to a step.
	light  func(run *flow.Run, step int)
	idle   string // what it says with no run
	frame  *tk.Window
	head   *tk.TLabelWidget
	outs   *tk.TButtonWidget // saves a file the run made
	steps  *tree
	ans    *resultsPanel
	run    *flow.Run
	flow   *flow.Flow
	inputs []flow.Input
	live   []flow.Step // of a run going on
	// whole is the step chosen for a run just shown: seeing it leaves the
	// whole path lit.
	whole   int
	buttons []*tk.TButtonWidget
}

func newRunPane(v *flowsView, f *tk.Window) *runPane {
	return buildRunPane(&runPane{w: v.w, v: v, light: v.light, idle: "Run the flow (▶ Run, Ctrl+Enter): each step it takes shows here, with its answers."}, f)
}

// newWatchPane shows runs that are somebody else's: without the buttons.
func newWatchPane(w *window, f *tk.Window, light func(*flow.Run, int)) *runPane {
	return buildRunPane(&runPane{w: w, light: light, idle: "Each step it takes shows here, with its answers."}, f)
}

func buildRunPane(p *runPane, f *tk.Window) *runPane {
	p.frame = f
	p.head = label(f, p.idle, "Muted", tk.Wraplength("200m"), tk.Justify("left"))
	tk.Grid(p.head, tk.Row(0), tk.Column(0), tk.Sticky("we"), tk.Padx("1m"), tk.Pady("0.5m"))
	p.outs = f.TButton(tk.Txt("Save output ▾"), tk.Style("Small.TButton"), tk.Command(func() { p.saveOutput() }))
	tip(p.outs, "save a file the run made, such as a report (the flow's outputs)")
	pw := f.TPanedwindow(tk.Orient("horizontal"))
	left := pw.TFrame()
	p.steps = newTree(left.Window, "step", []string{"node", "answers", "then"}, []int{64, 100, 240, 190}, tk.Height(6))
	tk.Grid(p.steps.frame, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(left, 0, tk.Weight(1))
	tk.GridColumnConfigure(left, 0, tk.Weight(1))
	tk.Bind(p.steps.tv, "<<TreeviewSelect>>", tk.Command(func() { p.showStep() }))
	bar := left.TFrame()
	for _, b := range []struct {
		text, help string
		do         func()
	}{
		{"Fork here", "run again from the selected step: the steps before it as they were, the model asked again from it on", func() { p.fork(false) }},
		{"Edit answers…", "change the selected step's answers, and run on from them: what if the model had said no?", func() { p.fork(true) }},
		{"Save as test…", "keep these inputs, with the ending they reached, in the flow's test set", func() { p.saveAsTest() }},
		{"Copy JSON", "the whole run as JSON, as dcide flow run --json prints it", func() { p.copyJSON() }},
	} {
		if p.v == nil {
			break
		}
		bt := bar.TButton(tk.Txt(b.text), tk.Command(b.do))
		tip(bt, b.help)
		bt.Configure(tk.State("disabled"))
		p.buttons = append(p.buttons, bt)
		tk.Pack(bt, tk.Side("left"), tk.Padx("0 0.5m"))
	}
	tk.Grid(bar, tk.Row(1), tk.Column(0), tk.Sticky("w"), tk.Pady("0.5m"))
	p.ans = newAnswerPanel(p.w, pw.Window)
	pw.Add(left.Window, tk.Weight(3))
	pw.Add(p.ans.frame.Window, tk.Weight(2))
	tk.Grid(pw, tk.Row(1), tk.Column(0), tk.Columnspan(2), tk.Sticky("news"))
	tk.GridRowConfigure(f, 1, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
	return p
}

func (p *runPane) clear() {
	p.run, p.flow, p.inputs, p.live = nil, nil, nil, nil
	p.steps.clear()
	p.ans.message("", "Select a step to see its answers.")
	p.head.Configure(tk.Txt(p.idle), tk.Style("Muted.TLabel"))
	tk.GridRemove(p.outs.Window)
	p.enable(false)
}

func (p *runPane) enable(on bool) {
	state := "disabled"
	if on {
		state = "normal"
	}
	for _, b := range p.buttons {
		b.Configure(tk.State(state))
	}
}

// start clears the pane for a run beginning.
func (p *runPane) start(f *flow.Flow, inputs []flow.Input) {
	p.clear()
	p.flow, p.inputs = f, inputs
	names := make([]string, len(inputs))
	for i, in := range inputs {
		names[i] = in.Label()
	}
	p.head.Configure(tk.Txt("Running over "+strings.Join(names, ", ")+"…"), tk.Style("Muted.TLabel"))
}

func (p *runPane) addStep(s flow.Step) {
	if p.run == nil {
		p.live = append(p.live, s)
	}
	i := len(p.steps.tv.Children(""))
	id := fmt.Sprint(i)
	p.steps.add("", id, fmt.Sprint(i+1), []string{s.Node, session.AnswersLine(s), session.StepThen(s)})
	if s.Sub != nil {
		for j, ss := range s.Sub.Steps {
			p.steps.add(id, fmt.Sprintf("%s/%d", id, j), "", []string{ss.Node, session.AnswersLine(ss), session.StepThen(ss)}, "dim")
		}
	}
	for j, r := range s.Runs {
		answers, then, tag := "", "ended "+r.Outcome(), "dim"
		if a := lastAsk(r); a != nil {
			answers = session.AnswersLine(*a)
		}
		if r.Error != "" {
			then, tag = "failed: "+r.Error, "failed"
		}
		p.steps.add(id, fmt.Sprintf("%s/%d", id, j), "", []string{r.ItemName(), answers, then}, tag)
	}
	p.steps.tv.See(id)
}

// lastAsk is the last step of a run that asked something, nil for none.
func lastAsk(r *flow.Run) *flow.Step {
	for i := len(r.Steps) - 1; i >= 0; i-- {
		if r.Steps[i].Kind == flow.KindAsk {
			return &r.Steps[i]
		}
	}
	return nil
}

// show shows a finished run.
func (p *runPane) show(run *flow.Run) {
	p.run = run
	if run.Flow != nil {
		p.flow = run.Flow
	}
	p.inputs = run.Inputs
	p.steps.clear()
	for _, s := range run.Steps {
		p.addStep(s)
	}
	text := fmt.Sprintf("Ended %s after %d steps · %s · %s · %.1f s · %d tokens · run %s", run.Ending, len(run.Steps), flow.SummaryOf(run).Inputs, run.Model, run.Seconds, run.Tokens(), run.ID)
	style := "OK.TLabel"
	switch {
	case run.Stopped:
		text, style = "Stopped after "+fmt.Sprint(len(run.Steps))+" steps.", "Muted.TLabel"
	case run.Error != "":
		text, style = "Did not end: "+run.Error, "Error.TLabel"
	}
	if run.Error == "" && len(run.Warnings) > 0 {
		text, style = "⚠ "+strings.Join(run.Warnings, "\n⚠ ")+"\n"+text, "Warn.TLabel"
	}
	if run.Parent != "" {
		text += fmt.Sprintf(" · forked from %s at step %d", run.Parent, run.ForkStep)
	}
	p.head.Configure(tk.Txt(text), tk.Style(style))
	if len(run.Outputs) > 0 {
		tk.Grid(p.outs, tk.Row(0), tk.Column(1), tk.Sticky("ne"), tk.Padx("1m"), tk.Pady("0.5m"))
	} else {
		tk.GridRemove(p.outs.Window)
	}
	p.enable(true)
	if n := len(run.Steps); n > 0 {
		// The last step that asked something is the one to look at first.
		sel := n - 1
		for i := n - 1; i >= 0; i-- {
			if run.Steps[i].Kind == flow.KindAsk {
				sel = i
				break
			}
		}
		p.whole = sel
		p.steps.selectID(fmt.Sprint(sel))
	}
}

func (p *runPane) failed(err error) {
	p.head.Configure(tk.Txt(err.Error()), tk.Style("Error.TLabel"))
}

// selectedStep is the selected top-level step, -1 for none.
func (p *runPane) selectedStep() int {
	id := p.steps.selected()
	if id == "" || p.run == nil {
		return -1
	}
	top, _, _ := strings.Cut(id, "/")
	i := atoi(top)
	if i < 0 || i >= len(p.run.Steps) {
		return -1
	}
	return i
}

// showStep draws the selected step's answers, and lights the path up to it.
func (p *runPane) showStep() {
	id := p.steps.selected()
	if id == "" {
		return
	}
	top, sub, isSub := strings.Cut(id, "/")
	steps := p.stepsShown()
	i := atoi(top)
	if i >= len(steps) {
		return
	}
	s := steps[i]
	f := p.flow
	inputs := p.inputs
	if isSub && atoi(sub) < len(s.Runs) {
		r := s.Runs[atoi(sub)]
		s, f, inputs = flow.Step{Node: r.ItemName()}, nil, r.Inputs
		if a := lastAsk(r); a != nil {
			s = *a
		} else if p.run != nil {
			p.light(p.run, i+1)
		}
		if s.Kind != flow.KindAsk {
			p.ans.message(s.Node, "Its run "+endedWords(r))
			return
		}
	} else if isSub && s.Sub != nil && atoi(sub) < len(s.Sub.Steps) {
		s = s.Sub.Steps[atoi(sub)]
		f = nil
	}
	if p.run != nil {
		upTo := i + 1
		if p.v == nil && i == p.whole {
			upTo = 0
		}
		p.whole = -1
		p.light(p.run, upTo)
	}
	if s.Kind != flow.KindAsk {
		p.ans.message(s.Node, strings.Join(append([]string{stepWords(s)}, missedWords(s)...), "\n"))
		return
	}
	var qs []prompt.Named
	if f != nil {
		if n := f.Node(s.Node); n != nil {
			qs, _, _ = n.ParsedQuestions()
		}
	}
	if len(s.Questions) > 0 { // as they were asked, templates filled in
		qs, _, _ = flow.Node{Questions: s.Questions}.ParsedQuestions()
	}
	res := &engine.Result{Names: s.AnswerNames(), Answers: map[string]any{}, InputTokens: s.Tokens, Seconds: s.Seconds, Device: "step " + fmt.Sprint(i+1)}
	for k, a := range s.AnswerMap() {
		res.Answers[k] = a
	}
	var sources []input.Source
	pic := ""
	pics := 0
	for _, in := range inputs {
		var reads []string
		if f != nil {
			if n := f.Node(s.Node); n != nil {
				reads = n.Inputs
			}
		}
		if !in.ReadBy(reads) {
			continue
		}
		sources = append(sources, in.Source())
		if in.Path != "" && sniffFile(in.Path).kind == input.Image {
			pic = in.Path
			pics++
		}
	}
	if pics != 1 {
		pic = ""
	}
	p.ans.show(res, qs, sources, s.Node, pic, 0.5, false)
}

// stepsShown are the steps the list shows: the run's, or a live run's.
func (p *runPane) stepsShown() []flow.Step {
	if p.run != nil {
		return p.run.Steps
	}
	return p.live
}

// stepWords say what a step that asked nothing did.
func stepWords(s flow.Step) string {
	switch s.Kind {
	case flow.KindStart:
		return "The run began here."
	case flow.KindEnd:
		return "The run ended here: " + s.Ending + "."
	case flow.KindSet, flow.KindJQ:
		return "Set " + session.AnswersLine(s) + "."
	case flow.KindFlow:
		return "Ran a sub-flow, which ended " + session.AnswersLine(s) + "; its steps are listed under this one."
	case flow.KindEach:
		failed := 0
		for _, r := range s.Runs {
			if r.Error != "" {
				failed++
			}
		}
		text := fmt.Sprintf("Ran a flow over %d items", len(s.Runs))
		if failed > 0 {
			text += fmt.Sprintf(", %d of which failed", failed)
		}
		return text + "; each is listed under this one."
	}
	if s.Took == "otherwise" || s.Took == "next" {
		return "No branch held: went on to " + s.Next + "."
	}
	return "Went on to " + s.Next + ": " + s.Took + "."
}

// missedWords say why each branch before the one taken was not.
func missedWords(s flow.Step) []string {
	out := make([]string, len(s.Missed))
	for i, m := range s.Missed {
		out[i] = fmt.Sprintf("Not %s: %s (%s).", m.To, m.Cond, m.Got)
	}
	return out
}

func endedWords(r *flow.Run) string {
	if r.Error != "" {
		return "failed: " + r.Error
	}
	return "ended " + r.Outcome() + "."
}

// saveOutput offers the files the run made, to save one.
func (p *runPane) saveOutput() {
	if p.run == nil {
		return
	}
	m := tk.Menu(tk.Tearoff(false))
	var names []string
	for name := range p.run.Outputs {
		names = append(names, name)
	}
	for _, name := range sortedStrings(names) {
		body := p.run.Outputs[name]
		m.AddCommand(tk.Lbl(name+"…"), tk.Command(func() {
			saveFile("Save "+name, filepath.Base(name), func(path string) {
				if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
					p.w.errorf("%v", err)
					return
				}
				p.w.statusRunf("Saved %s", path)
			})
		}))
	}
	tcl("tk_popup %s [winfo pointerx .] [winfo pointery .]", m)
}

// fork runs again from the selected step, with its answers edited first
// when edit is set.
func (p *runPane) fork(edit bool) {
	i := p.selectedStep()
	if p.run == nil || i < 0 {
		p.v.w.statusRunf("Select a step first")
		return
	}
	run := p.run
	if !edit {
		script, err := flow.Fork(run, i+1, nil)
		if err != nil {
			p.v.w.warnf("%v", err)
			return
		}
		p.v.runScript(script, run.Inputs, run)
		return
	}
	s := run.Steps[i]
	if s.Kind != flow.KindAsk {
		p.v.w.statusRunf("Step %d is a %s node: only an Ask node's answers can be edited", i+1, s.Kind)
		return
	}
	var qs []prompt.Named
	if run.Flow != nil {
		if n := run.Flow.Node(s.Node); n != nil {
			qs, _, _ = n.ParsedQuestions()
		}
	}
	answerDialog("Edit the answers of step "+fmt.Sprint(i+1)+" ("+s.Node+")",
		"Change the answers, then the run goes on from them, asking the model again from the next node.", qs, s.AnswerMap(), nil,
		func(answers json.RawMessage, err error) {
			if err != nil {
				return
			}
			script, err := flow.Fork(run, i+1, answers)
			if err != nil {
				p.v.w.warnf("%v", err)
				return
			}
			p.v.runScript(script, run.Inputs, run)
		})
}

func (p *runPane) copyJSON() {
	if p.run == nil {
		return
	}
	b, err := json.MarshalIndent(p.run, "", "  ")
	if err != nil {
		return
	}
	tk.ClipboardClear()
	tk.ClipboardAppend(string(b))
	p.v.w.statusRunf("Copied the run as JSON")
}

// saveAsTest keeps the run's inputs and ending in the flow's test set.
func (p *runPane) saveAsTest() {
	run := p.run
	if run == nil || run.Error != "" {
		p.v.w.statusRunf("Run the flow to the end first: a test keeps the ending it reached")
		return
	}
	v := p.v
	if v.inSub("its tests run this one too") {
		return
	}
	if v.path == "" {
		v.w.statusRunf("Save the flow first: its test set is kept beside it")
		v.saveAs()
		return
	}
	name := "case"
	if len(run.Inputs) > 0 {
		name = strings.TrimSuffix(run.Inputs[0].Label(), filepath.Ext(run.Inputs[0].Label()))
	}
	top := tk.Toplevel()
	top.WmTitle("Save as test")
	f := top.TFrame(tk.Padding("3m"))
	tk.Grid(label(f.Window, "The test runs these inputs through the flow and passes when the run ends as expected.", "Muted", tk.Wraplength("90m")), tk.Row(0), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
	nameE := entry(f.Window, name, 24)
	expect := f.TCombobox(tk.Values(tclList(v.f.Endings())), tk.Textvariable(run.Ending), tk.Width(22))
	tip(expect, "the ending this case should reach; change it when the run went the wrong way")
	tk.Grid(label(f.Window, "Name", ""), tk.Row(1), tk.Column(0), tk.Sticky("w"), tk.Pady("1m"))
	tk.Grid(nameE, tk.Row(1), tk.Column(1), tk.Sticky("we"))
	tk.Grid(label(f.Window, "Should end", ""), tk.Row(2), tk.Column(0), tk.Sticky("w"), tk.Pady("1m"))
	tk.Grid(expect, tk.Row(2), tk.Column(1), tk.Sticky("we"))
	bar := f.TFrame()
	ok := bar.TButton(tk.Txt("Save"), tk.Style("Accent.TButton"), tk.Command(func() {
		c := flow.Case{Name: strings.TrimSpace(nameE.Textvariable()), Inputs: append([]flow.Input(nil), run.Inputs...), Expect: strings.TrimSpace(expect.Textvariable())}
		if c.Name == "" || c.Expect == "" {
			return
		}
		tk.Destroy(top)
		v.tests.addCase(c)
	}))
	cancel := bar.TButton(tk.Txt("Cancel"), tk.Command(func() { tk.Destroy(top) }))
	tk.Pack(ok, tk.Side("left"), tk.Padx("0 1m"))
	tk.Pack(cancel, tk.Side("left"))
	tk.Grid(bar, tk.Row(3), tk.Column(0), tk.Columnspan(2), tk.Sticky("e"), tk.Pady("2m 0"))
	tk.Grid(f, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.Bind(top, "<Escape>", tk.Command(func() { tk.Destroy(top) }))
	tk.Focus(nameE)
}

// historyPane is the History tab: past runs, of this flow or of everything
// (the Ask tab's too), each shown, replayed, run again or compared.
type historyPane struct {
	v     *flowsView
	list  *tree
	all   *tk.TCheckbuttonWidget
	note  *tk.TLabelWidget
	items []flow.Summary
}

func newHistoryPane(v *flowsView, f *tk.Window) *historyPane {
	h := &historyPane{v: v}
	bar := f.TFrame(tk.Padding("1m"))
	h.all = bar.TCheckbutton(tk.Txt("Every run (the Ask tab's too)"), tk.Variable(false), tk.Command(func() { h.refresh() }))
	tk.Pack(h.all, tk.Side("left"), tk.Padx("0 2m"))
	for _, b := range []struct {
		text, help string
		do         func()
	}{
		{"Show", "show the run in the Result tab, its path on the graph (or double-click)", func() { h.show() }},
		{"Replay", "run it again through the flow as it is now, with the answers it had: where the flow changed, the model is asked", func() { h.replay(false) }},
		{"Run again", "run the same inputs through the flow as it is now, asking the model afresh", func() { h.replay(true) }},
		{"Compare…", "how the selected run differs from the one in the Result tab: the path, and each step's answers", func() { h.compare() }},
		{"Delete", "remove the run from the history", func() { h.remove() }},
	} {
		bt := bar.TButton(tk.Txt(b.text), tk.Command(b.do))
		tip(bt, b.help)
		tk.Pack(bt, tk.Side("left"), tk.Padx("0 0.5m"))
	}
	tk.Grid(bar, tk.Row(0), tk.Column(0), tk.Sticky("w"))
	h.list = newTree(f, "started", []string{"flow", "inputs", "ended", "steps", "model"}, []int{150, 150, 220, 110, 50, 80}, tk.Height(6))
	tk.Grid(h.list.frame, tk.Row(1), tk.Column(0), tk.Sticky("news"))
	tk.Bind(h.list.tv, "<Double-1>", tk.Command(func() { h.show() }))
	h.note = label(f, "", "Muted", tk.Wraplength("200m"))
	tk.Grid(h.note, tk.Row(2), tk.Column(0), tk.Sticky("we"), tk.Padx("1m"))
	tk.GridRowConfigure(f, 1, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
	return h
}

func (h *historyPane) refresh() {
	var keep func(flow.Summary) bool
	if !checked(h.all.Variable()) {
		path := h.v.path
		if len(h.v.trail) > 0 {
			path = ""
		}
		keep = flow.OfFlow(path, h.v.f.Name)
	}
	items, err := flow.DefaultHistory().List(keep, 300)
	if err != nil {
		h.note.Configure(tk.Txt(err.Error()))
		return
	}
	h.items = items
	h.list.clear()
	for i, s := range items {
		name := s.Name
		if s.Kind == flow.RunAsk {
			name = "Ask: " + name
		}
		if s.Test != "" {
			name += " (test " + s.Test + ")"
		}
		if s.Batch != "" {
			name += " (each file)"
		}
		tag := ""
		switch s.Outcome {
		case "error":
			tag = "failed"
		case "stopped":
			tag = "dim"
		}
		h.list.add("", fmt.Sprint(i), s.Started.Local().Format("2006-01-02 15:04:05"), []string{name, s.Inputs, s.Ended(), fmt.Sprint(s.Steps), s.Model}, tag)
	}
	where := "this flow's runs"
	if checked(h.all.Variable()) {
		where = "every run"
	}
	if len(items) == 0 {
		h.note.Configure(tk.Txt("No runs yet: ▶ Run keeps each run here. (" + flow.DefaultHistory().Dir + ")"))
		return
	}
	h.note.Configure(tk.Txt(fmt.Sprintf("%d of %s, newest first; kept in %s", len(items), where, flow.DefaultHistory().Dir)))
}

func (h *historyPane) selected() *flow.Run {
	id := h.list.selected()
	if id == "" || atoi(id) >= len(h.items) {
		h.v.w.statusRunf("Select a run first")
		return nil
	}
	run, err := flow.DefaultHistory().Load(h.items[atoi(id)].ID)
	if err != nil {
		h.v.w.errorf("%v", err)
		return nil
	}
	return run
}

// show shows a run: an ask in the Ask tab, a flow's in the Result tab
// (opening its flow if it is another).
func (h *historyPane) show() {
	run := h.selected()
	if run == nil {
		return
	}
	if run.Kind == flow.RunAsk {
		h.v.w.ask.showRun(run)
		return
	}
	v := h.v
	if run.Path != "" && run.Path != v.path && fileExists(run.Path) {
		v.open(run.Path)
	}
	switch {
	case v.cancelRun != nil:
		v.w.statusRunf("Wait for the run to end, or stop it")
		return
	case run.Batch != "":
		v.showBatch(run)
	default:
		v.res.show(run)
		v.light(run, 0)
	}
	v.bottom.Select(v.resTab)
}

// replay runs a past run again through the flow shown: with its answers
// (asking only where the flow now goes elsewhere), or afresh.
func (h *historyPane) replay(fresh bool) {
	run := h.selected()
	if run == nil {
		return
	}
	var script []flow.Step
	if !fresh {
		script = run.Steps
	}
	h.v.runScript(script, run.Inputs, run)
}

func (h *historyPane) remove() {
	id := h.list.selected()
	if id == "" || atoi(id) >= len(h.items) {
		return
	}
	if err := flow.DefaultHistory().Delete(h.items[atoi(id)].ID); err != nil {
		h.v.w.errorf("%v", err)
	}
	h.refresh()
}

// compare shows how the selected run differs from the Result tab's.
func (h *historyPane) compare() {
	other := h.selected()
	cur := h.v.res.run
	if other == nil {
		return
	}
	if cur == nil {
		h.v.w.statusRunf("Show a run in the Result tab first (run the flow, or Show one from here), then compare another with it")
		return
	}
	lines := session.DiffLines(session.RunLines(other), session.RunLines(cur))
	top := tk.Toplevel()
	top.WmTitle("Compare runs")
	box := newTextBox(top.Window, 24, tk.Width(100), tk.Font("TkFixedFont"), tk.Wrap("none"))
	box.t.TagConfigure("del", tk.Foreground(pal.err))
	box.t.TagConfigure("add", tk.Foreground(pal.ok))
	box.appendLine(fmt.Sprintf("- %s (%s, %s)", other.ID, other.Outcome(), other.Started.Local().Format(time.DateTime)), "del")
	box.appendLine(fmt.Sprintf("+ %s (%s, %s)", cur.ID, cur.Outcome(), cur.Started.Local().Format(time.DateTime)), "add")
	box.appendLine("")
	for _, l := range lines {
		tag := ""
		switch {
		case strings.HasPrefix(l, "- "):
			tag = "del"
		case strings.HasPrefix(l, "+ "):
			tag = "add"
		}
		box.appendLine(l, tag)
	}
	box.readOnly()
	tk.Grid(box.frame, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(top, 0, tk.Weight(1))
	tk.GridColumnConfigure(top, 0, tk.Weight(1))
	tk.Bind(top, "<Escape>", tk.Command(func() { tk.Destroy(top) }))
}

// testsPane is the Tests tab: the flow's test set, NAME.tests.json beside
// it or in the flow itself, run case by case.
type testsPane struct {
	v      *flowsView
	path   string
	suite  *flow.Suite
	held   bool // the cases are in the flow, under tests
	list   *tree
	note   *tk.TLabelWidget
	runBtn *tk.TButtonWidget
	last   map[string]flow.Result
	cancel context.CancelFunc
}

func newTestsPane(v *flowsView, f *tk.Window) *testsPane {
	t := &testsPane{v: v, last: map[string]flow.Result{}}
	bar := f.TFrame(tk.Padding("1m"))
	t.runBtn = bar.TButton(tk.Txt("▶ Run tests"), tk.Style("Accent.TButton"), tk.Command(func() { t.run() }))
	tip(t.runBtn, "run every case through the flow and check its ending (dcide flow test)")
	tk.Pack(t.runBtn, tk.Side("left"), tk.Padx("0 1m"))
	for _, b := range []struct {
		text, help string
		do         func()
	}{
		{"Stop", "stop the tests", func() {
			if t.cancel != nil {
				t.cancel()
			}
		}},
		{"Use inputs", "put the selected case's inputs in the Inputs tab, to run it on its own", func() { t.useInputs() }},
		{"Show run", "show the selected case's last run in the Result tab", func() { t.showRun() }},
		{"Expect…", "change the ending the selected case should reach", func() { t.expect() }},
		{"Remove", "remove the selected case", func() { t.remove() }},
		{"Open set…", "use another test set file for this flow", func() {
			openFiles("Test set", false, []filter{{"Test sets", []string{".tests.json", ".json"}}, allFiles}, func(p []string) { t.loadFrom(p[0]) })
		}},
	} {
		bt := bar.TButton(tk.Txt(b.text), tk.Command(b.do))
		tip(bt, b.help)
		tk.Pack(bt, tk.Side("left"), tk.Padx("0 0.5m"))
	}
	tk.Grid(bar, tk.Row(0), tk.Column(0), tk.Sticky("w"))
	t.list = newTree(f, "case", []string{"inputs", "should end", "ended", "path"}, []int{140, 180, 110, 130, 300}, tk.Height(6))
	tk.Grid(t.list.frame, tk.Row(1), tk.Column(0), tk.Sticky("news"))
	tk.Bind(t.list.tv, "<Double-1>", tk.Command(func() { t.showRun() }))
	t.note = label(f, "", "Muted", tk.Wraplength("200m"), tk.Justify("left"))
	tk.Grid(t.note, tk.Row(2), tk.Column(0), tk.Sticky("we"), tk.Padx("1m"))
	tk.GridRowConfigure(f, 1, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
	return t
}

// suitePath is the test set beside a flow file: NAME.tests.json.
func suitePath(flowPath string) string {
	base := strings.TrimSuffix(strings.TrimSuffix(flowPath, ".json"), ".flow")
	return base + ".tests.json"
}

// load reads the flow's test set, if it has one.
func (t *testsPane) load() {
	t.suite, t.path, t.held, t.last = nil, "", false, map[string]flow.Result{}
	if len(t.v.trail) > 0 {
		t.fill()
		return
	}
	if t.v.path != "" {
		t.path = suitePath(t.v.path)
		if s, err := flow.LoadSuite(t.path); err == nil {
			t.suite = s
		} else if !errors.Is(err, os.ErrNotExist) {
			t.v.w.warnf("tests: %v", err)
		}
		if rep, _ := flow.DefaultHistory().LastReport(t.path); rep != nil {
			for _, r := range rep.Results {
				t.last[r.Case] = r
			}
		}
	}
	if cases := t.v.f.Tests; t.suite == nil && len(cases) > 0 {
		t.suite, t.held = &flow.Suite{Flow: filepath.Base(t.v.path), Cases: slices.Clone(cases)}, true
	}
	t.fill()
}

// testCases are the cases of the test set shown.
func (v *flowsView) testCases() []flow.Case {
	if v.tests.suite == nil {
		return nil
	}
	return v.tests.suite.Cases
}

// lend puts an agent's test set in the pane, when the flow has none of its
// own: it is written once the flow has a file and the set is changed.
func (t *testsPane) lend(s *flow.Suite) {
	if t.suite == nil && s != nil && len(s.Cases) > 0 {
		t.suite = s
		t.fill()
	}
}

// keep writes a lent test set beside the flow, now that it has a file.
func (t *testsPane) keep() {
	if t.path != "" || t.held || t.suite == nil || t.v.path == "" {
		return
	}
	p := suitePath(t.v.path)
	if fileExists(p) {
		return
	}
	t.suite.Flow = filepath.Base(t.v.path)
	if err := t.suite.Save(p); err != nil {
		t.v.w.errorf("tests: %v", err)
		return
	}
	t.v.w.infof("saved %s, the tests the agent ran", p)
}

// save writes the test set, unless it is one lent to a flow with no file.
func (t *testsPane) save() {
	if t.held {
		t.v.change()
		t.v.f.Tests = slices.Clone(t.suite.Cases)
		t.v.draw()
		return
	}
	if t.path == "" {
		return
	}
	if err := t.suite.Save(t.path); err != nil {
		t.v.w.errorf("tests: %v", err)
	}
}

func (t *testsPane) loadFrom(p string) {
	s, err := flow.LoadSuite(p)
	if err != nil {
		t.v.w.errorf("tests: %v", err)
		return
	}
	t.suite, t.path, t.held = s, p, false
	t.last = map[string]flow.Result{}
	if rep, _ := flow.DefaultHistory().LastReport(p); rep != nil {
		for _, r := range rep.Results {
			t.last[r.Case] = r
		}
	}
	t.fill()
}

func (t *testsPane) fill() {
	t.list.clear()
	if t.suite == nil || len(t.suite.Cases) == 0 {
		msg := "No tests yet. Run the flow, then Save as test in the Result tab: the inputs are kept with the ending they reached, and ▶ Run tests checks that the flow still ends that way."
		if t.v.path == "" {
			msg = "Save the flow first: its tests are kept beside it, as NAME.tests.json. " + msg
		}
		if len(t.v.trail) > 0 {
			msg = "Tests run the whole flow: go back to " + t.v.whole().Name + " for them."
		}
		t.note.Configure(tk.Txt(msg), tk.Style("Muted.TLabel"))
		return
	}
	passed, failed := 0, 0
	for i, c := range t.suite.Cases {
		names := make([]string, len(c.Inputs))
		for j, in := range c.Inputs {
			names[j] = in.Label()
		}
		got, path, tag := "", "", ""
		if r, ok := t.last[c.Name]; ok {
			got, path = r.Got, strings.Join(r.Path, " → ")
			if r.Pass {
				passed++
				tag = "ok"
				got = "✓ " + got
			} else {
				failed++
				tag = "failed"
				got = "✗ " + got
				if len(r.Failures) > 0 {
					path = strings.Join(r.Failures, "; ")
				}
			}
		}
		t.list.add("", fmt.Sprint(i), c.Name, []string{strings.Join(names, ", "), caseWants(c), got, path}, tag)
	}
	where := "in " + t.path
	if t.held {
		where = "in the flow itself"
	} else if t.path == "" {
		where = "the agent ran; they are saved with the flow"
	}
	msg := fmt.Sprintf("%d cases %s.", len(t.suite.Cases), where)
	if passed+failed > 0 {
		msg += fmt.Sprintf(" Last run: %d passed, %d failed.", passed, failed)
	}
	t.note.Configure(tk.Txt(msg), tk.Style("Muted.TLabel"))
}

// addCase adds a case to the test set, creating it beside the flow.
func (t *testsPane) addCase(c flow.Case) {
	if t.path == "" {
		t.path = suitePath(t.v.path)
	}
	if t.suite == nil {
		t.suite = &flow.Suite{Flow: filepath.Base(t.v.path)}
	}
	t.suite.AddCase(t.path, c)
	where := filepath.Base(t.path)
	if t.held {
		t.save()
		where = "the flow: save it to keep them"
	} else if err := t.suite.Save(t.path); err != nil {
		t.v.w.errorf("tests: %v", err)
		return
	}
	t.fill()
	t.v.bottom.Select(t.v.testTab)
	t.v.w.statusRunf("Saved test %s (should end %s) in %s", c.Name, c.Expect, where)
}

func (t *testsPane) selected() (int, bool) {
	id := t.list.selected()
	if id == "" || t.suite == nil || atoi(id) >= len(t.suite.Cases) {
		t.v.w.statusRunf("Select a case first")
		return 0, false
	}
	return atoi(id), true
}

func (t *testsPane) useInputs() {
	i, ok := t.selected()
	if !ok {
		return
	}
	v := t.v
	v.addInputs(flow.ResolveInputs(t.suite.Cases[i].Inputs, filepath.Dir(t.path)))
	v.bottom.Select(v.inTab)
}

func (t *testsPane) showRun() {
	i, ok := t.selected()
	if !ok {
		return
	}
	r, ok := t.last[t.suite.Cases[i].Name]
	if !ok || r.RunID == "" {
		t.v.w.statusRunf("This case has not run yet: ▶ Run tests")
		return
	}
	run, err := flow.DefaultHistory().Load(r.RunID)
	if err != nil {
		t.v.w.errorf("%v", err)
		return
	}
	t.v.res.show(run)
	t.v.light(run, 0)
	t.v.bottom.Select(t.v.resTab)
}

func (t *testsPane) expect() {
	i, ok := t.selected()
	if !ok {
		return
	}
	c := &t.suite.Cases[i]
	m := tk.Menu(tk.Tearoff(false))
	for _, e := range t.v.f.Endings() {
		m.AddCommand(tk.Lbl(e), tk.Command(func() {
			c.Expect = e
			t.save()
			t.fill()
		}))
	}
	tcl("tk_popup %s [winfo pointerx .] [winfo pointery .]", m)
}

func (t *testsPane) remove() {
	i, ok := t.selected()
	if !ok {
		return
	}
	t.suite.Cases = append(t.suite.Cases[:i], t.suite.Cases[i+1:]...)
	t.save()
	t.fill()
}

// run runs every case, filling in each as it finishes.
func (t *testsPane) run() {
	v := t.v
	if t.suite == nil || len(t.suite.Cases) == 0 || v.cancelRun != nil {
		t.fill()
		return
	}
	v.flushEdit()
	if err := v.problem(); err != nil {
		v.showFirstIssue()
		v.w.statusRunf("The flow does not run yet: %v", err)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.cancel, v.cancelRun = cancel, cancel
	v.busy(true)
	ctx = v.meter.begin(ctx, "starting")
	f, fp, sp, suite, load := v.f.Clone(), v.path, t.path, t.suite, v.loader()
	if fp == "" && sp != "" {
		fp = suite.FlowPath(sp)
	}
	prev, _ := flow.DefaultHistory().LastReport(sp)
	t.note.Configure(tk.Txt(fmt.Sprintf("Running %d cases…", len(suite.Cases))), tk.Style("Muted.TLabel"))
	go func() {
		r, err := v.flowRunner(ctx, load)
		var rep *flow.Report
		if err == nil {
			h := flow.DefaultHistory()
			rep = flow.RunSuite(ctx, suite, sp, f, fp, r, 2, func(res flow.Result, run *flow.Run) {
				if run != nil {
					_ = h.Save(run)
				}
				post(func() {
					t.last[res.Case] = res
					t.fill()
				})
			})
			if ctx.Err() == nil && sp != "" {
				_ = h.SaveReport(sp, rep)
			}
		}
		post(func() {
			t.cancel, v.cancelRun = nil, nil
			cancel()
			v.busy(false)
			v.w.refreshStatus()
			if err != nil {
				t.note.Configure(tk.Txt(err.Error()), tk.Style("Error.TLabel"))
				return
			}
			t.fill()
			msg := fmt.Sprintf("%d passed, %d failed.", rep.Passed, rep.Failed)
			for _, c := range flow.Changes(prev, rep) {
				switch {
				case c.Fixed:
					msg += fmt.Sprintf(" Fixed since last time: %s.", c.Case)
				case c.Broke:
					msg += fmt.Sprintf(" Broken since last time: %s (was %s, now %s).", c.Case, c.Was, c.Now)
				case !c.WasMissing:
					msg += fmt.Sprintf(" %s now ends %s (was %s).", c.Case, c.Now, c.Was)
				}
			}
			style := "OK.TLabel"
			if rep.Failed > 0 {
				style = "Error.TLabel"
			}
			t.note.Configure(tk.Txt(msg), tk.Style(style))
			v.w.statusRunf("Tests: %s", msg)
			v.hist.refresh()
		})
	}()
}

// caseWants is what a test case expects, in a few words.
func caseWants(c flow.Case) string {
	var parts []string
	if c.Expect != "" {
		parts = append(parts, c.Expect)
	}
	if c.ExpectError != "" {
		parts = append(parts, "an error: "+c.ExpectError)
	}
	switch n := len(c.Assert); n {
	case 0:
	case 1:
		parts = append(parts, "1 assertion")
	default:
		parts = append(parts, fmt.Sprintf("%d assertions", n))
	}
	return strings.Join(parts, ", ")
}
