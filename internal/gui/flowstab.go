package gui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/flow"
)

// flowsView is the Flows tab: Ask with branches. The library of flows is
// on the left, the flow drawn as a graph in the middle, the selected
// node's inspector on the right; below the graph, the inputs a run reads,
// the result of the last run step by step, the flow's past runs, and its
// test set.
type flowsView struct {
	w     *window
	frame *tk.TFrameWidget
	meter *meterBar // a run's progress

	lib     *tree
	libPath map[string]string // library row → flow file
	libNote *tk.TLabelWidget

	title  *tk.TLabelWidget
	status *tk.TButtonWidget
	runBtn *tk.TButtonWidget
	stop   *tk.TButtonWidget

	graph // of the flow being edited

	insp      *tk.TFrameWidget
	side      *tk.TNotebookWidget // insp and the aggregate results
	inspOf    string
	inspDirty bool // the inspector shows a node whose fields changed shape
	// nodeIssues redraws the inspected node's problems.
	nodeIssues func()

	bottom  *tk.TNotebookWidget
	in      *inputsPanel
	inTab   *tk.TFrameWidget
	resTab  *tk.TFrameWidget
	histTab *tk.TFrameWidget
	testTab *tk.TFrameWidget
	res     *runPane
	hist    *historyPane
	tests   *testsPane

	// The flow being edited.
	path   string
	saved  string
	stable string // the flow as of the last undo point
	undo   []string
	redo   []string
	// editing: typing in the inspector, grouped into one undo step.
	editing bool
	editN   int

	// disk is the file as this window last read or wrote it, to tell when
	// an agent, or another program, changes it.
	disk diskFile
	// agent is which of an agent's flows this is, when it has no file.
	agent  *agentOrigin
	banner *banner

	// trail is the way back from a flow being edited in the one that holds
	// it, outermost first; chain is that flow, and those it is in, outwards.
	trail  []level
	chain  []*flow.Flow
	crumbs *banner
	// checked are the flow's issues as last worked out, for the text key.
	checked struct {
		key    string
		at     time.Time
		issues []flow.Issue
	}
	// heldInputs are the files that were in a flow, by where in heldDir
	// they are written for the inputs list.
	heldDir    string
	heldInputs map[string]flow.Input

	drag struct {
		id    string
		x, y  float64
		moved bool
	}
	// The runs over each file, as the chart shows them, and which of them
	// the graph and the Result tab show (-1: the one running).
	chart  *eachChart
	pinned int
	// namesFiles is whether the flow's nodes name the files they read,
	// which are then read together unless the user says otherwise.
	namesFiles bool

	cancelRun context.CancelFunc
}

// portRef is a node's way out: branch i, or flow.PortNext.
type portRef struct {
	node string
	port int
}

func newFlowsView(w *window, parent *tk.Window) *flowsView {
	v := &flowsView{w: w, frame: parent.TFrame(), graph: newGraph(), pinned: -1, nodeIssues: func() {}, libPath: map[string]string{}}
	f := v.frame.Window

	v.toolbar(f)
	v.banner = newBanner(f, 1)
	v.crumbs = newBanner(f, 2)

	// Library | (canvas over the bottom notebook) | inspector.
	pw := f.TPanedwindow(tk.Orient("horizontal"))
	left := pw.TFrame(tk.Padding("1m"))
	v.library(left.Window)
	center := pw.TPanedwindow(tk.Orient("vertical"))
	cf := center.TFrame()
	v.canvas(cf.Window)
	v.bottom = center.TNotebook()
	v.inTab = v.bottom.TFrame()
	v.in = newInputsPanel(w, v.inTab.Window)
	v.in.flowMode(func(texts []flow.Input) string {
		if v.f == nil {
			return ""
		}
		return v.f.TextClash(texts)
	}, func() *flow.Flow {
		if v.f == nil {
			return &flow.Flow{}
		}
		return v.f.Clone()
	})
	v.in.onSelect = func(path string) {
		if i := v.itemAt(path); i >= 0 && i != v.pinned {
			v.showItem(i)
		}
	}
	tk.Grid(v.in.frame, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	ib := v.inTab.TFrame(tk.Padding("1m"))
	sample := ib.TButton(tk.Txt("Use the flow's sample inputs"), tk.Style("Small.TButton"), tk.Command(func() { v.loadSampleInputs() }))
	tip(sample, "put the inputs saved with the flow back in this list")
	keep := ib.TButton(tk.Txt("Save as the flow's sample inputs"), tk.Style("Small.TButton"), tk.Command(func() { v.saveSampleInputs() }))
	tip(keep, "keep these inputs in the flow file, so it opens ready to run")
	tk.Pack(sample, tk.Side("left"), tk.Padx("0 1m"))
	tk.Pack(keep, tk.Side("left"))
	tk.Grid(ib, tk.Row(1), tk.Column(0), tk.Sticky("w"))
	tk.GridRowConfigure(v.inTab, 0, tk.Weight(1))
	tk.GridColumnConfigure(v.inTab, 0, tk.Weight(1))
	v.resTab = v.bottom.TFrame()
	v.res = newRunPane(v, v.resTab.Window)
	v.histTab = v.bottom.TFrame()
	v.hist = newHistoryPane(v, v.histTab.Window)
	v.testTab = v.bottom.TFrame()
	v.tests = newTestsPane(v, v.testTab.Window)
	v.bottom.Add(v.inTab, tk.Txt(" Inputs "))
	v.bottom.Add(v.resTab, tk.Txt(" Result "))
	v.bottom.Add(v.histTab, tk.Txt(" History "))
	v.bottom.Add(v.testTab, tk.Txt(" Tests "))
	tk.Bind(v.bottom, "<<NotebookTabChanged>>", tk.Command(func() {
		if v.bottom.Select(nil) == v.histTab.String() {
			v.hist.refresh()
		}
	}))
	center.Add(cf.Window, tk.Weight(3))
	center.Add(v.bottom.Window, tk.Weight(2))
	// The flow or its selected node; and, once run over several files,
	// their aggregate results.
	right := pw.TNotebook()
	v.side = right
	v.insp = right.TFrame(tk.Padding("1m"))
	v.chart = newEachChart(right.Window, v.pickItem, v.closeChart)
	right.Add(v.insp, tk.Txt(" Flow "))
	right.Add(v.chart.frame, tk.Txt(" Aggregate results "))
	tcl("%s hide %s", right, v.chart.frame)
	pw.Add(left.Window, tk.Weight(0))
	pw.Add(center.Window, tk.Weight(4))
	pw.Add(right.Window, tk.Weight(2))
	tk.Grid(pw, tk.Row(3), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(f, 3, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
	restyle = append(restyle, func() { v.draw() })
	// The panes' first sizes: the graph gets most of the height, the
	// inspector a third of the width; after that they are the user's.
	placed := false
	tk.Bind(pw, "<Configure>", tk.Command(func(e *tk.Event) {
		width, height := atoi(e.Width), atoi(e.Height)
		if placed || width < 400 {
			return
		}
		placed = true
		tcl("%s sashpos 0 %d", pw, max(170, width/8))
		tcl("%s sashpos 1 %d", pw, width-max(380, width*3/10))
		tcl("%s sashpos 0 %d", center, height/2)
		tk.TclAfter(200*time.Millisecond, func() { v.fit() })
	}))

	v.setFlow(flow.New("untitled"), "")
	v.saved = ""
	v.fillLibrary()
	v.watchDisk()
	return v
}

// toolbar is grouped by task: the file, building the graph, running it,
// and sharing it.
func (v *flowsView) toolbar(f *tk.Window) {
	bar := f.TFrame(tk.Padding("1m"))
	col := 0
	group := func(name string) *tk.TFrameWidget {
		g := bar.TFrame()
		tk.Grid(label(g.Window, name, "Muted"), tk.Row(0), tk.Column(0), tk.Columnspan(20), tk.Sticky("w"))
		tk.Grid(g, tk.Row(0), tk.Column(col), tk.Sticky("nw"), tk.Padx("0 0.8m"))
		col++
		return g
	}
	btnIn := func(g *tk.TFrameWidget, text, help string, do func()) *tk.TButtonWidget {
		b := g.TButton(tk.Txt(text), tk.Width(-len([]rune(text))), tk.Style("Small.TButton"), tk.Command(do))
		tip(b, help)
		tk.Grid(b, tk.Row(1), tk.Column(len(tk.WinfoChildren(g.Window))-1), tk.Padx("0 0.2m"))
		return b
	}
	file := group("File")
	btnIn(file, "New", "a new flow: a start, one question, an end for each answer", func() { v.newFlow() })
	btnIn(file, "Open…", "open a flow file (NAME.flow.json)", func() {
		openFiles("Open flow", false, flowFilters, func(p []string) { v.open(p[0]) })
	})
	btnIn(file, "Save", "save the flow (Ctrl+S)", func() { v.save() })
	btnIn(file, "Save as…", "save the flow under another name", func() { v.saveAs() })

	build := group("Build: add a node, then wire it")
	for _, k := range []string{flow.KindAsk, flow.KindRule, flow.KindSet, flow.KindJQ, flow.KindFlow, flow.KindEach, flow.KindEnd} {
		btnIn(build, "+ "+kindLabel(k), flow.KindHelp[k], func() { v.addNode(k) })
	}
	btnIn(build, "Arrange", "place the nodes in columns from the start", func() { v.arrange() })
	btnIn(build, "Fit", "fit the flow in the view", func() { v.fit() })
	btnIn(build, "↶", "undo (Ctrl+Z)", func() { v.doUndo() })
	btnIn(build, "↷", "redo (Ctrl+Y)", func() { v.doRedo() })

	run := group("Run")
	v.runBtn = btnIn(run, "▶ Run", "run the flow over the inputs below (Ctrl+Enter); the path it takes lights up", func() { v.run() })
	tcl("ttk::style configure SmallAccent.TButton {*}[ttk::style configure Accent.TButton] -padding {6 2}")
	tcl("ttk::style layout SmallAccent.TButton [ttk::style layout Accent.TButton]")
	tcl("ttk::style map SmallAccent.TButton {*}[ttk::style map Accent.TButton]")
	v.runBtn.Configure(tk.Style("SmallAccent.TButton"))
	v.stop = btnIn(run, "Stop", "stop the run (Esc)", func() { v.cancel() })
	v.stop.Configure(tk.State("disabled"))
	me := run.TCheckbutton(tk.Txt("I answer"), tk.Variable(false), tk.Command(func() {}))
	tip(me, "answer every question yourself in a dialog instead of the model, to try a flow's branches (also Run ▸ Answer questions myself)")
	tk.Grid(me, tk.Row(1), tk.Column(len(tk.WinfoChildren(run.Window))-1), tk.Padx("1m 0"))
	v.w.humanBoxes = append(v.w.humanBoxes, me)
	tk.Bind(me, "<ButtonRelease-1>", tk.Command(func() {
		tk.TclAfterIdle(func() { v.w.setHuman(checked(me.Variable())) })
	}))

	share := group("Share")
	btnIn(share, "Copy command", "the dcide flow run command that runs this flow over these inputs", func() { v.copyCommand() })
	btnIn(share, "Export ▾", "save the flow as one file with all it needs, the drawing as SVG, or the graph for Graphviz", func() {
		m := tk.Menu(tk.Tearoff(false))
		m.AddCommand(tk.Lbl("One file, with the flows it runs…"), tk.Command(func() { v.exportWhole(false) }))
		m.AddCommand(tk.Lbl("One file, with its tests too…"), tk.Command(func() { v.exportWhole(true) }))
		m.AddCommand(tk.Lbl("SVG…"), tk.Command(func() { v.export("svg") }))
		m.AddCommand(tk.Lbl("Graphviz DOT…"), tk.Command(func() { v.export("dot") }))
		tcl("tk_popup %s [winfo pointerx .] [winfo pointery .]", m)
	})

	tk.GridColumnConfigure(bar, col, tk.Weight(1))
	tk.Grid(bar, tk.Row(0), tk.Column(0), tk.Sticky("we"))
}

var flowFilters = []filter{{"Flows", []string{".flow.json", ".json"}}, allFiles}

func kindLabel(k string) string {
	switch k {
	case flow.KindAsk:
		return "Ask"
	case flow.KindFlow:
		return "Sub-flow"
	case flow.KindJQ:
		return "jq"
	}
	return capitalize(k)
}

// library lists the built-in examples and the flows opened lately.
func (v *flowsView) library(f *tk.Window) {
	tk.Grid(label(f, "Flows", "Heading"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	v.lib = newTree(f, "flow", nil, []int{190}, tk.Height(14), tk.Show("tree"))
	tk.Grid(v.lib.frame, tk.Row(1), tk.Column(0), tk.Sticky("news"))
	tk.Bind(v.lib.tv, "<<TreeviewSelect>>", tk.Command(func() {
		if p, ok := v.libPath[v.lib.selected()]; ok && p != v.path {
			v.open(p)
		}
	}))
	v.libNote = label(f, "", "Muted", tk.Wraplength("48m"), tk.Justify("left"))
	tk.Grid(v.libNote, tk.Row(2), tk.Column(0), tk.Sticky("we"), tk.Pady("1m"))
	tk.GridRowConfigure(f, 1, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
}

// fillLibrary lists the examples and recent flows.
func (v *flowsView) fillLibrary() {
	v.lib.clear()
	v.libPath = map[string]string{}
	v.lib.add("", "ex", "Examples", nil, "dim")
	tcl("%s item ex -open 1", v.lib.tv)
	for _, ex := range flow.Examples() {
		id := "ex/" + ex.Name
		v.lib.add("ex", id, ex.Name, nil)
		v.libPath[id] = filepath.Join(flow.ExamplesDir(), ex.Name, ex.Flow)
	}
	v.lib.add("", "recent", "Recent", nil, "dim")
	tcl("%s item recent -open 1", v.lib.tv)
	for i, p := range v.w.prefs.RecentFlows {
		if !fileExists(p) || strings.HasPrefix(p, flow.ExamplesDir()) {
			continue
		}
		id := fmt.Sprintf("recent/%d", i)
		v.lib.add("recent", id, strings.TrimSuffix(filepath.Base(p), ".flow.json"), nil)
		v.libPath[id] = p
	}
	for id, p := range v.libPath {
		if p == v.path {
			v.lib.selectID(id)
		}
	}
	v.libNote.Configure(tk.Txt("Pick an example to see a flow run: open it, then ▶ Run. Your own flows show under Recent once opened or saved."))
}

// libraryOpen opens an example, copying it out of dcide the first time.
func (v *flowsView) openExample(name string) {
	p, err := flow.CopyExample(name, flow.ExamplesDir(), false)
	if err != nil {
		v.w.errorf("flows: %v", err)
		return
	}
	v.open(p)
}

func (v *flowsView) marshal() string {
	b, err := v.f.Marshal()
	if err != nil {
		return ""
	}
	return string(b)
}

func (v *flowsView) dirty() bool { return flowText(v.whole()) != v.saved }

// confirmLeave asks to save a changed flow before another replaces it.
func (v *flowsView) confirmLeave() bool {
	if v.w.scripted {
		return true
	}
	v.flushEdit()
	if !v.dirty() || v.path == "" && len(v.trail) == 0 && len(v.f.Nodes) <= 4 && v.saved == "" && v.marshal() == v.blank() {
		return true
	}
	name := v.whole().Name
	if v.path != "" {
		name = filepath.Base(v.path)
	}
	switch tk.MessageBox(tk.Title("Flow not saved"), tk.Msg(name+" has changes not saved."), tk.Detail("Save them first?"), tk.Type("yesnocancel")) {
	case "yes":
		return v.save()
	case "no":
		return true
	}
	return false
}

func (v *flowsView) blank() string {
	b, _ := flow.New("untitled").Marshal()
	return string(b)
}

// setFlow shows a flow, from path ("" for one not saved yet).
func (v *flowsView) setFlow(f *flow.Flow, path string) {
	f.Layout(false)
	v.path, v.f, v.sel, v.connect, v.moved = path, f, "", nil, false
	v.saved = v.marshal()
	v.stable = v.saved
	v.disk, v.agent = readDisk(path), nil
	v.trail, v.chain = nil, []*flow.Flow{f}
	v.banner.hide()
	v.crumbs.hide()
	v.undo, v.redo = nil, nil
	v.clearLit()
	v.res.clear()
	v.closeChart()
	v.in.modeChosen, v.namesFiles = false, f.NamesFiles()
	v.in.defaultMode(!v.namesFiles)
	v.showInspector()
	v.draw()
	tk.TclAfter(100*time.Millisecond, func() { v.fit() })
}

// open opens a flow file.
func (v *flowsView) open(p string) {
	if p == v.path || !v.confirmLeave() {
		return
	}
	if !fileExists(p) {
		// An example not copied out yet.
		for _, ex := range flow.Examples() {
			if p == filepath.Join(flow.ExamplesDir(), ex.Name, ex.Flow) {
				v.openExample(ex.Name)
				return
			}
		}
	}
	f, err := flow.Load(p)
	if err != nil {
		v.w.errorf("flows: %v", err)
		tk.MessageBox(tk.Icon("error"), tk.Title("Open flow"), tk.Msg("This is not a flow dcide reads."), tk.Detail(err.Error()))
		return
	}
	abs, _ := filepath.Abs(p)
	v.setFlow(f, abs)
	v.loadSampleInputs()
	v.w.prefs.addRecentFlow(abs)
	v.fillLibrary()
	v.tests.load()
	v.hist.refresh()
	v.w.infof("opened %s", abs)
}

// openFlow shows a flow that has no file yet, such as one made from the
// Ask tab's questions.
func (v *flowsView) openFlow(f *flow.Flow) {
	if !v.confirmLeave() {
		return
	}
	v.setFlow(f, "")
	v.saved = ""
	v.loadSampleInputs()
	v.tests.load()
	v.hist.refresh()
	v.draw()
}

func (v *flowsView) newFlow() {
	if !v.confirmLeave() {
		return
	}
	v.setFlow(flow.New("my-flow"), "")
	v.saved = ""
	v.tests.load()
	v.hist.refresh()
	v.draw()
	v.selectNode("ask")
}

// save writes the flow to its file, asking for one first if it has none.
func (v *flowsView) save() bool {
	v.flushEdit()
	if v.path == "" {
		v.saveAs()
		return false
	}
	if v.diskChanged() {
		v.askDisk()
		v.w.statusRunf("%s was not saved: it has changed on disk. Choose which to keep", filepath.Base(v.path))
		return false
	}
	if err := v.whole().Save(v.path); err != nil {
		v.w.errorf("save flow: %v", err)
		return false
	}
	v.saved = flowText(v.whole())
	v.disk = readDisk(v.path)
	v.banner.hide()
	v.w.prefs.addRecentFlow(v.path)
	v.fillLibrary()
	v.w.infof("saved %s", v.path)
	v.draw()
	return true
}

func (v *flowsView) saveAs() {
	v.back(0) // the open flow gets the file, not one it holds
	name := v.f.Name
	if name == "" {
		name = "my-flow"
	}
	saveFile("Save flow", name+".flow.json", v.saveTo)
}

// saveTo gives the flow a file at p, which the dialog asked about if it was
// there, with the tests an agent's flow came with.
func (v *flowsView) saveTo(p string) {
	if !strings.HasSuffix(p, ".json") {
		p += ".flow.json"
	}
	v.back(0)
	// Sample inputs keep pointing at the same files from the new place.
	if v.path != "" {
		for i, in := range v.f.Inputs {
			if in.Path != "" && !filepath.IsAbs(in.Path) {
				v.f.Inputs[i].Path = filepath.Join(filepath.Dir(v.path), in.Path)
			}
		}
	}
	v.path, _ = filepath.Abs(p)
	v.disk = readDisk(v.path)
	v.relativeInputs()
	if !v.save() {
		return
	}
	v.agent = nil
	v.tests.keep()
	v.tests.load()
	v.hist.refresh()
}

// relativeInputs makes the sample inputs' paths relative to the flow file
// where they are beside or under it.
func (v *flowsView) relativeInputs() {
	if v.path == "" {
		return
	}
	dir := filepath.Dir(v.path)
	for i, in := range v.f.Inputs {
		if in.Path == "" || !filepath.IsAbs(in.Path) {
			continue
		}
		if rel, err := filepath.Rel(dir, in.Path); err == nil && !strings.HasPrefix(rel, "..") {
			v.f.Inputs[i].Path = filepath.ToSlash(rel)
		}
	}
}

// change records the flow before a change, for undo.
func (v *flowsView) change() {
	v.flushEdit()
	v.undo = append(v.undo, v.marshal())
	if len(v.undo) > 300 {
		v.undo = v.undo[1:]
	}
	v.redo = nil
}

// edited follows typing that changed the flow: one undo step for a burst
// of it.
func (v *flowsView) edited() {
	if !v.editing {
		v.undo = append(v.undo, v.stable)
		v.redo = nil
		v.editing = true
	}
	v.editN++
	n := v.editN
	tk.TclAfter(700*time.Millisecond, func() {
		if n == v.editN {
			v.flushEdit()
		}
	})
	v.draw()
}

func (v *flowsView) flushEdit() {
	if v.editing {
		v.editing = false
		v.stable = v.marshal()
		v.in.check()
	}
}

func (v *flowsView) restore(s string) {
	f, err := flow.Parse([]byte(s))
	if err != nil {
		return
	}
	v.put(f)
	if v.f.Node(v.sel) == nil {
		v.sel = ""
	}
	v.stable = s
	v.showInspector()
	v.draw()
}

func (v *flowsView) doUndo() {
	v.flushEdit()
	if len(v.undo) == 0 {
		return
	}
	v.redo = append(v.redo, v.marshal())
	s := v.undo[len(v.undo)-1]
	v.undo = v.undo[:len(v.undo)-1]
	v.restore(s)
}

func (v *flowsView) doRedo() {
	v.flushEdit()
	if len(v.redo) == 0 {
		return
	}
	v.undo = append(v.undo, v.marshal())
	s := v.redo[len(v.redo)-1]
	v.redo = v.redo[:len(v.redo)-1]
	v.restore(s)
}

// loadSampleInputs puts the flow's sample inputs in the inputs list.
func (v *flowsView) loadSampleInputs() {
	dir := ""
	if v.path != "" {
		dir = filepath.Dir(v.path)
	}
	v.addInputs(flow.ResolveInputs(v.f.Inputs, dir))
}

// saveSampleInputs keeps the inputs list in the flow.
func (v *flowsView) saveSampleInputs() {
	ins := v.inputs()
	if len(ins) == 0 {
		v.w.warnf("add inputs first: files, or text")
		return
	}
	v.change()
	v.f.Inputs = v.putBack(ins)
	v.relativeInputs()
	v.draw()
	v.w.statusRunf("The flow keeps %d sample inputs; save it to keep them in its file", len(ins))
}

// inputs are the inputs list as a run's inputs.
func (v *flowsView) inputs() []flow.Input { return v.in.flowInputs() }

func (v *flowsView) copyCommand() {
	if v.inSub("dcide flow run runs a flow file") {
		return
	}
	path := v.path
	if path == "" {
		path = v.f.Name + ".flow.json"
	}
	parts := []string{"dcide", "flow", "run", shellQuote(path)}
	if v.in.eachMode() {
		parts = append(parts, "--each")
	}
	folders := map[string]bool{}
	for i, in := range v.inputs() {
		if i < len(v.in.files) && v.in.whole(v.in.files[i].root) {
			if root := v.in.files[i].root; !folders[root] {
				folders[root] = true
				parts = append(parts, shellQuote(root))
			}
			continue
		}
		if in.Path != "" {
			parts = append(parts, shellQuote(in.Path))
		} else {
			parts = append(parts, "--state", shellQuote(in.Text))
		}
	}
	cmd := strings.Join(parts, " ")
	tk.ClipboardClear()
	tk.ClipboardAppend(cmd)
	v.w.statusRunf("Copied: %s", cmd)
}

func (v *flowsView) export(kind string) {
	name := v.f.Name
	saveFile("Export", name+"."+kind, func(p string) {
		text := v.f.DOT()
		if kind == "svg" {
			text = v.f.SVG(v.lit)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			v.w.errorf("export: %v", err)
			return
		}
		v.w.infof("saved %s", p)
	})
}

// showFirstIssue selects the first node with a problem.
func (v *flowsView) showFirstIssue() {
	for _, is := range v.issues() {
		if !is.Warning {
			if is.Node != "" && v.f.Node(is.Node) != nil {
				v.selectNode(is.Node)
			} else {
				v.selectNode("")
				v.side.Select(v.insp)
			}
			return
		}
	}
	for _, is := range v.issues() {
		if is.Node != "" && v.f.Node(is.Node) != nil {
			v.selectNode(is.Node)
			return
		}
	}
}
