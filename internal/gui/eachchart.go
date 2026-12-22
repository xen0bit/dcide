package gui

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/flow"
)

// answerBar is one answer as a bar: how tall (0 to 1), whether it stands
// out, and a label.
type answerBar struct {
	v      float64
	strong bool
	label  string
}

// segmentBar is the bar of answer m, of type typ: a video segment's, or a
// file's. levels is how many a score has above its lowest.
func segmentBar(m map[string]any, typ string, levels int, threshold float64) answerBar {
	switch {
	case typ == prompt.Noul:
		v := num(m["noul"])
		return answerBar{v, v >= threshold, ""}
	case typ == prompt.Choice && m["choices"] != nil:
		names := choiceNames(m)
		if len(names) == 0 {
			return answerBar{0.08, false, ""}
		}
		return answerBar{1, true, strings.Join(names, ",")}
	case typ == prompt.Choice:
		label, _ := m["choice"].(string)
		return answerBar{num(m["confidence"]), true, label}
	case typ == prompt.Score:
		v := 0.0
		if levels > 0 {
			v = num(m["score"]) / float64(levels)
		}
		return answerBar{v, true, short(num(m["score"]))}
	}
	v := num(m["found"])
	if _, ok := m["found"]; !ok {
		v = num(m["confidence"])
	}
	b := answerBar{v: v, strong: v >= 0.5}
	switch t := m[typ].(type) {
	case nil, map[string]any, []any:
	default:
		b.label = fmt.Sprint(t)
	}
	return b
}

func choiceNames(m map[string]any) []string {
	cs, _ := m["choices"].([]any)
	names := make([]string, len(cs))
	for i, c := range cs {
		names[i], _ = c.(string)
	}
	return names
}

// eachItem is one file's run, or why there is none.
type eachItem struct {
	path string
	run  *flow.Run
}

func (it eachItem) name() string { return flow.Input{Path: it.path}.Label() }

// The kinds of a chart's groups, in the order they are drawn.
const (
	groupAnswer = iota
	groupNotAsked
	groupStopped
	groupFailed
)

type eachBar struct {
	answerBar
	index int
	title string
}

// eachGroup is the files that ended, or answered, alike.
type eachGroup struct {
	name string
	kind int
	bars []eachBar
}

// question is one an ask node of a flow asks.
type question struct {
	node, name string
	values     []string
}

// groupRuns groups runs for the chart: by ending, or by their answers to
// q. order is the groups' names in the order to draw them. The web page's
// js/flows/each.js does the same.
func groupRuns(items []eachItem, order []string, q *question) []eachGroup {
	var groups []eachGroup
	add := func(name string, kind int, b eachBar) {
		i := slices.IndexFunc(groups, func(g eachGroup) bool { return g.kind == kind && g.name == name })
		if i < 0 {
			i = len(groups)
			groups = append(groups, eachGroup{name: name, kind: kind})
		}
		groups[i].bars = append(groups[i].bars, b)
	}
	for i, it := range items {
		r := it.run
		say := func(s string) string { return it.name() + ": " + s }
		if q != nil {
			a := lastAnswer(r, *q)
			if a == nil {
				why := "not asked"
				if r.Error != "" {
					why = r.Error
				}
				add("not asked", groupNotAsked, eachBar{answerBar{v: 0.08}, i, say(why)})
				continue
			}
			typ, _ := a["type"].(string)
			levels := 0
			if legend, ok := a["legend"].(map[string]any); ok {
				levels = len(legend) - 1
			}
			b := segmentBar(a, typ, levels, 0.5)
			g := answerGroup(a, typ)
			if typ == prompt.Noul || typ == prompt.Choice {
				b.label = "" // the group's name says it
			}
			add(g, groupAnswer, eachBar{b, i, say(fmt.Sprintf("%s (%s)", cmp.Or(b.label, g), pct(b.v)))})
			continue
		}
		switch {
		case r.Stopped:
			add("stopped", groupStopped, eachBar{answerBar{v: 1}, i, say("stopped")})
		case r.Error != "":
			add("failed", groupFailed, eachBar{answerBar{v: 1}, i, say(r.Error)})
		default:
			b := eachBar{answerBar{v: 1}, i, say(r.Ending)}
			if p := lastProb(r); p != nil {
				b.v, b.strong = *p, true
				b.title += ", " + pct(*p)
			}
			add(r.Ending, groupAnswer, b)
		}
	}
	at := func(g eachGroup) int {
		if i := slices.Index(order, g.name); i >= 0 {
			return i
		}
		return len(order)
	}
	slices.SortStableFunc(groups, func(a, b eachGroup) int {
		x, errX := strconv.Atoi(a.name)
		y, errY := strconv.Atoi(b.name)
		byName := strings.Compare(a.name, b.name)
		if errX == nil && errY == nil {
			byName = cmp.Compare(x, y)
		}
		return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(at(a), at(b)), byName)
	})
	return groups
}

// lastProb is the probability behind the last branch that has one.
func lastProb(r *flow.Run) *float64 {
	for _, s := range slices.Backward(r.Steps) {
		if s.Prob != nil {
			return s.Prob
		}
	}
	return nil
}

// lastAnswer is a run's last answer to q, nil when it was not asked.
func lastAnswer(r *flow.Run, q question) map[string]any {
	for _, s := range slices.Backward(r.Steps) {
		if s.Node == q.node {
			if a, ok := s.AnswerMap()[q.name].(map[string]any); ok {
				return a
			}
		}
	}
	return nil
}

// answerGroup is the group an answer is drawn in.
func answerGroup(a map[string]any, typ string) string {
	found := a[typ] != nil
	switch typ {
	case prompt.Noul:
		if num(a["noul"]) >= 0.5 {
			return "yes"
		}
		return "no"
	case prompt.Choice:
		if a["choices"] != nil {
			return cmp.Or(strings.Join(choiceNames(a), ", "), "none")
		}
		c, _ := a["choice"].(string)
		return cmp.Or(c, "don't know")
	case prompt.Score:
		return strconv.Itoa(int(math.Round(num(a["score"]))))
	case prompt.Boxes:
		bs, _ := a["boxes"].([]any)
		found = len(bs) > 0
	}
	if found {
		return "found"
	}
	return "not found"
}

// eachChart is the strip under the graph: a flow's runs over each file, a
// bar a file, grouped. A click on a bar shows its file.
type eachChart struct {
	frame *tk.TFrameWidget
	c     *tk.CanvasWidget
	head  *tk.TLabelWidget
	show  *tk.TComboboxWidget

	onPick  func(i int)
	items   []eachItem
	total   int
	sel     int
	endings []string
	qs      []question
	spots   []spot
	hover   int
}

// spot is where a bar was drawn.
type spot struct {
	x0, x1, index int
	title         string
}

const (
	byEnding   = "how they ended"
	chartBarsH = 52 // the bars' height
	chartNameH = 18 // their groups' names, above them
)

func newEachChart(parent *tk.Window, onPick func(i int), onClose func()) *eachChart {
	ch := &eachChart{frame: parent.TFrame(tk.Padding("1m")), onPick: onPick, sel: -1, hover: -1}
	f := ch.frame.Window
	ch.head = label(f, "", "Muted")
	tk.Grid(ch.head, tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(label(f, "Show", "Muted"), tk.Row(0), tk.Column(1), tk.Padx("1m"))
	ch.show = combo(f, byEnding, 24, byEnding)
	tip(ch.show, "What the bars show: each file's ending, by the probability behind the last branch taken; or its answer to a question")
	tk.Bind(ch.show, "<<ComboboxSelected>>", tk.Command(func() { ch.draw() }))
	tk.Grid(ch.show, tk.Row(0), tk.Column(2))
	x := f.TButton(tk.Txt("×"), tk.Width(2), tk.Style("Small.TButton"), tk.Command(onClose))
	tip(x, "Close the chart (the runs stay in the history)")
	tk.Grid(x, tk.Row(0), tk.Column(3), tk.Padx("1m 0"))
	var sx *tk.TScrollbarWidget
	ch.c = f.Canvas(tk.Height(chartNameH+chartBarsH+2), tk.Highlightthickness(0), tk.Background(pal.bg),
		tk.Xscrollcommand(func(e *tk.Event) {
			e.ScrollSet(sx)
			// Shown only when the bars outgrow the strip.
			if tcl("%s xview", ch.c) == "0.0 1.0" {
				tk.GridRemove(sx.Window)
			} else {
				tk.Grid(sx)
			}
		}))
	sx = f.TScrollbar(tk.Orient("horizontal"), tk.Command(func(e *tk.Event) { e.Xview(ch.c) }))
	tk.Grid(ch.c, tk.Row(1), tk.Column(0), tk.Columnspan(4), tk.Sticky("we"))
	tk.Grid(sx, tk.Row(2), tk.Column(0), tk.Columnspan(4), tk.Sticky("we"))
	tk.GridColumnConfigure(ch.frame, 0, tk.Weight(1))
	at := func(e *tk.Event) int {
		x := e.X + int(math.Round(ch.left()))
		return slices.IndexFunc(ch.spots, func(s spot) bool { return x >= s.x0 && x <= s.x1 })
	}
	tk.Bind(ch.c, "<ButtonPress-1>", tk.Command(func(e *tk.Event) {
		if i := at(e); i >= 0 {
			ch.onPick(ch.spots[i].index)
		}
	}))
	// The bar under the pointer is named in the heading.
	tk.Bind(ch.c, "<Motion>", tk.Command(func(e *tk.Event) {
		if i := at(e); i != ch.hover {
			ch.hover = i
			ch.sayHead()
		}
	}))
	tk.Bind(ch.c, "<Leave>", tk.Command(func() { ch.hover = -1; ch.sayHead() }))
	tk.Bind(ch.c, "<Configure>", tk.Command(func() { ch.draw() }))
	restyle = append(restyle, func() {
		ch.c.Configure(tk.Background(pal.bg))
		ch.draw()
	})
	return ch
}

// left is where the strip is scrolled to.
func (ch *eachChart) left() float64 {
	x, _ := strconv.ParseFloat(tcl("%s canvasx 0", ch.c), 64)
	return x
}

// start readies the chart for total runs of f.
func (ch *eachChart) start(f *flow.Flow, total int) {
	ch.items, ch.total, ch.sel, ch.endings, ch.qs = nil, total, -1, f.Endings(), nil
	names := []string{byEnding}
	for _, n := range f.Nodes {
		if n.Kind != flow.KindAsk {
			continue
		}
		for _, q := range n.QuestionTypes() {
			ch.qs = append(ch.qs, question{n.ID, q.Name, q.Values})
			names = append(names, n.ID+": "+q.Name)
		}
	}
	ch.show.Configure(tk.Values(tclList(names)), tk.Textvariable(byEnding))
	ch.draw()
}

func (ch *eachChart) add(it eachItem) {
	ch.items = append(ch.items, it)
	ch.draw()
}

func (ch *eachChart) selectBar(i int) {
	ch.sel = i
	ch.draw()
	for _, s := range ch.spots {
		if s.index == i {
			ch.see(s)
		}
	}
}

// see scrolls to a bar out of view.
func (ch *eachChart) see(s spot) {
	width, all := atoi(tcl("winfo width %s", ch.c)), ch.width()
	left := int(ch.left())
	if all > width && (s.x0 < left || s.x1 > left+width) {
		tcl("%s xview moveto %f", ch.c, float64(max(s.x0-width/2, 0))/float64(all))
	}
}

func (ch *eachChart) width() int {
	if len(ch.spots) == 0 {
		return 1
	}
	return ch.spots[len(ch.spots)-1].x1 + 4
}

func (ch *eachChart) sayHead() {
	n := len(ch.items)
	text := fmt.Sprintf("%d files, each run on its own", n)
	if n < ch.total {
		text = fmt.Sprintf("%d of %d files run", n, ch.total)
	}
	if n > 0 {
		text += ". Click a bar for its file."
	}
	if ch.hover >= 0 && ch.hover < len(ch.spots) {
		text = clip(ch.spots[ch.hover].title, 90)
	}
	ch.head.Configure(tk.Txt(text))
}

func (ch *eachChart) groups() []eachGroup {
	order := ch.endings
	var q *question
	for i := range ch.qs {
		if ch.show.Textvariable() == ch.qs[i].node+": "+ch.qs[i].name {
			q = &ch.qs[i]
			order = q.values
		}
	}
	return groupRuns(ch.items, order, q)
}

func (ch *eachChart) draw() {
	ch.c.Delete("all")
	ch.spots = nil
	groups := ch.groups()
	const gap, minBar, maxBar = 14, 8, 40
	barW := maxBar
	if n := len(ch.items); n > 0 {
		room := atoi(tcl("winfo width %s", ch.c)) - gap*len(groups)
		barW = max(minBar, min(maxBar, room/n-2))
	}
	x := 2
	for _, g := range groups {
		name := fmt.Sprintf("%s  %d", clip(g.name, 24), len(g.bars))
		fill, fg := pal.border, pal.fg
		switch g.kind {
		case groupFailed:
			fill, fg = pal.err, pal.err
		case groupNotAsked, groupStopped:
			fg = pal.muted
		}
		ch.c.CreateText(x, 2, tk.Anchor("nw"), tk.Txt(name), tk.Fill(fg), tk.Font("TkSmallCaptionFont"))
		nameW := atoi(tcl("font measure TkSmallCaptionFont %s", quote(name)))
		bx := x
		for _, b := range g.bars {
			color := fill
			if b.strong {
				color = pal.accent
			}
			bottom := chartNameH + chartBarsH
			ch.c.CreateRectangle(bx, chartNameH, bx+barW, bottom, tk.Fill(pal.field), tk.Outline(""))
			top := bottom - max(2, int(math.Max(0, math.Min(1, b.v))*chartBarsH))
			ch.c.CreateRectangle(bx, top, bx+barW, bottom, tk.Fill(color), tk.Outline(""))
			if b.label != "" && barW >= 6*len([]rune(b.label))+4 {
				ch.c.CreateText(bx+barW/2, max(top-1, chartNameH+12), tk.Anchor("s"), tk.Txt(b.label), tk.Fill(pal.fg), tk.Font("TkSmallCaptionFont"))
			}
			if b.index == ch.sel {
				ch.c.CreateRectangle(bx+1, chartNameH+1, bx+barW-1, bottom-1, tk.Outline(pal.fg), tk.Width(2))
			}
			ch.spots = append(ch.spots, spot{bx, bx + barW, b.index, b.title})
			bx += barW + 2
		}
		x = max(bx, x+nameW) + gap
	}
	ch.c.Configure(tk.Scrollregion(fmt.Sprintf("0 0 %d %d", max(x-gap, 1), chartNameH+chartBarsH+2)))
	ch.sayHead()
}
