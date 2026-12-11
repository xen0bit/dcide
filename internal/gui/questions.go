package gui

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/session"
)

// kinds are the question types as the builder offers them: a number with a
// range is an estimate.
var kinds = []struct{ label, typ, help string }{
	{"Yes/No", prompt.Noul, "The probability that the answer is yes."},
	{"Choice", prompt.Choice, "One of the options (or several, with Multiple), with each one's probability."},
	{"Score", prompt.Score, "A level on a scale, lowest first, with the distribution over levels."},
	{"Number", prompt.Number, "A number read from the input, and where it was read."},
	{"Estimate", "estimate", "A number estimated in a range, with an 80% interval."},
	{"Text", prompt.Text, "A piece of the input's text, and where it is."},
	{"Date", prompt.Date, "A date read from the input, as YYYY-MM-DD."},
	{"Box", prompt.Box, "Where one thing is in the picture (one picture only)."},
	{"Boxes", prompt.Boxes, "Where each of up to 16 things is in the picture (one picture only)."},
}

func kindLabels() []string {
	out := make([]string, len(kinds))
	for i, k := range kinds {
		out[i] = k.label
	}
	return out
}

func kindOf(label string) (typ, help string) {
	for _, k := range kinds {
		if k.label == label {
			return k.typ, k.help
		}
	}
	return prompt.Noul, ""
}

func labelOf(s *session.QuestionSpec) string {
	typ := s.Type
	if typ == prompt.Number && s.Range != nil {
		typ = "estimate"
	}
	for _, k := range kinds {
		if k.typ == typ {
			return k.label
		}
	}
	return "Yes/No"
}

// card is one question in the builder.
type card struct {
	p      *questionsPanel
	frame  *tk.TLabelframeWidget
	kind   *tk.TComboboxWidget
	name   *tk.TEntryWidget
	text   *tk.TEntryWidget
	help   *tk.TLabelWidget
	errLbl *tk.TLabelWidget

	noulF          *tk.TFrameWidget
	ifYes, ifNo    *tk.TEntryWidget
	choiceF        *tk.TFrameWidget
	options        *textBox
	multiple       *tk.TCheckbuttonWidget
	scoreF         *tk.TFrameWidget
	levels         *textBox
	numberF        *tk.TFrameWidget
	unit           *tk.TEntryWidget
	low, high      *tk.TEntryWidget
	step           *tk.TEntryWidget
	estimateFields []*tk.Window
	boxesF         *tk.TFrameWidget
	max            *tk.TSpinboxWidget
}

// questionsPanel is the question builder, and the same questions as JSON.
type questionsPanel struct {
	w      *window
	frame  *tk.TFrameWidget
	nb     *tk.TNotebookWidget
	area   *scrollArea
	cards  []*card
	json   *textBox
	jsonOK *tk.TLabelWidget
	shown  string // the JSON as last drawn from the builder
	onEdit func()
}

func newQuestionsPanel(w *window, parent *tk.Window) *questionsPanel {
	p := &questionsPanel{w: w, frame: parent.TFrame(tk.Padding("1m"))}
	f := p.frame.Window
	head := f.TFrame()
	tk.Grid(label(head.Window, "Questions", "Heading"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	add := head.TMenubutton(tk.Txt("+ Add question"))
	addMenu := add.Menu(tk.Tearoff(false))
	for _, k := range kinds {
		addMenu.AddCommand(tk.Lbl(k.label+"  —  "+k.help), tk.Command(func() {
			c := p.addCard(&session.QuestionSpec{Type: k.typ})
			c.kind.Configure(tk.Textvariable(k.label))
			c.typeChanged()
			tk.Focus(c.text)
		}))
	}
	add.Configure(tk.Mnu(addMenu))
	tk.Grid(add, tk.Row(0), tk.Column(2))
	tk.GridColumnConfigure(head, 1, tk.Weight(1))
	tk.Grid(head, tk.Row(0), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))

	p.nb = f.TNotebook()
	p.area = newScrollArea(p.nb.Window)
	tk.GridColumnConfigure(p.area.inner, 0, tk.Weight(1))
	jf := p.nb.TFrame(tk.Padding("1m"))
	p.json = newTextBox(jf.Window, 10, tk.Font("TkFixedFont"), tk.Wrap("none"))
	p.jsonOK = label(jf.Window, "The questions as the JSON --schema takes: edit here, or load and save files.", "Muted", tk.Wraplength("90m"))
	jbar := jf.TFrame()
	jbar.TButton(tk.Txt("Open…"), tk.Command(func() { p.importSchema() }))
	jbar.TButton(tk.Txt("Save…"), tk.Command(func() { p.exportSchema() }))
	jbar.TButton(tk.Txt("Copy"), tk.Command(func() { tk.ClipboardClear(); tk.ClipboardAppend(p.json.text()) }))
	for i, c := range tk.WinfoChildren(jbar.Window) {
		tk.Grid(c, tk.Row(0), tk.Column(i), tk.Padx("0.5m"))
	}
	tk.Grid(p.json.frame, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.Grid(p.jsonOK, tk.Row(1), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	tk.Grid(jbar, tk.Row(2), tk.Column(0), tk.Sticky("w"))
	tk.GridRowConfigure(jf, 0, tk.Weight(1))
	tk.GridColumnConfigure(jf, 0, tk.Weight(1))
	tk.Bind(p.json.t, "<KeyRelease>", tk.Command(func() { p.checkJSON() }))
	restyle = append(restyle, func() { p.json.t.TagConfigure("bad", tk.Background(pal.err), tk.Foreground("white")) })

	p.nb.Add(p.area.outer, tk.Txt(" Builder "))
	p.nb.Add(jf, tk.Txt(" JSON "))
	tk.Bind(p.nb, "<<NotebookTabChanged>>", tk.Command(func() { p.tabChanged() }))
	tk.Grid(p.nb, tk.Row(1), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(f, 1, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
	return p
}

func (p *questionsPanel) onJSONTab() bool { return p.nb.Select(nil) != p.area.outer.String() }

// tabChanged keeps the two views the same questions.
func (p *questionsPanel) tabChanged() {
	if p.onJSONTab() {
		p.shown = p.builderJSON()
		p.json.set(p.shown)
		p.checkJSON()
		return
	}
	if p.json.text() == p.shown {
		return
	}
	sc, err := session.ParseSchema([]byte(p.json.text()))
	if err != nil {
		p.w.errorf("the JSON was not applied to the builder: %v", err)
		p.nb.Select(1)
		return
	}
	p.loadSchema(sc.Object)
}

// builderJSON is the builder's questions as the schema, valid or not.
func (p *questionsPanel) builderJSON() string {
	var obj prompt.Object
	for i, c := range p.cards {
		s := c.spec()
		name := s.Name
		if name == "" {
			name = fmt.Sprintf("q%d", i+1)
		}
		obj = append(obj, prompt.Member{Key: name, Value: s.Object()})
	}
	if obj == nil {
		return "{}"
	}
	js, err := prompt.PythonJSON(obj, 2)
	if err != nil {
		return "{}"
	}
	return js
}

func (p *questionsPanel) checkJSON() {
	p.json.t.TagRemove("bad", "1.0", "end")
	_, err := session.ParseSchema([]byte(p.json.text()))
	if err == nil {
		p.jsonOK.Configure(tk.Txt("Valid: these questions are what is asked."), tk.Style("OK.TLabel"))
		return
	}
	p.jsonOK.Configure(tk.Txt(err.Error()), tk.Style("Error.TLabel"))
}

// loadSchema replaces the builder's questions with a schema's.
func (p *questionsPanel) loadSchema(obj prompt.Object) {
	for _, c := range p.cards {
		tk.Destroy(c.frame)
	}
	p.cards = nil
	for _, m := range obj {
		s, err := session.SpecFromObject(m.Key, m.Value)
		if err != nil {
			p.w.errorf("question %q: %v", m.Key, err)
			continue
		}
		if strings.HasPrefix(s.Name, "q") && atoi(s.Name[1:]) == len(p.cards)+1 {
			s.Name = "" // named by its place, as it would be anyway
		}
		p.addCard(s)
	}
	if p.onJSONTab() {
		p.shown = p.builderJSON()
		p.json.set(p.shown)
		p.checkJSON()
	}
	p.edited()
}

func (p *questionsPanel) importSchema() {
	openFiles("Open questions", false, jsonFilters, func(path []string) { p.readSchema(path[0]) })
}

func (p *questionsPanel) readSchema(path string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		p.w.errorf("%v", err)
		return
	}
	sc, err := session.ParseSchema(raw)
	if err != nil {
		p.w.errorf("%s: %v", path, err)
		tk.MessageBox(tk.Icon("error"), tk.Title("Open questions"), tk.Msg("These are not questions dcide reads."), tk.Detail(err.Error()))
		return
	}
	p.loadSchema(sc.Object)
	p.w.infof("opened %d questions from %s", len(sc.Named), path)
}

func (p *questionsPanel) exportSchema() {
	js := p.builderJSON()
	if p.onJSONTab() {
		js = p.json.text()
	}
	saveFile("Save questions", "questions.json", func(path string) { p.writeSchema(path, js) })
}

func (p *questionsPanel) writeSchema(path, js string) {
	if err := os.WriteFile(path, []byte(js+"\n"), 0o644); err != nil {
		p.w.errorf("%v", err)
		return
	}
	p.w.infof("saved the questions to %s; ask them from the command line with: dcide -s %s", path, shellQuote(path))
}

// questions are the questions to ask: the JSON's when it is in view, else
// the builder's.
func (p *questionsPanel) questions() ([]prompt.Named, prompt.Object, error) {
	if p.onJSONTab() {
		sc, err := session.ParseSchema([]byte(p.json.text()))
		if err != nil {
			return nil, nil, err
		}
		return sc.Named, sc.Object, nil
	}
	specs := make([]*session.QuestionSpec, len(p.cards))
	for i, c := range p.cards {
		specs[i] = c.spec()
		specs[i].From = fmt.Sprintf("question %d", i+1)
	}
	return session.BuildQuestions(specs, nil)
}

func (p *questionsPanel) edited() {
	if p.onEdit != nil {
		p.onEdit()
	}
}

func (p *questionsPanel) regrid() {
	for i, c := range p.cards {
		c.frame.Configure(tk.Txt(fmt.Sprintf(" Question %d ", i+1)))
		tk.Grid(c.frame, tk.Row(i), tk.Column(0), tk.Sticky("we"), tk.Padx("0.5m"), tk.Pady("1m"))
	}
	p.area.refresh()
}

func (p *questionsPanel) addCard(s *session.QuestionSpec) *card {
	c := &card{p: p}
	c.frame = p.area.inner.TLabelframe(tk.Padding("1m"))
	f := c.frame.Window
	edit := func() { c.validate(); p.edited() }
	entry := func(parent *tk.Window, value string, width int) *tk.TEntryWidget {
		e := parent.TEntry(tk.Textvariable(value), tk.Width(width))
		tk.Bind(e, "<KeyRelease>", tk.Command(edit))
		return e
	}

	top := f.TFrame()
	c.kind = combo(top.Window, labelOf(s), 9, kindLabels()...)
	tk.Bind(c.kind, "<<ComboboxSelected>>", tk.Command(func() { c.typeChanged() }))
	c.name = entry(top.Window, s.Name, 12)
	tip(c.name, "A name for the answer, as NAME=question gives one on the command line; empty: q1, q2, … by place")
	up := top.TButton(tk.Txt("▲"), tk.Width(2), tk.Command(func() { p.move(c, -1) }))
	down := top.TButton(tk.Txt("▼"), tk.Width(2), tk.Command(func() { p.move(c, 1) }))
	rm := top.TButton(tk.Txt("✕"), tk.Width(2), tk.Command(func() { p.remove(c) }))
	tip(rm, "Remove this question")
	tk.Grid(c.kind, tk.Row(0), tk.Column(0))
	tk.Grid(label(top.Window, "name", "Muted"), tk.Row(0), tk.Column(1), tk.Padx("1m"))
	tk.Grid(c.name, tk.Row(0), tk.Column(2), tk.Sticky("w"))
	tk.Grid(up, tk.Row(0), tk.Column(4))
	tk.Grid(down, tk.Row(0), tk.Column(5))
	tk.Grid(rm, tk.Row(0), tk.Column(6), tk.Padx("0.5m"))
	tk.GridColumnConfigure(top, 3, tk.Weight(1))

	c.text = entry(f, s.Text, 40)
	c.help = label(f, "", "Muted", tk.Wraplength("80m"))

	// One frame of fields a type; the type in use is shown.
	c.noulF = f.TFrame()
	c.ifYes = entry(c.noulF.Window, deref(s.IfYes), 30)
	c.ifNo = entry(c.noulF.Window, deref(s.IfNo), 30)
	tk.Grid(label(c.noulF.Window, "Yes means", "Muted"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(c.ifYes, tk.Row(0), tk.Column(1), tk.Sticky("we"), tk.Pady("0.3m"))
	tk.Grid(label(c.noulF.Window, "No means", "Muted"), tk.Row(1), tk.Column(0), tk.Sticky("w"))
	tk.Grid(c.ifNo, tk.Row(1), tk.Column(1), tk.Sticky("we"), tk.Pady("0.3m"))
	tk.GridColumnConfigure(c.noulF, 1, tk.Weight(1))

	c.choiceF = f.TFrame()
	tk.Grid(label(c.choiceF.Window, "Options, one a line: name, or name = what it means", "Muted"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	c.options = newTextBox(c.choiceF.Window, 4)
	c.options.set(optionLines(s.Options))
	tk.Bind(c.options.t, "<KeyRelease>", tk.Command(edit))
	c.multiple = c.choiceF.TCheckbutton(tk.Txt("Multiple: each option is yes or no on its own"), tk.Variable(s.Multiple), tk.Command(edit))
	tk.Grid(c.options.frame, tk.Row(1), tk.Column(0), tk.Sticky("we"))
	tk.Grid(c.multiple, tk.Row(2), tk.Column(0), tk.Sticky("w"))
	tk.GridColumnConfigure(c.choiceF, 0, tk.Weight(1))

	c.scoreF = f.TFrame()
	tk.Grid(label(c.scoreF.Window, "Levels, one a line, lowest first (2 to 10)", "Muted"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	c.levels = newTextBox(c.scoreF.Window, 4)
	c.levels.set(strings.Join(s.Levels, "\n"))
	tk.Bind(c.levels.t, "<KeyRelease>", tk.Command(edit))
	tk.Grid(c.levels.frame, tk.Row(1), tk.Column(0), tk.Sticky("we"))
	tk.GridColumnConfigure(c.scoreF, 0, tk.Weight(1))

	c.numberF = f.TFrame()
	c.unit = entry(c.numberF.Window, deref(s.Unit), 10)
	lo, hi := "", ""
	if len(s.Range) == 2 {
		lo, hi = fmt.Sprint(s.Range[0]), fmt.Sprint(s.Range[1])
	}
	stepText := ""
	if s.Step != nil {
		stepText = fmt.Sprint(s.Step)
	}
	c.low, c.high, c.step = entry(c.numberF.Window, lo, 8), entry(c.numberF.Window, hi, 8), entry(c.numberF.Window, stepText, 6)
	tk.Grid(label(c.numberF.Window, "Unit", "Muted"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(c.unit, tk.Row(0), tk.Column(1), tk.Sticky("w"), tk.Columnspan(3))
	l1, l2, l3 := label(c.numberF.Window, "From", "Muted"), label(c.numberF.Window, "to", "Muted"), label(c.numberF.Window, "step", "Muted")
	tk.Grid(l1, tk.Row(1), tk.Column(0), tk.Sticky("w"))
	tk.Grid(c.low, tk.Row(1), tk.Column(1), tk.Pady("0.3m"))
	tk.Grid(l2, tk.Row(1), tk.Column(2), tk.Padx("1m"))
	tk.Grid(c.high, tk.Row(1), tk.Column(3))
	tk.Grid(l3, tk.Row(1), tk.Column(4), tk.Padx("1m"))
	tk.Grid(c.step, tk.Row(1), tk.Column(5))
	c.estimateFields = []*tk.Window{l1.Window, l2.Window, l3.Window, c.low.Window, c.high.Window, c.step.Window}

	c.boxesF = f.TFrame()
	maxText := "4"
	if s.Max != nil {
		maxText = fmt.Sprint(s.Max)
	}
	c.max = c.boxesF.TSpinbox(tk.From(1), tk.To(16), tk.Width(4), tk.Textvariable(maxText), tk.Command(edit))
	tk.Bind(c.max, "<KeyRelease>", tk.Command(edit))
	tk.Grid(label(c.boxesF.Window, "At most", "Muted"), tk.Row(0), tk.Column(0))
	tk.Grid(c.max, tk.Row(0), tk.Column(1), tk.Padx("1m"))
	tk.Grid(label(c.boxesF.Window, "things (1 to 16)", "Muted"), tk.Row(0), tk.Column(2))

	c.errLbl = label(f, "", "Error", tk.Wraplength("80m"))
	tk.Grid(top, tk.Row(0), tk.Column(0), tk.Sticky("we"))
	tk.Grid(c.text, tk.Row(1), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	tk.Grid(c.help, tk.Row(2), tk.Column(0), tk.Sticky("we"))
	tk.Grid(c.errLbl, tk.Row(4), tk.Column(0), tk.Sticky("we"))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))

	p.cards = append(p.cards, c)
	c.typeChanged()
	p.regrid()
	return c
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func optionLines(o prompt.Object) string {
	var b strings.Builder
	for _, m := range o {
		b.WriteString(m.Key)
		if d, ok := m.Value.(string); ok {
			b.WriteString(" = " + d)
		}
		b.WriteByte('\n')
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func (c *card) typ() string { t, _ := kindOf(c.kind.Textvariable()); return t }

// typeChanged shows the fields of the card's type.
func (c *card) typeChanged() {
	typ, help := kindOf(c.kind.Textvariable())
	c.help.Configure(tk.Txt(help))
	for _, f := range []*tk.TFrameWidget{c.noulF, c.choiceF, c.scoreF, c.numberF, c.boxesF} {
		tk.GridRemove(f.Window)
	}
	var show *tk.TFrameWidget
	switch typ {
	case prompt.Noul:
		show = c.noulF
	case prompt.Choice:
		show = c.choiceF
	case prompt.Score:
		show = c.scoreF
	case prompt.Number, "estimate":
		show = c.numberF
		for _, w := range c.estimateFields {
			if typ == "estimate" {
				tk.Grid(w)
			} else {
				tk.GridRemove(w)
			}
		}
	case prompt.Boxes:
		show = c.boxesF
	}
	if show != nil {
		tk.Grid(show, tk.Row(3), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	}
	c.validate()
	c.p.area.refresh()
	c.p.edited()
}

// spec is the card as a question spec.
func (c *card) spec() *session.QuestionSpec {
	s := &session.QuestionSpec{Name: strings.TrimSpace(c.name.Textvariable()), Text: c.text.Textvariable()}
	opt := func(e *tk.TEntryWidget) *string {
		v := strings.TrimSpace(e.Textvariable())
		if v == "" {
			return nil
		}
		return &v
	}
	switch typ := c.typ(); typ {
	case prompt.Noul:
		s.Type, s.IfYes, s.IfNo = typ, opt(c.ifYes), opt(c.ifNo)
	case prompt.Choice:
		s.Type = typ
		s.Options = prompt.Object{}
		for _, line := range strings.Split(c.options.text(), "\n") {
			name, desc, hasDesc := strings.Cut(line, "=")
			if name = strings.TrimSpace(name); name == "" {
				continue
			}
			var d any
			if hasDesc {
				d = strings.TrimSpace(desc)
			}
			s.Options = append(s.Options, prompt.Member{Key: name, Value: d})
		}
		s.Multiple = checked(c.multiple.Variable())
	case prompt.Score:
		s.Type = typ
		s.Levels = []string{}
		for _, line := range strings.Split(c.levels.text(), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				s.Levels = append(s.Levels, line)
			}
		}
	case prompt.Number, "estimate":
		s.Type, s.Unit = prompt.Number, opt(c.unit)
		if typ == "estimate" {
			s.Range = []any{number(c.low.Textvariable()), number(c.high.Textvariable())}
			if v := strings.TrimSpace(c.step.Textvariable()); v != "" {
				s.Step = number(v)
			}
		}
	case prompt.Boxes:
		s.Type, s.Max = typ, number(c.max.Textvariable())
	default:
		s.Type = typ
	}
	return s
}

// number is a field's number, or its text when it is not one, so the
// check says what is wrong with it.
func number(s string) any {
	if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
		return n
	}
	if f, err := atof(s); err == nil {
		return f
	}
	return strings.TrimSpace(s)
}

// validate shows prompt's verdict on the card's question.
func (c *card) validate() bool {
	if strings.TrimSpace(c.text.Textvariable()) == "" {
		c.errLbl.Configure(tk.Txt("Type the question above."), tk.Style("Muted.TLabel"))
		return false
	}
	err := c.spec().Check()
	c.errLbl.Configure(tk.Style("Error.TLabel"))
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	c.errLbl.Configure(tk.Txt(msg))
	return err == nil
}

func (p *questionsPanel) move(c *card, by int) {
	for i, x := range p.cards {
		if x == c {
			j := i + by
			if j < 0 || j >= len(p.cards) {
				return
			}
			p.cards[i], p.cards[j] = p.cards[j], p.cards[i]
			p.regrid()
			p.edited()
			return
		}
	}
}

func (p *questionsPanel) remove(c *card) {
	for i, x := range p.cards {
		if x == c {
			p.cards = append(p.cards[:i], p.cards[i+1:]...)
			tk.Destroy(c.frame)
			p.regrid()
			p.edited()
			return
		}
	}
}

// shellQuote is s as one POSIX shell word.
func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./=:,@+") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
