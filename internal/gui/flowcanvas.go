package gui

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/flow"
)

// The canvas: each node a box with its title and kind on top, then a row
// per way out (its branches, then next), each with a port (●) that is
// dragged, or clicked, onto the node it goes to.
const (
	portTop = 46.0
	portRow = 18.0
)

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
	var sx, sy *tk.TScrollbarWidget
	v.c = f.Canvas(tk.Background(pal.field), tk.Highlightthickness(0),
		tk.Xscrollcommand(func(e *tk.Event) { e.ScrollSet(sx) }), tk.Yscrollcommand(func(e *tk.Event) { e.ScrollSet(sy) }))
	canvases = append(canvases, v.c)
	sx = f.TScrollbar(tk.Orient("horizontal"), tk.Command(func(e *tk.Event) { e.Xview(v.c) }))
	sy = f.TScrollbar(tk.Command(func(e *tk.Event) { e.Yview(v.c) }))
	tk.Grid(v.c, tk.Row(1), tk.Column(0), tk.Sticky("news"))
	tk.Grid(sy, tk.Row(1), tk.Column(1), tk.Sticky("ns"))
	tk.Grid(sx, tk.Row(2), tk.Column(0), tk.Sticky("we"))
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
	tk.Bind(v.c, "<ButtonPress-2>", tk.Command(func(e *tk.Event) { v.moved = true; tcl("%s scan mark %d %d", v.c, e.X, e.Y) }))
	// Until the user zooms or pans, the flow is kept fitted to the view.
	refit := 0
	tk.Bind(v.c, "<Configure>", tk.Command(func() {
		if v.moved {
			return
		}
		refit++
		n := refit
		tk.TclAfter(120*time.Millisecond, func() {
			if n == refit && !v.moved {
				v.fit()
			}
		})
	}))
	tk.Bind(v.c, "<B2-Motion>", tk.Command(func(e *tk.Event) { tcl("%s scan dragto %d %d 1", v.c, e.X, e.Y) }))
	tk.Bind(v.c, "<Control-MouseWheel>", tk.Command(func(e *tk.Event) {
		v.moved = true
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
}

func nodeHeight(n flow.Node) float64 {
	return max(flow.NodeHeight, portTop+float64(len(n.Ports()))*portRow+4)
}

func portY(n flow.Node, pi int) float64 { return n.Y + portTop + float64(pi)*portRow + portRow/2 - 2 }

// subtitle is the line under a node's title: what it does.
func subtitle(n flow.Node) string {
	switch n.Kind {
	case flow.KindAsk:
		qs := n.QuestionTypes()
		names := make([]string, len(qs))
		for i, q := range qs {
			names[i] = q.Name
		}
		if len(names) == 0 {
			return "ask · no questions"
		}
		return "ask · " + strings.Join(names, ", ")
	case flow.KindEnd:
		return "end ⇒ " + n.EndingName()
	case flow.KindSet:
		var parts []string
		for k := range n.Set {
			parts = append(parts, k)
		}
		for k := range n.Add {
			parts = append(parts, k+"+")
		}
		return "set · " + strings.Join(sortedStrings(parts), ", ")
	case flow.KindFlow:
		return "runs " + filepath.Base(n.Flow)
	}
	return n.Kind
}

func sortedStrings(xs []string) []string {
	for i := 1; i < len(xs); i++ {
		for j := i; j > 0 && xs[j] < xs[j-1]; j-- {
			xs[j], xs[j-1] = xs[j-1], xs[j]
		}
	}
	return xs
}

// kindColor is a kind's colour, grey for one unknown.
func kindColor(kind string) string {
	if c, ok := flow.KindColor[kind]; ok {
		return c
	}
	return "#888888"
}

// draw redraws the graph, and the title and checks above it.
func (v *flowsView) draw() {
	c := v.c
	c.Delete("all")
	z := v.zoom
	if names := v.f.NamesFiles(); names != v.namesFiles {
		v.namesFiles = names
		v.in.defaultMode(!names)
	}
	issues := v.f.Check()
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
	font := sizedFont("DcideFlow", "TkDefaultFont", -max(int(13*z), 5))
	small := sizedFont("DcideFlowSmall", "TkDefaultFont", -max(int(11*z), 4))
	w := flow.NodeWidth
	for _, n := range v.f.Nodes {
		for pi, p := range n.Ports() {
			to := v.f.Node(p.To)
			if to == nil {
				continue
			}
			x1, y1 := (n.X+w)*z, portY(n, pi)*z
			x2, y2 := to.X*z, (to.Y+nodeHeight(*to)/2)*z
			color, width := pal.muted, 1.5
			key := n.ID + ">" + to.ID
			if litEdge[key] {
				color, width = pal.accent, 3
			}
			dx := max(40*z, (x2-x1)/2)
			if x2 < x1+20*z { // a way back: loop round below
				c.CreateLine(x1, y1, x1+40*z, y1, x1+40*z, y2+60*z, x2-40*z, y2+60*z, x2-40*z, y2, x2, y2, tk.Smooth(true), tk.Fill(color), tk.Width(width), tk.Linearrow("last"), tk.Tags("edge"))
			} else {
				c.CreateLine(x1, y1, x1+dx, y1, x2-dx, y2, x2, y2, tk.Smooth(true), tk.Fill(color), tk.Width(width), tk.Linearrow("last"), tk.Tags("edge"))
			}
			if p, ok := v.litProb[key]; ok && litEdge[key] {
				c.CreateText((x1+x2)/2, (y1+y2)/2-9*z, tk.Txt(fmt.Sprintf("p=%.2f", p)), tk.Fill(pal.accent), tk.Font(small))
			}
		}
	}
	for i, n := range v.f.Nodes {
		h := nodeHeight(n)
		x1, y1, x2, y2 := n.X*z, n.Y*z, (n.X+w)*z, (n.Y+h)*z
		tag := fmt.Sprintf("n%d", i)
		outline, ow := pal.border, 1.0
		switch {
		case n.ID == v.running:
			outline, ow = pal.warn, 3
		case n.ID == v.sel:
			outline, ow = pal.accent, 3
		case v.bad[n.ID]:
			outline, ow = pal.err, 2.5
		case lit[n.ID] > 0:
			outline, ow = pal.accent, 2
		}
		fill := pal.bg
		if lit[n.ID] > 0 && lit[n.ID] == len(shown) {
			fill = pal.sel
		}
		c.CreateRectangle(x1, y1, x2, y2, tk.Fill(fill), tk.Outline(outline), tk.Width(ow), tk.Tags(tag+" node"))
		c.CreateRectangle(x1, y1, x1+6*z, y2, tk.Fill(kindColor(n.Kind)), tk.Outline(""), tk.Tags(tag+" node"))
		c.CreateText(x1+12*z, y1+6*z, tk.Anchor("nw"), tk.Txt(clip(n.Label(), 22)), tk.Fill(pal.fg), tk.Font(font), tk.Tags(tag+" node"))
		sub := subtitle(n)
		if lit[n.ID] > 0 {
			sub = fmt.Sprintf("#%d · %s", lit[n.ID], sub)
		}
		c.CreateText(x1+12*z, y1+24*z, tk.Anchor("nw"), tk.Txt(clip(sub, 30)), tk.Fill(pal.muted), tk.Font(small), tk.Tags(tag+" node"))
		for pi, p := range n.Ports() {
			py := portY(n, pi) * z
			pt := fmt.Sprintf("p%d_%d", i, pi)
			color := pal.muted
			if p.To == "" {
				color = pal.warn
			}
			if v.connect != nil && v.connect.node == n.ID && v.connect.port == p.Index {
				color = pal.accent
			}
			text := p.Label
			if p.To == "" {
				text += " → ?"
			}
			c.CreateText(x2-10*z, py, tk.Anchor("e"), tk.Txt(clip(text, 30)), tk.Fill(pal.muted), tk.Font(small), tk.Tags(tag+" node"))
			r := 5 * z
			c.CreateOval(x2-r, py-r, x2+r, py+r, tk.Fill(color), tk.Outline(pal.bg), tk.Tags(pt+" port"))
		}
	}
	tcl(`set bb [%[1]s bbox all]; if {$bb ne ""} { %[1]s configure -scrollregion [list [expr {[lindex $bb 0]-80}] [expr {[lindex $bb 1]-80}] [expr {[lindex $bb 2]+200}] [expr {[lindex $bb 3]+200}]] }`, c)
	name := v.f.Name
	if v.path != "" {
		name = filepath.Base(v.path)
	} else {
		name += " (not saved)"
	}
	if v.path != "" && v.dirty() {
		name += " ●"
	}
	v.title.Configure(tk.Txt(name))
	v.zoomL.Configure(tk.Txt(fmt.Sprintf("%.0f%%", v.zoom*100)))
	if !v.editing {
		v.stable = v.marshal()
	}
}

// bounds are the nodes' extent, in flow units.
func (v *flowsView) bounds() (x1, y1, x2, y2 float64) {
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

// centerOn scrolls a point of the flow to the view's middle.
func (v *flowsView) centerOn(fx, fy float64) {
	var r [4]float64
	_, _ = fmt.Sscan(tcl("%s cget -scrollregion", v.c), &r[0], &r[1], &r[2], &r[3])
	w, h := r[2]-r[0], r[3]-r[1]
	if w <= 0 || h <= 0 {
		return
	}
	vw, vh := float64(atoi(tcl("winfo width %s", v.c))), float64(atoi(tcl("winfo height %s", v.c)))
	tcl("%s xview moveto %f", v.c, max(0, (fx*v.zoom-r[0]-vw/2)/w))
	tcl("%s yview moveto %f", v.c, max(0, (fy*v.zoom-r[1]-vh/2)/h))
}

func (v *flowsView) setZoom(z float64) {
	v.zoom = max(0.3, min(z, 2.5))
	v.draw()
}

// fit zooms so the whole flow shows.
func (v *flowsView) fit() {
	v.moved = false
	x1, y1, x2, y2 := v.bounds()
	vw, vh := float64(atoi(tcl("winfo width %s", v.c))), float64(atoi(tcl("winfo height %s", v.c)))
	if vw < 50 || vh < 50 {
		vw, vh = 900, 500
	}
	v.setZoom(max(0.55, min(vw/(x2-x1+120), vh/(y2-y1+120), 1.3)))
	v.centerOn((x1+x2)/2, (y1+y2)/2)
}

func (v *flowsView) arrange() {
	v.change()
	v.f.Layout(true)
	v.draw()
	v.fit()
}

// at is what is under a canvas point: a node, or a port of one.
func (v *flowsView) at(e *tk.Event) (node string, port *portRef, x, y float64) {
	_, _ = fmt.Sscan(tcl("%s canvasx %d", v.c, e.X), &x)
	_, _ = fmt.Sscan(tcl("%s canvasy %d", v.c, e.Y), &y)
	items := strings.Fields(tcl("%s find overlapping %f %f %f %f", v.c, x-3, y-3, x+3, y+3))
	for i := len(items) - 1; i >= 0; i-- {
		for _, t := range strings.Fields(tcl("%s gettags %s", v.c, items[i])) {
			var ni, pi int
			if n, _ := fmt.Sscanf(t, "p%d_%d", &ni, &pi); n == 2 && ni < len(v.f.Nodes) {
				nd := v.f.Nodes[ni]
				if ps := nd.Ports(); pi < len(ps) {
					return nd.ID, &portRef{nd.ID, ps[pi].Index}, x, y
				}
			}
			if n, _ := fmt.Sscanf(t, "n%d", &ni); n == 1 && ni < len(v.f.Nodes) && !strings.Contains(t, "_") {
				return v.f.Nodes[ni].ID, nil, x, y
			}
		}
	}
	return "", nil, x, y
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

// sizedFont is a named font like base at size (negative: pixels), made on
// first use: tk9.0 would quote a "family size" spec as one family name.
func sizedFont(name, base string, size int) string {
	if tcl("lsearch [font names] %s", name) == "-1" {
		tcl("font create %s {*}[font actual %s]", name, base)
	}
	tcl("font configure %s -size %d", name, size)
	return name
}

func (v *flowsView) clearLit() {
	v.lit, v.litProb, v.litStep, v.running = nil, map[string]float64{}, 0, ""
}

// light shows a run's path on the graph, up to step (0: all of it).
func (v *flowsView) light(run *flow.Run, step int) {
	v.clearLit()
	if run == nil {
		v.draw()
		return
	}
	v.lit = run.PathIDs()
	for _, s := range run.Steps {
		if s.Prob != nil && s.Next != "" {
			v.litProb[s.Node+">"+s.Next] = *s.Prob
		}
	}
	v.litStep = step
	v.draw()
}
