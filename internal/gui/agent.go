package gui

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/activity"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/flow"
	"github.com/xen0bit/dcide/internal/input"
)

// agentView is the Agent tab: what AI agents do with dcide over MCP, as
// they do it. On the left are the calls, newest first, or the flows the
// agents made; on the right the one selected. It only watches: nothing here
// reaches the agent. What the agent made can be taken over, in the Ask and
// Flows tabs.
type agentView struct {
	w     *window
	frame *tk.TFrameWidget
	feed  *agentFeed

	snap  activity.Snapshot
	state string

	calls  *tree
	flows  *tree
	lists  *tk.TNotebookWidget
	callsF *tk.TFrameWidget
	flowsF *tk.TFrameWidget
	note   *tk.TLabelWidget
	follow *tk.TButtonWidget
	clear  *tk.TButtonWidget

	callRows []row
	flowRows []row
	uses     []activity.FlowUse // as flowRows

	following bool
	sel       string // the call selected
	selFlow   string // the flow selected, by its key
	behind    int    // calls begun since following stopped
	missed    int    // calls that came while there was no connection
	seen      map[string]string

	first *firstPage
	ask   *agentAsk
	each  *agentEach
	flow  *agentFlow
	shown *tk.TFrameWidget

	fetching map[string]bool // inputs on their way, by inputKey
}

func newAgentView(w *window, parent *tk.Window) *agentView {
	v := &agentView{w: w, frame: parent.TFrame(tk.Padding("1m")), following: true, state: feedNone, seen: map[string]string{}, fetching: map[string]bool{}}
	f := v.frame.Window
	pw := f.TPanedwindow(tk.Orient("horizontal"))
	left := pw.TFrame()

	bar := left.TFrame()
	v.note = label(bar.Window, "", "Muted", tk.Wraplength("85m"), tk.Justify("left"))
	v.follow = bar.TButton(tk.Txt("Following"), tk.Style("Small.TButton"), tk.Command(func() { v.setFollow(true) }))
	tip(v.follow, "keep the newest call selected; selecting an older one stops it (End)")
	v.clear = bar.TButton(tk.Txt("Clear"), tk.Style("Small.TButton"), tk.Command(func() { v.clearCalls() }))
	tip(v.clear, "let go of the calls that have ended, here and on the web page; runs stay in the History")
	tk.Grid(v.note, tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(v.follow, tk.Row(0), tk.Column(1), tk.Padx("1m"))
	tk.Grid(v.clear, tk.Row(0), tk.Column(2))
	tk.GridColumnConfigure(bar, 0, tk.Weight(1))
	tk.Grid(bar, tk.Row(0), tk.Column(0), tk.Sticky("we"), tk.Pady("0 1m"))

	v.lists = left.TNotebook()
	v.callsF, v.flowsF = v.lists.TFrame(), v.lists.TFrame()
	v.calls = newTree(v.callsF.Window, "what it did", []string{"how it went", "at"}, []int{270, 150, 48}, tk.Height(20))
	v.flows = newTree(v.flowsF.Window, "flow", []string{"", "at"}, []int{150, 270, 48}, tk.Height(20))
	for _, x := range []struct {
		t *tree
		f *tk.TFrameWidget
	}{{v.calls, v.callsF}, {v.flows, v.flowsF}} {
		tcl("%[1]s column #0 -stretch 1; %[1]s column c0 -stretch 1; %[1]s column c1 -stretch 0", x.t.tv)
		tk.Grid(x.t.frame, tk.Row(0), tk.Column(0), tk.Sticky("news"))
		tk.GridRowConfigure(x.f, 0, tk.Weight(1))
		tk.GridColumnConfigure(x.f, 0, tk.Weight(1))
	}
	v.lists.Add(v.callsF, tk.Txt(" Activity "))
	v.lists.Add(v.flowsF, tk.Txt(" Flows "))
	tk.Grid(v.lists, tk.Row(1), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(left, 1, tk.Weight(1))
	tk.GridColumnConfigure(left, 0, tk.Weight(1))
	tk.Bind(v.calls.tv, "<<TreeviewSelect>>", tk.Command(func() { v.picked() }))
	tk.Bind(v.calls.tv, "<End>", tk.Command(func() { v.setFollow(true) }))
	tk.Bind(v.flows.tv, "<<TreeviewSelect>>", tk.Command(func() { v.pickedFlow() }))
	tk.Bind(v.lists, "<<NotebookTabChanged>>", tk.Command(func() { v.draw() }))

	right := pw.TFrame(tk.Padding("2m 0 0 0"))
	tk.GridRowConfigure(right, 0, tk.Weight(1))
	tk.GridColumnConfigure(right, 0, tk.Weight(1))
	v.first = newFirstPage(v, right.Window)
	v.ask = newAgentAsk(v, right.Window)
	v.each = newAgentEach(v, right.Window)
	v.flow = newAgentFlow(v, right.Window)
	for _, p := range []*tk.TFrameWidget{v.first.frame, v.ask.frame, v.each.frame, v.flow.frame} {
		tk.Grid(p, tk.Row(0), tk.Column(0), tk.Sticky("news"))
		tk.GridRemove(p.Window)
	}
	pw.Add(left.Window, tk.Weight(1))
	pw.Add(right.Window, tk.Weight(3))
	tk.Grid(pw, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(f, 0, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
	placed := false
	tk.Bind(pw, "<Configure>", tk.Command(func(e *tk.Event) {
		if width := atoi(e.Width); !placed && width >= 400 {
			placed = true
			tcl("%s sashpos 0 %d", pw, max(500, width/3))
		}
	}))
	v.feed = newAgentFeed(v.soon)
	v.draw()
	return v
}

// soon has the feed read and drawn a moment from now, on Tk's goroutine: an
// agent's answers can come many a second.
func (v *agentView) soon() {
	time.Sleep(80 * time.Millisecond)
	post(v.take)
}

func (v *agentView) visible() bool { return v.w.current() == v.frame.String() }

// flowsShown is whether the flows are listed, not the calls.
func (v *agentView) flowsShown() bool { return v.lists.Select(nil) == v.flowsF.String() }

func (v *agentView) newest() *activity.Call {
	if n := len(v.snap.Calls); n > 0 {
		return v.snap.Calls[n-1]
	}
	return nil
}

func (v *agentView) call(id string) *activity.Call {
	for _, c := range v.snap.Calls {
		if c.ID == id {
			return c
		}
	}
	return nil
}

// take reads what is new in the feed, and shows it.
func (v *agentView) take() {
	was := v.state
	v.snap, v.state = v.feed.read()
	if was != v.state {
		v.w.refreshStatus() // a model was loaded, or unloaded
	}
	// news is the last call that began or ended since.
	var news *activity.Call
	began, flowsToo := 0, false
	seen := make(map[string]string, len(v.snap.Calls))
	for _, c := range v.snap.Calls {
		old, known := v.seen[c.ID]
		if !known {
			began++
			flowsToo = flowsToo || len(c.Flows) > 0
		}
		if old != c.State {
			news = c
		}
		seen[c.ID] = c.State
	}
	v.seen = seen
	if was == feedLost && v.state == feedLive {
		v.missed = began
	} else if began > 0 {
		v.missed = 0
	}
	if len(v.snap.Calls) == 0 {
		v.following, v.behind = true, 0
	}
	switch newest := v.newest(); {
	case v.following && newest != nil:
		v.sel, v.behind = newest.ID, 0
	case v.call(v.sel) == nil && newest != nil:
		v.sel = newest.ID
		v.behind = 0
	default:
		v.behind += began
	}
	if flowsToo {
		v.w.flows.agentChanged(v.snap.Flows())
	}
	if v.visible() {
		v.draw()
		return
	}
	if news != nil {
		v.w.agentNews(news)
	}
}

func (v *agentView) setFollow(on bool) {
	v.following = on
	if c := v.newest(); on && c != nil {
		v.sel, v.behind = c.ID, 0
		v.lists.Select(v.callsF)
	}
	v.draw()
}

// picked is a call selected in the list; one older than the newest stops
// following.
func (v *agentView) picked() {
	id := v.calls.selected()
	if id == "" || id == v.sel || v.call(id) == nil {
		return
	}
	v.sel = id
	v.following = v.following && id == v.newest().ID
	v.draw()
}

func (v *agentView) pickedFlow() {
	i := slices.IndexFunc(v.flowRows, func(r row) bool { return r.id == v.flows.selected() })
	if i < 0 || i >= len(v.uses) {
		return
	}
	u := v.uses[i]
	if k := u.Call.Key(u.Flow); k != v.selFlow {
		v.selFlow = k
		v.draw()
	}
}

func (v *agentView) clearCalls() {
	go func() {
		if err := v.feed.clear(); err != nil {
			post(func() { v.w.warnf("clear the agents' calls: %v", err) })
		}
	}()
}

var agentMarks = map[string]string{activity.Waiting: "·", activity.Running: "▸", activity.Done: "✓", activity.Failed: "✗", activity.Cancelled: "–"}

var agentTags = map[string]string{activity.Waiting: "dim", activity.Running: "mark", activity.Failed: "failed", activity.Cancelled: "dim"}

func clock(t time.Time) string { return t.Local().Format("15:04") }

// draw shows the lists and what is selected.
func (v *agentView) draw() {
	if v.feed == nil {
		return // still being made
	}
	v.note.Configure(tk.Txt(v.noteText()), tk.Style(map[bool]string{true: "Warn.TLabel", false: "Muted.TLabel"}[v.state == feedLost]))
	text := "Follow"
	switch {
	case v.following:
		text = "Following"
	case v.behind > 0:
		text = fmt.Sprintf("%d new · Follow", v.behind)
	}
	v.follow.Configure(tk.Txt(text))
	over := tk.State("disabled")
	if slices.ContainsFunc(v.snap.Calls, func(c *activity.Call) bool { return c.Over() }) {
		over = tk.State("normal")
	}
	v.clear.Configure(over)

	var rows []row
	for _, g := range agentGroups(v.snap) {
		id := "s/" + g.session.ID
		how := "ended"
		tag := "dim"
		if g.session.Connected {
			how, tag = "connected", "ok"
		}
		name := g.session.Agent
		if g.session.Folder != "" {
			how += " · " + filepath.Base(g.session.Folder)
		}
		rows = append(rows, row{id: id, text: name, values: []string{how, ""}, tag: tag})
		for _, c := range g.calls {
			o := c.Outcome()
			rows = append(rows, row{id: c.ID, parent: id, text: agentMarks[o] + " " + c.Title(), values: []string{c.Tail(), clock(c.Started)}, tag: agentTags[o]})
		}
	}
	v.callRows = v.calls.sync(v.callRows, rows)
	v.uses = v.snap.Flows()
	rows = nil
	var use *activity.FlowUse
	for i, u := range v.uses {
		doc := u.Doc()
		how, mark, tag := "never run", "✓", ""
		switch {
		case !doc.Runs():
			how, mark, tag = "would not run", "✗", "failed"
		case u.Ran != nil:
			it := u.Ran.Items[u.Item]
			how = "last ended " + it.Ending
			if it.Ending == "" {
				how = "last run: " + it.State
			}
		}
		if doc.Path == "" {
			how += " · not saved to a file"
		}
		rows = append(rows, row{id: fmt.Sprintf("f%d", i), text: mark + " " + doc.Name, values: []string{how, clock(u.Call.Started)}, tag: tag})
		if u.Call.Key(u.Flow) == v.selFlow {
			use = &v.uses[i]
		}
	}
	v.flowRows = v.flows.sync(v.flowRows, rows)
	if use == nil && len(v.uses) > 0 {
		use = &v.uses[0]
		v.selFlow = use.Call.Key(use.Flow)
	}

	c, place := v.call(v.sel), -1
	if v.flowsShown() {
		c = nil
		if use != nil {
			c, place = use.Call, use.Flow
			v.flows.choose(v.flowRows[slices.IndexFunc(v.uses, func(u activity.FlowUse) bool { return u.Call.Key(u.Flow) == v.selFlow })].id)
		}
	} else if c != nil {
		v.calls.choose(c.ID)
	}
	switch {
	case c == nil:
		v.first.update()
		v.page(v.first.frame)
	case len(c.Flows) > 0:
		v.page(v.flow.frame)
		v.flow.update(c, place)
	case c.Tool == "ask_each" && len(c.Items) > 0:
		v.page(v.each.frame)
		v.each.update(c)
	default:
		v.page(v.ask.frame)
		v.ask.update(c)
	}
}

// page shows one of the pages on the right.
func (v *agentView) page(f *tk.TFrameWidget) {
	if v.shown == f {
		return
	}
	if v.shown != nil {
		tk.GridRemove(v.shown.Window)
	}
	v.shown = f
	tk.Grid(f)
}

func (v *agentView) noteText() string {
	if v.state == feedLost {
		return "The model was unloaded. What is listed stays until this window closes."
	}
	var bits []string
	if who := connectedAgents(v.snap); len(who) > 0 {
		bits = append(bits, "Connected: "+strings.Join(who, ", "))
	}
	if v.missed > 0 {
		bits = append(bits, fmt.Sprintf("%d %s came while this window was not connected", v.missed, plural("call", v.missed)))
	}
	if v.snap.Dropped > 0 {
		bits = append(bits, fmt.Sprintf("%d older %s let go to make room", v.snap.Dropped, plural("call", v.snap.Dropped)))
	}
	return strings.Join(bits, " · ")
}

// have are a call's inputs at places as a run's, with the files there are;
// those the agent gave whole are fetched, and drawn once they come.
func (v *agentView) have(c *activity.Call, places []int) []flow.Input {
	var out []flow.Input
	for _, i := range places {
		in := c.Inputs[i].FlowInput()
		if in.Path == "" && c.Inputs[i].Held {
			if in.Path = v.feed.have(c, i); in.Path == "" {
				v.fetch(c, i)
			}
		}
		out = append(out, in)
	}
	return out
}

func (v *agentView) fetch(c *activity.Call, i int) {
	key := inputKey(c, i)
	if v.fetching[key] {
		return
	}
	v.fetching[key] = true
	go func() {
		_, ok := v.feed.file(c, i)
		post(func() {
			if ok && v.sel == c.ID && v.visible() {
				v.ask.drawn, v.each.answer, v.flow.drawn = "", "", ""
				v.draw()
			}
		})
	}()
}

// callQuestions are what an ask, or ask_each, asks.
func callQuestions(c *activity.Call) ([]prompt.Named, prompt.Object, error) {
	return flow.Node{Kind: flow.KindAsk, Questions: c.Questions}.ParsedQuestions()
}

// drawItem draws an item's answers in r, or what is asked while there are
// none.
func (v *agentView) drawItem(r *resultsPanel, c *activity.Call, it activity.Item) {
	ins := v.have(c, it.Inputs)
	var sources []input.Source
	var pics []string
	for _, in := range ins {
		if in.Path != "" && !fileExists(in.Path) {
			continue
		}
		if in.Path != "" && sniffFile(in.Path).kind == input.Image {
			pics = append(pics, in.Path)
		}
		sources = append(sources, in.Source())
	}
	pic := ""
	if len(pics) == 1 {
		pic = pics[0]
	}
	qs, _, _ := callQuestions(c)
	if len(it.Answers) > 0 {
		res := &engine.Result{Names: activity.Names(it.Answers), Answers: answersOf(it), InputTokens: it.Tokens, Seconds: it.Seconds, Device: it.Device, Segments: it.Segments}
		r.show(res, qs, sources, it.Name, pic, 0.5, false)
		return
	}
	var b strings.Builder
	title := ""
	switch it.State {
	case activity.Running:
		title = "Asking…"
	case activity.Waiting:
		title = "Not reached yet"
	}
	if it.Error != "" {
		b.WriteString(it.Error + "\n\n")
	}
	for _, q := range qs {
		fmt.Fprintf(&b, "%s: %s\n", q.Name, q.Question.Instructions)
	}
	b.WriteString("\n")
	for _, in := range ins {
		if in.Text != "" {
			fmt.Fprintf(&b, "“%s”\n", clip(in.Text, 1500))
		} else if pic == "" {
			b.WriteString(in.Label() + "\n")
		}
	}
	r.pending(title, strings.TrimSpace(b.String()), pic)
}

// openAsk opens a call's questions in the Ask tab, over the inputs of an
// item, or of each of them when all is set.
func (v *agentView) openAsk(c *activity.Call, i int, all bool) {
	n := &flow.Node{ID: "ask", Kind: flow.KindAsk, Questions: c.Questions}
	v.w.statusRunf("Bringing the agent's question…")
	go func() {
		var ins []flow.Input
		var gone []string
		if all {
			// Each item was asked about on its own, which the Ask tab does
			// with files; what was read with every item comes after them.
			var each, shared []int
			for x := range c.Inputs {
				if x < len(c.Items) {
					each = append(each, x)
				} else {
					shared = append(shared, x)
				}
			}
			ins, gone = v.feed.inputs(c, each, true)
			more, lost := v.feed.inputs(c, shared, false)
			ins, gone = append(ins, more...), append(gone, lost...)
		} else {
			ins, gone = v.feed.inputs(c, c.Items[i].Inputs, false)
		}
		post(func() {
			v.sayGone(gone)
			if !all && len(c.Items[i].Answers) > 0 {
				it := c.Items[i]
				v.w.ask.showRun(&flow.Run{Kind: flow.RunAsk, Model: c.Model, Started: c.Started, Inputs: ins,
					Flow:  &flow.Flow{Name: "ask", Nodes: []flow.Node{*n}},
					Steps: []flow.Step{{Node: "ask", Kind: flow.KindAsk, Answers: it.Answers, Tokens: it.Tokens, Seconds: it.Seconds}}})
			} else if _, ok := v.w.ask.fill(ins, n, !all); !ok {
				return
			} else {
				v.w.ask.res.message("", "The agent's questions and inputs: change them, then ▶ Run.")
			}
			v.w.statusRunf("Opened what %s asked: change it and ask again", c.Session.Agent)
		})
	}()
}

func (v *agentView) sayGone(gone []string) {
	if len(gone) > 0 {
		v.w.warnf("no longer to be had: %s", strings.Join(gone, ", "))
	}
}

// openFlow opens the flow at place i of c in the Flows tab, with the inputs
// of item it of c (-1: of its last run), its tests and that run. then is
// "run" to run it again, or "inputs" to swap what it runs on.
func (v *agentView) openFlow(c *activity.Call, i, it int, then string) {
	fv := v.w.flows
	if fv.cancelRun != nil {
		v.w.statusRunf("A flow of yours is running: stop it, or wait for it, first")
		return
	}
	doc := c.Flows[i]
	if doc.Flow == nil {
		return
	}
	key := c.Key(i)
	var suite *flow.Suite
	from := c
	if at := slices.IndexFunc(v.uses, func(u activity.FlowUse) bool { return u.Call.Key(u.Flow) == key }); at >= 0 {
		u := v.uses[at]
		if it < 0 && u.Ran != nil {
			from, it = u.Ran, u.Item
		}
		if u.Tested != nil {
			suite = u.Tested.Suite(u.Place)
		}
	}
	v.w.statusRunf("Bringing %s…", doc.Name)
	go func() {
		var ins []flow.Input
		var gone []string
		if it >= 0 {
			ins, gone = v.feed.inputs(from, from.Items[it].Inputs, false)
		}
		post(func() {
			v.sayGone(gone)
			if !fv.openAgent(agentOrigin{key: key, agent: c.Session.Agent}, doc, suite) {
				v.w.statusRunf("")
				return
			}
			v.w.selectView(fv.frame)
			if it >= 0 {
				fv.putInputs(ins)
			}
			switch {
			case then == "run" && it < 0:
				fv.askInputs("Pick what to run it on: the agent has not run it")
			case then == "run" && len(gone) > 0:
				fv.askInputs("Some of the agent's inputs are gone: add others")
			case then == "run":
				fv.runScript(nil, ins, nil)
			case then == "inputs":
				fv.askInputs("Swap the inputs, then ▶ Run")
			default:
				v.w.statusRunf("Opened %s, made by %s", doc.Name, c.Session.Agent)
				if it < 0 || !from.Items[it].Over() {
					return
				}
				if run := from.Run(from.Items[it]); run != nil {
					run.Inputs = ins
					fv.res.show(run)
					fv.light(run, 0)
					fv.bottom.Select(fv.resTab)
				}
			}
		})
	}()
}

// askInputs shows the inputs list, saying what to do with it.
func (v *flowsView) askInputs(text string) {
	v.bottom.Select(v.inTab)
	v.w.statusRunf("%s", text)
}

// putInputs puts a run's inputs in the inputs list.
func (v *flowsView) putInputs(ins []flow.Input) {
	v.in.clear()
	for _, in := range ins {
		if in.Path != "" {
			v.in.add(in.Path)
		} else {
			v.in.state.set(in.Text)
		}
	}
	v.in.setTogether(true) // the agent's run read them all
	v.in.modeChosen = true
	v.in.check()
}

// openAgent opens an agent's flow: its file, when it has one, so saving it
// changes what the agent runs next; else a copy with no file yet.
func (v *flowsView) openAgent(from agentOrigin, doc activity.Flow, suite *flow.Suite) bool {
	if doc.Path != "" && fileExists(doc.Path) {
		if v.path != doc.Path {
			v.open(doc.Path)
		}
		if v.path != doc.Path {
			return false
		}
		v.tests.lend(suite)
		return true
	}
	if v.agent != nil && v.agent.key == from.key && v.marshal() == v.saved {
		// The same flow, not changed here: its latest version goes in.
	} else if !v.confirmLeave() {
		return false
	}
	v.takeAgent(from, doc)
	v.tests.lend(suite)
	return true
}

func (v *flowsView) takeAgent(from agentOrigin, doc activity.Flow) {
	from.text = flowText(doc.Flow)
	v.setFlow(doc.Flow.Clone(), "")
	v.agent, v.lent = &from, doc.Subflows
	v.loadSampleInputs()
	v.tests.load()
	v.hist.refresh()
	v.showInspector()
	v.draw()
}

func flowText(f *flow.Flow) string {
	b, err := f.Marshal()
	if err != nil {
		return ""
	}
	return string(b)
}

// agentChanged offers an agent's new version of the flow open here, when it
// has no file; watchDisk sees to one that has.
func (v *flowsView) agentChanged(uses []activity.FlowUse) {
	if v.agent == nil {
		return
	}
	at := slices.IndexFunc(uses, func(u activity.FlowUse) bool { return u.Call.Key(u.Flow) == v.agent.key })
	if at < 0 {
		return
	}
	doc := uses[at].Doc()
	if doc.Flow == nil || flowText(doc.Flow) == v.agent.text {
		return
	}
	text := v.agent.agent + " has changed " + doc.Name + " since you opened it."
	if v.dirty() {
		text += " Your changes here are not saved."
	}
	from := *v.agent
	v.banner.show(text,
		bannerButton{"Open its version", "put the agent's flow in place of the one here", func() { v.takeAgent(from, doc) }},
		bannerButton{"Keep mine", "go on with the flow here", func() {
			v.agent.text = flowText(doc.Flow)
			v.banner.hide()
		}},
		bannerButton{"Save mine as…", "keep the flow here in a file of its own", v.saveAs},
	)
}

// agentNews says what an agent began or ended on the status bar, and marks
// the Agent tab, without leaving the tab shown.
func (w *window) agentNews(c *activity.Call) {
	w.statusAgent.Configure(tk.Txt("◆ " + c.Session.Agent + ": " + clip(c.Line(), 70)))
	tk.Grid(w.statusAgent)
	tcl("%s tab %s -text {%s}", w.nb, w.agent.frame, " Agent ● ")
}

// agentSeen takes the mark away.
func (w *window) agentSeen() {
	tk.GridRemove(w.statusAgent.Window)
	tcl("%s tab %s -text {%s}", w.nb, w.agent.frame, " Agent ")
	w.agent.draw()
}
