package gui

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/flow"
)

// Each node is a box with its title and kind on top, then a row per way
// out (its branches, then next), each with a port (●).
const (
	portTop = 46.0
	portRow = 18.0
)

// graph is a flow drawn on a canvas, with the path of a run lit: what the
// Flows tab edits, and the Agent tab watches.
type graph struct {
	c     *tk.CanvasWidget
	f     *flow.Flow
	zoomL *tk.TLabelWidget // says the zoom; nil for none
	// redraw draws it, and what goes with it.
	redraw func()

	zoom float64
	// moved: the user zoomed or panned, so resizing no longer refits.
	moved   bool
	sel     string
	connect *portRef
	bad     map[string]bool // nodes with a problem

	// lit is the path of the run shown, up to litStep, with the
	// probability behind each edge taken.
	lit     []string
	litProb map[string]float64
	litStep int
	running string // the node a live run is at
}

func newGraph() graph {
	return graph{zoom: 1, bad: map[string]bool{}, litProb: map[string]float64{}}
}

// build makes the canvas, with its scrollbars, at a row of f.
func (g *graph) build(f *tk.Window, row int) {
	var sx, sy *tk.TScrollbarWidget
	g.c = f.Canvas(tk.Background(pal.field), tk.Highlightthickness(0),
		tk.Xscrollcommand(func(e *tk.Event) { e.ScrollSet(sx) }), tk.Yscrollcommand(func(e *tk.Event) { e.ScrollSet(sy) }))
	canvases = append(canvases, g.c)
	sx = f.TScrollbar(tk.Orient("horizontal"), tk.Command(func(e *tk.Event) { e.Xview(g.c) }))
	sy = f.TScrollbar(tk.Command(func(e *tk.Event) { e.Yview(g.c) }))
	tk.Grid(g.c, tk.Row(row), tk.Column(0), tk.Sticky("news"))
	tk.Grid(sy, tk.Row(row), tk.Column(1), tk.Sticky("ns"))
	tk.Grid(sx, tk.Row(row+1), tk.Column(0), tk.Sticky("we"))
	tk.Bind(g.c, "<ButtonPress-2>", tk.Command(func(e *tk.Event) { g.moved = true; tcl("%s scan mark %d %d", g.c, e.X, e.Y) }))
	// Until the user zooms or pans, the flow is kept fitted to the view.
	refit := 0
	tk.Bind(g.c, "<Configure>", tk.Command(func() {
		if g.moved {
			return
		}
		refit++
		n := refit
		tk.TclAfter(120*time.Millisecond, func() {
			if n == refit && !g.moved {
				g.fit()
			}
		})
	}))
	tk.Bind(g.c, "<B2-Motion>", tk.Command(func(e *tk.Event) { tcl("%s scan dragto %d %d 1", g.c, e.X, e.Y) }))
	tk.Bind(g.c, "<Control-MouseWheel>", tk.Command(func(e *tk.Event) {
		g.moved = true
		if e.Delta > 0 {
			g.setZoom(g.zoom * 1.1)
		} else {
			g.setZoom(g.zoom / 1.1)
		}
	}))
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
		for k := range n.Let {
			parts = append(parts, k)
		}
		return "set · " + strings.Join(sortedStrings(parts), ", ")
	case flow.KindJQ:
		return "jq ⇒ " + n.Into
	case flow.KindFlow:
		return "runs " + filepath.Base(n.Flow)
	case flow.KindEach:
		return filepath.Base(n.Flow) + " for each of " + n.Over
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

// paint draws the flow.
func (g *graph) paint() {
	c, z := g.c, g.zoom
	c.Delete("all")
	if g.f == nil {
		return
	}
	lit := map[string]int{}
	shown := g.lit
	if g.litStep > 0 && g.litStep <= len(g.lit) {
		shown = g.lit[:g.litStep]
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
	for _, n := range g.f.Nodes {
		for pi, p := range n.Ports() {
			to := g.f.Node(p.To)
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
			if p, ok := g.litProb[key]; ok && litEdge[key] {
				c.CreateText((x1+x2)/2, (y1+y2)/2-9*z, tk.Txt(fmt.Sprintf("p=%.2f", p)), tk.Fill(pal.accent), tk.Font(small))
			}
		}
	}
	for i, n := range g.f.Nodes {
		h := nodeHeight(n)
		x1, y1, x2, y2 := n.X*z, n.Y*z, (n.X+w)*z, (n.Y+h)*z
		tag := fmt.Sprintf("n%d", i)
		outline, ow := pal.border, 1.0
		switch {
		case n.ID == g.running:
			outline, ow = pal.warn, 3
		case n.ID == g.sel:
			outline, ow = pal.accent, 3
		case g.bad[n.ID]:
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
			if g.connect != nil && g.connect.node == n.ID && g.connect.port == p.Index {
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
	if g.zoomL != nil {
		g.zoomL.Configure(tk.Txt(fmt.Sprintf("%.0f%%", z*100)))
	}
}

// bounds are the nodes' extent, in flow units.
func (g *graph) bounds() (x1, y1, x2, y2 float64) {
	if g.f == nil || len(g.f.Nodes) == 0 {
		return 0, 0, 100, 100
	}
	x1, y1, x2, y2 = 1e9, 1e9, -1e9, -1e9
	for _, n := range g.f.Nodes {
		x1, y1 = min(x1, n.X), min(y1, n.Y)
		x2, y2 = max(x2, n.X+flow.NodeWidth), max(y2, n.Y+nodeHeight(n))
	}
	return
}

// centerOn scrolls a point of the flow to the view's middle.
func (g *graph) centerOn(fx, fy float64) {
	var r [4]float64
	_, _ = fmt.Sscan(tcl("%s cget -scrollregion", g.c), &r[0], &r[1], &r[2], &r[3])
	w, h := r[2]-r[0], r[3]-r[1]
	if w <= 0 || h <= 0 {
		return
	}
	vw, vh := float64(atoi(tcl("winfo width %s", g.c))), float64(atoi(tcl("winfo height %s", g.c)))
	tcl("%s xview moveto %f", g.c, max(0, (fx*g.zoom-r[0]-vw/2)/w))
	tcl("%s yview moveto %f", g.c, max(0, (fy*g.zoom-r[1]-vh/2)/h))
}

func (g *graph) setZoom(z float64) {
	g.zoom = max(0.3, min(z, 2.5))
	g.redraw()
}

// fit zooms so the whole flow shows.
func (g *graph) fit() {
	g.moved = false
	x1, y1, x2, y2 := g.bounds()
	vw, vh := float64(atoi(tcl("winfo width %s", g.c))), float64(atoi(tcl("winfo height %s", g.c)))
	if vw < 50 || vh < 50 {
		vw, vh = 900, 500
	}
	g.setZoom(max(0.55, min(vw/(x2-x1+120), vh/(y2-y1+120), 1.3)))
	g.centerOn((x1+x2)/2, (y1+y2)/2)
}

// at is what is under a canvas point: a node, or a port of one.
func (g *graph) at(e *tk.Event) (node string, port *portRef, x, y float64) {
	_, _ = fmt.Sscan(tcl("%s canvasx %d", g.c, e.X), &x)
	_, _ = fmt.Sscan(tcl("%s canvasy %d", g.c, e.Y), &y)
	items := strings.Fields(tcl("%s find overlapping %f %f %f %f", g.c, x-3, y-3, x+3, y+3))
	for i := len(items) - 1; i >= 0; i-- {
		for _, t := range strings.Fields(tcl("%s gettags %s", g.c, items[i])) {
			var ni, pi int
			if n, _ := fmt.Sscanf(t, "p%d_%d", &ni, &pi); n == 2 && ni < len(g.f.Nodes) {
				nd := g.f.Nodes[ni]
				if ps := nd.Ports(); pi < len(ps) {
					return nd.ID, &portRef{nd.ID, ps[pi].Index}, x, y
				}
			}
			if n, _ := fmt.Sscanf(t, "n%d", &ni); n == 1 && ni < len(g.f.Nodes) && !strings.Contains(t, "_") {
				return g.f.Nodes[ni].ID, nil, x, y
			}
		}
	}
	return "", nil, x, y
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

func (g *graph) clearLit() {
	g.lit, g.litProb, g.litStep, g.running = nil, map[string]float64{}, 0, ""
}

// light shows a run's path on the graph, up to step (0: all of it).
func (g *graph) light(run *flow.Run, step int) {
	g.clearLit()
	if run == nil {
		g.redraw()
		return
	}
	g.lit = run.PathIDs()
	for _, s := range run.Steps {
		if s.Prob != nil && s.Next != "" {
			g.litProb[s.Node+">"+s.Next] = *s.Prob
		}
	}
	g.litStep = step
	g.redraw()
}
