package gui

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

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

// eachChart is the aggregate results, in the panel beside the graph: a
// flow's runs over each file, as a chart of how they ended and one of the
// answers to each of its questions. Each has a bar a file, grouped by
// ending or answer. A click on a bar shows its result.
type eachChart struct {
	frame *tk.TFrameWidget
	c     *tk.CanvasWidget
	head  *tk.TLabelWidget

	onPick  func(i int)
	items   []eachItem
	total   int
	sel     int
	shows   []chartOf
	spots   []spot
	hover   int
	height  int
	waiting bool          // a draw is due
	took    time.Duration // the last draw
}

// chartOf is one chart: of a question's answers, or, q nil, of endings.
type chartOf struct {
	title string
	order []string
	q     *question
}

// spot is where a bar was drawn.
type spot struct {
	x0, y0, x1, y1, index int
	title                 string
}

const chartNameH = 18 // a title's or a group's name's height

func newEachChart(parent *tk.Window, onPick func(i int), onClose func()) *eachChart {
	ch := &eachChart{frame: parent.TFrame(tk.Padding("1m")), onPick: onPick, sel: -1, hover: -1}
	f := ch.frame.Window
	// Two lines whatever they say, so the charts stay put.
	ch.head = label(f, "", "Muted", tk.Justify("left"), tk.Anchor("nw"))
	tk.Grid(ch.head, tk.Row(0), tk.Column(0), tk.Sticky("we"))
	x := f.TButton(tk.Txt("×"), tk.Width(2), tk.Style("Small.TButton"), tk.Command(onClose))
	tip(x, "Close the results (the runs stay in the history)")
	tk.Grid(x, tk.Row(0), tk.Column(1), tk.Columnspan(2), tk.Sticky("ne"), tk.Padx("1m 0"))
	// The scroll area's canvas is drawn on: the wheel scrolls it.
	var sb *tk.TScrollbarWidget
	ch.c = f.Canvas(tk.Width(200), tk.Height(200), tk.Highlightthickness(0), tk.Background(pal.bg),
		tk.Yscrollcommand(func(e *tk.Event) { e.ScrollSet(sb) }))
	sb = f.TScrollbar(tk.Command(func(e *tk.Event) { e.Yview(ch.c) }))
	tk.Grid(ch.c, tk.Row(1), tk.Column(0), tk.Columnspan(2), tk.Sticky("news"), tk.Pady("1m 0"))
	tk.Grid(sb, tk.Row(1), tk.Column(2), tk.Sticky("ns"))
	tk.GridRowConfigure(ch.frame, 1, tk.Weight(1))
	tk.GridColumnConfigure(ch.frame, 0, tk.Weight(1))
	scrollAreas = append(scrollAreas, &scrollArea{c: ch.c})
	at := func(e *tk.Event) int {
		y := e.Y + ch.top()
		return slices.IndexFunc(ch.spots, func(s spot) bool { return e.X >= s.x0 && e.X <= s.x1 && y >= s.y0 && y <= s.y1 })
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
	tk.Bind(ch.c, "<Configure>", tk.Command(func(e *tk.Event) {
		ch.head.Configure(tk.Wraplength(max(100, atoi(e.Width)-30)))
		ch.draw()
	}))
	restyle = append(restyle, func() {
		ch.c.Configure(tk.Background(pal.bg))
		ch.draw()
	})
	return ch
}

// top is where the charts are scrolled to.
func (ch *eachChart) top() int {
	y, _ := atof(tcl("%s canvasy 0", ch.c))
	return int(math.Round(y))
}

// start readies the charts for total runs of f.
func (ch *eachChart) start(f *flow.Flow, total int) {
	ch.items, ch.total, ch.sel = nil, total, -1
	ch.shows = []chartOf{{"How they ended", f.Endings(), nil}}
	for _, n := range f.Nodes {
		if n.Kind != flow.KindAsk {
			continue
		}
		for _, q := range n.QuestionTypes() {
			ch.shows = append(ch.shows, chartOf{cmp.Or(n.Title, n.ID) + ": " + q.Name, q.Values, &question{n.ID, q.Name, q.Values}})
		}
	}
	ch.draw()
	tcl("%s yview moveto 0", ch.c)
}

// add adds a finished run. Runs that finish close together are drawn
// together.
func (ch *eachChart) add(it eachItem) {
	ch.items = append(ch.items, it)
	if ch.waiting {
		return
	}
	ch.waiting = true
	// Many files' charts take a while to draw: most of the time is the runs'.
	tk.TclAfter(max(100*time.Millisecond, 5*ch.took), func() {
		if ch.waiting {
			ch.draw()
		}
	})
}

// selectBar marks file i's bar in every chart, and brings one into view
// when none is.
func (ch *eachChart) selectBar(i int) {
	ch.sel = i
	ch.draw()
	top, height := ch.top(), atoi(tcl("winfo height %s", ch.c))
	first := -1
	for _, s := range ch.spots {
		if s.index != i {
			continue
		}
		if s.y0 >= top && s.y1 <= top+height {
			return
		}
		if first < 0 {
			first = s.y0
		}
	}
	if first >= 0 && ch.height > 0 {
		tcl("%s yview moveto %f", ch.c, float64(max(first-2*chartNameH, 0))/float64(ch.height))
	}
}

func (ch *eachChart) sayHead() {
	n := len(ch.items)
	text := fmt.Sprintf("%d files, each run on its own", n)
	if n < ch.total {
		text = fmt.Sprintf("%d of %d files run", n, ch.total)
	}
	if n > 0 {
		text += ".\nClick a bar for its result."
	}
	if ch.hover >= 0 && ch.hover < len(ch.spots) {
		text = clip(ch.spots[ch.hover].title, 80)
	}
	if !strings.Contains(text, "\n") {
		text += "\n"
	}
	ch.head.Configure(tk.Txt(text))
}

func (ch *eachChart) draw() {
	began := time.Now()
	defer func() { ch.took = time.Since(began) }()
	ch.waiting = false
	ch.c.Delete("all")
	ch.spots, ch.height = nil, 0
	defer ch.sayHead()
	room := atoi(tcl("winfo width %s", ch.c)) - 4
	if len(ch.items) == 0 || room < 60 {
		ch.c.Configure(tk.Scrollregion("0 0 1 1"))
		return
	}
	barW, barH := 14, 40
	switch {
	case ch.total <= 12:
		barW = 24
	case ch.total > 60:
		barW, barH = 9, 28
	}
	const font = "TkSmallCaptionFont"
	y := 0
	for _, s := range ch.shows {
		ch.c.CreateText(2, y, tk.Anchor("nw"), tk.Txt(s.title), tk.Fill(pal.fg), tk.Font("TkHeadingFont"), tk.Width(room))
		y = atoi(tcl("lindex [%s bbox all] 3", ch.c)) + 4
		// Groups go side by side while they fit; a group's bars wrap.
		x, rowH := 2, 0
		for _, g := range groupRuns(ch.items, s.order, s.q) {
			name := fmt.Sprintf("%s  %d", clip(g.name, 30), len(g.bars))
			fill, fg := pal.border, pal.fg
			switch g.kind {
			case groupFailed:
				fill, fg = pal.err, pal.err
			case groupNotAsked, groupStopped:
				fg = pal.muted
			}
			perRow := max(1, room/(barW+2))
			w := max(atoi(tcl("font measure %s %s", font, quote(name))), min(len(g.bars), perRow)*(barW+2))
			h := chartNameH + (len(g.bars)+perRow-1)/perRow*(barH+2)
			if x > 2 && x+w > room {
				x, y, rowH = 2, y+rowH+6, 0
			}
			ch.c.CreateText(x, y, tk.Anchor("nw"), tk.Txt(name), tk.Fill(fg), tk.Font(font))
			for i, b := range g.bars {
				color := fill
				if b.strong {
					color = pal.accent
				}
				x0, y0 := x+i%perRow*(barW+2), y+chartNameH+i/perRow*(barH+2)
				x1, y1 := x0+barW, y0+barH
				ch.c.CreateRectangle(x0, y0, x1, y1, tk.Fill(pal.field), tk.Outline(""))
				ch.c.CreateRectangle(x0, y1-max(2, int(math.Max(0, math.Min(1, b.v))*float64(barH))), x1, y1, tk.Fill(color), tk.Outline(""))
				if b.index == ch.sel {
					ch.c.CreateRectangle(x0+1, y0+1, x1-1, y1-1, tk.Outline(pal.fg), tk.Width(2))
				}
				ch.spots = append(ch.spots, spot{x0, y0, x1, y1, b.index, b.title})
			}
			x, rowH = x+w+14, max(rowH, h)
		}
		y += rowH + 16
	}
	ch.height = max(y, atoi(tcl("winfo height %s", ch.c)))
	ch.c.Configure(tk.Scrollregion(fmt.Sprintf("0 0 %d %d", room, ch.height)))
}
