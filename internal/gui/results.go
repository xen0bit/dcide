package gui

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/input"
)

// resultsPanel draws an answer: a card a question, the boxes on the
// picture, the spans in the text; and the same as JSON and -a lines.
type resultsPanel struct {
	w       *window
	frame   *tk.TFrameWidget
	meta    *tk.TLabelWidget
	nb      *tk.TNotebookWidget
	area    *scrollArea
	pic     *picture
	source  *textBox
	srcLbl  *tk.TLabelWidget
	json    *textBox
	answers *textBox
	cards   []*tk.TLabelframeWidget
	empty   *tk.TLabelWidget
	// onSegment, when set, is called with the start, in seconds, of a
	// video's segment clicked in an answer's timeline.
	onSegment func(start float64)
}

func newResultsPanel(w *window, parent *tk.Window) *resultsPanel {
	return buildResultsPanel(w, parent, true)
}

// newAnswerPanel is a results panel without the Ask tab's buttons: a
// flow step's answers.
func newAnswerPanel(w *window, parent *tk.Window) *resultsPanel {
	return buildResultsPanel(w, parent, false)
}

func buildResultsPanel(w *window, parent *tk.Window, buttons bool) *resultsPanel {
	r := &resultsPanel{w: w, frame: parent.TFrame(tk.Padding("1m"))}
	f := r.frame.Window
	head := f.TFrame()
	tk.Grid(label(head.Window, "Answer", "Heading"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	r.meta = label(head.Window, "", "Muted")
	tk.Grid(r.meta, tk.Row(0), tk.Column(1), tk.Sticky("w"), tk.Padx("2m"))
	tk.GridColumnConfigure(head, 1, tk.Weight(1))
	tk.Grid(head, tk.Row(0), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))

	r.nb = f.TNotebook()
	r.area = newScrollArea(r.nb.Window)
	tk.GridColumnConfigure(r.area.inner, 0, tk.Weight(1))
	r.empty = label(r.area.inner.Window, "Answers appear here.\n\nTry Examples ▸ Support ticket, then Ctrl+Enter.", "Muted", tk.Justify("center"))
	tk.Grid(r.empty, tk.Row(0), tk.Column(0), tk.Pady("10m"))
	r.pic = newPicture(r.area.inner.Window, 420, 260)
	// The picture fills the panel's width, and its height up to what is
	// in view, so the whole of it shows.
	r.pic.maxHeight = func() int { return atoi(tcl("winfo height %s", r.area.c)) - 12 }
	r.area.onResize = func() {
		if r.pic.fit() {
			return
		}
		r.pic.redraw()
	}
	r.srcLbl = label(r.area.inner.Window, "What the model read, with what each answer points at", "Muted")
	r.source = newTextBox(r.area.inner.Window, 6).readOnly()

	r.json = newTextBox(r.nb.Window, 10, tk.Font("TkFixedFont"), tk.Wrap("none")).readOnly()
	r.answers = newTextBox(r.nb.Window, 10, tk.Font("TkFixedFont"), tk.Wrap("none")).readOnly()
	r.nb.Add(r.area.outer, tk.Txt(" Visual "))
	r.nb.Add(r.json.frame, tk.Txt(" JSON "))
	r.nb.Add(r.answers.frame, tk.Txt(" Answers (-a) "))
	tk.Grid(r.nb, tk.Row(1), tk.Column(0), tk.Sticky("news"))

	tk.GridRowConfigure(f, 1, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
	if !buttons {
		return r
	}
	bar := f.TFrame()
	// The answer on one row; the request, to run elsewhere, on the next.
	curl := bar.TButton(tk.Txt("Copy as curl"), tk.Command(func() { w.ask.copyCurl() }))
	tip(curl, "The questions and inputs as a request to the HTTP API (POST /v1/systemone), which the Models tab serves with \"Serve HTTP on\"")
	for row, buttons := range [][]tk.Widget{{
		bar.TButton(tk.Txt("Copy JSON"), tk.Command(func() { r.copyText(r.json.text()) })),
		bar.TButton(tk.Txt("Copy answers"), tk.Command(func() { r.copyText(r.answers.text()) })),
		bar.TButton(tk.Txt("Save…"), tk.Command(func() { w.ask.saveResult() })),
	}, {
		bar.TButton(tk.Txt("Copy as command"), tk.Command(func() { w.ask.copyCommand() })),
		curl,
	}} {
		for i, c := range buttons {
			tk.Grid(c, tk.Row(row), tk.Column(i), tk.Sticky("we"), tk.Padx("0.5m"), tk.Pady("0.5m"))
		}
	}
	tk.Grid(bar, tk.Row(2), tk.Column(0), tk.Sticky("w"))
	tk.GridRowConfigure(f, 1, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
	return r
}

// message clears the answer and says why there is none.
func (r *resultsPanel) message(title, text string) {
	for _, c := range r.cards {
		tk.Destroy(c)
	}
	r.cards = nil
	tk.GridRemove(r.pic.c.Window, r.srcLbl.Window, r.source.frame.Window)
	r.empty.Configure(tk.Txt(text))
	tk.Grid(r.empty)
	r.meta.Configure(tk.Txt(title))
	r.json.set("")
	r.answers.set("")
	r.area.refresh()
}

func (r *resultsPanel) copyText(s string) {
	if s == "" {
		return
	}
	tk.ClipboardClear()
	tk.ClipboardAppend(s)
	r.w.statusRunf("Copied")
}

// plain is an answer as plain JSON values: float64, string, []any,
// map[string]any, whichever way it arrived.
func plain(v any) map[string]any {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

func num(v any) float64 {
	f, _ := v.(float64)
	return f
}

func pct(p float64) string { return fmt.Sprintf("%.0f%%", 100*p) }

func short(v float64) string {
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'g', 4, 64)
}

// show draws res; title names what it is about (a file asked about on its
// own) and pic is the picture its boxes are drawn on.
func (r *resultsPanel) show(res *engine.Result, qs []prompt.Named, sources []input.Source, title, pic string, threshold float64, fromDaemon bool) {
	for _, c := range r.cards {
		tk.Destroy(c)
	}
	r.cards = nil
	tk.GridRemove(r.empty.Window)
	meta := fmt.Sprintf("%d tokens · %.2f s · %s", res.InputTokens, res.Seconds, res.Device)
	if res.Segments > 0 {
		meta = fmt.Sprintf("%d segments · %s", res.Segments, meta)
	}
	if title != "" {
		meta = title + " · " + meta
	}
	if fromDaemon {
		meta += " · by the loaded model"
	}
	r.meta.Configure(tk.Txt(meta))
	if js, err := envelope(res); err == nil {
		r.json.set(js)
	}
	r.answers.set(answerLines(res))

	// What the model read, for spans.
	state := res.State
	if state == nil {
		state = singleText(sources)
	}
	stateText := ""
	if state != nil {
		stateText, _ = prompt.StateText(state)
	}
	r.source.set(stateText)
	for i := range pal.marks {
		r.source.t.TagConfigure(fmt.Sprintf("q%d", i), tk.Background(pal.marks[i]))
	}

	types := map[string]prompt.Question{}
	for _, n := range qs {
		types[n.Name] = n.Question
	}
	var boxes []drawnBox
	spans := false
	// The picture first, so it is in view; the cards below.
	row := 1
	for i, name := range res.Names {
		color := pal.marks[i%len(pal.marks)]
		a := plain(res.Answers[name])
		card := r.area.inner.TLabelframe(tk.Txt(" "+name+" "), tk.Padding("1m"))
		r.cards = append(r.cards, card)
		tk.Grid(card, tk.Row(row), tk.Column(0), tk.Sticky("we"), tk.Padx("0.5m"), tk.Pady("0.8m"))
		row++
		q := types[name]
		if q.Instructions != "" {
			tk.Grid(label(card.Window, q.Instructions, "Muted", tk.Wraplength("110m")), tk.Row(0), tk.Column(0), tk.Sticky("w"))
		}
		body := card.TFrame()
		tk.Grid(body, tk.Row(1), tk.Column(0), tk.Sticky("we"))
		tk.GridColumnConfigure(card, 0, tk.Weight(1))
		bs, sp := r.drawAnswer(body.Window, a, q, color, threshold, stateText, i)
		boxes = append(boxes, bs...)
		spans = spans || sp
		if segs, _ := a["segments"].([]any); len(segs) > 1 {
			tl := card.TFrame()
			tk.Grid(tl, tk.Row(2), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m 0"))
			r.timeline(tl.Window, a, segs, threshold)
		}
	}
	// The picture the answer is about, with its boxes if it has any.
	if pic != "" {
		r.pic.show(pic, boxes)
		tk.Grid(r.pic.c, tk.Row(0), tk.Column(0), tk.Sticky("we"), tk.Padx("0.5m"), tk.Pady("0 1m"))
	} else {
		tk.GridRemove(r.pic.c.Window)
	}
	if spans && stateText != "" {
		tk.Grid(r.srcLbl, tk.Row(row), tk.Column(0), tk.Sticky("w"))
		tk.Grid(r.source.frame, tk.Row(row+1), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	} else {
		tk.GridRemove(r.srcLbl.Window, r.source.frame.Window)
	}
	r.nb.Select(0)
	r.area.refresh()
	tcl("%s yview moveto 0", r.area.c)
}

// timeline draws an answer's segments along the video: each one's own
// answer as a bar, the threshold across them for a yes or no. A click on
// one shows its frames.
func (r *resultsPanel) timeline(f *tk.Window, a map[string]any, segs []any, threshold float64) {
	typ, _ := a["type"].(string)
	head := fmt.Sprintf("Each of %d segments' answer", len(segs))
	switch typ {
	case prompt.Noul:
		yes := 0
		for _, s := range segs {
			if num(plain(s)["noul"]) >= threshold {
				yes++
			}
		}
		head = fmt.Sprintf("Yes in %d of %d segments; %s on average", yes, len(segs), pct(num(a["mean"])))
	case prompt.Choice:
		head = fmt.Sprintf("%d segments, weighed by length", len(segs))
	}
	if r.onSegment != nil {
		head += ". Click one for its frames."
	}
	tk.Grid(label(f, head, "Muted", tk.Wraplength("110m")), tk.Row(0), tk.Column(0), tk.Sticky("w"))

	const width, height, axis = 380, 64, 14
	c := f.Canvas(tk.Width(width), tk.Height(height+axis), tk.Highlightthickness(0), tk.Background(pal.bg))
	lo := num(plain(segs[0])["start"])
	hi := num(plain(segs[len(segs)-1])["end"])
	if !(hi > lo) {
		return
	}
	xOf := func(t float64) int { return 2 + int((t-lo)/(hi-lo)*float64(width-4)) }
	levels := 0
	if legend, ok := a["legend"].(map[string]any); ok {
		levels = len(legend) - 1
	}
	type span struct {
		x0, x1 int
		start  float64
	}
	var spans []span
	for _, s := range segs {
		m := plain(s)
		start, end := num(m["start"]), num(m["end"])
		var v float64
		strong := false
		label := ""
		switch {
		case typ == prompt.Noul:
			v = num(m["noul"])
			strong = v >= threshold
		case typ == prompt.Choice && m["choices"] != nil:
			cs, _ := m["choices"].([]any)
			v = 1
			strong = len(cs) > 0
			if !strong {
				v = 0.08
			}
			names := make([]string, len(cs))
			for i, c := range cs {
				names[i], _ = c.(string)
			}
			label = strings.Join(names, ",")
		case typ == prompt.Choice:
			v = num(m["confidence"])
			label, _ = m["choice"].(string)
			strong = label == a["choice"]
		case typ == prompt.Score:
			if levels > 0 {
				v = num(m["score"]) / float64(levels)
			}
			label = short(num(m["score"]))
			strong = true
		default:
			v = num(m["found"])
			if _, ok := m["found"]; !ok {
				v = num(m["confidence"])
			}
			strong = v >= 0.5
			if t, ok := m[typ]; ok && t != nil {
				label = fmt.Sprint(t)
			}
		}
		x0, x1 := xOf(start), max(xOf(end)-1, xOf(start)+1)
		fill := pal.border
		if strong {
			fill = pal.accent
		}
		c.CreateRectangle(x0, 2, x1, height, tk.Fill(pal.field), tk.Outline(""))
		top := height - int(math.Max(0, math.Min(1, v))*float64(height-4))
		c.CreateRectangle(x0, top, x1, height, tk.Fill(fill), tk.Outline(""))
		if label != "" && x1-x0 >= 6*len([]rune(label))+4 {
			c.CreateText((x0+x1)/2, max(top-2, 12), tk.Anchor("s"), tk.Txt(label), tk.Fill(pal.fg), tk.Font("TkSmallCaptionFont"))
		}
		spans = append(spans, span{x0, x1, start})
	}
	if typ == prompt.Noul && threshold >= 0 {
		y := height - int(threshold*float64(height-4))
		c.CreateLine(0, y, width, y, tk.Fill(pal.warn), tk.Dash(4, 3))
	}
	c.CreateText(2, height+axis-1, tk.Anchor("sw"), tk.Txt(seconds(lo)), tk.Fill(pal.muted), tk.Font("TkSmallCaptionFont"))
	c.CreateText(width-2, height+axis-1, tk.Anchor("se"), tk.Txt(seconds(hi)), tk.Fill(pal.muted), tk.Font("TkSmallCaptionFont"))
	if r.onSegment != nil {
		tk.Bind(c, "<ButtonPress-1>", tk.Command(func(e *tk.Event) {
			for _, s := range spans {
				if e.X >= s.x0 && e.X <= s.x1 {
					r.onSegment(s.start)
					return
				}
			}
		}))
	}
	tk.Grid(c, tk.Row(1), tk.Column(0), tk.Sticky("w"), tk.Pady("0.5m"))
}

// singleText is the one text input's text, which is what the model read
// when it is the only input: for a daemon's answer, which does not say.
func singleText(sources []input.Source) any {
	if len(sources) != 1 {
		return nil
	}
	s := sources[0]
	data := s.Data
	if s.Path != "" {
		var err error
		if data, err = os.ReadFile(s.Path); err != nil {
			return nil
		}
	}
	k, err := input.Sniff(data)
	if err != nil || k != input.Text {
		return nil
	}
	return strings.TrimRight(string(data), "\n")
}

// drawAnswer draws one answer into f; it returns the boxes to draw on the
// picture, and whether it marked a span.
func (r *resultsPanel) drawAnswer(f *tk.Window, a map[string]any, q prompt.Question, color string, threshold float64, stateText string, i int) ([]drawnBox, bool) {
	typ, _ := a["type"].(string)
	big := func(text string, row int) {
		tk.Grid(label(f, text, "", tk.Font("DcideHeading"), tk.Wraplength("110m")), tk.Row(row), tk.Column(0), tk.Sticky("w"))
	}
	switch typ {
	case prompt.Noul:
		p := num(a["noul"])
		verdict, style := "No", "Error"
		if p >= threshold {
			verdict, style = "Yes", "OK"
		}
		tk.Grid(label(f, verdict, style, tk.Font("DcideHeading")), tk.Row(0), tk.Column(0), tk.Sticky("w"))
		bars(f, 1, []bar{{"yes", p, true}}, threshold)
	case prompt.Choice:
		probs, _ := a["probabilities"].(map[string]any)
		chosen := map[string]bool{}
		if c, ok := a["choice"].(string); ok {
			chosen[c] = true
			big(c, 0)
		}
		if cs, ok := a["choices"].([]any); ok {
			var names []string
			for _, c := range cs {
				chosen[c.(string)] = true
				names = append(names, c.(string))
			}
			if len(names) == 0 {
				big("none of them", 0)
			} else {
				big(strings.Join(names, ", "), 0)
			}
		}
		var bs []bar
		for _, o := range q.Options {
			bs = append(bs, bar{o.Name, num(probs[o.Name]), chosen[o.Name]})
		}
		if len(bs) == 0 {
			for k, v := range probs {
				bs = append(bs, bar{k, num(v), chosen[k]})
			}
		}
		if _, multi := a["choices"]; !multi {
			sort.SliceStable(bs, func(i, j int) bool { return bs[i].p > bs[j].p })
		}
		bars(f, 1, bs, -1)
	case prompt.Score:
		probs, _ := a["probabilities"].(map[string]any)
		legend, _ := a["legend"].(map[string]any)
		score := num(a["score"])
		lvl := int(math.Round(score))
		name, _ := legend[strconv.Itoa(lvl)].(string)
		big(fmt.Sprintf("%s  (%s of %d)", name, short(score), len(probs)-1), 0)
		var bs []bar
		for k := range len(probs) {
			l, _ := legend[strconv.Itoa(k)].(string)
			bs = append(bs, bar{fmt.Sprintf("%d %s", k, l), num(probs[strconv.Itoa(k)]), k == lvl})
		}
		bars(f, 1, bs, -1)
	case prompt.Number, prompt.Text, prompt.Date:
		_, estimate := a["interval"]
		if estimate {
			n, iv := num(a["number"]), a["interval"].([]any)
			unit, _ := a["unit"].(string)
			big(strings.TrimSpace(short(n)+" "+unit), 0)
			tk.Grid(label(f, fmt.Sprintf("80%% likely between %s and %s", short(num(iv[0])), short(num(iv[1]))), "Muted"), tk.Row(1), tk.Column(0), tk.Sticky("w"))
			interval(f, 2, num(iv[0]), n, num(iv[1]), q)
			return nil, false
		}
		v := a[typ]
		if v == nil {
			big("not found", 0)
			tk.Grid(label(f, fmt.Sprintf("found: %s", pct(num(a["found"]))), "Muted"), tk.Row(1), tk.Column(0), tk.Sticky("w"))
			return nil, false
		}
		text := fmt.Sprint(v)
		if fv, ok := v.(float64); ok {
			text = short(fv)
		}
		if unit, _ := a["unit"].(string); unit != "" {
			text += " " + unit
		}
		big(text, 0)
		detail := "found: " + pct(num(a["found"]))
		if t, _ := a["text"].(string); t != "" && t != text {
			detail += ` · read from "` + t + `"`
		}
		if path, _ := a["path"].([]any); len(path) > 0 {
			detail += fmt.Sprintf(" · in %v", path)
		}
		chip := f.Canvas(tk.Width(12), tk.Height(12), tk.Highlightthickness(0), tk.Background(color))
		tk.Grid(label(f, detail, "Muted", tk.Wraplength("110m")), tk.Row(1), tk.Column(0), tk.Sticky("w"))
		span, _ := a["span"].([]any)
		if len(span) == 2 && stateText != "" {
			start, end := int(num(span[0])), int(num(span[1]))
			tag := fmt.Sprintf("q%d", i%len(pal.marks))
			r.source.t.TagAdd(tag, fmt.Sprintf("1.0 + %d chars", start), fmt.Sprintf("1.0 + %d chars", end))
			tk.Grid(chip, tk.Row(0), tk.Column(1), tk.Sticky("e"))
			tk.GridColumnConfigure(f, 0, tk.Weight(1))
			return nil, true
		}
		tk.Destroy(chip)
	case prompt.Box:
		bx, _ := a["box"].(map[string]any)
		found := num(a["found"])
		if bx == nil {
			big("not found", 0)
			return nil, false
		}
		big(fmt.Sprintf("found: %s · confidence %s", pct(found), pct(num(a["confidence"]))), 0)
		boxInfo(f, 1, bx)
		return []drawnBox{toBox(bx, "", color, true)}, false
	case prompt.Boxes:
		list, _ := a["boxes"].([]any)
		count := int(num(a["count"]))
		atLeast, _ := a["at_least"].(bool)
		head := fmt.Sprintf("%d found", count)
		if atLeast {
			head = fmt.Sprintf("at least %d (as many as asked for)", count)
		}
		big(head, 0)
		var out []drawnBox
		for k, it := range list {
			m, _ := it.(map[string]any)
			bx, _ := m["box"].(map[string]any)
			lbl := fmt.Sprintf("%d · %s", k+1, pct(num(m["confidence"])))
			tk.Grid(label(f, fmt.Sprintf("%d. found %s, confidence %s", k+1, pct(num(m["found"])), pct(num(m["confidence"]))), "Muted"), tk.Row(k+1), tk.Column(0), tk.Sticky("w"))
			out = append(out, toBox(bx, lbl, color, false))
		}
		return out, false
	default:
		js, _ := json.MarshalIndent(a, "", "  ")
		tk.Grid(label(f, string(js), "", tk.Font("TkFixedFont")), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	}
	return nil, false
}

func toBox(bx map[string]any, lbl, color string, thick bool) drawnBox {
	return drawnBox{top: num(bx["top"]), bottom: num(bx["bottom"]), left: num(bx["left"]), right: num(bx["right"]), label: lbl, color: color, thick: thick}
}

func boxInfo(f *tk.Window, row int, bx map[string]any) {
	tk.Grid(label(f, fmt.Sprintf("top %s · bottom %s · left %s · right %s",
		pct(num(bx["top"])), pct(num(bx["bottom"])), pct(num(bx["left"])), pct(num(bx["right"]))), "Muted"), tk.Row(row), tk.Column(0), tk.Sticky("w"))
}

// bar is one probability in a chart.
type bar struct {
	name   string
	p      float64
	strong bool
}

// bars draws probabilities as horizontal bars, with a threshold line when
// threshold >= 0.
func bars(f *tk.Window, row int, bs []bar, threshold float64) {
	const width, rowH, labelW, pctW = 380, 20, 130, 46
	c := f.Canvas(tk.Width(width), tk.Height(len(bs)*rowH+4), tk.Highlightthickness(0), tk.Background(pal.bg))
	barW := width - labelW - pctW
	for i, b := range bs {
		y := 2 + i*rowH
		name := b.name
		if len([]rune(name)) > 18 {
			name = string([]rune(name)[:17]) + "…"
		}
		fg, fill := pal.muted, pal.border
		if b.strong {
			fg, fill = pal.fg, pal.accent
		}
		c.CreateText(labelW-6, y+rowH/2, tk.Anchor("e"), tk.Txt(name), tk.Fill(fg))
		c.CreateRectangle(labelW, y+4, labelW+barW, y+rowH-4, tk.Outline(""), tk.Fill(pal.field))
		c.CreateRectangle(labelW, y+4, labelW+int(float64(barW)*math.Max(0, math.Min(1, b.p))), y+rowH-4, tk.Outline(""), tk.Fill(fill))
		c.CreateText(labelW+barW+6, y+rowH/2, tk.Anchor("w"), tk.Txt(pct(b.p)), tk.Fill(fg))
	}
	if threshold >= 0 {
		x := labelW + int(float64(barW)*threshold)
		c.CreateLine(x, 0, x, len(bs)*rowH+4, tk.Fill(pal.warn), tk.Width(2))
	}
	tk.Grid(c, tk.Row(row), tk.Column(0), tk.Sticky("w"), tk.Pady("0.5m"))
}

// interval draws an estimate's 80% interval and median, on the question's
// range when it has one.
func interval(f *tk.Window, row int, lo, mid, hi float64, q prompt.Question) {
	const width, height, pad = 380, 34, 20
	min, max := lo, hi
	if q.Estimate != nil {
		min, max = q.Estimate.Low, q.Estimate.High
	}
	if max <= min {
		max = min + 1
	}
	x := func(v float64) int { return pad + int(float64(width-2*pad)*(v-min)/(max-min)) }
	c := f.Canvas(tk.Width(width), tk.Height(height), tk.Highlightthickness(0), tk.Background(pal.bg))
	c.CreateLine(pad, 12, width-pad, 12, tk.Fill(pal.border), tk.Width(2))
	c.CreateRectangle(x(lo), 6, x(hi), 18, tk.Outline(""), tk.Fill(pal.sel))
	c.CreateLine(x(mid), 2, x(mid), 22, tk.Fill(pal.accent), tk.Width(3))
	c.CreateText(pad, 28, tk.Anchor("w"), tk.Txt(short(min)), tk.Fill(pal.muted))
	c.CreateText(width-pad, 28, tk.Anchor("e"), tk.Txt(short(max)), tk.Fill(pal.muted))
	tk.Grid(c, tk.Row(row), tk.Column(0), tk.Sticky("w"), tk.Pady("0.5m"))
}
