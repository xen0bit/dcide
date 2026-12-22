package gui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/activity"
	"github.com/xen0bit/dcide/internal/flow"
)

// firstPage is what the Agent tab shows with no call to show.
type firstPage struct {
	v      *agentView
	frame  *tk.TFrameWidget
	title  *tk.TLabelWidget
	text   *tk.TLabelWidget
	cmds   *tk.TFrameWidget
	sample *tk.TFrameWidget
	last   *tk.TLabelWidget
}

const agentExample = "Use dcide to find which of the pictures in photos/ show a receipt, and read each one's total."

func newFirstPage(v *agentView, parent *tk.Window) *firstPage {
	p := &firstPage{v: v, frame: parent.TFrame(tk.Padding("8m"))}
	f := p.frame.Window
	wrap := tk.Wraplength("170m")
	left := tk.Justify("left")
	p.title = label(f, "", "Heading")
	p.text = label(f, "", "", wrap, left)
	p.cmds, p.sample = f.TFrame(), f.TFrame()
	for i, c := range []string{"dcide mcp install claude", "dcide mcp install opencode"} {
		p.command(p.cmds.Window, i, c)
	}
	tk.Grid(label(p.sample.Window, "Then ask it for something like:", ""), tk.Row(0), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"), tk.Pady("2m 0"))
	p.command(p.sample.Window, 1, agentExample)
	p.last = label(f, "What it asks shows here as it asks it, and everything it makes is yours to run again, change and keep. F1 says more.", "Muted", wrap, left)
	for i, x := range []tk.Widget{p.title, p.text, p.cmds, p.sample, p.last} {
		tk.Grid(x, tk.Row(i), tk.Column(0), tk.Sticky("w"), tk.Pady("1m"))
	}
	return p
}

func (p *firstPage) command(f *tk.Window, r int, text string) {
	e := entry(f, text, 78)
	e.Configure(tk.State("readonly"), tk.Font("TkFixedFont"))
	b := f.TButton(tk.Txt("Copy"), tk.Style("Small.TButton"), tk.Command(func() {
		tk.ClipboardClear()
		tk.ClipboardAppend(text)
		p.v.w.statusRunf("Copied: %s", text)
	}))
	tk.Grid(e, tk.Row(r), tk.Column(0), tk.Sticky("w"), tk.Pady("0.5m"))
	tk.Grid(b, tk.Row(r), tk.Column(1), tk.Padx("1m"))
}

func (p *firstPage) update() {
	who := connectedAgents(p.v.snap)
	title, text := "Watch your agent work", "Give your agent dcide's tools once, in a terminal, then start it again:"
	cmds, sample := true, true
	switch {
	case p.v.state == feedOld:
		title = "The loaded model is an older dcide's"
		text = "It keeps no record of what agents ask. Unload it on the Models tab; the next question starts this version's."
		cmds, sample = false, false
	case p.v.flowsShown():
		title = "No flows yet"
		text = "Ask your agent to make one: “Write a dcide flow that decides whether a receipt can be approved, and test it on receipts/.” Every version it checks shows here, for you to run, change and keep."
		cmds, sample = false, false
	case len(who) > 0:
		title = "Connected: " + strings.Join(who, ", ")
		text = "Its first question will show here as it asks it. If the model is not loaded yet, that one takes a while: this tab says what it is waiting for."
		cmds = false
	}
	p.title.Configure(tk.Txt(title))
	p.text.Configure(tk.Txt(text))
	for f, on := range map[*tk.TFrameWidget]bool{p.cmds: cmds, p.sample: sample} {
		if on {
			tk.Grid(f)
		} else {
			tk.GridRemove(f.Window)
		}
	}
}

// agentHead is the top of every pane: what the call is, who asked, when,
// and what may be done with it.
type agentHead struct {
	frame              *tk.TFrameWidget
	title, meta, stage *tk.TLabelWidget
	bar                *tk.TFrameWidget
	n                  int
}

func newAgentHead(parent *tk.Window) *agentHead {
	h := &agentHead{frame: parent.TFrame()}
	f := h.frame.Window
	h.title = label(f, "", "Heading")
	h.meta = label(f, "", "Muted")
	h.stage = label(f, "", "Warn", tk.Wraplength("200m"), tk.Justify("left"))
	h.bar = f.TFrame()
	tk.Grid(h.title, tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(h.meta, tk.Row(1), tk.Column(0), tk.Sticky("w"))
	tk.Grid(h.stage, tk.Row(2), tk.Column(0), tk.Sticky("w"))
	tk.Grid(h.bar, tk.Row(3), tk.Column(0), tk.Sticky("w"), tk.Pady("1m"))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
	return h
}

func (h *agentHead) button(text, help, style string, do func()) *tk.TButtonWidget {
	b := h.bar.TButton(tk.Txt(text), tk.Style(style), tk.Command(do))
	tip(b, help)
	tk.Grid(b, tk.Row(0), tk.Column(h.n), tk.Padx("0 1m"))
	h.n++
	return b
}

func (h *agentHead) update(c *activity.Call) {
	h.title.Configure(tk.Txt(c.Title()))
	bits := []string{c.Session.Agent}
	if c.Session.Folder != "" {
		bits[0] += " in " + c.Session.Folder
	}
	bits = append(bits, c.Started.Local().Format(time.DateTime))
	if c.Seconds > 0 {
		bits = append(bits, fmt.Sprintf("%.1f s", c.Seconds))
	}
	if c.Model != "" {
		bits = append(bits, c.Model)
	}
	h.meta.Configure(tk.Txt(strings.Join(append(bits, c.State), " · ")))
	text, style := "", "Warn.TLabel"
	switch {
	case c.Error != "":
		text, style = c.Error, "Error.TLabel"
	case c.Stage != "":
		text = capitalize(c.Stage) + "…"
	}
	h.stage.Configure(tk.Txt(text), tk.Style(style))
	if text == "" {
		tk.GridRemove(h.stage.Window)
	} else {
		tk.Grid(h.stage)
	}
}

func enabled(on bool) tk.Opt {
	if on {
		return tk.State("normal")
	}
	return tk.State("disabled")
}

// itemKey changes when there is something new of an item to draw.
func itemKey(c *activity.Call, i int) string {
	if i < 0 || i >= len(c.Items) {
		return c.ID
	}
	it := c.Items[i]
	return fmt.Sprintf("%s/%d/%s/%d/%v", c.ID, i, it.State, len(it.Steps), len(it.Answers) > 0)
}

// agentAsk shows an ask: its answers, or what is asked until they come.
type agentAsk struct {
	v     *agentView
	frame *tk.TFrameWidget
	head  *agentHead
	res   *resultsPanel
	open  *tk.TButtonWidget
	c     *activity.Call
	drawn string
}

func newAgentAsk(v *agentView, parent *tk.Window) *agentAsk {
	p := &agentAsk{v: v, frame: parent.TFrame()}
	f := p.frame.Window
	p.head = newAgentHead(f)
	p.open = p.head.button("Open in Ask", "these questions and inputs in the Ask tab, to change and ask again", "Accent.TButton", func() { v.openAsk(p.c, 0, false) })
	p.res = newAnswerPanel(v.w, f)
	tk.Grid(p.head.frame, tk.Row(0), tk.Column(0), tk.Sticky("we"))
	tk.Grid(p.res.frame, tk.Row(1), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(f, 1, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
	return p
}

func (p *agentAsk) update(c *activity.Call) {
	p.c = c
	p.head.update(c)
	p.open.Configure(enabled(len(c.Items) > 0))
	key := itemKey(c, 0)
	if key == p.drawn {
		return
	}
	p.drawn = key
	if len(c.Items) == 0 {
		p.res.message("", "It asked nothing.")
		return
	}
	p.v.drawItem(p.res, c, c.Items[0])
}

// agentEach shows an ask_each: its inputs as they are answered, and the
// answers of one of them.
type agentEach struct {
	v      *agentView
	frame  *tk.TFrameWidget
	head   *agentHead
	bar    *tk.TProgressbarWidget
	count  *tk.TLabelWidget
	filter *tk.TComboboxWidget
	list   *tree
	res    *resultsPanel

	c       *activity.Call
	names   []string // the questions'
	filters []rowFilter
	by      rowFilter
	rows    []row
	sel     int
	chosen  bool   // by the user; until then the last answered is shown
	answer  string // the itemKey drawn
}

func newAgentEach(v *agentView, parent *tk.Window) *agentEach {
	p := &agentEach{v: v, frame: parent.TFrame()}
	f := p.frame.Window
	p.head = newAgentHead(f)
	p.head.button("Open all in Ask", "these questions about every input, in the Ask tab, to change and ask again", "Accent.TButton", func() { v.openAsk(p.c, 0, true) })
	p.head.button("Open this one in Ask", "these questions about the row selected, in the Ask tab", "TButton", func() { v.openAsk(p.c, p.sel, false) })
	tk.Grid(p.head.frame, tk.Row(0), tk.Column(0), tk.Sticky("we"))
	line := f.TFrame()
	p.bar = line.TProgressbar(tk.Length(160), tk.Maximum(1000))
	p.count = label(line.Window, "", "Muted")
	p.filter = combo(line.Window, everyAnswer, 26, everyAnswer)
	tip(p.filter, "which inputs are listed")
	tk.Bind(p.filter, "<<ComboboxSelected>>", tk.Command(func() { p.refilter() }))
	tk.Grid(p.bar, tk.Row(0), tk.Column(0), tk.Padx("0 2m"))
	tk.Grid(p.count, tk.Row(0), tk.Column(1), tk.Sticky("w"))
	tk.Grid(label(line.Window, "Show", ""), tk.Row(0), tk.Column(2), tk.Padx("1m"))
	tk.Grid(p.filter, tk.Row(0), tk.Column(3))
	tk.GridColumnConfigure(line, 1, tk.Weight(1))
	tk.Grid(line, tk.Row(1), tk.Column(0), tk.Sticky("we"), tk.Pady("0 1m"))
	pw := f.TPanedwindow(tk.Orient("horizontal"))
	left := pw.TFrame()
	p.list = newTree(left.Window, "input", nil, []int{200}, tk.Height(12))
	tk.Grid(p.list.frame, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(left, 0, tk.Weight(1))
	tk.GridColumnConfigure(left, 0, tk.Weight(1))
	tk.Bind(p.list.tv, "<<TreeviewSelect>>", tk.Command(func() { p.picked() }))
	p.res = newAnswerPanel(v.w, pw.Window)
	pw.Add(left.Window, tk.Weight(1))
	pw.Add(p.res.frame.Window, tk.Weight(1))
	tk.Grid(pw, tk.Row(2), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(f, 2, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
	return p
}

func (p *agentEach) update(c *activity.Call) {
	was := p.c
	p.c = c
	p.head.update(c)
	if was == nil || was.ID != c.ID {
		p.sel, p.chosen, p.answer = 0, false, ""
		p.names = activity.Names(c.Questions)
		p.filters = rowFilters(c)
		p.by = p.filters[0]
		labels := make([]string, len(p.filters))
		for i, f := range p.filters {
			labels[i] = f.label
		}
		p.filter.Configure(tk.Values(tclList(labels)), tk.Textvariable(everyAnswer))
		p.list.clear()
		p.rows = nil
		p.list.columns(p.names, 120)
	} else if !p.chosen && !c.Over() {
		for i, it := range slices.Backward(c.Items) {
			if it.Over() && !was.Items[i].Over() {
				p.sel = i
				break
			}
		}
	}
	p.draw()
}

func (p *agentEach) draw() {
	c := p.c
	over, failed := 0, 0
	var rows []row
	for i, it := range c.Items {
		if it.Over() {
			over++
		}
		if it.State == activity.Failed {
			failed++
		}
		if !p.by.fits(it, 0.5) {
			continue
		}
		cells := answerCells(it, p.names)
		if it.Error != "" && len(cells) > 0 {
			cells[0] = it.Error
		}
		name := it.Name
		if name == "" {
			name = fmt.Sprint(i + 1)
		}
		rows = append(rows, row{id: fmt.Sprint(i), text: agentMarks[it.State] + " " + name, values: cells, tag: agentTags[it.State]})
	}
	p.rows = p.list.sync(p.rows, rows)
	text := fmt.Sprintf("%d of %d done", over, len(c.Items))
	if failed > 0 {
		text += fmt.Sprintf(" · %d failed", failed)
	}
	if p.by.label != everyAnswer {
		text += fmt.Sprintf(" · %d shown", len(rows))
	}
	p.count.Configure(tk.Txt(text))
	p.bar.Configure(tk.Value(1000 * over / max(1, len(c.Items))))
	if c.Over() {
		tk.GridRemove(p.bar.Window)
	} else {
		tk.Grid(p.bar)
	}
	p.list.choose(fmt.Sprint(p.sel))
	if key := itemKey(c, p.sel); key != p.answer {
		p.answer = key
		p.v.drawItem(p.res, c, c.Items[p.sel])
	}
}

func (p *agentEach) picked() {
	id := p.list.selected()
	if id == "" || atoi(id) == p.sel || atoi(id) >= len(p.c.Items) {
		return
	}
	p.sel, p.chosen = atoi(id), true
	p.draw()
}

func (p *agentEach) refilter() {
	want := p.filter.Textvariable()
	if i := slices.IndexFunc(p.filters, func(f rowFilter) bool { return f.label == want }); i >= 0 {
		p.by = p.filters[i]
	}
	// What is selected is among what is shown.
	if !p.by.fits(p.c.Items[p.sel], 0.5) {
		if i := slices.IndexFunc(p.c.Items, func(it activity.Item) bool { return p.by.fits(it, 0.5) }); i >= 0 {
			p.sel, p.chosen = i, true
		}
	}
	p.draw()
}

// agentFlow shows the flows of a check, a run or a test: the graph, with
// what is wrong or the path taken, and under it the cases and the steps.
type agentFlow struct {
	v      *agentView
	frame  *tk.TFrameWidget
	head   *agentHead
	pick   *tk.TComboboxWidget
	saved  *tk.TLabelWidget
	issues *tk.TFrameWidget
	marks  []*tk.TButtonWidget
	graph  graph
	cases  *tree
	casesF *tk.TFrameWidget
	pane   *tk.TPanedwindowWidget
	steps  *runPane
	again  *tk.TButtonWidget
	path   *tk.TButtonWidget
	btns   []*tk.TButtonWidget

	c      *activity.Call
	at     int // the flow shown, in Call.Flows
	sel    int // the item shown, -1 for none
	chosen bool
	rows   []row
	drawn  string // the itemKey drawn
	live   int    // steps shown of a run going on, -1 when none is
}

func newAgentFlow(v *agentView, parent *tk.Window) *agentFlow {
	p := &agentFlow{v: v, frame: parent.TFrame(), graph: newGraph(), sel: -1, live: -1}
	f := p.frame.Window
	p.head = newAgentHead(f)
	open := func(then string) func() { return func() { v.openFlow(p.c, p.at, p.sel, then) } }
	p.again = p.head.button("▶ Run again", "run this flow on the same inputs, as your own run, in the Flows tab", "Accent.TButton", open("run"))
	p.btns = []*tk.TButtonWidget{
		p.head.button("Run on other inputs…", "open it in the Flows tab with its inputs, to swap them before running", "TButton", open("inputs")),
		p.head.button("Open in Flows", "the whole editor, with this flow, its inputs, its tests and this run: change it, fork the run, save it", "TButton", open("")),
		p.head.button("Copy flow JSON", "the flow as NAME.flow.json has it", "TButton", func() {
			tk.ClipboardClear()
			tk.ClipboardAppend(flowText(p.doc().Flow))
			v.w.statusRunf("Copied the flow: paste it to the agent, or save it as %s.flow.json", p.doc().Name)
		}),
	}
	p.path = p.head.button("Copy path", "where the flow's file is", "TButton", func() {
		tk.ClipboardClear()
		tk.ClipboardAppend(p.doc().Path)
		v.w.statusRunf("Copied: %s", p.doc().Path)
	})
	tk.Grid(p.head.frame, tk.Row(0), tk.Column(0), tk.Sticky("we"))

	line := f.TFrame()
	p.pick = combo(line.Window, "", 34, "")
	tip(p.pick, "which of the call's flows is shown")
	tk.Bind(p.pick, "<<ComboboxSelected>>", tk.Command(func() {
		if i := atoi(tcl("%s current", p.pick)); i >= 0 && i != p.at {
			p.setFlow(i)
			p.draw()
		}
	}))
	p.saved = label(line.Window, "", "Muted")
	tk.Grid(p.pick, tk.Row(0), tk.Column(0), tk.Padx("0 2m"))
	tk.Grid(p.saved, tk.Row(0), tk.Column(1), tk.Sticky("w"))
	p.graph.zoomL = label(line.Window, "", "Muted")
	fit := line.TButton(tk.Txt("Fit"), tk.Style("Small.TButton"), tk.Command(func() { p.graph.fit() }))
	tip(fit, "fit the flow in the view; the middle button drags it and Ctrl+wheel zooms")
	tk.Grid(p.graph.zoomL, tk.Row(0), tk.Column(2), tk.Padx("1m"))
	tk.Grid(fit, tk.Row(0), tk.Column(3))
	tk.GridColumnConfigure(line, 1, tk.Weight(1))
	tk.Grid(line, tk.Row(1), tk.Column(0), tk.Sticky("we"))
	p.issues = f.TFrame()
	tk.Grid(p.issues, tk.Row(2), tk.Column(0), tk.Sticky("we"))

	p.pane = f.TPanedwindow(tk.Orient("vertical"))
	gf := p.pane.TFrame()
	p.graph.redraw = p.graph.paint
	p.graph.build(gf.Window, 0)
	tk.GridRowConfigure(gf, 0, tk.Weight(1))
	tk.GridColumnConfigure(gf, 0, tk.Weight(1))
	restyle = append(restyle, p.graph.paint)
	tk.Bind(p.graph.c, "<ButtonPress-1>", tk.Command(func(e *tk.Event) {
		if p.graph.f != nil {
			id, _, _, _ := p.graph.at(e)
			p.pickNode(id)
		}
	}))
	p.casesF = p.pane.TFrame()
	p.cases = newTree(p.casesF.Window, "case", []string{"of", "should end", "ended"}, []int{150, 200, 120, 160}, tk.Height(4))
	tk.Grid(p.cases.frame, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(p.casesF, 0, tk.Weight(1))
	tk.GridColumnConfigure(p.casesF, 0, tk.Weight(1))
	tk.Bind(p.cases.tv, "<<TreeviewSelect>>", tk.Command(func() {
		if id := p.cases.selected(); id != "" && atoi(id) != p.sel && atoi(id) < len(p.c.Items) {
			p.sel, p.chosen = atoi(id), true
			p.draw()
		}
	}))
	sf := p.pane.TFrame()
	p.steps = newWatchPane(v.w, sf.Window, p.graph.light)
	p.pane.Add(gf.Window, tk.Weight(3))
	p.pane.Add(p.casesF.Window, tk.Weight(1))
	p.pane.Add(sf.Window, tk.Weight(3))
	tk.Grid(p.pane, tk.Row(3), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(f, 3, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
	return p
}

func (p *agentFlow) doc() activity.Flow { return p.c.Flows[p.at] }

// update shows c, and of its flows the one at place, unless that is -1.
func (p *agentFlow) update(c *activity.Call, place int) {
	fresh := p.c == nil || p.c.ID != c.ID || place >= 0 && place != p.at
	p.c = c
	p.head.update(c)
	if fresh {
		names := make([]string, len(c.Flows))
		for i, f := range c.Flows {
			names[i] = f.Name
			if !f.Runs() {
				names[i] += " ✗"
			}
		}
		p.pick.Configure(tk.Values(tclList(names)))
		if len(names) > 1 {
			tk.Grid(p.pick)
		} else {
			tk.GridRemove(p.pick.Window)
		}
		p.showCases(c.Tool == "flow_test")
		p.setFlow(max(place, 0))
	}
	p.draw()
}

// showCases has the pane of test cases there or not.
func (p *agentFlow) showCases(on bool) {
	there := strings.Contains(tcl("%s panes", p.pane), p.casesF.String())
	switch {
	case on && !there:
		tcl("%s insert 1 %s -weight 1", p.pane, p.casesF)
	case !on && there:
		tcl("%s forget %s", p.pane, p.casesF)
	}
}

// setFlow shows the flow at place i, and none of its runs yet.
func (p *agentFlow) setFlow(i int) {
	p.at, p.sel, p.chosen, p.drawn, p.live = i, -1, false, "", -1
	d := p.doc()
	tcl("%s current %d", p.pick, i)
	saved := "not saved to a file: it goes when the model is unloaded, unless one of you saves it"
	if d.Path != "" {
		saved = d.Path
	}
	if d.Flow == nil {
		saved = ""
	}
	p.saved.Configure(tk.Txt(saved))
	p.again.Configure(enabled(d.Runs()))
	for _, b := range p.btns {
		b.Configure(enabled(d.Flow != nil))
	}
	p.path.Configure(enabled(d.Path != ""))

	for _, b := range p.marks {
		tk.Destroy(b)
	}
	p.marks = nil
	mark := func(text, node string) {
		b := p.issues.TButton(tk.Txt(text), tk.Style("Toolbutton"), tk.Command(func() { p.pickNode(node) }))
		tk.Grid(b, tk.Row(len(p.marks)), tk.Column(0), tk.Sticky("w"))
		p.marks = append(p.marks, b)
	}
	if d.Error != "" {
		mark("✗ "+d.Error, "")
	}
	p.graph.bad = map[string]bool{}
	for n, is := range d.Issues {
		if !is.Warning && is.Node != "" {
			p.graph.bad[is.Node] = true
		}
		if n == 5 {
			mark(fmt.Sprintf("… and %d more", len(d.Issues)-n), "")
		} else if n < 5 {
			sign, node := "✗ ", ""
			if is.Warning {
				sign = "! "
			}
			if is.Node != "" {
				node = is.Node + ": "
			}
			mark(sign+node+is.Message, is.Node)
		}
	}
	if len(p.marks) == 0 {
		tk.GridRemove(p.issues.Window)
	} else {
		tk.Grid(p.issues)
	}
	p.graph.f = nil
	if d.Flow != nil {
		p.graph.f = d.Flow.Clone()
		p.graph.f.Layout(false)
	}
	p.graph.sel = ""
	p.graph.clearLit()
	p.graph.fit()
	tk.TclAfter(150*time.Millisecond, func() {
		if !p.graph.moved {
			p.graph.fit()
		}
	})
	p.steps.clear()
	if len(p.c.Items) == 0 {
		p.steps.head.Configure(tk.Txt("It was checked, not run."))
	}
}

// choose is the run to show: the one going on, until the user picks one.
func (p *agentFlow) choose() {
	if p.sel >= 0 && (p.chosen || p.c.Over() && p.drawn != "") {
		return
	}
	first, last, going := -1, -1, -1
	for i, it := range p.c.Items {
		if it.Flow != p.at {
			continue
		}
		if first < 0 {
			first = i
		}
		if it.State == activity.Running && going < 0 {
			going = i
		}
		if it.Over() {
			last = i
		}
	}
	p.sel = max(going, -1)
	if p.sel < 0 {
		p.sel = last
	}
	if p.sel < 0 {
		p.sel = first
	}
}

func (p *agentFlow) draw() {
	p.choose()
	c := p.c
	if c.Tool == "flow_test" {
		var rows []row
		for i, it := range c.Items {
			if it.Flow != p.at {
				continue
			}
			names := make([]string, len(it.Inputs))
			for j, x := range it.Inputs {
				names[j] = c.Inputs[x].Name
			}
			mark, tag, ended := agentMarks[it.State], agentTags[it.State], it.Ending
			if it.Over() {
				mark, tag = "✗", "failed"
				if it.Pass {
					mark, tag = "✓", "ok"
				}
			}
			if it.Error != "" {
				ended = it.Error
			}
			rows = append(rows, row{id: fmt.Sprint(i), text: mark + " " + it.Name, values: []string{strings.Join(names, ", "), it.Expect, ended}, tag: tag})
		}
		p.rows = p.cases.sync(p.rows, rows)
		p.cases.choose(fmt.Sprint(p.sel))
	}
	p.drawRun()
}

// drawRun shows the run's steps as they come, adding to those drawn, and
// its path on the graph.
func (p *agentFlow) drawRun() {
	key := itemKey(p.c, p.sel)
	if p.sel < 0 || key == p.drawn {
		return
	}
	same := strings.HasPrefix(p.drawn, fmt.Sprintf("%s/%d/", p.c.ID, p.sel))
	p.drawn = key
	it := p.c.Items[p.sel]
	run := p.c.Run(it)
	if run == nil {
		return
	}
	run.Inputs = p.v.have(p.c, it.Inputs)
	run.Flow = p.graph.f
	if it.Over() {
		p.live = -1
		p.steps.show(run)
		p.graph.light(run, 0)
		return
	}
	if !same || p.live < 0 {
		p.steps.start(run.Flow, run.Inputs)
		p.live = 0
	}
	for i := p.live; i < len(run.Steps); i++ {
		p.steps.addStep(run.Steps[i])
		if run.Steps[i].Kind == flow.KindAsk {
			p.steps.steps.selectID(fmt.Sprint(i))
		}
	}
	p.live = len(run.Steps)
	p.graph.light(run, 0)
	p.graph.running = run.Flow.Start
	if n := len(run.Steps); n > 0 {
		p.graph.running = run.Steps[n-1].Next
	}
	p.graph.paint()
}

// pickNode selects a node, and the last step the run took at it.
func (p *agentFlow) pickNode(id string) {
	p.graph.sel = id
	p.graph.paint()
	if id == "" {
		return
	}
	for i, s := range slices.Backward(p.steps.stepsShown()) {
		if s.Node == id {
			p.steps.steps.selectID(fmt.Sprint(i))
			return
		}
	}
}
