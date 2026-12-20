package flow

import (
	"fmt"
	"html"
	"math"
	"sort"
	"strings"
)

// NodeSize is a node's box on the canvas.
const (
	NodeWidth  = 140.0
	NodeHeight = 56.0
)

// KindColor is each kind's colour, on the canvas and in exports.
var KindColor = map[string]string{
	KindStart:    "#3d8b5a",
	KindQuestion: "#4f6bed",
	KindPick:     "#8a55c9",
	KindRule:     "#c98a1b",
	KindSet:      "#5f7480",
	KindChild:    "#2f8f9d",
	KindEnd:      "#b3473e",
}

// Label is the text a node's box shows: its title, else its id.
func (n Node) Label() string {
	if n.Title != "" {
		return n.Title
	}
	return n.ID
}

// Layout places the nodes that have no place yet, in columns by their
// distance from a start node, so a flow written by hand still draws.
func (f *File) Layout() {
	placed := false
	for _, n := range f.Nodes {
		if n.X != 0 || n.Y != 0 {
			placed = true
		}
	}
	if placed {
		return
	}
	depth := map[string]int{}
	var queue []string
	for _, n := range f.Nodes {
		if n.Kind == KindStart {
			depth[n.ID] = 0
			queue = append(queue, n.ID)
		}
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		n := f.Node(id)
		next := []string{}
		for _, e := range n.Edges() {
			next = append(next, e[1])
		}
		if n.Kind == KindChild {
			next = append(next, n.Flow)
		}
		for _, to := range next {
			if _, ok := depth[to]; !ok && f.Node(to) != nil {
				depth[to] = depth[id] + 1
				queue = append(queue, to)
			}
		}
	}
	rows := map[int]int{}
	for i := range f.Nodes {
		d, ok := depth[f.Nodes[i].ID]
		if !ok {
			d = 0
			for _, v := range depth {
				d = max(d, v+1)
			}
		}
		f.Nodes[i].X = 40 + float64(d)*(NodeWidth+50)
		f.Nodes[i].Y = 40 + float64(rows[d])*(NodeHeight+40)
		rows[d]++
	}
}

func esc(s string) string { return html.EscapeString(s) }

// SVG draws the flow: boxes coloured by kind, arrows labelled by port, and
// the nodes of path, when given, outlined as a run passed them.
func (f *File) SVG(path []string) string {
	g := *f
	g.Nodes = append([]Node(nil), f.Nodes...)
	g.Layout()
	passed := map[string]bool{}
	for _, p := range path {
		passed[p] = true
	}
	maxX, maxY := 0.0, 0.0
	for _, n := range g.Nodes {
		maxX, maxY = math.Max(maxX, n.X+NodeWidth), math.Max(maxY, n.Y+NodeHeight)
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%.0f" height="%.0f" viewBox="0 0 %.0f %.0f" font-family="sans-serif" font-size="12">`+"\n", maxX+40, maxY+40, maxX+40, maxY+40)
	b.WriteString(`<defs><marker id="arrow" viewBox="0 0 10 10" refX="10" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M0,0L10,5L0,10z" fill="#666"/></marker></defs>` + "\n")
	b.WriteString(`<rect width="100%" height="100%" fill="#fbfbfc"/>` + "\n")
	for _, n := range g.Nodes {
		edges := n.Edges()
		if n.Kind == KindChild && n.Flow != "" {
			edges = append(edges, [2]string{"runs", n.Flow})
		}
		for _, e := range edges {
			to := g.Node(e[1])
			if to == nil {
				continue
			}
			x1, y1 := n.X+NodeWidth, n.Y+NodeHeight/2
			x2, y2 := to.X, to.Y+NodeHeight/2
			dash := ""
			if e[0] == "runs" {
				dash = ` stroke-dasharray="4 3"`
			}
			mx := (x1 + x2) / 2
			fmt.Fprintf(&b, `<path d="M%.1f,%.1f C%.1f,%.1f %.1f,%.1f %.1f,%.1f" fill="none" stroke="#666" stroke-width="1.4"%s marker-end="url(#arrow)"/>`+"\n", x1, y1, mx, y1, mx, y2, x2, y2, dash)
			if e[0] != PortNext {
				fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" fill="#444" text-anchor="middle">%s</text>`+"\n", mx, (y1+y2)/2-4, esc(e[0]))
			}
		}
	}
	for _, n := range g.Nodes {
		color := KindColor[n.Kind]
		if color == "" {
			color = "#999"
		}
		stroke, width := color, 1.5
		if passed[n.ID] {
			stroke, width = "#111", 3.5
		}
		fmt.Fprintf(&b, `<g><rect x="%.1f" y="%.1f" width="%.0f" height="%.0f" rx="8" fill="#fff" stroke="%s" stroke-width="%.1f"/>`, n.X, n.Y, NodeWidth, NodeHeight, stroke, width)
		fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.0f" height="16" rx="8" fill="%s"/>`, n.X, n.Y, NodeWidth, color)
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" fill="#fff" font-size="10">%s</text>`, n.X+8, n.Y+12, esc(n.Kind))
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" fill="#111">%s</text></g>`+"\n", n.X+8, n.Y+38, esc(clipText(n.Label(), 20)))
	}
	b.WriteString("</svg>\n")
	return b.String()
}

func clipText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// DOT is the flow as a Graphviz graph.
func (f *File) DOT() string {
	var b strings.Builder
	fmt.Fprintf(&b, "digraph %q {\n  rankdir=LR;\n  node [shape=box, style=\"rounded,filled\", fillcolor=white, fontname=\"sans-serif\"];\n", f.Name)
	ids := make([]string, 0, len(f.Nodes))
	for _, n := range f.Nodes {
		ids = append(ids, n.ID)
	}
	sort.Strings(ids)
	for _, id := range ids {
		n := f.Node(id)
		fmt.Fprintf(&b, "  %q [label=%q, color=%q];\n", n.ID, n.Kind+": "+n.Label(), KindColor[n.Kind])
	}
	for _, id := range ids {
		n := f.Node(id)
		for _, e := range n.Edges() {
			fmt.Fprintf(&b, "  %q -> %q [label=%q];\n", n.ID, e[1], e[0])
		}
		if n.Kind == KindChild && n.Flow != "" {
			fmt.Fprintf(&b, "  %q -> %q [style=dashed, label=\"runs\"];\n", n.ID, n.Flow)
		}
	}
	b.WriteString("}\n")
	return b.String()
}
