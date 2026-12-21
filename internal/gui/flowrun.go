package gui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/flow"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/session"
)

// flowRunner is a runner that asks what the window asks: the model this
// window or the daemon holds, or the person at it.
func (v *flowsView) flowRunner(ctx context.Context) (flow.Runner, error) {
	settings := v.w.settingsNow()
	asker, err := v.w.getAsker(ctx, settings)
	if err != nil {
		return flow.Runner{}, err
	}
	model := session.ModelName(settings)
	if _, ok := asker.(humanAsker); ok {
		model = humanDevice
	}
	w := v.w
	in := input.Options{MinFrameSide: w.prefs.minFrameSide(), Warn: func(f string, args ...any) {
		s := fmt.Sprintf(f, args...)
		post(func() { w.warnf("%s", s) })
	}}
	return flow.Runner{Ask: session.FlowAsk(asker, engine.Options{}, in), Model: model}, nil
}

// run runs the flow over the inputs tab's inputs, lighting the path as it
// goes.
func (v *flowsView) run() { v.runScript(nil, nil, "") }

// runScript runs the flow, replaying script first (a fork or a replay of
// parent); inputs nil are the inputs tab's.
func (v *flowsView) runScript(script []flow.Step, inputs []flow.Input, parent string) {
	if v.cancelRun != nil {
		return
	}
	v.flushEdit()
	if err := v.f.Err(); err != nil {
		v.showFirstIssue()
		v.w.statusRunf("The flow does not run yet: %v", err)
		return
	}
	if inputs == nil {
		inputs = v.inputs()
		if msg := v.in.check(); msg != "" {
			v.bottom.Select(v.inTab)
			v.w.statusRunf("%s", msg)
			return
		}
	}
	if len(inputs) == 0 {
		v.bottom.Select(v.inTab)
		v.w.statusRunf("Add the inputs to run the flow over: files, or text")
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	v.cancelRun = cancel
	v.busy(true)
	f := v.f.Clone()
	path := v.path
	v.res.start(f, inputs)
	v.bottom.Select(v.resTab)
	v.clearLit()
	v.draw()
	v.w.statusRunf("Running %s…", f.Name)
	go func() {
		r, err := v.flowRunner(ctx)
		var run *flow.Run
		if err == nil {
			r.Script = script
			r.OnStep = func(s flow.Step) {
				post(func() {
					v.res.addStep(s)
					v.lit = append(v.lit, s.Node)
					if s.Prob != nil && s.Next != "" {
						v.litProb[s.Node+">"+s.Next] = *s.Prob
					}
					v.running = s.Next
					v.draw()
				})
			}
			if path == "" {
				r.Load = func(p string) (*flow.Flow, error) { return flow.Load(p) }
			}
			run = r.Run(ctx, f, path, inputs)
			if parent != "" {
				run.Parent = parent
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
			v.w.statusRunf("%s ended %s after %d steps (%.1f s)", f.Name, run.Ending, len(run.Steps), run.Seconds)
		})
	}()
}

func (v *flowsView) busy(on bool) {
	if on {
		v.runBtn.Configure(tk.State("disabled"))
		v.stop.Configure(tk.State("normal"))
		v.tests.runBtn.Configure(tk.State("disabled"))
		return
	}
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
	v       *flowsView
	frame   *tk.Window
	head    *tk.TLabelWidget
	steps   *tree
	ans     *resultsPanel
	run     *flow.Run
	flow    *flow.Flow
	inputs  []flow.Input
	buttons []*tk.TButtonWidget
}

func newRunPane(v *flowsView, f *tk.Window) *runPane {
	p := &runPane{v: v, frame: f}
	p.head = label(f, "Run the flow (▶ Run, Ctrl+Enter): each step it takes shows here, with its answers.", "Muted", tk.Wraplength("200m"), tk.Justify("left"))
	tk.Grid(p.head, tk.Row(0), tk.Column(0), tk.Columnspan(2), tk.Sticky("we"), tk.Padx("1m"), tk.Pady("0.5m"))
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
		bt := bar.TButton(tk.Txt(b.text), tk.Command(b.do))
		tip(bt, b.help)
		bt.Configure(tk.State("disabled"))
		p.buttons = append(p.buttons, bt)
		tk.Pack(bt, tk.Side("left"), tk.Padx("0 0.5m"))
	}
	tk.Grid(bar, tk.Row(1), tk.Column(0), tk.Sticky("w"), tk.Pady("0.5m"))
	p.ans = newAnswerPanel(v.w, pw.Window)
	pw.Add(left.Window, tk.Weight(3))
	pw.Add(p.ans.frame.Window, tk.Weight(2))
	tk.Grid(pw, tk.Row(1), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(f, 1, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
	return p
}

func (p *runPane) clear() {
	p.run, p.flow, p.inputs = nil, nil, nil
	p.steps.clear()
	p.ans.message("", "Select a step to see its answers.")
	p.head.Configure(tk.Txt("Run the flow (▶ Run, Ctrl+Enter): each step it takes shows here, with its answers."), tk.Style("Muted.TLabel"))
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

func stepThen(s flow.Step) string {
	switch {
	case s.Kind == flow.KindEnd:
		return "ends: " + s.Ending
	case s.Next == "":
		return ""
	case s.Took == "next" || s.Took == "otherwise":
		return "→ " + s.Next
	}
	t := "→ " + s.Next + "  (" + s.Took
	if s.Prob != nil {
		t += fmt.Sprintf(", p=%.2f", *s.Prob)
	}
	return t + ")"
}

// answersLine is a step's answers in a few words.
func answersLine(s flow.Step) string {
	if len(s.Set) > 0 {
		var parts []string
		for _, k := range sortedKeysAny(s.Set) {
			parts = append(parts, fmt.Sprintf("%s=%v", k, s.Set[k]))
		}
		return strings.Join(parts, ", ")
	}
	m := s.AnswerMap()
	var parts []string
	for _, n := range s.AnswerNames() {
		v, err := session.Scalar(m[n])
		if err != nil {
			v = "?"
		}
		parts = append(parts, n+": "+v)
	}
	line := strings.Join(parts, ", ")
	if s.Edited {
		line = "✎ " + line
	} else if s.Replayed {
		line = "↺ " + line
	}
	return line
}

func (p *runPane) addStep(s flow.Step) {
	i := len(p.steps.tv.Children(""))
	id := fmt.Sprint(i)
	p.steps.add("", id, fmt.Sprint(i+1), []string{s.Node, answersLine(s), stepThen(s)})
	if s.Sub != nil {
		for j, ss := range s.Sub.Steps {
			p.steps.add(id, fmt.Sprintf("%s/%d", id, j), "", []string{ss.Node, answersLine(ss), stepThen(ss)}, "dim")
		}
	}
	p.steps.tv.See(id)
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
	names := make([]string, len(run.Inputs))
	for i, in := range run.Inputs {
		names[i] = in.Label()
	}
	text := fmt.Sprintf("Ended %s after %d steps · %s · %s · %.1f s · %d tokens · run %s", run.Ending, len(run.Steps), strings.Join(names, ", "), run.Model, run.Seconds, run.Tokens(), run.ID)
	style := "OK.TLabel"
	switch {
	case run.Stopped:
		text, style = "Stopped after "+fmt.Sprint(len(run.Steps))+" steps.", "Muted.TLabel"
	case run.Error != "":
		text, style = "Did not end: "+run.Error, "Error.TLabel"
	}
	if run.Parent != "" {
		text += fmt.Sprintf(" · forked from %s at step %d", run.Parent, run.ForkStep)
	}
	p.head.Configure(tk.Txt(text), tk.Style(style))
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
	if isSub && s.Sub != nil && atoi(sub) < len(s.Sub.Steps) {
		s = s.Sub.Steps[atoi(sub)]
		f = nil
	}
	if p.run != nil {
		p.v.light(p.run, i+1)
	}
	if s.Kind != flow.KindAsk {
		p.ans.message(s.Node, stepWords(s))
		return
	}
	var qs []prompt.Named
	if f != nil {
		if n := f.Node(s.Node); n != nil {
			qs, _, _ = n.ParsedQuestions()
		}
	}
	res := &engine.Result{Names: s.AnswerNames(), Answers: map[string]any{}, InputTokens: s.Tokens, Seconds: s.Seconds, Device: "step " + fmt.Sprint(i+1)}
	for k, a := range s.AnswerMap() {
		res.Answers[k] = a
	}
	var sources []input.Source
	pic := ""
	pics := 0
	for _, in := range p.inputs {
		var reads []string
		if f != nil {
			if n := f.Node(s.Node); n != nil {
				reads = n.Inputs
			}
		}
		if len(reads) > 0 && !containsStr(reads, in.Label()) {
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
	return nil
}

// stepWords say what a step that asked nothing did.
func stepWords(s flow.Step) string {
	switch s.Kind {
	case flow.KindStart:
		return "The run began here."
	case flow.KindEnd:
		return "The run ended here: " + s.Ending + "."
	case flow.KindSet:
		return "Set " + answersLine(s) + "."
	case flow.KindFlow:
		return "Ran a sub-flow, which ended " + answersLine(s) + "; its steps are listed under this one."
	}
	if s.Took == "otherwise" || s.Took == "next" {
		return "No branch held: went on to " + s.Next + "."
	}
	return "Went on to " + s.Next + ": " + s.Took + "."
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
		p.v.runScript(script, run.Inputs, run.ID)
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
			p.v.runScript(script, run.Inputs, run.ID)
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
		keep = flow.OfFlow(h.v.path, h.v.f.Name)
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
		tag := ""
		switch s.Outcome {
		case "error":
			tag = "failed"
		case "stopped":
			tag = "dim"
		}
		h.list.add("", fmt.Sprint(i), s.Started.Local().Format("2006-01-02 15:04:05"), []string{name, s.Inputs, s.Outcome, fmt.Sprint(s.Steps), s.Model}, tag)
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
	v.res.show(run)
	v.light(run, 0)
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
	h.v.runScript(script, run.Inputs, run.ID)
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
	lines := diffLines(runLines(other), runLines(cur))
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

// runLines are a run as lines to compare: a step a line, and its answers.
func runLines(r *flow.Run) []string {
	var out []string
	for i, s := range r.Steps {
		out = append(out, fmt.Sprintf("%d %s %s", i+1, s.Node, stepThen(s)))
		if l := answersLine(s); l != "" {
			out = append(out, "    "+strings.TrimLeft(l, "✎↺ "))
		}
	}
	return append(out, "outcome: "+r.Outcome())
}

// diffLines is b against a, line by line: "  " kept, "- " only in a, "+ "
// only in b.
func diffLines(a, b []string) []string {
	n, m := len(a), len(b)
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out []string
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			out = append(out, "  "+a[i])
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			out = append(out, "- "+a[i])
			i++
		default:
			out = append(out, "+ "+b[j])
			j++
		}
	}
	for ; i < n; i++ {
		out = append(out, "- "+a[i])
	}
	for ; j < m; j++ {
		out = append(out, "+ "+b[j])
	}
	return out
}

// testsPane is the Tests tab: the flow's test set, NAME.tests.json beside
// it, run case by case.
type testsPane struct {
	v      *flowsView
	path   string
	suite  *flow.Suite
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
	t.suite, t.path, t.last = nil, "", map[string]flow.Result{}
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
	t.fill()
}

func (t *testsPane) loadFrom(p string) {
	s, err := flow.LoadSuite(p)
	if err != nil {
		t.v.w.errorf("tests: %v", err)
		return
	}
	t.suite, t.path = s, p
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
			}
		}
		t.list.add("", fmt.Sprint(i), c.Name, []string{strings.Join(names, ", "), c.Expect, got, path}, tag)
	}
	msg := fmt.Sprintf("%d cases in %s.", len(t.suite.Cases), t.path)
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
	if err := t.suite.Save(t.path); err != nil {
		t.v.w.errorf("tests: %v", err)
		return
	}
	t.fill()
	t.v.bottom.Select(t.v.testTab)
	t.v.w.statusRunf("Saved test %s (should end %s) in %s", c.Name, c.Expect, filepath.Base(t.path))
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
	v.in.clear()
	v.in.state.set("")
	for _, in := range flow.ResolveInputs(t.suite.Cases[i].Inputs, filepath.Dir(t.path)) {
		if in.Path != "" {
			v.in.add(in.Path)
		} else {
			v.in.state.set(in.Text)
		}
	}
	v.in.check()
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
			if err := t.suite.Save(t.path); err != nil {
				t.v.w.errorf("tests: %v", err)
			}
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
	if err := t.suite.Save(t.path); err != nil {
		t.v.w.errorf("tests: %v", err)
	}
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
	if err := v.f.Err(); err != nil {
		v.showFirstIssue()
		v.w.statusRunf("The flow does not run yet: %v", err)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.cancel, v.cancelRun = cancel, cancel
	v.busy(true)
	f, fp, sp, suite := v.f.Clone(), v.path, t.path, t.suite
	if fp == "" {
		fp = suite.FlowPath(sp)
	}
	prev, _ := flow.DefaultHistory().LastReport(sp)
	t.note.Configure(tk.Txt(fmt.Sprintf("Running %d cases…", len(suite.Cases))), tk.Style("Muted.TLabel"))
	go func() {
		r, err := v.flowRunner(ctx)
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
			if ctx.Err() == nil {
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
