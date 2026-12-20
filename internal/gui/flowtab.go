package gui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/harness/domains"
	"github.com/xen0bit/dcide/internal/harness/domains/flow"
	"github.com/xen0bit/dcide/internal/harness/runs"
)

// flowView draws a flow file as a graph and edits it: nodes from the
// palette, dragged into place, ports wired to nodes, each node's fields
// in the panel beside, checked as it changes. A run of a case through the
// flow, or a trace opened, lights up the path it took.
type flowView struct {
	w     *window
	frame *tk.TFrameWidget

	c       *tk.CanvasWidget
	mini    *tk.CanvasWidget
	title   *tk.TLabelWidget
	issues  *tree
	panel   *tk.TFrameWidget
	caseE   *tk.TEntryWidget
	modelC  *tk.TComboboxWidget
	stepS   *tk.TScaleWidget
	stepL   *tk.TLabelWidget
	zoomL   *tk.TLabelWidget
	panelOf string // the node the panel shows

	path    string
	f       *flow.File
	saved   string
	undo    []string
	redo    []string
	zoom    float64
	sel     string
	connect *[2]string // a port waiting for its node: node id, port
	drag    struct {
		id         string
		x, y       float64
		moved      bool
		start, cur [2]float64
	}
	bad map[string]bool

	// What a run or trace lit up: the nodes in order, and the probability
	// of each edge taken, by "from>to".
	lit     []string
	litProb map[string]float64
	litStep int
	litOut  string
	litCase string
}

func newFlowView(w *window, parent *tk.Window) *flowView {
	v := &flowView{w: w, frame: parent.TFrame(), zoom: 1, bad: map[string]bool{}, litProb: map[string]float64{}}
	f := v.frame.Window

	// Toolbar.
	bar := f.TFrame(tk.Padding("1m"))
	btn := func(text, help string, do func()) {
		b := bar.TButton(tk.Txt(text), tk.Command(do))
		tip(b, help)
		tk.Pack(b, tk.Side("left"), tk.Padx("0 0.5m"))
	}
	btn("New", "a new flow, from the starter", func() {
		saveFile("New flow", "my-flow.json", func(p string) {
			v.newFlow(p, strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)))
		})
	})
	btn("Open…", "open a flow file", func() {
		openFiles("Flow", false, jsonFilters, func(p []string) { v.load(p[0]) })
	})
	btn("Examples ▾", "open one of the example flows, into a file of your own", func() { v.exampleMenu() })
	btn("Save", "save the flow (dcide run --flow FILE runs it)", func() { v.save() })
	btn("Save as…", "save the flow under another name", func() {
		saveFile("Save flow as", filepath.Base(v.path), func(p string) { v.path = p; v.save() })
	})
	btn("Undo", "undo the last change (Ctrl+Z)", func() { v.doUndo() })
	btn("Redo", "redo (Ctrl+Y)", func() { v.doRedo() })
	btn("−", "zoom out (Ctrl+wheel)", func() { v.setZoom(v.zoom / 1.25) })
	btn("+", "zoom in", func() { v.setZoom(v.zoom * 1.25) })
	btn("Fit", "fit the flow in the view", func() { v.fit() })
	btn("Arrange", "place the nodes in columns from the start", func() { v.arrange() })
	btn("SVG…", "save the drawing as SVG, with the path lit (dcide flow svg)", func() { v.export("svg") })
	btn("DOT…", "save the graph for Graphviz (dcide flow dot)", func() { v.export("dot") })
	btn("JSON", "edit the flow's file in the Cases tab", func() {
		if v.save() {
			w.cases.ed.open(v.path, nil)
			w.selectView(w.cases.frame)
		}
	})
	v.zoomL = label(bar.Window, "100%", "Muted")
	tk.Pack(v.zoomL, tk.Side("left"), tk.Padx("1m"))
	v.title = label(bar.Window, "", "Heading")
	tk.Pack(v.title, tk.Side("right"))
	tk.Grid(bar, tk.Row(0), tk.Column(0), tk.Columnspan(3), tk.Sticky("we"))

	// Palette.
	pal_ := f.TFrame(tk.Padding("1m"))
	tk.Grid(label(pal_.Window, "Add", "Heading"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	help := map[string]string{
		flow.KindStart:    "where a run starts",
		flow.KindQuestion: "asks the model typed questions (yes/no, choice, score) about the state",
		flow.KindPick:     "asks the model to pick from a list, with priorities and routes",
		flow.KindRule:     "decides yes or no from answers so far: all, any, not, if-then, at least",
		flow.KindSet:      "sets, adds to or copies variables",
		flow.KindChild:    "runs a part of the flow as a child session, and keeps its outcome",
		flow.KindEnd:      "ends the run with a result and an outcome",
	}
	for i, k := range flow.Kinds {
		b := pal_.TButton(tk.Txt(k), tk.Width(9), tk.Command(func() { v.addNode(k) }))
		tip(b, help[k])
		tk.Grid(b, tk.Row(i+1), tk.Column(0), tk.Sticky("we"), tk.Pady("0.3m"))
	}
	tk.Grid(label(pal_.Window, "Click a node to edit it; drag it to move it; click a port (●), then a node, to wire them. Delete removes the node selected.", "Muted", tk.Wraplength("30m"), tk.Justify("left")), tk.Row(len(flow.Kinds)+1), tk.Column(0), tk.Sticky("w"), tk.Pady("2m"))
	v.mini = pal_.Canvas(tk.Width(150), tk.Height(110), tk.Highlightthickness(1), tk.Background(pal.field))
	canvases = append(canvases, v.mini)
	tip(v.mini, "the whole flow; click to go there")
	tk.Grid(v.mini, tk.Row(len(flow.Kinds)+2), tk.Column(0), tk.Sticky("we"))
	tk.Bind(v.mini, "<ButtonPress-1>", tk.Command(func(e *tk.Event) { v.miniJump(e.X, e.Y) }))
	tk.Grid(pal_, tk.Row(1), tk.Column(0), tk.Sticky("ns"))

	// Canvas.
	cf := f.TFrame()
	var sx, sy *tk.TScrollbarWidget
	v.c = cf.Canvas(tk.Background(pal.field), tk.Highlightthickness(0),
		tk.Xscrollcommand(func(e *tk.Event) { e.ScrollSet(sx); v.drawMini() }), tk.Yscrollcommand(func(e *tk.Event) { e.ScrollSet(sy); v.drawMini() }))
	canvases = append(canvases, v.c)
	sx = cf.TScrollbar(tk.Orient("horizontal"), tk.Command(func(e *tk.Event) { e.Xview(v.c) }))
	sy = cf.TScrollbar(tk.Command(func(e *tk.Event) { e.Yview(v.c) }))
	tk.Grid(v.c, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.Grid(sy, tk.Row(0), tk.Column(1), tk.Sticky("ns"))
	tk.Grid(sx, tk.Row(1), tk.Column(0), tk.Sticky("we"))
	tk.GridRowConfigure(cf, 0, tk.Weight(1))
	tk.GridColumnConfigure(cf, 0, tk.Weight(1))
	tk.Grid(cf, tk.Row(1), tk.Column(1), tk.Sticky("news"))
	tk.Bind(v.c, "<ButtonPress-1>", tk.Command(func(e *tk.Event) { v.press(e) }))
	tk.Bind(v.c, "<B1-Motion>", tk.Command(func(e *tk.Event) { v.motion(e) }))
	tk.Bind(v.c, "<ButtonRelease-1>", tk.Command(func(e *tk.Event) { v.release(e) }))
	tk.Bind(v.c, "<ButtonPress-2>", tk.Command(func(e *tk.Event) { tcl("%s scan mark %d %d", v.c, e.X, e.Y) }))
	tk.Bind(v.c, "<B2-Motion>", tk.Command(func(e *tk.Event) { tcl("%s scan dragto %d %d 1", v.c, e.X, e.Y) }))
	tk.Bind(v.c, "<Control-MouseWheel>", tk.Command(func(e *tk.Event) {
		if e.Delta > 0 {
			v.setZoom(v.zoom * 1.1)
		} else {
			v.setZoom(v.zoom / 1.1)
		}
	}))
	tk.Bind(v.c, "<Delete>", tk.Command(func() { v.deleteSelected() }))
	tk.Bind(v.c, "<Escape>", tk.Command(func() { v.connect = nil; v.draw() }))
	tk.Bind(v.c, "<Control-z>", tk.Command(func() { v.doUndo() }))
	tk.Bind(v.c, "<Control-y>", tk.Command(func() { v.doRedo() }))

	// Right: the node's fields, the checks, a run.
	side := f.TFrame(tk.Padding("1m"))
	area := newScrollArea(side.Window)
	v.panel = area.inner
	tk.Grid(area.outer, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.Grid(label(side.Window, "Checks", "Heading"), tk.Row(1), tk.Column(0), tk.Sticky("w"))
	v.issues = newTree(side.Window, "node", []string{"issue"}, []int{90, 300}, tk.Height(5))
	tk.Bind(v.issues.tv, "<<TreeviewSelect>>", tk.Command(func() {
		if id := v.issues.selected(); id != "" {
			if node := tcl("%s item %s -text", v.issues.tv, id); node != "" && v.f != nil && v.f.Node(node) != nil {
				v.selectNode(node)
			}
		}
	}))
	tk.Grid(v.issues.frame, tk.Row(2), tk.Column(0), tk.Sticky("we"))
	run := side.TFrame()
	tk.Grid(label(run.Window, "Try it", "Heading"), tk.Row(0), tk.Column(0), tk.Columnspan(3), tk.Sticky("w"))
	v.caseE = entry(run.Window, "", 20)
	tip(v.caseE, "a case folder of the flow domain (case.json with its input)")
	tk.Grid(label(run.Window, "Case", ""), tk.Row(1), tk.Column(0), tk.Sticky("w"))
	tk.Grid(v.caseE, tk.Row(1), tk.Column(1), tk.Sticky("we"))
	tk.Grid(run.TButton(tk.Txt("…"), tk.Width(2), tk.Command(func() {
		chooseFolder("Case folder", func(p string) { v.caseE.Configure(tk.Textvariable(p)) })
	})), tk.Row(1), tk.Column(2))
	v.modelC = run.TCombobox(tk.Values(tclList(modelSpecs)), tk.Textvariable("fake/yes"), tk.Width(16))
	tk.Grid(label(run.Window, "Model", ""), tk.Row(2), tk.Column(0), tk.Sticky("w"))
	tk.Grid(v.modelC, tk.Row(2), tk.Column(1), tk.Columnspan(2), tk.Sticky("we"))
	rb := run.TFrame()
	runB := rb.TButton(tk.Txt("Run"), tk.Style("Accent.TButton"), tk.Command(func() { v.runCase() }))
	tip(runB, "save the flow, run the case through it, and light up the path it took")
	traceB := rb.TButton(tk.Txt("Open trace…"), tk.Command(func() {
		openFiles("Trace of a flow run", false, []filter{{"Traces", []string{".jsonl"}}, allFiles}, func(p []string) { v.lightTrace(p[0]) })
	}))
	stepB := rb.TButton(tk.Txt("In Trace tab"), tk.Command(func() {
		if v.litOut != "" {
			w.trace.open(v.litOut, v.litCase)
			w.selectView(w.trace.frame)
		}
	}))
	for _, b := range []*tk.TButtonWidget{runB, traceB, stepB} {
		tk.Pack(b, tk.Side("left"), tk.Padx("0 0.5m"))
	}
	tk.Grid(rb, tk.Row(3), tk.Column(0), tk.Columnspan(3), tk.Sticky("w"), tk.Pady("0.5m"))
	v.stepS = run.TScale(tk.Orient("horizontal"), tk.From(0), tk.To(1), tk.Command(func() {
		v.litStep = int(atofOr(tcl("%s get", v.stepS), 0) + 0.5)
		v.draw()
	}))
	tip(v.stepS, "step through the path the run took")
	tk.Grid(v.stepS, tk.Row(4), tk.Column(0), tk.Columnspan(3), tk.Sticky("we"))
	v.stepL = label(run.Window, "", "Muted")
	tk.Grid(v.stepL, tk.Row(5), tk.Column(0), tk.Columnspan(3), tk.Sticky("w"))
	tk.GridColumnConfigure(run, 1, tk.Weight(1))
	tk.Grid(run, tk.Row(3), tk.Column(0), tk.Sticky("we"), tk.Pady("1m"))
	tk.GridRowConfigure(side, 0, tk.Weight(1))
	tk.GridColumnConfigure(side, 0, tk.Weight(1))
	tk.Grid(side, tk.Row(1), tk.Column(2), tk.Sticky("news"))
	tk.GridRowConfigure(f, 1, tk.Weight(1))
	tk.GridColumnConfigure(f, 1, tk.Weight(1))
	tk.GridColumnConfigure(f, 2, tk.Minsize(380))
	restyle = append(restyle, func() { v.draw() })

	v.f = flow.New("untitled")
	v.saved = v.marshal()
	v.showPanel()
	v.draw()
	return v
}

func (v *flowView) marshal() string {
	b, err := v.f.Marshal()
	if err != nil {
		return ""
	}
	return string(b)
}

// load opens a flow file.
func (v *flowView) load(path string) {
	if !v.confirmLeave() {
		return
	}
	f, err := flow.Load(path)
	if err != nil {
		// A flow that does not check out still opens, to be fixed.
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			v.w.errorf("flow: %v", rerr)
			return
		}
		f = &flow.File{}
		if jerr := json.Unmarshal(b, f); jerr != nil {
			v.w.errorf("flow: %v", err)
			return
		}
	}
	f.Layout()
	v.path, v.f, v.sel, v.connect = path, f, "", nil
	v.saved = v.marshal()
	v.undo, v.redo = nil, nil
	v.clearLit()
	// A case beside the flow, to try it on.
	if v.caseE.Textvariable() == "" {
		if m := runs.CaseFolders(filepath.Join(filepath.Dir(filepath.Dir(path)), "cases")); len(m) > 0 {
			v.caseE.Configure(tk.Textvariable(m[0]))
		}
	}
	v.showPanel()
	v.draw()
	v.fit()
}

func (v *flowView) newFlow(path, name string) {
	if !v.confirmLeave() {
		return
	}
	v.path, v.f, v.sel = path, flow.New(name), ""
	v.saved = ""
	v.undo, v.redo = nil, nil
	v.clearLit()
	v.save()
	v.showPanel()
	v.draw()
	v.fit()
}

func (v *flowView) exampleMenu() {
	m := tk.Menu(tk.Tearoff(false))
	for _, name := range flow.ExampleFlows() {
		m.AddCommand(tk.Lbl(name), tk.Command(func() {
			f, _, err := flow.Open(name)
			if err != nil {
				v.w.errorf("flow: %v", err)
				return
			}
			saveFile("Save the example as", name+".json", func(p string) {
				b, err := f.Marshal()
				if err == nil {
					err = os.WriteFile(p, b, 0o644)
				}
				if err != nil {
					v.w.errorf("flow: %v", err)
					return
				}
				v.load(p)
			})
		}))
	}
	tcl("tk_popup %s [winfo pointerx .] [winfo pointery .]", m)
}

func (v *flowView) dirty() bool { return v.path != "" && v.marshal() != v.saved }

func (v *flowView) confirmLeave() bool {
	if !v.dirty() {
		return true
	}
	switch tk.MessageBox(tk.Title("Flow not saved"), tk.Msg(filepath.Base(v.path)+" has changes not saved."), tk.Detail("Save them first?"), tk.Type("yesnocancel")) {
	case "yes":
		return v.save()
	case "no":
		return true
	}
	return false
}

func (v *flowView) save() bool {
	if v.path == "" {
		saveFile("Save flow", v.f.Name+".json", func(p string) { v.path = p; v.save() })
		return false
	}
	b, err := v.f.Marshal()
	if err == nil {
		if err = os.MkdirAll(filepath.Dir(v.path), 0o755); err == nil {
			err = os.WriteFile(v.path, b, 0o644)
		}
	}
	if err != nil {
		v.w.errorf("save flow: %v", err)
		return false
	}
	v.saved = string(b)
	v.w.infof("saved %s", v.path)
	v.draw()
	return true
}

// change records the flow before a change, for undo.
func (v *flowView) change() {
	v.undo = append(v.undo, v.marshal())
	if len(v.undo) > 200 {
		v.undo = v.undo[1:]
	}
	v.redo = nil
}

func (v *flowView) restore(s string) {
	f := &flow.File{}
	if json.Unmarshal([]byte(s), f) != nil {
		return
	}
	v.f = f
	if v.f.Node(v.sel) == nil {
		v.sel = ""
	}
	v.showPanel()
	v.draw()
}

func (v *flowView) doUndo() {
	if len(v.undo) == 0 {
		return
	}
	v.redo = append(v.redo, v.marshal())
	s := v.undo[len(v.undo)-1]
	v.undo = v.undo[:len(v.undo)-1]
	v.restore(s)
}

func (v *flowView) doRedo() {
	if len(v.redo) == 0 {
		return
	}
	v.undo = append(v.undo, v.marshal())
	s := v.redo[len(v.redo)-1]
	v.redo = v.redo[:len(v.redo)-1]
	v.restore(s)
}

// ports are a node's out ports: its kind's, and a pick's route per option.
func ports(n flow.Node) []string {
	out := n.Ports()
	if n.Kind == flow.KindPick {
		for _, o := range n.Options {
			out = append(out, o.Key)
		}
	}
	for k := range n.Routes {
		found := false
		for _, p := range out {
			found = found || p == k
		}
		if !found {
			out = append(out, k)
		}
	}
	return out
}

func target(n *flow.Node, port string) string {
	switch port {
	case flow.PortNext:
		return n.Next
	case flow.PortYes:
		return n.Yes
	case flow.PortNo:
		return n.No
	}
	return n.Routes[port]
}

func setTarget(n *flow.Node, port, to string) {
	switch port {
	case flow.PortNext:
		n.Next = to
	case flow.PortYes:
		n.Yes = to
	case flow.PortNo:
		n.No = to
	default:
		if to == "" {
			delete(n.Routes, port)
			return
		}
		if n.Routes == nil {
			n.Routes = map[string]string{}
		}
		n.Routes[port] = to
	}
}

// A node's box: its title and kind on top, then a row per out port.
const (
	portTop = 44.0
	portRow = 16.0
)

func nodeHeight(n flow.Node) float64 {
	return max(flow.NodeHeight, portTop+float64(len(ports(n)))*portRow+4)
}

// portY is the height of a node's port pi, in flow units.
func portY(n flow.Node, pi int) float64 { return n.Y + portTop + float64(pi)*portRow + portRow/2 - 4 }

// draw redraws the graph.
func (v *flowView) draw() {
	c := v.c
	c.Delete("all")
	if v.f == nil {
		return
	}
	z := v.zoom
	v.bad = map[string]bool{}
	issues := v.f.Check()
	for _, is := range issues {
		if !is.Warning && is.Node != "" {
			v.bad[is.Node] = true
		}
	}
	v.fillIssues(issues)
	lit := map[string]int{}
	shown := v.lit
	if v.litStep > 0 && v.litStep <= len(v.lit) {
		shown = v.lit[:v.litStep]
	}
	for i, id := range shown {
		lit[id] = i + 1
	}
	litEdge := map[string]bool{}
	for i := 1; i < len(shown); i++ {
		litEdge[shown[i-1]+">"+shown[i]] = true
	}
	// Pixel sizes (negative), so the text scales with the boxes. Named
	// fonts: tk9.0 would quote a "family size" spec as one family name.
	font := sizedFont("DcideFlow", "TkDefaultFont", -max(int(13*z), 5))
	small := sizedFont("DcideFlowSmall", "TkDefaultFont", -max(int(11*z), 4))
	// Edges first, under the nodes.
	for _, n := range v.f.Nodes {
		for pi, p := range ports(n) {
			to := v.f.Node(target(&n, p))
			if to == nil {
				continue
			}
			x1, y1 := (n.X+flow.NodeWidth)*z, portY(n, pi)*z
			x2, y2 := to.X*z, (to.Y+nodeHeight(*to)/2)*z
			color, width := pal.muted, 1.5
			key := n.ID + ">" + to.ID
			if litEdge[key] {
				color, width = pal.accent, 3
			}
			dx := max(40*z, (x2-x1)/2)
			c.CreateLine(x1, y1, x1+dx, y1, x2-dx, y2, x2, y2, tk.Smooth(true), tk.Fill(color), tk.Width(width), tk.Linearrow("last"), tk.Tags("edge"))
			if p, ok := v.litProb[key]; ok && litEdge[key] {
				c.CreateText((x1+x2)/2, (y1+y2)/2-8*z, tk.Txt(fmt.Sprintf("%.2f", p)), tk.Fill(pal.accent), tk.Font(small))
			}
		}
		if n.Kind == flow.KindChild {
			if to := v.f.Node(n.Flow); to != nil {
				c.CreateLine((n.X+flow.NodeWidth/2)*z, (n.Y+nodeHeight(n))*z, (to.X+flow.NodeWidth/2)*z, to.Y*z,
					tk.Fill(KindColorOr(flow.KindChild)), tk.Dash(4, 3), tk.Linearrow("last"), tk.Tags("edge"))
			}
		}
	}
	for i, n := range v.f.Nodes {
		h := nodeHeight(n)
		x1, y1, x2, y2 := n.X*z, n.Y*z, (n.X+flow.NodeWidth)*z, (n.Y+h)*z
		tag := fmt.Sprintf("n%d", i)
		outline, ow := pal.border, 1.0
		switch {
		case v.bad[n.ID]:
			outline, ow = pal.err, 2.5
		case n.ID == v.sel:
			outline, ow = pal.accent, 3
		case lit[n.ID] > 0:
			outline, ow = pal.accent, 2
		}
		fill := pal.bg
		if lit[n.ID] > 0 && lit[n.ID] == len(shown) {
			fill = pal.sel
		}
		c.CreateRectangle(x1, y1, x2, y2, tk.Fill(fill), tk.Outline(outline), tk.Width(ow), tk.Tags(tag+" node"))
		c.CreateRectangle(x1, y1, x1+6*z, y2, tk.Fill(KindColorOr(n.Kind)), tk.Outline(""), tk.Tags(tag+" node"))
		c.CreateText(x1+12*z, y1+6*z, tk.Anchor("nw"), tk.Txt(clip(n.Label(), 19)), tk.Fill(pal.fg), tk.Font(font), tk.Tags(tag+" node"))
		sub := n.Kind
		if n.ID == v.f.Start {
			sub += " · start"
		}
		if lit[n.ID] > 0 {
			sub += fmt.Sprintf(" · #%d", lit[n.ID])
		}
		c.CreateText(x1+12*z, y1+22*z, tk.Anchor("nw"), tk.Txt(sub), tk.Fill(pal.muted), tk.Font(small), tk.Tags(tag+" node"))
		for pi, p := range ports(n) {
			py := portY(n, pi) * z
			pt := fmt.Sprintf("p%d_%d", i, pi)
			color := pal.muted
			if target(&n, p) == "" {
				color = pal.warn
			}
			if v.connect != nil && v.connect[0] == n.ID && v.connect[1] == p {
				color = pal.accent
			}
			label := p
			if to := target(&n, p); to != "" {
				label += " → " + to
			}
			c.CreateText(x2-10*z, py, tk.Anchor("e"), tk.Txt(clip(label, 22)), tk.Fill(pal.muted), tk.Font(small), tk.Tags(tag+" node"))
			r := 5 * z
			c.CreateOval(x2-r, py-r, x2+r, py+r, tk.Fill(color), tk.Outline(pal.bg), tk.Tags(pt+" port"))
		}
	}
	tcl(`set bb [%[1]s bbox all]; if {$bb ne ""} { %[1]s configure -scrollregion [list [expr {[lindex $bb 0]-80}] [expr {[lindex $bb 1]-80}] [expr {[lindex $bb 2]+200}] [expr {[lindex $bb 3]+200}]] }`, c)
	name := v.f.Name
	if v.path != "" {
		name = filepath.Base(v.path)
	}
	if v.dirty() {
		name += " ●"
	}
	v.title.Configure(tk.Txt(name))
	v.zoomL.Configure(tk.Txt(fmt.Sprintf("%.0f%%", v.zoom*100)))
	v.drawMini()
}

// KindColorOr is a kind's colour, grey for one unknown.
func KindColorOr(kind string) string {
	if c, ok := flow.KindColor[kind]; ok {
		return c
	}
	return "#888888"
}

func (v *flowView) fillIssues(issues []flow.Issue) {
	v.issues.clear()
	for i, is := range issues {
		tag := "failed"
		if is.Warning {
			tag = "dim"
		}
		v.issues.add("", fmt.Sprint(i), is.Node, []string{is.Message}, tag)
	}
	if len(issues) == 0 {
		v.issues.add("", "ok", "", []string{"✓ the flow runs"}, "ok")
	}
}

// bounds are the nodes' extent, in flow units.
func (v *flowView) bounds() (x1, y1, x2, y2 float64) {
	if len(v.f.Nodes) == 0 {
		return 0, 0, 100, 100
	}
	x1, y1, x2, y2 = 1e9, 1e9, -1e9, -1e9
	for _, n := range v.f.Nodes {
		x1, y1 = min(x1, n.X), min(y1, n.Y)
		x2, y2 = max(x2, n.X+flow.NodeWidth), max(y2, n.Y+nodeHeight(n))
	}
	return
}

func (v *flowView) drawMini() {
	m := v.mini
	m.Delete("all")
	if v.f == nil {
		return
	}
	x1, y1, x2, y2 := v.bounds()
	mw, mh := 150.0, 110.0
	s := min(mw/(x2-x1+40), mh/(y2-y1+40))
	ox, oy := x1-20, y1-20
	for _, n := range v.f.Nodes {
		color := KindColorOr(n.Kind)
		m.CreateRectangle((n.X-ox)*s, (n.Y-oy)*s, (n.X+flow.NodeWidth-ox)*s, (n.Y+nodeHeight(n)-oy)*s, tk.Fill(color), tk.Outline(""))
	}
	// The view.
	var vx1, vx2, vy1, vy2 float64
	_, _ = fmt.Sscan(tcl("%s canvasx 0", v.c), &vx1)
	_, _ = fmt.Sscan(tcl("%s canvasy 0", v.c), &vy1)
	_, _ = fmt.Sscan(tcl("%s canvasx [winfo width %s]", v.c, v.c), &vx2)
	_, _ = fmt.Sscan(tcl("%s canvasy [winfo height %s]", v.c, v.c), &vy2)
	z := v.zoom
	m.CreateRectangle((vx1/z-ox)*s, (vy1/z-oy)*s, (vx2/z-ox)*s, (vy2/z-oy)*s, tk.Outline(pal.accent), tk.Width(1.5))
}

// miniJump scrolls the view to a point of the minimap.
func (v *flowView) miniJump(mx, my int) {
	x1, y1, x2, y2 := v.bounds()
	s := min(150.0/(x2-x1+40), 110.0/(y2-y1+40))
	fx, fy := float64(mx)/s+x1-20, float64(my)/s+y1-20
	v.centerOn(fx, fy)
}

// centerOn scrolls a point of the flow to the view's middle.
func (v *flowView) centerOn(fx, fy float64) {
	var r [4]float64
	_, _ = fmt.Sscan(tcl("%s cget -scrollregion", v.c), &r[0], &r[1], &r[2], &r[3])
	w, h := r[2]-r[0], r[3]-r[1]
	if w <= 0 || h <= 0 {
		return
	}
	vw, vh := float64(atoi(tcl("winfo width %s", v.c))), float64(atoi(tcl("winfo height %s", v.c)))
	tcl("%s xview moveto %f", v.c, max(0, (fx*v.zoom-r[0]-vw/2)/w))
	tcl("%s yview moveto %f", v.c, max(0, (fy*v.zoom-r[1]-vh/2)/h))
	v.drawMini()
}

func (v *flowView) setZoom(z float64) {
	v.zoom = max(0.25, min(z, 3))
	v.draw()
}

// fit zooms so the whole flow shows.
func (v *flowView) fit() {
	x1, y1, x2, y2 := v.bounds()
	vw, vh := float64(atoi(tcl("winfo width %s", v.c))), float64(atoi(tcl("winfo height %s", v.c)))
	if vw < 50 || vh < 50 {
		vw, vh = 900, 600
	}
	v.setZoom(max(0.7, min(vw/(x2-x1+120), vh/(y2-y1+120), 1.5)))
	v.centerOn((x1+x2)/2, (y1+y2)/2)
}

func (v *flowView) arrange() {
	v.change()
	for i := range v.f.Nodes {
		v.f.Nodes[i].X, v.f.Nodes[i].Y = 0, 0
	}
	v.f.Layout()
	v.draw()
	v.fit()
}

// at is what is under a canvas point: a node, or a port of one.
func (v *flowView) at(e *tk.Event) (node, port string, x, y float64) {
	_, _ = fmt.Sscan(tcl("%s canvasx %d", v.c, e.X), &x)
	_, _ = fmt.Sscan(tcl("%s canvasy %d", v.c, e.Y), &y)
	items := strings.Fields(tcl("%s find overlapping %f %f %f %f", v.c, x-2, y-2, x+2, y+2))
	for i := len(items) - 1; i >= 0; i-- {
		for _, t := range strings.Fields(tcl("%s gettags %s", v.c, items[i])) {
			var ni, pi int
			if n, _ := fmt.Sscanf(t, "p%d_%d", &ni, &pi); n == 2 && ni < len(v.f.Nodes) {
				nd := v.f.Nodes[ni]
				if ps := ports(nd); pi < len(ps) {
					return nd.ID, ps[pi], x, y
				}
			}
			if n, _ := fmt.Sscanf(t, "n%d", &ni); n == 1 && ni < len(v.f.Nodes) && !strings.Contains(t, "_") {
				return v.f.Nodes[ni].ID, "", x, y
			}
		}
	}
	return "", "", x, y
}

func (v *flowView) press(e *tk.Event) {
	tk.Focus(v.c)
	node, port, x, y := v.at(e)
	switch {
	case port != "":
		v.connect = &[2]string{node, port}
		v.w.statusRunf("Wiring %s's %s: click the node it goes to (Esc: none)", node, port)
		v.draw()
	case node != "" && v.connect != nil:
		from := v.f.Node(v.connect[0])
		if from != nil {
			v.change()
			setTarget(from, v.connect[1], node)
		}
		v.connect = nil
		v.w.statusRunf("")
		v.showPanel()
		v.draw()
	case node != "":
		n := v.f.Node(node)
		v.drag.id, v.drag.x, v.drag.y, v.drag.moved = node, x/v.zoom-n.X, y/v.zoom-n.Y, false
		v.selectNode(node)
	default:
		if v.connect != nil {
			// A click on nothing unwires the port.
			if from := v.f.Node(v.connect[0]); from != nil && target(from, v.connect[1]) != "" {
				v.change()
				setTarget(from, v.connect[1], "")
			}
			v.connect = nil
			v.w.statusRunf("")
		}
		v.sel = ""
		v.showPanel()
		v.draw()
	}
}

func (v *flowView) motion(e *tk.Event) {
	if v.drag.id == "" {
		return
	}
	n := v.f.Node(v.drag.id)
	if n == nil {
		return
	}
	var x, y float64
	_, _ = fmt.Sscan(tcl("%s canvasx %d", v.c, e.X), &x)
	_, _ = fmt.Sscan(tcl("%s canvasy %d", v.c, e.Y), &y)
	if !v.drag.moved {
		v.change()
		v.drag.moved = true
	}
	// Snap to a 10-unit grid.
	n.X = float64(int((x/v.zoom-v.drag.x)/10+0.5) * 10)
	n.Y = float64(int((y/v.zoom-v.drag.y)/10+0.5) * 10)
	v.draw()
}

func (v *flowView) release(*tk.Event) { v.drag.id = "" }

func (v *flowView) selectNode(id string) {
	v.sel = id
	v.showPanel()
	v.draw()
}

// addNode adds a node of a kind at the view's middle.
func (v *flowView) addNode(kind string) {
	v.change()
	id := kind
	for i := 2; v.f.Node(id) != nil; i++ {
		id = fmt.Sprintf("%s%d", kind, i)
	}
	var x, y float64
	_, _ = fmt.Sscan(tcl("%s canvasx [expr {[winfo width %s]/2}]", v.c, v.c), &x)
	_, _ = fmt.Sscan(tcl("%s canvasy [expr {[winfo height %s]/2}]", v.c, v.c), &y)
	n := flow.Node{ID: id, Kind: kind, X: float64(int(x/v.zoom/10) * 10), Y: float64(int(y/v.zoom/10) * 10)}
	switch kind {
	case flow.KindQuestion:
		n.Task = "Read the input."
		n.Questions = harness.Questions{{ID: "ok", Question: harness.BoolQuestion("Does the input do what it should?", "It does.", "It does not.")}}
	case flow.KindPick:
		n.Instructions = "Which fits best?"
		n.Options = []flow.Option{{Key: "a", Text: "The first"}, {Key: "b", Text: "The second"}}
		n.Limit = 1
	case flow.KindRule:
		th := 0.5
		n.Rule = &harness.Rule{Kind: harness.RuleLeaf, Leaf: "vars.ask.ok"}
		n.Threshold = &th
	case flow.KindSet:
		n.Set = map[string]json.RawMessage{"seen": json.RawMessage("true")}
	case flow.KindChild:
		n.Flow = v.f.Start
	case flow.KindEnd:
		n.Result = "done"
	}
	// Wire the selected node's free port to it.
	if s := v.f.Node(v.sel); s != nil {
		for _, p := range ports(*s) {
			if target(s, p) == "" {
				setTarget(s, p, id)
				break
			}
		}
	}
	v.f.Nodes = append(v.f.Nodes, n)
	if kind == flow.KindStart && v.f.Start == "" {
		v.f.Start = id
	}
	v.selectNode(id)
}

func (v *flowView) deleteSelected() {
	if v.sel == "" {
		return
	}
	v.change()
	id := v.sel
	out := v.f.Nodes[:0]
	for _, n := range v.f.Nodes {
		if n.ID != id {
			out = append(out, n)
		}
	}
	v.f.Nodes = out
	for i := range v.f.Nodes {
		n := &v.f.Nodes[i]
		for _, p := range ports(*n) {
			if target(n, p) == id {
				setTarget(n, p, "")
			}
		}
		if n.Flow == id {
			n.Flow = ""
		}
	}
	if v.f.Start == id {
		v.f.Start = ""
	}
	v.sel = ""
	v.showPanel()
	v.draw()
}

// panel fields: what a field is, how it reads and writes a node.
type nodeField struct {
	name, help string
	kinds      []string // the kinds that have it; nil: all
	multiline  bool
	json       bool
	get        func(n *flow.Node) string
	set        func(n *flow.Node, s string) error
}

func jsonOf(v any) string {
	b, err := harness.MarshalJSON(v)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(indentJSON(b)))
}

func setJSON(s string, into any) error {
	s = strings.TrimSpace(s)
	if s == "" || s == "null" {
		s = "null"
	}
	return json.Unmarshal([]byte(s), into)
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

var nodeFields = []nodeField{
	{name: "id", help: "the node's id, which edges name", get: func(n *flow.Node) string { return n.ID }, set: func(n *flow.Node, s string) error {
		if strings.TrimSpace(s) == "" {
			return fmt.Errorf("a node needs an id")
		}
		n.ID = strings.TrimSpace(s)
		return nil
	}},
	{name: "title", help: "a label for people; the model never sees it", get: func(n *flow.Node) string { return n.Title }, set: func(n *flow.Node, s string) error { n.Title = s; return nil }},
	{name: "task", help: "what the model is told the work is", kinds: []string{flow.KindQuestion, flow.KindPick}, multiline: true,
		get: func(n *flow.Node) string { return n.Task }, set: func(n *flow.Node, s string) error { n.Task = s; return nil }},
	{name: "show", help: "the state paths the model reads, comma-separated (input.text, vars.x); all of input and vars when empty", kinds: []string{flow.KindQuestion, flow.KindPick},
		get: func(n *flow.Node) string { return strings.Join(n.Show, ", ") }, set: func(n *flow.Node, s string) error { n.Show = splitList(s); return nil }},
	{name: "questions", help: "the questions, by id: {\"id\": {\"type\": \"noul\"|\"choice\"|\"score\", \"instructions\": ..., \"criteria\": ...}}", kinds: []string{flow.KindQuestion}, multiline: true, json: true,
		get: func(n *flow.Node) string { return jsonOf(n.Questions) }, set: func(n *flow.Node, s string) error {
			var qs harness.Questions
			if err := setJSON(s, &qs); err != nil {
				return err
			}
			for _, q := range qs {
				if err := q.Question.Check(); err != nil {
					return fmt.Errorf("%s: %w", q.ID, err)
				}
			}
			n.Questions = qs
			return nil
		}},
	{name: "instructions", help: "the pick's question", kinds: []string{flow.KindPick}, multiline: true,
		get: func(n *flow.Node) string { return n.Instructions }, set: func(n *flow.Node, s string) error { n.Instructions = s; return nil }},
	{name: "options", help: "the fixed choices: [{\"key\", \"text\", \"priority\"}]; lower priority stays when there are too many", kinds: []string{flow.KindPick}, multiline: true, json: true,
		get: func(n *flow.Node) string { return jsonOf(n.Options) }, set: func(n *flow.Node, s string) error { n.Options = nil; return setJSON(s, &n.Options) }},
	{name: "from", help: "a path to a list of choices (strings, or {key, text}) instead of options", kinds: []string{flow.KindPick},
		get: func(n *flow.Node) string { return n.From }, set: func(n *flow.Node, s string) error { n.From = strings.TrimSpace(s); return nil }},
	{name: "limit", help: "how many choices the model may pick", kinds: []string{flow.KindPick},
		get: func(n *flow.Node) string { return fmt.Sprint(n.Limit) }, set: func(n *flow.Node, s string) error { n.Limit = atoi(s); return nil }},
	{name: "rule", help: "the test: a path, path=value, or {\"all\"|\"any\": [...]}, {\"not\": r}, {\"if\": r, \"then\": r}, {\"atLeast\": n, \"of\": [...]}", kinds: []string{flow.KindRule}, multiline: true, json: true,
		get: func(n *flow.Node) string { return jsonOf(n.Rule) }, set: func(n *flow.Node, s string) error {
			var r *harness.Rule
			if err := setJSON(s, &r); err != nil {
				return err
			}
			n.Rule = r
			return nil
		}},
	{name: "threshold", help: "a number at or over this holds (default 0.5)", kinds: []string{flow.KindRule},
		get: func(n *flow.Node) string {
			if n.Threshold == nil {
				return ""
			}
			return fmt.Sprint(*n.Threshold)
		}, set: func(n *flow.Node, s string) error {
			if strings.TrimSpace(s) == "" {
				n.Threshold = nil
				return nil
			}
			f, err := atof(s)
			if err != nil {
				return err
			}
			n.Threshold = &f
			return nil
		}},
	{name: "set", help: "variables set to JSON values: {\"name\": value}", kinds: []string{flow.KindSet}, multiline: true, json: true,
		get: func(n *flow.Node) string { return jsonOf(n.Set) }, set: func(n *flow.Node, s string) error { n.Set = nil; return setJSON(s, &n.Set) }},
	{name: "add", help: "numbers added to variables: {\"name\": 1}", kinds: []string{flow.KindSet}, json: true,
		get: func(n *flow.Node) string { return jsonOf(n.Add) }, set: func(n *flow.Node, s string) error { n.Add = nil; return setJSON(s, &n.Add) }},
	{name: "copy", help: "paths copied into variables: {\"name\": \"input.x\"}", kinds: []string{flow.KindSet}, json: true,
		get: func(n *flow.Node) string { return jsonOf(n.Copy) }, set: func(n *flow.Node, s string) error { n.Copy = nil; return setJSON(s, &n.Copy) }},
	{name: "flow", help: "the node the child session starts at", kinds: []string{flow.KindChild},
		get: func(n *flow.Node) string { return n.Flow }, set: func(n *flow.Node, s string) error { n.Flow = strings.TrimSpace(s); return nil }},
	{name: "input", help: "the path whose value is the child's input; all of input when empty", kinds: []string{flow.KindChild},
		get: func(n *flow.Node) string { return n.Input }, set: func(n *flow.Node, s string) error { n.Input = strings.TrimSpace(s); return nil }},
	{name: "store", help: "the variable that keeps the node's answers or result; its id when empty", kinds: []string{flow.KindQuestion, flow.KindPick, flow.KindChild},
		get: func(n *flow.Node) string { return n.Store }, set: func(n *flow.Node, s string) error { n.Store = strings.TrimSpace(s); return nil }},
	{name: "result", help: "how a run that ends here ended, such as escalated", kinds: []string{flow.KindEnd},
		get: func(n *flow.Node) string { return n.Result }, set: func(n *flow.Node, s string) error { n.Result = strings.TrimSpace(s); return nil }},
	{name: "outcome", help: "the variables the outcome reports, comma-separated; all when empty", kinds: []string{flow.KindEnd},
		get: func(n *flow.Node) string { return strings.Join(n.Outcome, ", ") }, set: func(n *flow.Node, s string) error { n.Outcome = splitList(s); return nil }},
}

// showPanel shows the selected node's fields, or the flow's.
func (v *flowView) showPanel() {
	for _, c := range tk.WinfoChildren(v.panel.Window) {
		tk.Destroy(c)
	}
	p := v.panel.Window
	n := v.f.Node(v.sel)
	v.panelOf = v.sel
	row := 0
	note := label(p, "", "Error", tk.Wraplength("85m"))
	if n == nil {
		v.flowPanel(p, note)
		return
	}
	tk.Grid(label(p, n.Kind+" node", "Heading"), tk.Row(row), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
	row++
	type got struct {
		f    nodeField
		read func() string
	}
	var fields []got
	for _, f := range nodeFields {
		if f.kinds != nil {
			has := false
			for _, k := range f.kinds {
				has = has || k == n.Kind
			}
			if !has {
				continue
			}
		}
		lb := label(p, f.name, "")
		tip(lb, f.help)
		tk.Grid(lb, tk.Row(row), tk.Column(0), tk.Sticky("nw"), tk.Padx("0 1m"), tk.Pady("0.3m"))
		if f.multiline {
			h := 3
			if f.json {
				h = 6
			}
			box := newTextBox(p, h, tk.Font("TkFixedFont"), tk.Width(34))
			box.set(f.get(n))
			tk.Grid(box.frame, tk.Row(row), tk.Column(1), tk.Sticky("we"), tk.Pady("0.3m"))
			fields = append(fields, got{f, box.text})
		} else {
			e := entry(p, f.get(n), 30)
			tip(e, f.help)
			tk.Grid(e, tk.Row(row), tk.Column(1), tk.Sticky("we"), tk.Pady("0.3m"))
			fields = append(fields, got{f, e.Textvariable})
		}
		row++
	}
	if n.Kind == flow.KindQuestion {
		qb := p.TFrame()
		for _, t := range []struct{ name, json string }{
			{"+ yes/no", `{"type": "noul", "instructions": "Is it so?", "criteria": {"true": "It is.", "false": "It is not."}}`},
			{"+ choice", `{"type": "choice", "instructions": "Which is it?", "criteria": {"a": "The first", "b": "The second"}}`},
			{"+ score", `{"type": "score", "instructions": "How much?", "criteria": ["none", "some", "a lot"]}`},
		} {
			b := qb.TButton(tk.Txt(t.name), tk.Command(func() {
				var q harness.Question
				if err := json.Unmarshal([]byte(t.json), &q); err != nil {
					note.Configure(tk.Txt(err.Error()))
					return
				}
				v.change()
				id := "q"
				for i := 2; ; i++ {
					if _, ok := n.Questions.Get(id); !ok {
						break
					}
					id = fmt.Sprintf("q%d", i)
				}
				n.Questions = append(n.Questions, harness.Named{ID: id, Question: q})
				v.showPanel()
				v.draw()
			}))
			tk.Pack(b, tk.Side("left"), tk.Padx("0 0.5m"))
		}
		tk.Grid(qb, tk.Row(row), tk.Column(1), tk.Sticky("w"))
		row++
	}
	// Ports: where each goes.
	ids := []string{""}
	for _, o := range v.f.Nodes {
		if o.ID != n.ID {
			ids = append(ids, o.ID)
		}
	}
	portBoxes := map[string]*tk.TComboboxWidget{}
	for _, port := range ports(*n) {
		tk.Grid(label(p, "→ "+port, ""), tk.Row(row), tk.Column(0), tk.Sticky("w"), tk.Pady("0.3m"))
		cb := p.TCombobox(tk.Values(tclList(ids)), tk.Textvariable(target(n, port)), tk.State("readonly"), tk.Width(20))
		tip(cb, "the node "+port+" goes to")
		tk.Grid(cb, tk.Row(row), tk.Column(1), tk.Sticky("w"), tk.Pady("0.3m"))
		portBoxes[port] = cb
		row++
	}
	tk.Grid(note, tk.Row(row), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
	row++
	bar := p.TFrame()
	apply := bar.TButton(tk.Txt("Apply"), tk.Style("Accent.TButton"), tk.Command(func() {
		before := v.marshal()
		old := *n
		oldID := n.ID
		for _, g := range fields {
			if err := g.f.set(n, g.read()); err != nil {
				*n = old
				note.Configure(tk.Txt(g.f.name + ": " + err.Error()))
				return
			}
		}
		for port, cb := range portBoxes {
			setTarget(n, port, cb.Textvariable())
		}
		if n.ID != oldID {
			if v.f.Node(n.ID) != n {
				*n = old
				note.Configure(tk.Txt("id: another node is " + n.ID))
				return
			}
			v.rename(oldID, n.ID)
		}
		v.undo = append(v.undo, before)
		v.redo = nil
		v.sel = n.ID
		v.showPanel()
		v.draw()
	}))
	del := bar.TButton(tk.Txt("Delete node"), tk.Command(func() { v.deleteSelected() }))
	start := bar.TButton(tk.Txt("Make start"), tk.Command(func() { v.change(); v.f.Start = n.ID; v.draw(); v.showPanel() }))
	tip(start, "runs start at this node")
	for _, b := range []*tk.TButtonWidget{apply, del, start} {
		tk.Pack(b, tk.Side("left"), tk.Padx("0 0.5m"))
	}
	tk.Grid(bar, tk.Row(row), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"), tk.Pady("1m"))
	tk.GridColumnConfigure(p, 1, tk.Weight(1))
}

// rename follows a node's new id in every edge.
func (v *flowView) rename(from, to string) {
	for i := range v.f.Nodes {
		n := &v.f.Nodes[i]
		for _, p := range ports(*n) {
			if target(n, p) == from {
				setTarget(n, p, to)
			}
		}
		if n.Flow == from {
			n.Flow = to
		}
	}
	if v.f.Start == from {
		v.f.Start = to
	}
}

// flowPanel shows the flow's own fields.
func (v *flowView) flowPanel(p *tk.Window, note *tk.TLabelWidget) {
	tk.Grid(label(p, "The flow", "Heading"), tk.Row(0), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
	name := entry(p, v.f.Name, 30)
	version := entry(p, v.f.Version, 30)
	summary := newTextBox(p, 3, tk.Width(34))
	summary.set(v.f.Summary)
	var ids []string
	for _, n := range v.f.Nodes {
		ids = append(ids, n.ID)
	}
	start := p.TCombobox(tk.Values(tclList(ids)), tk.Textvariable(v.f.Start), tk.State("readonly"), tk.Width(20))
	limits := newTextBox(p, 4, tk.Font("TkFixedFont"), tk.Width(34))
	limits.set(jsonOf(v.f.Limits))
	rows := []struct {
		name, help string
		w          tk.Widget
	}{
		{"name", "the flow's name, in run records", name},
		{"version", "bump it when the flow changes what runs do: runs record it", version},
		{"summary", "what the flow is for", summary.frame},
		{"start", "the node runs start at", start},
		{"limits", "steps and requests a run may take: {\"steps\": 20, \"windowShare\": 0.9}", limits.frame},
	}
	for i, r := range rows {
		lb := label(p, r.name, "")
		tip(lb, r.help)
		tk.Grid(lb, tk.Row(i+1), tk.Column(0), tk.Sticky("nw"), tk.Padx("0 1m"), tk.Pady("0.3m"))
		tk.Grid(r.w, tk.Row(i+1), tk.Column(1), tk.Sticky("we"), tk.Pady("0.3m"))
	}
	tk.Grid(note, tk.Row(len(rows)+1), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
	apply := p.TButton(tk.Txt("Apply"), tk.Style("Accent.TButton"), tk.Command(func() {
		var lim harness.Limits
		if err := setJSON(limits.text(), &lim); err != nil {
			note.Configure(tk.Txt("limits: " + err.Error()))
			return
		}
		v.change()
		v.f.Name, v.f.Version, v.f.Summary = strings.TrimSpace(name.Textvariable()), strings.TrimSpace(version.Textvariable()), summary.text()
		v.f.Start, v.f.Limits = start.Textvariable(), lim
		v.showPanel()
		v.draw()
	}))
	tk.Grid(apply, tk.Row(len(rows)+2), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"), tk.Pady("1m"))
	tk.Grid(label(p, "Select a node to edit it; add nodes from the palette.", "Muted", tk.Wraplength("85m")), tk.Row(len(rows)+3), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
	tk.GridColumnConfigure(p, 1, tk.Weight(1))
}

func (v *flowView) export(kind string) {
	name := strings.TrimSuffix(filepath.Base(v.path), filepath.Ext(v.path))
	if name == "" {
		name = v.f.Name
	}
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

func (v *flowView) clearLit() {
	v.lit, v.litProb, v.litStep, v.litOut, v.litCase = nil, map[string]float64{}, 0, "", ""
	v.stepL.Configure(tk.Txt(""))
}

// runCase saves the flow and runs the case through it, then lights the
// path.
func (v *flowView) runCase() {
	if !v.save() {
		return
	}
	folder := strings.TrimSpace(v.caseE.Textvariable())
	if folder == "" {
		v.w.errorf("flow: pick a case folder to run")
		return
	}
	runner, err := domains.Runner(flow.Name, map[string]string{"flow": v.path})
	if err != nil {
		v.w.errorf("flow: %v", err)
		return
	}
	spec := v.modelC.Textvariable()
	dir, err := os.MkdirTemp("", "dcide-flow-run-")
	if err != nil {
		v.w.errorf("flow: %v", err)
		return
	}
	v.w.statusRunf("Running %s through %s with %s…", filepath.Base(folder), v.f.Name, spec)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		err := func() error {
			d, closeFn, err := v.w.openDecider(ctx, spec)
			if err != nil {
				return err
			}
			defer closeFn()
			return runs.RunCases(ctx, runner, []string{folder}, d, runs.Options{
				Out: dir, Concurrency: 1, Flags: map[string]string{"flow": v.path}, Source: runs.Source{Version: "dcide " + v.w.app.Version},
			})
		}()
		post(func() {
			if err != nil {
				v.w.errorf("flow run: %v", err)
				return
			}
			ids, _ := runs.CaseIDs(dir)
			if len(ids) == 0 {
				v.w.errorf("flow run: no case ran")
				return
			}
			v.lightTrace(runs.CaseFiles(dir, ids[0]).Trace)
			v.litOut, v.litCase = dir, ids[0]
			if res, err := runs.ReadResult(dir, ids[0]); err == nil {
				v.w.statusRunf("%s: %s after %d steps", ids[0], endingText(*res), res.Steps)
				v.w.infof("%s: %s", ids[0], compactJSON(res.Outcome))
			}
		})
	}()
}

// lightTrace lights the path a flow trace took, with the probability of
// each pick and rule that chose an edge where the trace has it.
func (v *flowView) lightTrace(path string) {
	entries, err := runs.ReadTrace(path)
	if err != nil {
		v.w.errorf("trace: %v", err)
		return
	}
	v.clearLit()
	v.litOut, v.litCase = filepath.Dir(filepath.Dir(filepath.Dir(path))), filepath.Base(filepath.Dir(path))
	var last []string
	asked := map[int]string{} // step → the node that asked
	var answers []harness.Entry
	for _, e := range entries {
		switch e.Type {
		case harness.EntryState:
			var s struct {
				Node string   `json:"node"`
				Path []string `json:"path"`
			}
			if json.Unmarshal(e.State, &s) == nil {
				last = s.Path
				asked[e.Step+1] = s.Node
			}
		case harness.EntryAnswers:
			answers = append(answers, e)
		}
	}
	v.lit = last
	// The probability each answering node gave its way out: a pick's pick,
	// a question's first bool.
	for _, a := range answers {
		from := asked[a.Step]
		if from == "" {
			continue
		}
		next := ""
		for i, id := range last {
			if id == from && i+1 < len(last) {
				next = last[i+1]
			}
		}
		if next == "" {
			continue
		}
		ids := make([]string, 0, len(a.Answers))
		for id := range a.Answers {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			ans := a.Answers[id]
			switch ans.Type {
			case harness.TypeChoice:
				v.litProb[from+">"+next] = ans.Probabilities[ans.Choice]
			case harness.TypeBool:
				v.litProb[from+">"+next] = ans.Probability
			}
			break
		}
	}
	v.litStep = len(v.lit)
	v.stepS.Configure(tk.From(1), tk.To(max(len(v.lit), 1)))
	tcl("%s set %d", v.stepS, v.litStep)
	v.stepL.Configure(tk.Txt(fmt.Sprintf("path: %s", strings.Join(v.lit, " → "))))
	v.draw()
}

// compactJSON is JSON in one line.
func compactJSON(b []byte) string {
	var out bytes.Buffer
	if json.Compact(&out, b) != nil {
		return string(b)
	}
	return out.String()
}

// sizedFont is a named font like base at size (negative: pixels), made on
// first use.
func sizedFont(name, base string, size int) string {
	if tcl("lsearch [font names] %s", name) == "-1" {
		tcl("font create %s {*}[font actual %s]", name, base)
	}
	tcl("font configure %s -size %d", name, size)
	return name
}
