package flow

import (
	"fmt"
	"html"
	"math"
	"strings"
)

// A node's box on the canvas and in exports.
const (
	NodeWidth  = 170.0
	NodeHeight = 56.0
)

// KindColor is each kind's colour, on the canvas and in exports.
var KindColor = map[string]string{
	KindStart: "#3d8b5a",
	KindAsk:   "#4f6bed",
	KindRule:  "#c98a1b",
	KindSet:   "#5f7480",
	KindFlow:  "#2f8f9d",
	KindEach:  "#7a5bb5",
	KindJQ:    "#8a7a2e",
	KindEnd:   "#b3473e",
}

// Layout places the nodes in columns by their distance from the start, so
// a flow written by hand draws. With force false it leaves a flow alone
// when any node has a place.
func (f *Flow) Layout(force bool) {
	if !force {
		for _, n := range f.Nodes {
			if n.X != 0 || n.Y != 0 {
				return
			}
		}
	}
	depth := map[string]int{}
	queue := []string{}
	if f.Node(f.Start) != nil {
		depth[f.Start] = 0
		queue = append(queue, f.Start)
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, p := range f.Node(id).Ports() {
			if _, ok := depth[p.To]; !ok && f.Node(p.To) != nil {
				depth[p.To] = depth[id] + 1
				queue = append(queue, p.To)
			}
		}
	}
	deepest := 0
	for _, d := range depth {
		deepest = max(deepest, d)
	}
	rows := map[int]int{}
	for i := range f.Nodes {
		d, ok := depth[f.Nodes[i].ID]
		if !ok {
			d = deepest + 1
		}
		f.Nodes[i].X = 40 + float64(d)*(NodeWidth+70)
		f.Nodes[i].Y = 40 + float64(rows[d])*(NodeHeight+60)
		rows[d]++
	}
}

func esc(s string) string { return html.EscapeString(s) }

// SVG draws the flow: boxes coloured by kind, arrows labelled by branch,
// and the nodes of path, when given, outlined as a run passed them.
func (f *Flow) SVG(path []string) string {
	g := f.Clone()
	g.Layout(false)
	passed := map[string]bool{}
	for _, p := range path {
		passed[p] = true
	}
	maxX, maxY := 0.0, 0.0
	for _, n := range g.Nodes {
		maxX, maxY = math.Max(maxX, n.X+NodeWidth), math.Max(maxY, n.Y+NodeHeight)
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%.0f" height="%.0f" viewBox="0 0 %.0f %.0f" font-family="sans-serif" font-size="12">`+"\n", maxX+60, maxY+60, maxX+60, maxY+60)
	b.WriteString(`<defs><marker id="arrow" viewBox="0 0 10 10" refX="10" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M0,0L10,5L0,10z" fill="#666"/></marker></defs>` + "\n")
	b.WriteString(`<rect width="100%" height="100%" fill="#fbfbfc"/>` + "\n")
	for _, n := range g.Nodes {
		for _, p := range n.Ports() {
			to := g.Node(p.To)
			if to == nil {
				continue
			}
			x1, y1 := n.X+NodeWidth, n.Y+NodeHeight/2
			x2, y2 := to.X, to.Y+NodeHeight/2
			mx := (x1 + x2) / 2
			stroke := "#666"
			if passed[n.ID] && passed[to.ID] {
				stroke = "#111"
			}
			fmt.Fprintf(&b, `<path d="M%.1f,%.1f C%.1f,%.1f %.1f,%.1f %.1f,%.1f" fill="none" stroke="%s" stroke-width="1.4" marker-end="url(#arrow)"/>`+"\n", x1, y1, mx, y1, mx, y2, x2, y2, stroke)
			if p.Label != "next" {
				fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" fill="#444" text-anchor="middle">%s</text>`+"\n", mx, (y1+y2)/2-4, esc(clipText(p.Label, 28)))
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
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" fill="#111">%s</text></g>`+"\n", n.X+8, n.Y+38, esc(clipText(n.Label(), 24)))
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
func (f *Flow) DOT() string {
	var b strings.Builder
	fmt.Fprintf(&b, "digraph %q {\n  rankdir=LR;\n  node [shape=box, style=\"rounded,filled\", fillcolor=white, fontname=\"sans-serif\"];\n", f.Name)
	for _, n := range f.Nodes {
		fmt.Fprintf(&b, "  %q [label=%q, color=%q];\n", n.ID, n.Kind+": "+n.Label(), KindColor[n.Kind])
	}
	for _, n := range f.Nodes {
		for _, p := range n.Ports() {
			if p.To != "" {
				fmt.Fprintf(&b, "  %q -> %q [label=%q];\n", n.ID, p.To, p.Label)
			}
		}
	}
	b.WriteString("}\n")
	return b.String()
}

// Text is the flow as an outline: each node, what it asks, and where its
// branches go, as dcide flow show prints it.
func (f *Flow) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s", f.Name)
	if f.Summary != "" {
		fmt.Fprintf(&b, ": %s", f.Summary)
	}
	b.WriteString("\n")
	if len(f.Params) > 0 {
		fmt.Fprintf(&b, "params: %s\n", strings.Join(f.Params, ", "))
	}
	if vars := f.VarNames(); len(vars) > 0 {
		fmt.Fprintf(&b, "variables: %s\n", strings.Join(vars, ", "))
	}
	if len(f.Files) > 0 {
		fmt.Fprintf(&b, "of a folder, reads: %s\n", strings.Join(f.Files, " "))
	}
	if f.Result != "" {
		fmt.Fprintf(&b, "result: %s\n", f.Result)
	}
	if len(f.Outputs) > 0 {
		fmt.Fprintf(&b, "outputs: %s\n", strings.Join(sortedKeys(f.Outputs), ", "))
	}
	for _, n := range f.Nodes {
		fmt.Fprintf(&b, "\n[%s] %s", n.Kind, n.ID)
		if n.Title != "" {
			fmt.Fprintf(&b, " (%s)", n.Title)
		}
		b.WriteString("\n")
		for _, q := range n.QuestionTypes() {
			fmt.Fprintf(&b, "  ? %s (%s): %s\n", q.Name, q.Type, q.Text)
		}
		if len(n.Inputs) > 0 {
			fmt.Fprintf(&b, "  reads %s\n", strings.Join(n.Inputs, ", "))
		}
		for _, k := range sortedKeys(n.Set) {
			fmt.Fprintf(&b, "  set %s = %v\n", k, n.Set[k])
		}
		for _, k := range sortedKeys(n.Add) {
			fmt.Fprintf(&b, "  add %v to %s\n", n.Add[k], k)
		}
		if n.Flow != "" {
			fmt.Fprintf(&b, "  runs %s", n.Flow)
			if n.Kind == KindEach {
				fmt.Fprintf(&b, " over each of %s, as %s", n.Over, n.AsName())
				if n.Collect != "" {
					fmt.Fprintf(&b, "; collects %s", n.Collect)
				}
				if n.OnError != "" {
					fmt.Fprintf(&b, "; on error, %s", n.OnError)
				}
			}
			b.WriteString("\n")
		}
		for _, k := range sortedKeys(n.With) {
			fmt.Fprintf(&b, "  with %s = %s\n", k, n.With[k])
		}
		if n.Kind == KindJQ {
			fmt.Fprintf(&b, "  %s = jq: %s\n", n.Into, strings.ReplaceAll(strings.TrimSpace(string(n.JQ)), "\n", "\n    "))
		}
		for _, k := range sortedKeys(n.Let) {
			fmt.Fprintf(&b, "  let %s = %s\n", k, n.Let[k])
		}
		if n.Kind == KindEnd {
			fmt.Fprintf(&b, "  ends: %s\n", n.EndingName())
		}
		for _, p := range n.Ports() {
			to := p.To
			if to == "" {
				to = "(nowhere)"
			}
			fmt.Fprintf(&b, "  %s → %s\n", p.Label, to)
		}
	}
	return b.String()
}
