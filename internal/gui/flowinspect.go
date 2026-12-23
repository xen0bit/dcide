package gui

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/flow"
)

// The inspector: the selected node's fields, or the flow's own when no
// node is selected. Ask nodes are edited with the Ask tab's question
// builder; branches are conditions picked from the questions, never typed
// as JSON.

const flowGuide = `How a flow runs

A run starts at the start node and follows the wires. An Ask node asks the model its questions about the run's inputs (the Inputs tab below), all at once, as the Ask tab does. Its branches test the answers, in order: the first whose conditions all hold is the way it goes on, else "otherwise".

Rule nodes branch on answers already given, and on variables, without asking anything. Set nodes give variables values, or add to them: counters, scores, flags. A Sub-flow node runs another flow file on the same inputs and branches on how it ended. An End node ends the run with its ending: approve, escalate, refund.

Run with ▶ (Ctrl+Enter): the path lights up as it goes, and the Result tab shows every step's answers. Save as test keeps the inputs with the ending they reached, so the Tests tab can check that later changes to the flow, or another model, still end the same way.`

func (v *flowsView) showInspector() {
	for _, c := range tk.WinfoChildren(v.insp.Window) {
		tk.Destroy(c)
	}
	v.inspOf, v.inspDirty = v.sel, false
	n := v.f.Node(v.sel)
	if n == nil {
		v.flowPanel()
		return
	}
	p := v.insp.Window
	head := p.TFrame()
	kind := head.TLabel(tk.Txt(" "+kindLabel(n.Kind)+" "), tk.Background(kindColor(n.Kind)), tk.Foreground("white"))
	tk.Grid(kind, tk.Row(0), tk.Column(0), tk.Sticky("w"))
	idE := entry(head.Window, n.ID, 12)
	tip(idE, "the node's id: branches and conditions name it (Enter renames)")
	titleE := entry(head.Window, n.Title, 18)
	tip(titleE, "a label for the graph; the model never sees it")
	tk.Grid(label(head.Window, "id", "Muted"), tk.Row(0), tk.Column(1), tk.Sticky("e"), tk.Padx("1m 0.5m"))
	tk.Grid(idE, tk.Row(0), tk.Column(2), tk.Sticky("w"))
	tk.Grid(label(head.Window, "title", "Muted"), tk.Row(0), tk.Column(3), tk.Sticky("e"), tk.Padx("1m 0.5m"))
	tk.Grid(titleE, tk.Row(0), tk.Column(4), tk.Sticky("we"))
	help := label(head.Window, flow.KindHelp[n.Kind], "Muted", tk.Wraplength("90m"), tk.Justify("left"))
	tk.Grid(help, tk.Row(1), tk.Column(0), tk.Columnspan(6), tk.Sticky("w"), tk.Pady("0.5m 0"))
	tk.GridColumnConfigure(head, 4, tk.Weight(1))
	rename := func() {
		to := strings.TrimSpace(idE.Textvariable())
		if to == n.ID {
			return
		}
		v.change()
		if err := v.f.Rename(n.ID, to); err != nil {
			v.undo = v.undo[:len(v.undo)-1]
			v.w.warnf("rename: %v", err)
			idE.Configure(tk.Textvariable(n.ID))
			return
		}
		v.sel = to
		v.showInspector()
		v.draw()
	}
	tk.Bind(idE, "<Return>", tk.Command(rename))
	tk.Bind(idE, "<FocusOut>", tk.Command(rename))
	tk.Bind(titleE, "<KeyRelease>", tk.Command(func() { n.Title = titleE.Textvariable(); v.edited() }))
	del := head.TButton(tk.Txt("Delete"), tk.Style("Small.TButton"), tk.Command(func() { v.deleteSelected() }))
	tip(del, "remove this node and every wire to it (Delete)")
	if n.Kind != flow.KindStart {
		tk.Grid(del, tk.Row(0), tk.Column(5), tk.Padx("1m 0"))
	}
	tk.Grid(head, tk.Row(0), tk.Column(0), tk.Sticky("we"))

	issues := label(p, "", "Error", tk.Wraplength("85m"), tk.Justify("left"))
	tk.Grid(issues, tk.Row(1), tk.Column(0), tk.Sticky("we"))
	v.nodeIssues = func() {
		var msgs []string
		for _, is := range v.f.Check() {
			if is.Node == n.ID {
				msgs = append(msgs, is.Message)
			}
		}
		issues.Configure(tk.Txt(strings.Join(msgs, "\n")))
	}
	v.nodeIssues()

	body := p.TFrame()
	tk.Grid(body, tk.Row(2), tk.Column(0), tk.Sticky("news"), tk.Pady("1m 0"))
	tk.GridRowConfigure(p, 2, tk.Weight(1))
	tk.GridColumnConfigure(p, 0, tk.Weight(1))
	switch n.Kind {
	case flow.KindAsk:
		v.askBody(body.Window, n)
	default:
		area := newScrollArea(body.Window)
		tk.Grid(area.outer, tk.Row(0), tk.Column(0), tk.Sticky("news"))
		tk.GridRowConfigure(body, 0, tk.Weight(1))
		tk.GridColumnConfigure(body, 0, tk.Weight(1))
		tk.GridColumnConfigure(area.inner, 0, tk.Weight(1))
		f := area.inner.Window
		row := 0
		next := func(w tk.Widget) {
			tk.Grid(w, tk.Row(row), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
			row++
		}
		switch n.Kind {
		case flow.KindStart:
			next(label(f, "Runs begin here. Connect its port to the first node, usually an Ask.", "Muted", tk.Wraplength("80m")))
			next(v.targetRow(f, n, flow.PortNext, "Next →"))
		case flow.KindRule:
			next(label(f, "Branches on answers already given, and on variables. The first branch whose conditions all hold is taken.", "Muted", tk.Wraplength("80m")))
			next(v.letFields(f, n))
			next(v.branches(f, n, area))
		case flow.KindSet:
			next(v.setFields(f, n))
			next(v.targetRow(f, n, flow.PortNext, "Next →"))
		case flow.KindJQ:
			next(v.jqFields(f, n))
			next(v.letFields(f, n))
			next(v.targetRow(f, n, flow.PortNext, "Next →"))
		case flow.KindFlow:
			next(v.subflowFields(f, n))
			next(v.letFields(f, n))
			next(v.branches(f, n, area))
		case flow.KindEach:
			next(v.subflowFields(f, n))
			next(v.eachFields(f, n))
			next(v.letFields(f, n))
			next(v.branches(f, n, area))
		case flow.KindEnd:
			next(v.endFields(f, n))
		}
		area.refresh()
	}
}

// flowPanel shows the flow's own fields, its checks, and how flows work.
func (v *flowsView) flowPanel() {
	v.nodeIssues = func() {}
	p := v.insp.Window
	area := newScrollArea(p)
	tk.Grid(area.outer, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(p, 0, tk.Weight(1))
	tk.GridColumnConfigure(p, 0, tk.Weight(1))
	f := area.inner.Window
	tk.GridColumnConfigure(f, 1, tk.Weight(1))
	tk.Grid(label(f, "The flow", "Heading"), tk.Row(0), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
	name := entry(f, v.f.Name, 24)
	summary := newTextBox(f, 3, tk.Width(34))
	summary.set(v.f.Summary)
	steps := entry(f, "", 6)
	if v.f.MaxSteps > 0 {
		steps.Configure(tk.Textvariable(strconv.Itoa(v.f.MaxSteps)))
	}
	tip(steps, fmt.Sprintf("a run that takes more steps stops with an error, in case it loops (0: %d)", flow.DefaultMaxSteps))
	params := entry(f, strings.Join(v.f.Params, ", "), 24)
	tip(params, "variables a run is given: what an Each or a Sub-flow of another flow passes this one, comma-separated")
	result := entry(f, v.f.Result, 24)
	tip(result, "an expression: what a run of this flow gives the Each that runs it")
	wanted := entry(f, strings.Join(v.f.Files, ", "), 24)
	tip(wanted, "of a folder the flow is run over, the files it reads (every text file when empty): patterns such as *.c, src/**/*.py, and !test for those it does not, comma-separated")
	rows := []struct {
		text string
		w    tk.Widget
	}{{"name", name}, {"what it is for", summary.frame}, {"most steps", steps}, {"params", params}, {"result", result}, {"files", wanted}}
	for i, r := range rows {
		tk.Grid(label(f, r.text, "Muted"), tk.Row(i+1), tk.Column(0), tk.Sticky("nw"), tk.Padx("0 1m"), tk.Pady("0.3m"))
		tk.Grid(r.w, tk.Row(i+1), tk.Column(1), tk.Sticky("we"), tk.Pady("0.3m"))
	}
	tk.Bind(name, "<KeyRelease>", tk.Command(func() { v.f.Name = strings.TrimSpace(name.Textvariable()); v.edited() }))
	tk.Bind(summary.t, "<KeyRelease>", tk.Command(func() { v.f.Summary = summary.text(); v.edited() }))
	tk.Bind(steps, "<KeyRelease>", tk.Command(func() { v.f.MaxSteps = atoi(steps.Textvariable()); v.edited() }))

	tk.Bind(params, "<KeyRelease>", tk.Command(func() {
		v.f.Params = nil
		for _, s := range strings.Split(params.Textvariable(), ",") {
			if s = strings.TrimSpace(s); s != "" {
				v.f.Params = append(v.f.Params, s)
			}
		}
		v.edited()
	}))
	tk.Bind(wanted, "<KeyRelease>", tk.Command(func() {
		v.f.Files = nil
		for _, s := range strings.Split(wanted.Textvariable(), ",") {
			if s = strings.TrimSpace(s); s != "" {
				v.f.Files = append(v.f.Files, s)
			}
		}
		v.edited()
	}))
	tk.Bind(result, "<KeyRelease>", tk.Command(func() { v.f.Result = strings.TrimSpace(result.Textvariable()); v.edited() }))

	row := len(rows) + 1
	tk.Grid(v.outputFields(f), tk.Row(row), tk.Column(0), tk.Columnspan(2), tk.Sticky("we"), tk.Pady("2m 0"))
	row++
	tk.Grid(label(f, "Checks", "Heading"), tk.Row(row), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"), tk.Pady("2m 0"))
	row++
	issues := v.f.Check()
	if len(issues) == 0 {
		tk.Grid(label(f, "✓ Nothing stops this flow running.", "OK"), tk.Row(row), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
		row++
	}
	for _, is := range issues {
		text := is.Message
		if !is.Warning {
			text = "✗ " + text
		}
		if is.Node != "" {
			text = is.Node + ": " + text
		}
		b := f.TButton(tk.Txt(clip(text, 70)), tk.Style("Toolbutton"), tk.Command(func() {
			if is.Node != "" && v.f.Node(is.Node) != nil {
				v.selectNode(is.Node)
			}
		}))
		tip(b, text)
		tk.Grid(b, tk.Row(row), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
		row++
	}
	guide := label(f, flowGuide, "Muted", tk.Wraplength("85m"), tk.Justify("left"))
	tk.Grid(guide, tk.Row(row), tk.Column(0), tk.Columnspan(2), tk.Sticky("we"), tk.Pady("3m 0"))
	area.refresh()
}

// askBody is an ask node's questions, in the Ask tab's builder, over its
// branches.
func (v *flowsView) askBody(f *tk.Window, n *flow.Node) {
	pw := f.TPanedwindow(tk.Orient("vertical"), tk.Height(300))
	top := pw.TFrame()
	qp := newQuestionsPanel(v.w, top.Window)
	tk.Grid(qp.frame, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(top, 0, tk.Weight(1))
	tk.GridColumnConfigure(top, 0, tk.Weight(1))
	loading := true
	if len(n.Questions) > 0 {
		if v, err := prompt.DecodeOrdered(n.Questions); err == nil {
			if o, ok := v.(prompt.Object); ok {
				qp.loadSchema(o)
			}
		}
	}
	if len(qp.cards) == 0 && qp.json.text() == "" {
		qp.addCard(nil)
	}
	shape := questionShape(*n)
	area := newScrollArea(pw.Window)
	tk.GridColumnConfigure(area.inner, 0, tk.Weight(1))
	rebuild := func() {
		for _, c := range tk.WinfoChildren(area.inner.Window) {
			tk.Destroy(c)
		}
		g := area.inner.Window
		reads := g.TFrame()
		tk.Grid(label(reads.Window, "Reads", "Muted"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
		readsE := entry(reads.Window, strings.Join(n.Inputs, ", "), 24)
		tip(readsE, "the names of the inputs this node asks about, comma-separated (a file's name, item for the file of a run over each, or text); empty: every input. The model reads one text at a time, so a flow over two texts asks about each in its own node.")
		tk.Grid(readsE, tk.Row(0), tk.Column(1), tk.Sticky("we"), tk.Padx("1m"))
		tk.Grid(label(reads.Window, "(empty: all inputs)", "Muted"), tk.Row(0), tk.Column(2), tk.Sticky("w"))
		tk.GridColumnConfigure(reads, 1, tk.Weight(1))
		tk.Bind(readsE, "<KeyRelease>", tk.Command(func() {
			n.Inputs = nil
			for _, s := range strings.Split(readsE.Textvariable(), ",") {
				if s = strings.TrimSpace(s); s != "" {
					n.Inputs = append(n.Inputs, s)
				}
			}
			v.edited()
		}))
		tk.Grid(reads, tk.Row(0), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
		tk.Grid(v.letFields(g, n), tk.Row(1), tk.Column(0), tk.Sticky("we"))
		tk.Grid(v.branches(g, n, area), tk.Row(2), tk.Column(0), tk.Sticky("we"))
		area.refresh()
	}
	qp.onEdit = func() {
		if loading {
			return
		}
		js := qp.builderJSON()
		if qp.onJSONTab() {
			js = qp.json.text()
		}
		if !json.Valid([]byte(js)) {
			return
		}
		n.Questions = json.RawMessage(js)
		v.edited()
		v.nodeIssues()
		// Branches pick from the questions: when their names or types
		// change, so do the branches' choices.
		if s := questionShape(*n); s != shape {
			shape = s
			tk.TclAfter(300*time.Millisecond, func() {
				if v.sel == n.ID && v.f.Node(n.ID) == n {
					rebuild()
				}
			})
		}
	}
	loading = false
	rebuild()
	pw.Add(top.Window, tk.Weight(3))
	pw.Add(area.outer.Window, tk.Weight(2))
	tk.Grid(pw, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(f, 0, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
}

// questionShape is a node's question names, types and values, to see when
// they change.
func questionShape(n flow.Node) string {
	b, _ := json.Marshal(n.QuestionTypes())
	return string(b)
}

// targetRow is a combobox picking where a port goes.
func (v *flowsView) targetRow(f *tk.Window, n *flow.Node, port int, text string) *tk.TFrameWidget {
	row := f.TFrame()
	tk.Grid(label(row.Window, text, ""), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	cur := n.Next
	if port != flow.PortNext && port < len(n.Branches) {
		cur = n.Branches[port].To
	}
	ids := []string{""}
	for _, o := range v.f.Nodes {
		if o.ID != n.ID && o.Kind != flow.KindStart {
			ids = append(ids, o.ID)
		}
	}
	cb := row.TCombobox(tk.Values(tclList(ids)), tk.Textvariable(cur), tk.State("readonly"), tk.Width(18))
	tip(cb, "the node this goes to; or drag the port on the graph onto it")
	tk.Bind(cb, "<<ComboboxSelected>>", tk.Command(func() {
		v.change()
		n.SetTarget(port, cb.Textvariable())
		v.nodeIssues()
		v.draw()
	}))
	tk.Grid(cb, tk.Row(0), tk.Column(1), tk.Sticky("w"), tk.Padx("1m"))
	return row
}

// refChoice is something a condition can test.
type refChoice struct {
	ref, label string
	typ        string // a question type, "estimate", "var" or "ending"
	values     []string
}

// refsFor are what n's conditions can test: its own questions, earlier
// nodes' questions, variables, a sub-flow's ending.
func (v *flowsView) refsFor(n *flow.Node) []refChoice {
	var out []refChoice
	if n.Kind == flow.KindAsk {
		for _, q := range n.QuestionTypes() {
			out = append(out, refChoice{ref: q.Name, label: q.Name + " (" + typeWord(q.Type) + ")", typ: q.Type, values: q.Values})
		}
	}
	if n.Kind == flow.KindFlow {
		var endings []string
		if sub := v.subflow(n); sub != nil {
			endings = sub.Endings()
		}
		out = append(out, refChoice{ref: "ending", label: "its ending", typ: "ending", values: endings})
	}
	eachRefs := func(at, of string) {
		for _, k := range []struct{ name, what string }{{"count", "how many it ran over"}, {"failed", "how many failed"}, {"collected", "how many results"}} {
			out = append(out, refChoice{ref: at + k.name, label: of + k.what, typ: "count"})
		}
	}
	if n.Kind == flow.KindEach {
		eachRefs("", "")
	}
	for _, o := range v.f.Nodes {
		if o.ID != n.ID && o.Kind == flow.KindEach {
			eachRefs(o.ID+".", o.ID+": ")
		}
		if o.ID == n.ID || o.Kind != flow.KindAsk {
			continue
		}
		for _, q := range o.QuestionTypes() {
			out = append(out, refChoice{ref: o.ID + "." + q.Name, label: o.ID + "." + q.Name + " (" + typeWord(q.Type) + ")", typ: q.Type, values: q.Values})
		}
	}
	for _, k := range v.f.VarNames() {
		out = append(out, refChoice{ref: "vars." + k, label: "variable " + k, typ: "var"})
	}
	if len(out) == 0 {
		return nil
	}
	for _, o := range v.f.Nodes {
		if o.ID != n.ID && o.Kind != flow.KindStart && o.Kind != flow.KindEnd {
			out = append(out, refChoice{ref: o.ID, label: "node " + o.ID, typ: "ran"})
		}
	}
	return append(out, refChoice{label: "an expression…", typ: "expr"})
}

func typeWord(t string) string {
	switch t {
	case prompt.Noul:
		return "yes/no"
	}
	return t
}

func (v *flowsView) subflow(n *flow.Node) *flow.Flow {
	if n.Flow == "" {
		return nil
	}
	p := n.Flow
	if !filepath.IsAbs(p) && v.path != "" {
		p = filepath.Join(filepath.Dir(v.path), p)
	}
	f, err := v.loader()(p)
	if err != nil {
		return nil
	}
	return f
}

// condTest is a way to test a value: "is yes", "above", "at least".
type condTest struct {
	label string
	// value: "" none, "pick" one of the values, "number", "text".
	value string
	build func(val string, values []string) (flow.Cond, bool)
	match func(c flow.Cond, values []string) (string, bool)
}

func f64p(f float64) *float64 { return &f }
func boolp(b bool) *bool      { return &b }

func plainCond(c flow.Cond) bool {
	return c.Above == nil && c.Below == nil && c.Found == nil
}

func isTest(label string, not bool, value string) condTest {
	return condTest{label: label, value: value,
		build: func(val string, _ []string) (flow.Cond, bool) {
			return flow.Cond{Is: strings.TrimSpace(val), Not: not}, strings.TrimSpace(val) != ""
		},
		match: func(c flow.Cond, _ []string) (string, bool) {
			return c.Is, c.Is != "" && c.Not == not && plainCond(c)
		}}
}

func fixedIs(label, is string) condTest {
	return condTest{label: label,
		build: func(string, []string) (flow.Cond, bool) { return flow.Cond{Is: is}, true },
		match: func(c flow.Cond, _ []string) (string, bool) {
			return "", strings.EqualFold(c.Is, is) && !c.Not && plainCond(c)
		}}
}

func numTest(label string, above bool) condTest {
	return condTest{label: label, value: "number",
		build: func(val string, _ []string) (flow.Cond, bool) {
			f, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
			if err != nil {
				return flow.Cond{}, false
			}
			if above {
				return flow.Cond{Above: &f}, true
			}
			return flow.Cond{Below: &f}, true
		},
		match: func(c flow.Cond, _ []string) (string, bool) {
			if c.Is != "" || c.Not || c.Found != nil {
				return "", false
			}
			if above && c.Above != nil && c.Below == nil {
				return strconv.FormatFloat(*c.Above, 'g', -1, 64), true
			}
			if !above && c.Below != nil && c.Above == nil {
				return strconv.FormatFloat(*c.Below, 'g', -1, 64), true
			}
			return "", false
		}}
}

func foundTest(label string, found bool) condTest {
	return condTest{label: label,
		build: func(string, []string) (flow.Cond, bool) { return flow.Cond{Found: boolp(found)}, true },
		match: func(c flow.Cond, _ []string) (string, bool) {
			return "", c.Found != nil && *c.Found == found && c.Is == "" && c.Above == nil && c.Below == nil && !c.Not
		}}
}

func answeredTest(label string, answered bool) condTest {
	return condTest{label: label,
		build: func(string, []string) (flow.Cond, bool) { return flow.Cond{Answered: boolp(answered)}, true },
		match: func(c flow.Cond, _ []string) (string, bool) {
			return "", c.Answered != nil && *c.Answered == answered && !c.Not
		}}
}

// matchCond is the test, by its place, and the value that c reads as; -1
// when it was written in a way the form has no words for.
func matchCond(c flow.Cond, typ string, values []string) (int, string) {
	if c.Expr != "" || c.Answered != nil && typ != "ran" {
		return -1, ""
	}
	for i, t := range testsFor(typ) {
		if val, ok := t.match(c, values); ok {
			return i, val
		}
	}
	return -1, ""
}

// levelTest is a score at least (or at most) a level.
func levelTest(label string, atLeast bool) condTest {
	return condTest{label: label, value: "pick",
		build: func(val string, levels []string) (flow.Cond, bool) {
			for i, l := range levels {
				if l == val {
					if atLeast {
						return flow.Cond{Above: f64p(float64(i) - 0.5)}, true
					}
					return flow.Cond{Below: f64p(float64(i) + 0.5)}, true
				}
			}
			return flow.Cond{}, false
		},
		match: func(c flow.Cond, levels []string) (string, bool) {
			if c.Is != "" || c.Not || c.Found != nil {
				return "", false
			}
			if atLeast && c.Above != nil && c.Below == nil {
				i := int(*c.Above + 0.5 + 1e-9)
				if *c.Above < 0 {
					i = 0
				}
				if i >= 0 && i < len(levels) && float64(i)-0.5 == *c.Above {
					return levels[i], true
				}
			}
			if !atLeast && c.Below != nil && c.Above == nil {
				i := int(*c.Below - 0.5 + 1e-9)
				if i >= 0 && i < len(levels) && float64(i)+0.5 == *c.Below {
					return levels[i], true
				}
			}
			return "", false
		}}
}

func truthyTest(label string) condTest {
	return condTest{label: label,
		build: func(string, []string) (flow.Cond, bool) { return flow.Cond{}, true },
		match: func(c flow.Cond, _ []string) (string, bool) { return "", c == (flow.Cond{Ref: c.Ref}) }}
}

// testsFor are the tests a value of a type takes.
func testsFor(typ string) []condTest {
	switch typ {
	case prompt.Noul:
		return []condTest{fixedIs("is yes", "yes"), fixedIs("is no", "no"), numTest("has yes above", true), numTest("has yes below", false)}
	case prompt.Choice:
		return []condTest{isTest("is", false, "pick"), isTest("is not", true, "pick")}
	case prompt.Score:
		return []condTest{isTest("is", false, "pick"), levelTest("is at least", true), levelTest("is at most", false)}
	case "ran":
		return []condTest{answeredTest("was reached", true), answeredTest("was not reached", false)}
	case prompt.Number, "estimate", "count":
		ts := []condTest{numTest("is above", true), numTest("is below", false)}
		if typ == prompt.Number {
			ts = append(ts, foundTest("is found", true), foundTest("is not found", false))
		}
		return ts
	case prompt.Text, prompt.Date:
		return []condTest{isTest("is", false, "text"), foundTest("is found", true), foundTest("is not found", false)}
	case prompt.Box:
		return []condTest{foundTest("is found", true), foundTest("is not found", false)}
	case prompt.Boxes:
		return []condTest{numTest("count above", true), numTest("count below", false), foundTest("are found", true), foundTest("none found", false)}
	case "ending":
		return []condTest{isTest("is", false, "pick"), isTest("is not", true, "pick")}
	case "var":
		return []condTest{isTest("is", false, "text"), isTest("is not", true, "text"), numTest("is above", true), numTest("is below", false), truthyTest("is set"), foundTest("is not set", false)}
	}
	return nil
}

// branches edits a node's branches: conditions, each from a question and
// a test, and where each branch goes; then where it goes otherwise.
func (v *flowsView) branches(f *tk.Window, n *flow.Node, area *scrollArea) *tk.TFrameWidget {
	box := f.TFrame()
	b := box.Window
	tk.GridColumnConfigure(box, 0, tk.Weight(1))
	refs := v.refsFor(n)
	again := func() {
		v.showInspector()
		v.draw()
	}
	row := 0
	if len(refs) == 0 && n.Kind == flow.KindRule {
		tk.Grid(label(b, "Add an Ask node, or a Set node's variable, for rules to test.", "Muted", tk.Wraplength("80m")), tk.Row(row), tk.Column(0), tk.Sticky("w"))
		row++
	}
	for bi := range n.Branches {
		br := &n.Branches[bi]
		lf := b.TLabelframe(tk.Txt(fmt.Sprintf(" Branch %d ", bi+1)), tk.Padding("1m"))
		tk.Grid(lf, tk.Row(row), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
		row++
		g := lf.Window
		tk.GridColumnConfigure(lf, 2, tk.Weight(1))
		for ci := range br.When {
			word := "if"
			if ci > 0 {
				word = "and"
			}
			tk.Grid(label(g, word, "Muted"), tk.Row(ci), tk.Column(0), tk.Sticky("w"))
			v.condRow(g, ci, n, br, ci, refs, again)
		}
		r := len(br.When)
		addAnd := g.TButton(tk.Txt("+ and"), tk.Style("Toolbutton"), tk.Command(func() {
			v.change()
			br.When = append(br.When, defaultCond(refs))
			again()
		}))
		tip(addAnd, "another condition that must hold too")
		tk.Grid(addAnd, tk.Row(r), tk.Column(1), tk.Sticky("w"))
		tr := v.targetRow(g, n, bi, "then go to")
		tk.Grid(tr, tk.Row(r+1), tk.Column(0), tk.Columnspan(3), tk.Sticky("w"), tk.Pady("0.5m 0"))
		mv := g.TFrame()
		for _, t := range []struct {
			text, help string
			do         func()
		}{
			{"▲", "try this branch earlier", func() {
				if bi > 0 {
					v.change()
					n.Branches[bi-1], n.Branches[bi] = n.Branches[bi], n.Branches[bi-1]
					again()
				}
			}},
			{"▼", "try this branch later", func() {
				if bi+1 < len(n.Branches) {
					v.change()
					n.Branches[bi+1], n.Branches[bi] = n.Branches[bi], n.Branches[bi+1]
					again()
				}
			}},
			{"✕", "remove this branch", func() {
				v.change()
				n.Branches = append(n.Branches[:bi], n.Branches[bi+1:]...)
				again()
			}},
		} {
			bt := mv.TButton(tk.Txt(t.text), tk.Width(2), tk.Style("Toolbutton"), tk.Command(t.do))
			tip(bt, t.help)
			tk.Pack(bt, tk.Side("left"))
		}
		tk.Grid(mv, tk.Row(r+1), tk.Column(3), tk.Sticky("e"))
	}
	add := b.TButton(tk.Txt("+ Add branch"), tk.Command(func() {
		v.change()
		n.Branches = append(n.Branches, flow.Branch{When: []flow.Cond{defaultCond(refs)}})
		again()
	}))
	tip(add, "a way out taken when its conditions hold: an answer is yes, a choice is billing, a number is above 100")
	if len(refs) == 0 {
		add.Configure(tk.State("disabled"))
	}
	tk.Grid(add, tk.Row(row), tk.Column(0), tk.Sticky("w"), tk.Pady("0.5m"))
	row++
	text := "Next →"
	if len(n.Branches) > 0 {
		text = "Otherwise →"
	}
	tk.Grid(v.targetRow(b, n, flow.PortNext, text), tk.Row(row), tk.Column(0), tk.Sticky("w"), tk.Pady("0.5m"))
	return box
}

// defaultCond is a new branch's condition: the first thing to test, at its
// first test.
func defaultCond(refs []refChoice) flow.Cond {
	if len(refs) == 0 {
		return flow.Cond{}
	}
	r := refs[0]
	if r.typ == "expr" {
		return flow.Cond{Expr: "true"}
	}
	ts := testsFor(r.typ)
	if len(ts) == 0 {
		return flow.Cond{Ref: r.ref}
	}
	val := ""
	if len(r.values) > 0 {
		val = r.values[0]
	}
	if ts[0].value == "number" {
		val = "0"
	}
	c, _ := ts[0].build(val, r.values)
	c.Ref = r.ref
	return c
}

// condRow is one condition: what it tests, how, and against what.
func (v *flowsView) condRow(g *tk.Window, row int, n *flow.Node, br *flow.Branch, ci int, refs []refChoice, again func()) {
	c := &br.When[ci]
	var ref *refChoice
	labels := make([]string, len(refs))
	for i := range refs {
		labels[i] = refs[i].label
		if refs[i].ref == c.Ref {
			ref = &refs[i]
		}
	}
	refLabel := c.Ref
	if ref != nil {
		refLabel = ref.label
	}
	if c.Expr != "" {
		refLabel = "an expression…"
	}
	refCB := g.TCombobox(tk.Values(tclList(labels)), tk.Textvariable(refLabel), tk.State("readonly"), tk.Width(15))
	tk.Grid(refCB, tk.Row(row), tk.Column(1), tk.Sticky("w"), tk.Padx("0.5m"))
	tk.Bind(refCB, "<<ComboboxSelected>>", tk.Command(func() {
		for i := range refs {
			if refs[i].label == refCB.Textvariable() {
				v.change()
				nc := defaultCond(refs[i : i+1])
				br.When[ci] = nc
				again()
				return
			}
		}
	}))
	rm := g.TButton(tk.Txt("✕"), tk.Width(2), tk.Style("Toolbutton"), tk.Command(func() {
		v.change()
		br.When = append(br.When[:ci], br.When[ci+1:]...)
		if len(br.When) == 0 {
			for i := range n.Branches {
				if &n.Branches[i] == br {
					n.Branches = append(n.Branches[:i], n.Branches[i+1:]...)
					break
				}
			}
		}
		again()
	}))
	tip(rm, "remove this condition")
	tk.Grid(rm, tk.Row(row), tk.Column(3), tk.Sticky("e"))
	if c.Expr != "" {
		e := entry(g, c.Expr, 24)
		tip(e, "the branch needs this expression to be true")
		tk.Grid(e, tk.Row(row), tk.Column(2), tk.Sticky("we"))
		tk.Bind(e, "<KeyRelease>", tk.Command(func() {
			if s := strings.TrimSpace(e.Textvariable()); s != "" {
				br.When[ci].Expr = s
				v.edited()
				v.nodeIssues()
			}
		}))
		return
	}
	if at, _, _ := strings.Cut(c.Ref, "."); ref == nil && (flow.RunsFlow(n.Kind) || v.f.Node(at) != nil && flow.RunsFlow(v.f.Node(at).Kind)) {
		// What a sub-flow gives - its variables, its result - is not listed.
		tk.Grid(label(g, c.String(), "Muted"), tk.Row(row), tk.Column(2), tk.Sticky("w"))
		return
	}
	if ref == nil {
		tk.Grid(label(g, c.String()+" — not in this flow", "Error"), tk.Row(row), tk.Column(2), tk.Sticky("w"))
		return
	}
	tests := testsFor(ref.typ)
	cur, curVal := matchCond(*c, ref.typ, ref.values)
	cell := g.TFrame()
	tk.Grid(cell, tk.Row(row), tk.Column(2), tk.Sticky("we"))
	if cur < 0 {
		// Written by hand in a way the form has no words for: kept as is.
		tk.Grid(label(cell.Window, strings.TrimPrefix(c.String(), c.Ref+" "), "Muted"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
		return
	}
	names := make([]string, len(tests))
	for i, t := range tests {
		names[i] = t.label
	}
	testCB := cell.TCombobox(tk.Values(tclList(names)), tk.Textvariable(tests[cur].label), tk.State("readonly"), tk.Width(10))
	tk.Grid(testCB, tk.Row(0), tk.Column(0), tk.Sticky("w"))
	var valW interface{ Textvariable() string }
	t := tests[cur]
	switch t.value {
	case "pick":
		cb := cell.TCombobox(tk.Values(tclList(ref.values)), tk.Textvariable(curVal), tk.Width(12))
		if len(ref.values) > 0 {
			cb.Configure(tk.State("readonly"))
		}
		tk.Grid(cb, tk.Row(0), tk.Column(1), tk.Sticky("w"), tk.Padx("0.5m"))
		valW = cb
		tk.Bind(cb, "<<ComboboxSelected>>", tk.Command(func() { v.setCond(br, ci, c.Ref, t, cb.Textvariable(), ref.values) }))
		tk.Bind(cb, "<KeyRelease>", tk.Command(func() { v.setCond(br, ci, c.Ref, t, cb.Textvariable(), ref.values) }))
	case "number", "text":
		e := entry(cell.Window, curVal, 10)
		tk.Grid(e, tk.Row(0), tk.Column(1), tk.Sticky("w"), tk.Padx("0.5m"))
		valW = e
		tk.Bind(e, "<KeyRelease>", tk.Command(func() { v.setCond(br, ci, c.Ref, t, e.Textvariable(), ref.values) }))
	}
	tk.Bind(testCB, "<<ComboboxSelected>>", tk.Command(func() {
		for _, nt := range tests {
			if nt.label != testCB.Textvariable() {
				continue
			}
			val := ""
			if valW != nil {
				val = valW.Textvariable()
			}
			if nt.value == "pick" && !containsStr(ref.values, val) && len(ref.values) > 0 {
				val = ref.values[0]
			}
			if nt.value == "number" {
				if _, err := strconv.ParseFloat(val, 64); err != nil {
					val = "0"
				}
			}
			nc, ok := nt.build(val, ref.values)
			if !ok {
				nc, _ = nt.build("0", ref.values)
			}
			v.change()
			nc.Ref = c.Ref
			br.When[ci] = nc
			again()
			return
		}
	}))
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// setCond rebuilds a condition from its test and value as they are typed.
func (v *flowsView) setCond(br *flow.Branch, ci int, ref string, t condTest, val string, values []string) {
	nc, ok := t.build(val, values)
	if !ok {
		return // not a number yet
	}
	nc.Ref = ref
	br.When[ci] = nc
	v.edited()
	v.nodeIssues()
}

// setFields edits a set node: one variable a line, NAME = VALUE to set it
// (a number, true or false, or text), NAME += NUMBER to add to it.
func (v *flowsView) setFields(f *tk.Window, n *flow.Node) *tk.TFrameWidget {
	box := f.TFrame()
	b := box.Window
	tk.Grid(label(b, "One variable a line: name = value sets it (a number, true, false or text); name += 1 adds to it; name := expression works it out from the answers and variables so far. Branches test variables as vars.name.", "Muted", tk.Wraplength("80m"), tk.Justify("left")), tk.Row(0), tk.Column(0), tk.Sticky("we"))
	tb := newTextBox(b, 5, tk.Font("TkFixedFont"))
	tb.set(setLines(*n))
	tk.Grid(tb.frame, tk.Row(1), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	errL := label(b, "", "Error", tk.Wraplength("80m"))
	tk.Grid(errL, tk.Row(2), tk.Column(0), tk.Sticky("we"))
	tk.GridColumnConfigure(box, 0, tk.Weight(1))
	tk.Bind(tb.t, "<KeyRelease>", tk.Command(func() {
		set, add, let, err := parseSetLines(tb.text())
		if err != nil {
			errL.Configure(tk.Txt(err.Error()))
			return
		}
		errL.Configure(tk.Txt(""))
		n.Set, n.Add, n.Let = set, add, let
		v.edited()
		v.nodeIssues()
	}))
	return box
}

func setLines(n flow.Node) string {
	var lines []string
	for _, k := range sortedKeysAny(n.Set) {
		b, _ := json.Marshal(n.Set[k])
		s := string(b)
		if str, ok := n.Set[k].(string); ok && !strings.ContainsAny(str, "\"\n") {
			s = str
		}
		lines = append(lines, k+" = "+s)
	}
	for _, k := range sortedKeysF(n.Add) {
		lines = append(lines, k+" += "+strconv.FormatFloat(n.Add[k], 'g', -1, 64))
	}
	for _, k := range sortedKeysS(n.Let) {
		lines = append(lines, k+" := "+n.Let[k])
	}
	return strings.Join(lines, "\n")
}

func sortedKeysAny(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return sortedStrings(out)
}

func sortedKeysF(m map[string]float64) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return sortedStrings(out)
}

func sortedKeysS(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return sortedStrings(out)
}

var (
	letLine  = regexp.MustCompile(`^(\w*)\s*:=\s*(.*)$`)
	addLine  = regexp.MustCompile(`^\w*\s*\+=`)
	exprLine = regexp.MustCompile(`^(\w+)\s*:?=\s*([^=\s].*)$`)
)

// parseSetLines reads a set node's lines.
func parseSetLines(text string) (map[string]any, map[string]float64, map[string]string, error) {
	set, add, let := map[string]any{}, map[string]float64{}, map[string]string{}
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if m := letLine.FindStringSubmatch(line); m != nil {
			if m[1] == "" || m[2] == "" {
				return nil, nil, nil, fmt.Errorf("line %d: write name := expression", i+1)
			}
			let[m[1]] = m[2]
			continue
		}
		if name, val, ok := strings.Cut(line, "+="); ok && addLine.MatchString(line) {
			f, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("line %d: += adds a number, not %q", i+1, strings.TrimSpace(val))
			}
			add[strings.TrimSpace(name)] = f
			continue
		}
		name, val, ok := strings.Cut(line, "=")
		if !ok {
			return nil, nil, nil, fmt.Errorf("line %d: write name = value, or name += number", i+1)
		}
		val = strings.TrimSpace(val)
		var x any
		if json.Unmarshal([]byte(val), &x) != nil {
			x = val
		}
		set[strings.TrimSpace(name)] = x
	}
	if len(set) == 0 {
		set = nil
	}
	if len(add) == 0 {
		add = nil
	}
	if len(let) == 0 {
		let = nil
	}
	return set, add, let, nil
}

// parseExprLines reads named expressions, a line each: name = expression.
func parseExprLines(text string) (map[string]string, error) {
	var out map[string]string
	for i, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		m := exprLine.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("line %d: write name = expression", i+1)
		}
		if out == nil {
			out = map[string]string{}
		}
		out[m[1]] = m[2]
	}
	return out, nil
}

// exprFields edits named expressions, a line each.
func (v *flowsView) exprFields(f *tk.Window, title, help string, of *map[string]string) *tk.TFrameWidget {
	box := f.TFrame()
	b := box.Window
	tk.GridColumnConfigure(box, 0, tk.Weight(1))
	tk.Grid(label(b, title, "Muted"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tb := newTextBox(b, max(2, len(*of)), tk.Font("TkFixedFont"))
	var lines []string
	for _, k := range sortedKeysS(*of) {
		lines = append(lines, k+" = "+(*of)[k])
	}
	tb.set(strings.Join(lines, "\n"))
	tip(tb.t, help)
	tk.Grid(tb.frame, tk.Row(1), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	errL := label(b, "", "Error", tk.Wraplength("80m"))
	tk.Bind(tb.t, "<KeyRelease>", tk.Command(func() {
		m, err := parseExprLines(tb.text())
		if err != nil {
			errL.Configure(tk.Txt(err.Error()))
			tk.Grid(errL, tk.Row(2), tk.Column(0), tk.Sticky("we"))
			return
		}
		tk.GridRemove(errL.Window)
		*of = m
		v.edited()
		v.nodeIssues()
	}))
	return box
}

// letFields edits the variables a node works out.
func (v *flowsView) letFields(f *tk.Window, n *flow.Node) *tk.TFrameWidget {
	return v.exprFields(f, "Work out (name = expression, one a line)", "variables worked out from the answers so far, before the branches are tried: severity = yes(answers.read.bad) ? \"high\" : \"low\". dcide flow guide expressions says what one can be", &n.Let)
}

// jqFields edits a jq node: its program, and the variable it gives.
func (v *flowsView) jqFields(f *tk.Window, n *flow.Node) *tk.TFrameWidget {
	box := f.TFrame()
	b := box.Window
	tk.GridColumnConfigure(box, 1, tk.Weight(1))
	tk.Grid(label(b, "A jq program that reads the run: .vars, .answers.NODE.QUESTION, .inputs and .path. It gives one value (put several in [ ]), and reaches no file, network or environment.", "Muted", tk.Wraplength("80m"), tk.Justify("left")), tk.Row(0), tk.Column(0), tk.Columnspan(2), tk.Sticky("we"))
	prog := newTextBox(b, 8, tk.Width(34))
	prog.set(string(n.JQ))
	tk.Grid(prog.frame, tk.Row(1), tk.Column(0), tk.Columnspan(2), tk.Sticky("we"), tk.Pady("0.5m"))
	tk.Bind(prog.t, "<KeyRelease>", tk.Command(func() {
		n.JQ = flow.Lines(strings.TrimRight(prog.text(), "\n"))
		v.edited()
		v.nodeIssues()
	}))
	tk.Grid(label(b, "kept as", "Muted"), tk.Row(2), tk.Column(0), tk.Sticky("w"), tk.Padx("0 1m"))
	into := entry(b, n.Into, 20)
	tip(into, "the variable the program's value goes to: vars.NAME")
	tk.Grid(into, tk.Row(2), tk.Column(1), tk.Sticky("we"))
	tk.Bind(into, "<KeyRelease>", tk.Command(func() {
		n.Into = strings.TrimSpace(into.Textvariable())
		v.edited()
		v.nodeIssues()
	}))
	return box
}

// eachFields edits what an each node runs over, and what it does with the
// results.
func (v *flowsView) eachFields(f *tk.Window, n *flow.Node) *tk.TFrameWidget {
	box := f.TFrame()
	b := box.Window
	tk.GridColumnConfigure(box, 1, tk.Weight(1))
	for i, r := range []struct {
		text, help string
		of         *string
	}{
		{"for each of", "a list, as an expression: inputs is the run's files; windows(inputs, 200, 20) cuts long ones into pieces of 200 lines that share 20; vars.findings is one made earlier", &n.Over},
		{"called", "the param the flow gets the item as (item when empty): vars.item", &n.As},
		{"collect in", "the variable the runs' results are listed in", &n.Collect},
	} {
		tk.Grid(label(b, r.text, "Muted"), tk.Row(i), tk.Column(0), tk.Sticky("w"), tk.Padx("0 1m"))
		e := entry(b, *r.of, 26)
		tip(e, r.help)
		tk.Grid(e, tk.Row(i), tk.Column(1), tk.Sticky("we"), tk.Pady("0.3m"))
		tk.Bind(e, "<KeyRelease>", tk.Command(func() {
			*r.of = strings.TrimSpace(e.Textvariable())
			v.edited()
			v.nodeIssues()
		}))
	}
	cur := n.OnError
	if cur == "" {
		cur = flow.OnErrorFail
	}
	tk.Grid(label(b, "on error", "Muted"), tk.Row(3), tk.Column(0), tk.Sticky("w"))
	cb := b.TCombobox(tk.Values(tclList([]string{flow.OnErrorFail, flow.OnErrorSkip, flow.OnErrorCollect})), tk.Textvariable(cur), tk.State("readonly"), tk.Width(10))
	tip(cb, "a run that fails: fail stops the whole run, skip goes on, collect goes on and lists the error among the results")
	tk.Grid(cb, tk.Row(3), tk.Column(1), tk.Sticky("w"), tk.Pady("0.3m"))
	tk.Bind(cb, "<<ComboboxSelected>>", tk.Command(func() {
		v.change()
		if n.OnError = cb.Textvariable(); n.OnError == flow.OnErrorFail {
			n.OnError = ""
		}
		v.edited()
	}))
	return box
}

// outputFields edits the files the flow makes as it ends.
func (v *flowsView) outputFields(f *tk.Window) *tk.TFrameWidget {
	box := f.TFrame()
	b := box.Window
	tk.GridColumnConfigure(box, 0, tk.Weight(1))
	tk.Grid(label(b, "Outputs", "Heading"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(label(b, "Files a run makes as it ends, such as a report: text with {{expression}}, {{for x in list}} … {{end}} and {{if test}} … {{end}}; or an expression, written as JSON.", "Muted", tk.Wraplength("85m"), tk.Justify("left")), tk.Row(1), tk.Column(0), tk.Sticky("we"))
	again := func() { v.showInspector() }
	var names []string
	for name := range v.f.Outputs {
		names = append(names, name)
	}
	row := 2
	for _, name := range sortedStrings(names) {
		o := v.f.Outputs[name]
		lf := b.TLabelframe(tk.Txt(" "+name+" "), tk.Padding("1m"))
		tk.Grid(lf, tk.Row(row), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
		row++
		tk.GridColumnConfigure(lf, 0, tk.Weight(1))
		g := lf.Window
		nameE := entry(g, name, 18)
		tk.Grid(nameE, tk.Row(0), tk.Column(0), tk.Sticky("we"))
		tk.Bind(nameE, "<Return>", tk.Command(func() {
			to := strings.TrimSpace(nameE.Textvariable())
			if _, taken := v.f.Outputs[to]; to == "" || taken {
				return
			}
			v.change()
			v.f.Outputs[to] = v.f.Outputs[name]
			delete(v.f.Outputs, name)
			again()
		}))
		tip(nameE, "the file's name (Enter renames)")
		kinds := []string{"text", "JSON of"}
		kind := kinds[0]
		if o.Value != "" {
			kind = kinds[1]
		}
		cb := g.TCombobox(tk.Values(tclList(kinds)), tk.Textvariable(kind), tk.State("readonly"), tk.Width(8))
		tk.Grid(cb, tk.Row(0), tk.Column(1), tk.Padx("0.5m"))
		tk.Bind(cb, "<<ComboboxSelected>>", tk.Command(func() {
			v.change()
			if cb.Textvariable() == kinds[1] {
				v.f.Outputs[name] = flow.Output{Value: "vars"}
			} else {
				v.f.Outputs[name] = flow.Output{Template: "# {{ending}}\n"}
			}
			again()
		}))
		rm := g.TButton(tk.Txt("✕"), tk.Width(2), tk.Style("Toolbutton"), tk.Command(func() {
			v.change()
			delete(v.f.Outputs, name)
			if len(v.f.Outputs) == 0 {
				v.f.Outputs = nil
			}
			again()
		}))
		tip(rm, "remove this output")
		tk.Grid(rm, tk.Row(0), tk.Column(2))
		lines := 6
		if o.Value != "" {
			lines = 2
		}
		tb := newTextBox(g, lines, tk.Font("TkFixedFont"))
		tb.set(string(o.Template) + o.Value)
		tk.Grid(tb.frame, tk.Row(1), tk.Column(0), tk.Columnspan(3), tk.Sticky("we"), tk.Pady("0.5m"))
		tk.Bind(tb.t, "<KeyRelease>", tk.Command(func() {
			if o.Value != "" {
				v.f.Outputs[name] = flow.Output{Value: tb.text()}
			} else {
				v.f.Outputs[name] = flow.Output{Template: flow.Lines(tb.text())}
			}
			v.edited()
		}))
	}
	add := b.TButton(tk.Txt("+ Output"), tk.Command(func() {
		v.change()
		if v.f.Outputs == nil {
			v.f.Outputs = map[string]flow.Output{}
		}
		name := "report.md"
		for i := 2; ; i++ {
			if _, taken := v.f.Outputs[name]; !taken {
				break
			}
			name = fmt.Sprintf("report-%d.md", i)
		}
		v.f.Outputs[name] = flow.Output{Template: "# {{ending}}\n"}
		again()
	}))
	tk.Grid(add, tk.Row(row), tk.Column(0), tk.Sticky("w"), tk.Pady("0.5m"))
	return box
}

// subflowFields picks a sub-flow node's flow file.
func (v *flowsView) subflowFields(f *tk.Window, n *flow.Node) *tk.TFrameWidget {
	box := f.TFrame()
	b := box.Window
	what := "Runs another flow file on the same inputs; its ending (and variables) are this node's answers, for the branches below."
	if n.Kind == flow.KindEach {
		what = "Runs another flow file once for each item of a list; each run reads the item's file alone, with any text."
	}
	tk.Grid(label(b, what, "Muted", tk.Wraplength("80m"), tk.Justify("left")), tk.Row(0), tk.Column(0), tk.Columnspan(3), tk.Sticky("we"))
	e := entry(b, n.Flow, 26)
	tip(e, "the flow file, relative to this one")
	tk.Grid(e, tk.Row(1), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	tk.Bind(e, "<KeyRelease>", tk.Command(func() { n.Flow = strings.TrimSpace(e.Textvariable()); v.edited() }))
	pick := b.TButton(tk.Txt("…"), tk.Width(2), tk.Command(func() {
		openFiles("Sub-flow", false, flowFilters, func(p []string) {
			v.change()
			n.Flow = p[0]
			if v.path != "" {
				if rel, err := filepath.Rel(filepath.Dir(v.path), p[0]); err == nil && !strings.HasPrefix(rel, "..") {
					n.Flow = filepath.ToSlash(rel)
				}
			}
			v.showInspector()
			v.draw()
		})
	}))
	tk.Grid(pick, tk.Row(1), tk.Column(1), tk.Padx("0.5m"))
	open := b.TButton(tk.Txt("Open"), tk.Command(func() {
		if sub := v.subflow(n); sub != nil {
			p := n.Flow
			if !filepath.IsAbs(p) && v.path != "" {
				p = filepath.Join(filepath.Dir(v.path), p)
			}
			if lent := v.lent; lent[filepath.Base(p)] != nil {
				v.openFlow(sub)
				v.lent = lent
				return
			}
			v.open(p)
		}
	}))
	tip(open, "open the sub-flow here")
	tk.Grid(open, tk.Row(1), tk.Column(2))
	tk.Grid(v.exprFields(b, "Gives it (param = expression, one a line)", "the flow's params: what it lists in its own, worked out here", &n.With), tk.Row(2), tk.Column(0), tk.Columnspan(3), tk.Sticky("we"))
	tk.GridColumnConfigure(box, 0, tk.Weight(1))
	return box
}

// endFields edits an end node's ending.
func (v *flowsView) endFields(f *tk.Window, n *flow.Node) *tk.TFrameWidget {
	box := f.TFrame()
	b := box.Window
	tk.Grid(label(b, "Ending", ""), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	e := entry(b, n.EndingName(), 20)
	tip(e, "how a run that ends here ended: tests expect it, and sub-flow nodes branch on it")
	tk.Grid(e, tk.Row(0), tk.Column(1), tk.Sticky("w"), tk.Padx("1m"))
	tk.Bind(e, "<KeyRelease>", tk.Command(func() {
		n.Ending = strings.TrimSpace(e.Textvariable())
		if n.Ending == n.ID {
			n.Ending = ""
		}
		v.edited()
	}))
	tk.Grid(label(b, "A run that reaches this node ends here, with this ending.", "Muted", tk.Wraplength("80m")), tk.Row(1), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"), tk.Pady("1m"))
	return box
}
