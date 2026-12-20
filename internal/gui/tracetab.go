package gui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/harness/deciders"
	"github.com/xen0bit/dcide/internal/harness/domains"
	"github.com/xen0bit/dcide/internal/harness/runs"
)

// traceStep is one step of a trace, as the Trace tab shows it.
type traceStep struct {
	n         int
	state     json.RawMessage // the state the step's questions were asked in
	after     json.RawMessage // the state after its answers; nil at the end
	questions harness.Questions
	answers   harness.Answers
	repeated  bool
}

// stepNote is what a person wrote about a step, kept in notes.json beside
// the trace.
type stepNote struct {
	Note string `json:"note,omitempty"`
	Mark bool   `json:"mark,omitempty"`
}

// traceView steps through a case's trace: each step's state, the
// questions asked in it with the answers' probabilities, what the answers
// changed, and a drawing of the state for domains that have one.
type traceView struct {
	w     *window
	frame *tk.TFrameWidget

	run     *tk.TEntryWidget
	caseBox *tk.TComboboxWidget
	session *tk.TComboboxWidget
	search  *tk.TEntryWidget
	slider  *tk.TScaleWidget
	stepLbl *tk.TLabelWidget
	steps   *tree
	header  *tk.TLabelWidget
	note    *tk.TEntryWidget
	mark    *tk.TCheckbuttonWidget
	forkTo  *tk.TComboboxWidget

	draw    *tk.CanvasWidget
	answers *tk.CanvasWidget
	state   *textBox
	diff    *textBox

	// What is open.
	out, caseID string
	files       runs.Files
	start       harness.Start
	end         *harness.Entry
	all         []traceStep
	cur         int
	notes       map[string]stepNote
	sessions    []runs.Session
	// final is the state the run ended in.
	final json.RawMessage
}

func newTraceView(w *window, parent *tk.Window) *traceView {
	t := &traceView{w: w, frame: parent.TFrame(), notes: map[string]stepNote{}}
	f := t.frame.Window

	// Top: what is open.
	top := f.TFrame(tk.Padding("1m"))
	t.run = entry(top.Window, "", 40)
	t.caseBox = combo(top.Window, "", 18)
	t.session = combo(top.Window, "case", 18)
	tk.Bind(t.caseBox, "<<ComboboxSelected>>", tk.Command(func() { t.open(t.out, t.caseBox.Textvariable()) }))
	tk.Bind(t.session, "<<ComboboxSelected>>", tk.Command(func() { t.load() }))
	browse := top.TButton(tk.Txt("Open run…"), tk.Command(func() {
		chooseFolder("Run folder", func(p string) { t.open(p, "") })
	}))
	file := top.TButton(tk.Txt("Open trace…"), tk.Command(func() {
		openFiles("Trace", false, []filter{{"Traces", []string{".jsonl"}}, allFiles}, func(p []string) { t.openFile(p[0]) })
	}))
	tip(file, "a trace.jsonl of its own, from dcide or from switch")
	items := []tk.Widget{label(top.Window, "Run", ""), t.run, browse, file, label(top.Window, "Case", ""), t.caseBox, label(top.Window, "Session", ""), t.session}
	for i, it := range items {
		tk.Grid(it, tk.Row(0), tk.Column(i), tk.Padx("0.5m"), tk.Sticky("we"))
	}
	tk.GridColumnConfigure(top, 1, tk.Weight(1))
	tk.Grid(top, tk.Row(0), tk.Column(0), tk.Sticky("we"))

	pw := f.TPanedwindow(tk.Orient("horizontal"))
	left := pw.TFrame(tk.Padding("1m"))
	right := pw.TFrame(tk.Padding("1m"))
	pw.Add(left.Window, tk.Weight(2))
	pw.Add(right.Window, tk.Weight(5))
	tk.Grid(pw, tk.Row(1), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(f, 1, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))

	// Left: the steps, a slider and search.
	l := left.Window
	sr := l.TFrame()
	t.search = entry(sr.Window, "", 20)
	tip(t.search, "show only the steps whose questions, answers, state or note hold this text")
	tk.Bind(t.search, "<KeyRelease>", tk.Command(func() { t.fill() }))
	marked := sr.TButton(tk.Txt("★"), tk.Width(2), tk.Command(func() { t.search.Configure(tk.Textvariable("★")); t.fill() }))
	tip(marked, "show the bookmarked steps")
	tk.Pack(label(sr.Window, "Find", ""), tk.Side("left"))
	tk.Pack(t.search, tk.Side("left"), tk.Fill("x"), tk.Expand(true), tk.Padx("1m"))
	tk.Pack(marked, tk.Side("left"))
	tk.Grid(sr, tk.Row(0), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	t.slider = l.TScale(tk.Orient("horizontal"), tk.From(0), tk.To(1), tk.Command(func(e *tk.Event) {
		if n := int(atofOr(t.sliderValue(), 0) + 0.5); n != t.cur {
			t.show(n)
		}
	}))
	tk.Grid(t.slider, tk.Row(1), tk.Column(0), tk.Sticky("we"))
	t.stepLbl = label(l, "", "Muted")
	tk.Grid(t.stepLbl, tk.Row(2), tk.Column(0), tk.Sticky("w"))
	t.steps = newTree(l, "step", []string{"asks", "answers"}, []int{70, 140, 220})
	tk.Bind(t.steps.tv, "<<TreeviewSelect>>", tk.Command(func() {
		if id := t.steps.selected(); id != "" {
			if n := atoi(id); n != t.cur {
				t.show(n)
			}
		}
	}))
	tk.Grid(t.steps.frame, tk.Row(3), tk.Column(0), tk.Sticky("news"))
	nb := l.TFrame()
	t.note = entry(nb.Window, "", 20)
	tip(t.note, "a note on this step, kept in notes.json beside the trace (Enter keeps it)")
	tk.Bind(t.note, "<Return>", tk.Command(func() { t.saveNote() }))
	tk.Bind(t.note, "<FocusOut>", tk.Command(func() { t.saveNote() }))
	t.mark = nb.TCheckbutton(tk.Txt("★"), tk.Variable(false), tk.Command(func() { t.saveNote() }))
	tip(t.mark, "bookmark this step")
	tk.Pack(label(nb.Window, "Note", ""), tk.Side("left"))
	tk.Pack(t.note, tk.Side("left"), tk.Fill("x"), tk.Expand(true), tk.Padx("1m"))
	tk.Pack(t.mark, tk.Side("left"))
	tk.Grid(nb, tk.Row(4), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	fb := l.TFrame()
	t.forkTo = fb.TCombobox(tk.Values(tclList(modelSpecs)), tk.Textvariable("local"), tk.Width(14))
	fork := fb.TButton(tk.Txt("Fork here"), tk.Command(func() { t.fork(nil) }))
	tip(fork, "run the case again: the steps before this one as recorded, then the model goes on (dcide replay --fork)")
	edit := fb.TButton(tk.Txt("Edit answer…"), tk.Command(func() { t.editAnswer() }))
	tip(edit, "change this step's answers, then fork: the model goes on from what you answered")
	replay := fb.TButton(tk.Txt("Replay"), tk.Command(func() { t.replay() }))
	tip(replay, "run the case again with the recorded answers, to check the domain still does the same (dcide replay)")
	tk.Pack(t.forkTo, tk.Side("left"))
	for _, b := range []*tk.TButtonWidget{fork, edit, replay} {
		tk.Pack(b, tk.Side("left"), tk.Padx("0.5m 0"))
	}
	tk.Grid(fb, tk.Row(5), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	tk.GridRowConfigure(l, 3, tk.Weight(1))
	tk.GridColumnConfigure(l, 0, tk.Weight(1))

	// Right: the step.
	r := right.Window
	t.header = label(r, "Open a run, then a case: each step shows here.", "Muted", tk.Wraplength("200m"), tk.Justify("left"))
	tk.Grid(t.header, tk.Row(0), tk.Column(0), tk.Columnspan(2), tk.Sticky("we"))
	t.draw = r.Canvas(tk.Height(300), tk.Width(320), tk.Highlightthickness(0), tk.Background(pal.field))
	t.answers = r.Canvas(tk.Height(300), tk.Highlightthickness(0), tk.Background(pal.field))
	canvases = append(canvases, t.draw, t.answers)
	tk.Grid(t.draw, tk.Row(1), tk.Column(0), tk.Sticky("news"), tk.Padx("0 1m"), tk.Pady("0.5m"))
	tk.Grid(t.answers, tk.Row(1), tk.Column(1), tk.Sticky("news"), tk.Pady("0.5m"))
	tk.Bind(t.answers, "<Configure>", tk.Command(func() { t.drawAnswers() }))
	tk.Bind(t.draw, "<Configure>", tk.Command(func() { t.drawState() }))
	tabs := r.TNotebook()
	t.state = newTextBox(tabs.Window, 12, tk.Font("TkFixedFont"), tk.Wrap("none")).readOnly()
	t.diff = newTextBox(tabs.Window, 12, tk.Font("TkFixedFont"), tk.Wrap("none")).readOnly()
	tabs.Add(t.diff.frame, tk.Txt(" What the answers changed "))
	tabs.Add(t.state.frame, tk.Txt(" State "))
	tk.Grid(tabs, tk.Row(2), tk.Column(0), tk.Columnspan(2), tk.Sticky("news"))
	tk.GridRowConfigure(r, 1, tk.Weight(3))
	tk.GridRowConfigure(r, 2, tk.Weight(2))
	tk.GridColumnConfigure(r, 0, tk.Weight(2))
	tk.GridColumnConfigure(r, 1, tk.Weight(3))
	restyle = append(restyle, func() { t.styleDiff(); t.drawAnswers(); t.drawState() })
	t.styleDiff()
	return t
}

func (t *traceView) styleDiff() {
	t.diff.t.TagConfigure("add", tk.Foreground(pal.ok))
	t.diff.t.TagConfigure("del", tk.Foreground(pal.err))
	t.diff.t.TagConfigure("same", tk.Foreground(pal.muted))
}

func atofOr(s string, d float64) float64 {
	f, err := atof(s)
	if err != nil {
		return d
	}
	return f
}

func (t *traceView) sliderValue() string { return tcl("%s get", t.slider) }

// open shows a case of a run; id "" is the run's first case.
func (t *traceView) open(out, id string) {
	ids, err := runs.CaseIDs(out)
	if err != nil || len(ids) == 0 {
		t.w.errorf("trace: %s has no cases: %v", out, err)
		return
	}
	if id == "" {
		id = ids[0]
	}
	t.out, t.caseID = out, id
	t.run.Configure(tk.Textvariable(out))
	t.caseBox.Configure(tk.Values(tclList(ids)), tk.Textvariable(id))
	t.files = runs.CaseFiles(out, id)
	t.sessions = runs.Sessions(t.files.Folder)
	names := []string{"case"}
	for _, s := range t.sessions {
		names = append(names, strings.Join(s.Path, "/"))
	}
	t.session.Configure(tk.Values(tclList(names)), tk.Textvariable("case"))
	t.load()
}

// openFile shows a trace file of its own.
func (t *traceView) openFile(path string) {
	// A case's trace in a run folder opens as that run's case, so it can
	// be forked and replayed.
	caseDir := filepath.Dir(path)
	if out := filepath.Dir(filepath.Dir(caseDir)); filepath.Base(path) == "trace.jsonl" &&
		filepath.Base(filepath.Dir(caseDir)) == "cases" && fileExists(runs.RunFile(out)) {
		t.open(out, filepath.Base(caseDir))
		return
	}
	t.out, t.caseID = "", ""
	t.files = runs.Files{Folder: filepath.Dir(path), Trace: path}
	t.run.Configure(tk.Textvariable(path))
	t.caseBox.Configure(tk.Values(""), tk.Textvariable(""))
	t.sessions = nil
	t.session.Configure(tk.Values("case"), tk.Textvariable("case"))
	t.load()
}

// files is the open session's files.
func (t *traceView) sessionFiles() runs.Files {
	name := t.session.Textvariable()
	for _, s := range t.sessions {
		if strings.Join(s.Path, "/") == name {
			return s.Files
		}
	}
	return t.files
}

// load reads the open session's trace.
func (t *traceView) load() {
	files := t.sessionFiles()
	entries, err := runs.ReadTrace(files.Trace)
	if err != nil {
		t.w.errorf("trace: %v", err)
		t.header.Configure(tk.Txt(err.Error()))
		return
	}
	t.all, t.end, t.final = stepsOf(entries)
	t.start, _ = harness.StartOf(entries)
	t.notes = map[string]stepNote{}
	if b, err := os.ReadFile(filepath.Join(files.Folder, "notes.json")); err == nil {
		_ = json.Unmarshal(b, &t.notes)
	}
	t.slider.Configure(tk.To(max(len(t.all), 1)))
	t.fill()
	t.show(min(1, len(t.all)))
}

// stepsOf are a trace's steps, how it ended, and its last state.
func stepsOf(entries []harness.Entry) ([]traceStep, *harness.Entry, json.RawMessage) {
	states := map[int]json.RawMessage{}
	var steps []traceStep
	var end *harness.Entry
	last := -1
	for _, e := range entries {
		switch e.Type {
		case harness.EntryState:
			states[e.Step] = e.State
			last = max(last, e.Step)
		case harness.EntryQuestions:
			steps = append(steps, traceStep{n: e.Step, questions: e.Questions})
		case harness.EntryAnswers:
			for i := range steps {
				if steps[i].n == e.Step {
					steps[i].answers, steps[i].repeated = e.Answers, e.Repeated
				}
			}
		case harness.EntryEnded, harness.EntryThrown:
			e := e
			end = &e
		}
	}
	for i := range steps {
		steps[i].state = states[steps[i].n-1]
		steps[i].after = states[steps[i].n]
	}
	return steps, end, states[last]
}

// fill lists the steps the search finds.
func (t *traceView) fill() {
	t.steps.clear()
	q := strings.ToLower(strings.TrimSpace(t.search.Textvariable()))
	for _, s := range t.all {
		key := strconv.Itoa(s.n)
		nt := t.notes[key]
		if q != "" {
			hay := strings.ToLower(string(s.state) + summarizeQuestions(s.questions) + summarizeAnswers(s.questions, s.answers) + nt.Note)
			if q == "★" {
				if !nt.Mark {
					continue
				}
			} else if !strings.Contains(hay, q) {
				continue
			}
		}
		text := key
		var tags []string
		if nt.Mark {
			text += " ★"
			tags = append(tags, "mark")
		}
		if s.repeated {
			tags = append(tags, "dim")
		}
		t.steps.add("", key, text, []string{summarizeQuestions(s.questions), summarizeAnswers(s.questions, s.answers)}, tags...)
	}
}

func summarizeQuestions(qs harness.Questions) string {
	ids := qs.IDs()
	if len(ids) > 4 {
		return strings.Join(ids[:4], ", ") + fmt.Sprintf(" +%d", len(ids)-4)
	}
	return strings.Join(ids, ", ")
}

func summarizeAnswers(qs harness.Questions, as harness.Answers) string {
	var parts []string
	for _, id := range qs.IDs() {
		a, ok := as[id]
		if !ok {
			continue
		}
		parts = append(parts, answerSummary(a))
		if len(parts) == 4 {
			break
		}
	}
	return strings.Join(parts, ", ")
}

func answerSummary(a harness.Answer) string {
	switch a.Type {
	case harness.TypeBool:
		return fmt.Sprintf("%.2f", a.Probability)
	case harness.TypeChoice:
		return fmt.Sprintf("%s %.2f", a.Choice, a.Probabilities[a.Choice])
	case harness.TypeScore:
		return fmt.Sprintf("%g (%.2f)", a.Score, a.Confidence)
	}
	return a.Type
}

// show shows step n (0: the start).
func (t *traceView) show(n int) {
	if len(t.all) == 0 {
		t.cur = 0
		t.header.Configure(tk.Txt("The trace has no steps."))
		t.state.set(prettyJSON(t.final))
		t.diff.set("")
		t.drawAnswers()
		t.drawState()
		return
	}
	n = max(1, min(n, len(t.all)))
	t.cur = n
	tcl("%s set %d", t.slider, n)
	key := strconv.Itoa(n)
	if t.steps.selected() != key {
		t.steps.selectID(key)
	}
	s := t.all[n-1]
	h := fmt.Sprintf("%s %s, case %s, model %s — step %d of %d", t.start.Domain, t.start.Version, t.start.Case, t.start.Model, n, len(t.all))
	if s.repeated {
		h += " (repeated from a recorded trace)"
	}
	if t.end != nil && n == len(t.all) {
		h += fmt.Sprintf("; ended: %s after %d steps", t.end.Ended, t.end.Steps)
		if t.end.Error != "" {
			h += ": " + t.end.Error
		}
	}
	t.header.Configure(tk.Txt(h))
	t.stepLbl.Configure(tk.Txt(fmt.Sprintf("step %d of %d", n, len(t.all))))
	nt := t.notes[key]
	t.note.Configure(tk.Textvariable(nt.Note))
	t.mark.Configure(tk.Variable(nt.Mark))
	t.state.set(prettyJSON(s.state))
	t.showDiff(s)
	t.drawAnswers()
	t.drawState()
}

// showDiff shows the lines of the state the step's answers changed.
func (t *traceView) showDiff(s traceStep) {
	b := t.diff.t
	b.Configure(tk.State("normal"))
	b.Delete("1.0", "end")
	if s.after == nil {
		b.Insert("end", "The run ended at this step.\n", "same")
	} else {
		for _, l := range diffLines(strings.Split(prettyJSON(s.state), "\n"), strings.Split(prettyJSON(s.after), "\n")) {
			switch l[0] {
			case '+':
				b.Insert("end", l+"\n", "add")
			case '-':
				b.Insert("end", l+"\n", "del")
			default:
				b.Insert("end", l+"\n", "same")
			}
		}
	}
	b.Configure(tk.State("disabled"))
}

// diffLines is a line diff of a and b: lines kept ("  "), taken out ("- ")
// and put in ("+ "), with the kept lines far from a change left out.
func diffLines(a, b []string) []string {
	if len(a)*len(b) > 4_000_000 {
		return []string{"  (the states are too large to compare here)"}
	}
	// Longest common subsequence, from the end.
	lcs := make([][]int32, len(a)+1)
	for i := range lcs {
		lcs[i] = make([]int32, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var all []string
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			all = append(all, "  "+a[i])
			i++
			j++
		case i < len(a) && (j == len(b) || lcs[i+1][j] >= lcs[i][j+1]):
			all = append(all, "- "+a[i])
			i++
		default:
			all = append(all, "+ "+b[j])
			j++
		}
	}
	// Keep 2 lines of context around changes.
	keep := make([]bool, len(all))
	changed := false
	for k, l := range all {
		if l[0] != ' ' {
			changed = true
			for c := max(0, k-2); c <= min(len(all)-1, k+2); c++ {
				keep[c] = true
			}
		}
	}
	if !changed {
		return []string{"  (the answers changed nothing in the state)"}
	}
	var out []string
	gap := false
	for k, l := range all {
		if keep[k] {
			out = append(out, l)
			gap = false
		} else if !gap {
			out = append(out, "  …")
			gap = true
		}
	}
	return out
}

// drawAnswers draws each question of the step with its answer's
// probabilities as bars.
func (t *traceView) drawAnswers() {
	c := t.answers
	c.Delete("all")
	if t.cur < 1 || t.cur > len(t.all) {
		return
	}
	s := t.all[t.cur-1]
	width := max(atoi(tcl("winfo width %s", c)), 200)
	barX, barW := 160, max(width-160-70, 60)
	y := 8
	bar := func(text string, p float64, strong bool) {
		color := pal.accent
		if !strong {
			color = pal.border
		}
		c.CreateText(barX-6, y+7, tk.Anchor("e"), tk.Txt(clip(text, 26)), tk.Fill(pal.fg), tk.Font("TkSmallCaptionFont"))
		c.CreateRectangle(barX, y+1, barX+barW, y+13, tk.Fill(pal.bg), tk.Outline(pal.border))
		c.CreateRectangle(barX, y+1, barX+int(float64(barW)*max(0, min(p, 1))), y+13, tk.Fill(color), tk.Outline(""))
		c.CreateText(barX+barW+6, y+7, tk.Anchor("w"), tk.Txt(fmt.Sprintf("%.3f", p)), tk.Fill(pal.muted), tk.Font("TkSmallCaptionFont"))
		y += 17
	}
	for _, n := range s.questions {
		q := n.Question
		a, ok := s.answers[n.ID]
		c.CreateText(8, y, tk.Anchor("nw"), tk.Txt(n.ID+" ("+q.Type+")"), tk.Fill(pal.fg), tk.Font("DcideHeading"))
		y += 18
		if instr := strings.TrimSpace(q.Instructions); instr != "" {
			id := c.CreateText(14, y, tk.Anchor("nw"), tk.Txt(clip(instr, 400)), tk.Fill(pal.muted), tk.Width(width-24), tk.Font("TkSmallCaptionFont"))
			bb := c.Bbox(id)
			if len(bb) == 4 {
				y = atoi(bb[3]) + 4
			}
		}
		if !ok {
			c.CreateText(14, y, tk.Anchor("nw"), tk.Txt("no answer"), tk.Fill(pal.err))
			y += 18
			continue
		}
		switch q.Type {
		case harness.TypeBool:
			bar("yes: "+q.True, a.Probability, a.Probability >= 0.5)
		case harness.TypeChoice:
			type lp struct {
				label string
				p     float64
			}
			var all []lp
			for _, l := range q.Labels {
				all = append(all, lp{l.Label, a.Probabilities[l.Label]})
			}
			sort.SliceStable(all, func(i, j int) bool { return all[i].p > all[j].p })
			for i, x := range all {
				if i == 8 {
					c.CreateText(barX, y, tk.Anchor("nw"), tk.Txt(fmt.Sprintf("… %d more", len(all)-8)), tk.Fill(pal.muted), tk.Font("TkSmallCaptionFont"))
					y += 16
					break
				}
				text, _ := q.LabelText(x.label)
				bar(x.label+" "+text, x.p, x.label == a.Choice)
			}
		case harness.TypeScore:
			lvl := ""
			if i := int(a.Score); i >= 0 && i < len(q.Levels) {
				lvl = q.Levels[i]
			}
			bar(fmt.Sprintf("score %g %s", a.Score, lvl), a.Confidence, true)
		}
		y += 6
	}
	tcl("%s configure -scrollregion [list 0 0 %d %d]", c, width, y)
}

// saveNote keeps the step's note and bookmark.
func (t *traceView) saveNote() {
	if t.cur < 1 {
		return
	}
	key := strconv.Itoa(t.cur)
	nt := stepNote{Note: strings.TrimSpace(t.note.Textvariable()), Mark: checked(t.mark.Variable())}
	if t.notes[key] == nt {
		return
	}
	if nt == (stepNote{}) {
		delete(t.notes, key)
	} else {
		t.notes[key] = nt
	}
	b, _ := json.MarshalIndent(t.notes, "", " ")
	path := filepath.Join(t.sessionFiles().Folder, "notes.json")
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		t.w.errorf("notes: %v", err)
		return
	}
	sel := t.cur
	t.fill()
	t.steps.selectID(strconv.Itoa(sel))
}

// runnerOf is the runner the open run was made with, and its case folder.
func (t *traceView) runnerOf() (harness.Runner, string, error) {
	if t.out == "" {
		return nil, "", fmt.Errorf("open the trace from its run folder to run it again")
	}
	rec, err := runs.ReadRecord(t.out)
	if err != nil {
		return nil, "", err
	}
	res, err := runs.ReadResult(t.out, t.caseID)
	if err != nil {
		return nil, "", err
	}
	if res.Folder == "" {
		return nil, "", fmt.Errorf("the run does not say where case %s's folder is", t.caseID)
	}
	r, err := domains.Runner(rec.Domain, rec.Flags)
	return r, res.Folder, err
}

// fork runs the case again from the step shown: first answers that step
// with edited (if set), else lets the model answer it.
func (t *traceView) fork(edited harness.Answers) {
	runner, folder, err := t.runnerOf()
	if err != nil {
		t.w.errorf("fork: %v", err)
		return
	}
	if t.session.Textvariable() != "case" {
		t.w.errorf("fork: fork the case, not one of its child sessions")
		return
	}
	n := t.cur - 1
	spec := t.forkTo.Textvariable()
	out := filepath.Join(filepath.Dir(t.out), fmt.Sprintf("%s-fork-%s-%d-%s", filepath.Base(t.out), t.caseID, t.cur, time.Now().Format("150405")))
	trace := t.files.Trace
	t.w.statusRunf("Forking %s at step %d with %s…", t.caseID, t.cur, spec)
	go func() {
		ctx := context.Background()
		res, err := func() (runs.CaseResult, error) {
			d, closeFn, err := t.w.openDecider(ctx, spec)
			if err != nil {
				return runs.CaseResult{}, err
			}
			defer closeFn()
			if edited != nil {
				d = &firstAnswers{Decider: d, answers: edited}
			}
			return runs.ReplayCase(ctx, runner, folder, trace, runs.ReplayOptions{
				Fork: n, IsFork: true, Decider: d, Out: out, Source: runs.Source{Version: "dcide " + t.w.app.Version},
			})
		}()
		post(func() {
			if err != nil {
				t.w.errorf("fork: %v", err)
				return
			}
			t.w.infof("fork of %s at step %d: %s after %d steps, into %s", res.Case, t.cur, endingText(res), res.Steps, out)
			t.w.statusRunf("Fork done: %s", filepath.Base(out))
			t.open(out, res.Case)
			t.w.cases.refreshRuns()
		})
	}()
}

func endingText(res runs.CaseResult) string {
	if res.Ended == nil {
		return "threw"
	}
	return string(*res.Ended)
}

// replay runs the case again with its recorded answers.
func (t *traceView) replay() {
	runner, folder, err := t.runnerOf()
	if err != nil {
		t.w.errorf("replay: %v", err)
		return
	}
	trace := t.files.Trace
	go func() {
		res, err := runs.ReplayCase(context.Background(), runner, folder, trace, runs.ReplayOptions{})
		post(func() {
			if err != nil {
				t.w.errorf("replay of %s: %v", t.caseID, err)
				tk.MessageBox(tk.Title("Replay"), tk.Msg("The replay differs from the trace"), tk.Detail(err.Error()), tk.Icon("warning"))
				return
			}
			t.w.infof("replay of %s matches: %s after %d steps, %s", res.Case, endingText(res), res.Steps, resultLine(res))
			tk.MessageBox(tk.Title("Replay"), tk.Msg("The replay matches the trace"), tk.Detail(fmt.Sprintf("%s after %d steps", endingText(res), res.Steps)))
		})
	}()
}

// editAnswer asks for new answers to the step shown, then forks from them.
func (t *traceView) editAnswer() {
	if t.cur < 1 || t.cur > len(t.all) {
		return
	}
	s := t.all[t.cur-1]
	humanDialog(harness.Request{State: s.state, Questions: s.questions}, func(as harness.Answers, err error) {
		if err == nil {
			t.fork(as)
		}
	})
}

// firstAnswers answers the first request asking its questions with fixed
// answers, then lets the model answer.
type firstAnswers struct {
	harness.Decider
	mu      sync.Mutex
	answers harness.Answers
}

func (f *firstAnswers) Decide(ctx context.Context, req harness.Request) (harness.Result, error) {
	f.mu.Lock()
	as := f.answers
	match := as != nil && len(req.Questions) == len(as)
	for _, n := range req.Questions {
		if _, ok := as[n.ID]; !ok {
			match = false
		}
	}
	if match {
		f.answers = nil
	}
	f.mu.Unlock()
	if match {
		res := deciders.Answered(as)
		res.Model = f.Model()
		return res, nil
	}
	return f.Decider.Decide(ctx, req)
}
