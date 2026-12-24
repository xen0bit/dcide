package gui

import (
	"fmt"
	"path/filepath"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/flow"
)

// canvas is the graph being edited: a port (●) is dragged, or clicked, onto
// the node it goes to.
func (v *flowsView) canvas(f *tk.Window) {
	head := f.TFrame(tk.Padding("1m 0"))
	v.title = label(head.Window, "", "Heading")
	v.status = head.TButton(tk.Txt(""), tk.Style("Toolbutton"), tk.Command(func() { v.showFirstIssue() }))
	tip(v.status, "what would stop the flow running; click to go to it")
	tk.Grid(v.title, tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(v.status, tk.Row(0), tk.Column(1), tk.Sticky("w"), tk.Padx("2m"))
	// A run's progress is beside the title, one line of a row whose height
	// it does not change: the graph stays put as runs begin and end.
	v.meter = newMeterBar(head.Window, 120)
	v.meter.text.Configure(tk.Wraplength(0))
	tk.Grid(v.meter.frame, tk.Row(0), tk.Column(2), tk.Sticky("we"))
	tk.GridRemove(v.meter.frame.Window)
	tk.GridColumnConfigure(head, 2, tk.Weight(1))
	tk.Grid(head, tk.Row(0), tk.Column(0), tk.Columnspan(2), tk.Sticky("we"))
	v.redraw = v.draw
	v.build(f, 1)
	hint := f.TFrame()
	tk.Grid(label(hint.Window, "Click a node to edit it · drag it to move it · drag a port (●) onto a node to connect them · Delete removes · middle button pans · Ctrl+wheel zooms", "Muted"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	v.zoomL = label(hint.Window, "100%", "Muted")
	tk.Grid(v.zoomL, tk.Row(0), tk.Column(1), tk.Sticky("e"))
	zo := hint.TButton(tk.Txt("−"), tk.Width(2), tk.Style("Toolbutton"), tk.Command(func() { v.moved = true; v.setZoom(v.zoom / 1.2) }))
	zi := hint.TButton(tk.Txt("+"), tk.Width(2), tk.Style("Toolbutton"), tk.Command(func() { v.moved = true; v.setZoom(v.zoom * 1.2) }))
	tk.Grid(zo, tk.Row(0), tk.Column(2))
	tk.Grid(zi, tk.Row(0), tk.Column(3))
	tk.GridColumnConfigure(hint, 0, tk.Weight(1))
	tk.Grid(hint, tk.Row(3), tk.Column(0), tk.Columnspan(2), tk.Sticky("we"), tk.Padx("1m"))
	tk.GridRowConfigure(f, 1, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
	tk.Bind(v.c, "<ButtonPress-1>", tk.Command(func(e *tk.Event) { v.press(e) }))
	tk.Bind(v.c, "<B1-Motion>", tk.Command(func(e *tk.Event) { v.motion(e) }))
	tk.Bind(v.c, "<ButtonRelease-1>", tk.Command(func(e *tk.Event) { v.release(e) }))
	tk.Bind(v.c, "<Delete>", tk.Command(func() { v.deleteSelected() }))
	tk.Bind(v.c, "<Escape>", tk.Command(func() { v.connect = nil; v.draw() }))
	tk.Bind(v.c, "<Control-z>", tk.Command(func() { v.doUndo() }))
	tk.Bind(v.c, "<Control-y>", tk.Command(func() { v.doRedo() }))
}

// draw redraws the graph, and the title and checks above it.
func (v *flowsView) draw() {
	if names := v.f.NamesFiles(); names != v.namesFiles {
		v.namesFiles = names
		v.in.defaultMode(!names)
	}
	issues := v.issues()
	v.bad = map[string]bool{}
	errs, warns := 0, 0
	for _, is := range issues {
		if is.Warning {
			warns++
		} else {
			errs++
			if is.Node != "" {
				v.bad[is.Node] = true
			}
		}
	}
	switch {
	case errs > 0:
		v.status.Configure(tk.Txt(fmt.Sprintf("✗ %d %s to fix before it runs", errs, plural("problem", errs))))
	case warns > 0:
		v.status.Configure(tk.Txt(fmt.Sprintf("✓ ready to run · %d %s", warns, plural("warning", warns))))
	default:
		v.status.Configure(tk.Txt("✓ ready to run"))
	}
	v.paint()
	name := v.whole().Name
	if v.path != "" {
		name = filepath.Base(v.path)
	} else {
		name += " (not saved)"
	}
	if v.path != "" && v.dirty() {
		name += " ●"
	}
	if n := len(v.trail); n > 0 {
		name += " › " + v.trail[n-1].name
	}
	v.title.Configure(tk.Txt(name))
	if !v.editing {
		v.stable = v.marshal()
	}
}

func (v *flowsView) arrange() {
	v.change()
	v.f.Layout(true)
	v.draw()
	v.fit()
}

func (v *flowsView) press(e *tk.Event) {
	tk.Focus(v.c)
	node, port, x, y := v.at(e)
	switch {
	case port != nil:
		v.connect = port
		v.drag.id = ""
		v.w.statusRunf("Connecting %s: release on (or click) the node it goes to; Esc cancels", node)
		v.draw()
	case node != "" && v.connect != nil:
		v.wire(node)
	case node != "":
		n := v.f.Node(node)
		v.drag.id, v.drag.x, v.drag.y, v.drag.moved = node, x/v.zoom-n.X, y/v.zoom-n.Y, false
		v.selectNode(node)
	default:
		if v.connect != nil {
			// A click on nothing disconnects the port.
			if from := v.f.Node(v.connect.node); from != nil {
				v.change()
				from.SetTarget(v.connect.port, "")
				v.showInspector()
			}
			v.connect = nil
			v.w.statusRunf("")
		}
		v.selectNode("")
	}
}

// wire points the port waiting for a node at node.
func (v *flowsView) wire(node string) {
	from := v.f.Node(v.connect.node)
	if from != nil && node != "" {
		v.change()
		from.SetTarget(v.connect.port, node)
		v.inspDirty = true
	}
	v.connect = nil
	v.w.statusRunf("")
	v.showInspector()
	v.draw()
}

func (v *flowsView) motion(e *tk.Event) {
	if v.connect != nil {
		var x, y float64
		_, _ = fmt.Sscan(tcl("%s canvasx %d", v.c, e.X), &x)
		_, _ = fmt.Sscan(tcl("%s canvasy %d", v.c, e.Y), &y)
		n := v.f.Node(v.connect.node)
		if n == nil {
			return
		}
		pi := 0
		for i, p := range n.Ports() {
			if p.Index == v.connect.port {
				pi = i
			}
		}
		v.c.Delete("rubber")
		v.c.CreateLine((n.X+flow.NodeWidth)*v.zoom, portY(*n, pi)*v.zoom, x, y, tk.Fill(pal.accent), tk.Width(2), tk.Dash(4, 3), tk.Linearrow("last"), tk.Tags("rubber"))
		return
	}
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
	n.X = float64(int((x/v.zoom-v.drag.x)/10+0.5) * 10)
	n.Y = float64(int((y/v.zoom-v.drag.y)/10+0.5) * 10)
	v.draw()
}

func (v *flowsView) release(e *tk.Event) {
	v.drag.id = ""
	if v.connect == nil {
		return
	}
	v.c.Delete("rubber")
	node, port, _, _ := v.at(e)
	if port != nil || node == "" || node == v.connect.node {
		return // a click on the port: wait for a click on a node
	}
	v.wire(node)
}

func (v *flowsView) selectNode(id string) {
	if v.sel != id {
		v.flushEdit()
	}
	v.sel = id
	v.showInspector()
	if id != "" {
		v.side.Select(v.insp)
	}
	v.draw()
}

// addNode adds a node of a kind, beside the selected node and wired from
// its first free way out.
func (v *flowsView) addNode(kind string) {
	v.change()
	id := v.f.NewID(kind)
	if kind == flow.KindEnd {
		id = v.f.NewID("end")
	}
	n := flow.Node{ID: id, Kind: kind}
	var x, y float64
	_, _ = fmt.Sscan(tcl("%s canvasx [expr {[winfo width %s]/2}]", v.c, v.c), &x)
	_, _ = fmt.Sscan(tcl("%s canvasy [expr {[winfo height %s]/2}]", v.c, v.c), &y)
	n.X, n.Y = float64(int(x/v.zoom/10)*10), float64(int(y/v.zoom/10)*10)
	switch kind {
	case flow.KindAsk:
		n.Title = "Ask"
		n.Questions = []byte(`{"q1": {"type": "noul", "instructions": ""}}`)
	case flow.KindRule:
		n.Title = "Rule"
	case flow.KindSet:
		n.Set = map[string]any{"flag": true}
	case flow.KindJQ:
		n.JQ, n.Into = ".vars", "result"
	case flow.KindEach:
		n.Title = "Each"
		n.Over, n.Collect = "inputs", "results"
	case flow.KindEnd:
		n.Ending = id
	}
	if s := v.f.Node(v.sel); s != nil {
		n.X, n.Y = s.X+flow.NodeWidth+70, s.Y
		for v.overlaps(n) {
			n.Y += flow.NodeHeight + 30
		}
		for _, p := range s.Ports() {
			if p.To == "" {
				s.SetTarget(p.Index, id)
				break
			}
		}
	}
	v.f.Nodes = append(v.f.Nodes, n)
	v.selectNode(id)
}

func (v *flowsView) overlaps(n flow.Node) bool {
	for _, m := range v.f.Nodes {
		if n.X < m.X+flow.NodeWidth && m.X < n.X+flow.NodeWidth && n.Y < m.Y+nodeHeight(m) && m.Y < n.Y+flow.NodeHeight {
			return true
		}
	}
	return false
}

func (v *flowsView) deleteSelected() {
	if v.sel == "" {
		return
	}
	v.change()
	v.f.Remove(v.sel)
	v.sel = ""
	v.showInspector()
	v.draw()
}
