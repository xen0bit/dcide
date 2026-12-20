package gui

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/harness/domains"
	"github.com/xen0bit/dcide/internal/harness/domains/flow"
	"github.com/xen0bit/dcide/internal/harness/domains/judge"
	"github.com/xen0bit/dcide/internal/harness/runs"
)

// File kinds the editor knows, by what it checks.
const (
	kindCase   = "case"
	kindSet    = "set"
	kindFlow   = "flow"
	kindRubric = "rubric"
	kindJudge  = "judge"
	kindJSON   = "json"
)

// fileKindOf guesses what a JSON file is from its name, its folder and what it
// holds.
func fileKindOf(path string, b []byte) string {
	base := strings.ToLower(filepath.Base(path))
	dir := strings.ToLower(filepath.Base(filepath.Dir(path)))
	switch {
	case base == "case.json":
		return kindCase
	case base == "rubric.json":
		return kindRubric
	}
	var m map[string]json.RawMessage
	_ = json.Unmarshal(b, &m)
	switch {
	case m["nodes"] != nil && m["start"] != nil:
		return kindFlow
	case m["ids"] != nil && m["cases"] != nil:
		return kindSet
	case m["items"] != nil:
		return kindRubric
	case dir == "judges" || m["scope"] != nil || m["texts"] != nil:
		return kindJudge
	case dir == "flows":
		return kindFlow
	case dir == "sets":
		return kindSet
	}
	return kindJSON
}

// issue is one thing a check found, with the path of the field it is at
// when known.
type issue struct {
	text    string
	warning bool
}

// checkKind checks a file's text as the command line would read it.
func checkKind(kind, path string, b []byte) []issue {
	if !json.Valid(b) {
		_, err := parseJSON(b)
		return []issue{{text: "not JSON: " + errText(err)}}
	}
	one := func(err error) []issue {
		if err == nil {
			return nil
		}
		return []issue{{text: err.Error()}}
	}
	switch kind {
	case kindCase:
		var head struct {
			Domain string `json:"domain"`
		}
		_ = json.Unmarshal(b, &head)
		name := head.Domain
		if name == "" {
			name = domains.DomainOfCase(filepath.Dir(path))
		}
		if name == "" {
			return []issue{{text: "the case does not say its domain (\"domain\"), so it is checked by none", warning: true}}
		}
		s, err := domains.Get(name)
		if err != nil {
			return one(err)
		}
		if s.CheckCase == nil {
			return nil
		}
		return one(s.CheckCase(b))
	case kindSet:
		var sf runs.SetFile
		if err := domains.StrictJSON(b, &sf); err != nil {
			return one(err)
		}
		if err := sf.Check(); err != nil {
			return one(err)
		}
		var out []issue
		root := filepath.Join(filepath.Dir(path), sf.Cases)
		for _, id := range sf.IDs {
			if !fileExists(filepath.Join(root, id, "case.json")) {
				out = append(out, issue{text: fmt.Sprintf("case %s is missing: no %s", id, filepath.Join(root, id, "case.json"))})
			}
		}
		for id := range sf.Expected {
			found := false
			for _, x := range sf.IDs {
				found = found || x == id
			}
			if !found {
				out = append(out, issue{text: "expected outcome of " + id + ", which the set does not schedule", warning: true})
			}
		}
		if sf.Labels != "" && !fileExists(filepath.Join(filepath.Dir(path), sf.Labels)) {
			out = append(out, issue{text: "no labels file " + sf.Labels})
		}
		return out
	case kindFlow:
		f, err := flow.Parse(b)
		if err != nil {
			return one(err)
		}
		var out []issue
		for _, is := range f.Check() {
			out = append(out, issue{text: is.String(), warning: is.Warning})
		}
		return out
	case kindRubric:
		var r judge.RubricFile
		return one(domains.StrictJSON(b, &r))
	case kindJudge:
		_, err := judge.ParseJudge(b)
		return one(err)
	}
	return nil
}

// editor edits one JSON file two ways, kept in step: a form (the file as a
// tree, each value edited in place) and the JSON itself. It checks the
// file as it changes, keeps an undo history, and autosaves edits not yet
// saved to the cache folder, offering them back after a crash.
type editor struct {
	w     *window
	frame *tk.TFrameWidget

	title  *tk.TLabelWidget
	kindL  *tk.TLabelWidget
	tabs   *tk.TNotebookWidget
	form   *tree
	text   *textBox
	issues *textBox
	extra  *tk.TFrameWidget

	keyE   *tk.TEntryWidget
	typeC  *tk.TComboboxWidget
	valueB *textBox
	editL  *tk.TLabelWidget

	path, kind string
	saved      string
	root       *jnode
	history    []string
	future     []string
	pending    bool
	// changed is told after each change (validated).
	changed func()
	// actions are the kind's own buttons.
	actions map[string][]editorAction
}

type editorAction struct {
	name, help string
	do         func(e *editor)
}

func newEditor(w *window, parent *tk.Window) *editor {
	e := &editor{w: w, frame: parent.TFrame(), actions: map[string][]editorAction{}}
	f := e.frame.Window
	head := f.TFrame()
	e.title = label(head.Window, "No file open", "Heading")
	e.kindL = label(head.Window, "", "Muted")
	tk.Pack(e.title, tk.Side("left"))
	tk.Pack(e.kindL, tk.Side("left"), tk.Padx("2m"))
	tk.Grid(head, tk.Row(0), tk.Column(0), tk.Sticky("we"))

	bar := f.TFrame()
	btn := func(text, help string, do func()) {
		b := bar.TButton(tk.Txt(text), tk.Command(do))
		tip(b, help)
		tk.Pack(b, tk.Side("left"), tk.Padx("0 0.5m"))
	}
	btn("Save", "save the file (Ctrl+S while editing)", func() { e.save() })
	btn("Save as…", "save it under another name", func() { e.saveAs() })
	btn("Revert", "go back to the file as saved", func() { e.revert() })
	btn("Undo", "undo the last change (form or JSON)", func() { e.undo() })
	btn("Redo", "redo what was undone", func() { e.redo() })
	btn("Format", "indent the JSON as the editors save it", func() { e.format() })
	btn("Compare…", "compare this file with another, line by line", func() { e.compare() })
	tk.Grid(bar, tk.Row(1), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	e.extra = f.TFrame()
	tk.Grid(e.extra, tk.Row(2), tk.Column(0), tk.Sticky("we"))

	e.tabs = f.TNotebook()
	formF := e.tabs.TFrame()
	e.form = newTree(formF.Window, "field", []string{"type", "value"}, []int{220, 70, 420})
	tk.Bind(e.form.tv, "<<TreeviewSelect>>", tk.Command(func() { e.pick() }))
	tk.Grid(e.form.frame, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	ed := formF.TFrame(tk.Padding("0 1m"))
	e.keyE = entry(ed.Window, "", 18)
	e.typeC = combo(ed.Window, "string", 8, "string", "number", "bool", "null", "json")
	e.valueB = newTextBox(ed.Window, 3, tk.Font("TkFixedFont"))
	tk.Grid(label(ed.Window, "Key", ""), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(e.keyE, tk.Row(0), tk.Column(1), tk.Sticky("w"), tk.Padx("1m"))
	tk.Grid(label(ed.Window, "Type", ""), tk.Row(0), tk.Column(2), tk.Sticky("w"))
	tk.Grid(e.typeC, tk.Row(0), tk.Column(3), tk.Sticky("w"), tk.Padx("1m"))
	tk.Grid(e.valueB.frame, tk.Row(1), tk.Column(0), tk.Columnspan(5), tk.Sticky("we"), tk.Pady("0.5m"))
	fb := ed.TFrame()
	for _, b := range []struct {
		text, help string
		do         func()
	}{
		{"Apply", "set the selected field to what is typed above", func() { e.apply() }},
		{"Add inside", "add a field to the selected object, or an item to the selected list", func() { e.addInside() }},
		{"Add after", "add a field or item after the selected one", func() { e.addAfter() }},
		{"Duplicate", "copy the selected field or item after itself", func() { e.duplicate() }},
		{"Delete", "remove the selected field or item", func() { e.remove() }},
		{"Up", "move the selected field or item up", func() { e.move(-1) }},
		{"Down", "move the selected field or item down", func() { e.move(1) }},
	} {
		bb := fb.TButton(tk.Txt(b.text), tk.Command(b.do))
		tip(bb, b.help)
		tk.Pack(bb, tk.Side("left"), tk.Padx("0 0.5m"))
	}
	tk.Grid(fb, tk.Row(2), tk.Column(0), tk.Columnspan(5), tk.Sticky("w"))
	e.editL = label(ed.Window, "", "Muted")
	tk.Grid(e.editL, tk.Row(3), tk.Column(0), tk.Columnspan(5), tk.Sticky("w"))
	tk.GridColumnConfigure(ed, 4, tk.Weight(1))
	tk.Grid(ed, tk.Row(1), tk.Column(0), tk.Sticky("we"))
	tk.GridRowConfigure(formF, 0, tk.Weight(1))
	tk.GridColumnConfigure(formF, 0, tk.Weight(1))

	e.text = newTextBox(e.tabs.Window, 20, tk.Font("TkFixedFont"), tk.Wrap("none"))
	tk.Bind(e.text.t, "<KeyRelease>", tk.Command(func() { e.textEdited() }))
	tk.Bind(e.text.t, "<<Paste>>", tk.Command(func() { e.textEdited() }))
	e.tabs.Add(formF, tk.Txt(" Form "))
	e.tabs.Add(e.text.frame, tk.Txt(" JSON "))
	tk.Grid(e.tabs, tk.Row(3), tk.Column(0), tk.Sticky("news"))
	e.issues = newTextBox(f, 4, tk.Font("TkFixedFont")).readOnly()
	tk.Grid(e.issues.frame, tk.Row(4), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	tk.GridRowConfigure(f, 3, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
	restyle = append(restyle, func() { e.styleIssues() })
	e.styleIssues()
	_, _ = tk.NewTicker(20*time.Second, func() { e.autosave() })
	return e
}

func (e *editor) styleIssues() {
	e.issues.t.TagConfigure("error", tk.Foreground(pal.err))
	e.issues.t.TagConfigure("warn", tk.Foreground(pal.warn))
	e.issues.t.TagConfigure("ok", tk.Foreground(pal.ok))
}

// autosavePath is where edits to path not yet saved are kept.
func autosavePath(path string) string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	abs, _ := filepath.Abs(path)
	sum := sha256.Sum256([]byte(abs))
	return filepath.Join(dir, "dcide", "autosave", hex.EncodeToString(sum[:8])+"-"+filepath.Base(path))
}

func (e *editor) dirty() bool { return e.path != "" && e.current() != e.saved }

func (e *editor) current() string { return e.text.text() + "\n" }

// confirmLeave asks before losing edits; true to go on.
func (e *editor) confirmLeave() bool {
	if !e.dirty() {
		return true
	}
	ans := tk.MessageBox(tk.Title("Edits not saved"), tk.Msg(filepath.Base(e.path)+" has edits not saved."), tk.Detail("Save them first?"),
		tk.Type("yesnocancel"), tk.Icon("question"))
	switch ans {
	case "yes":
		return e.save()
	case "no":
		e.dropAutosave()
		return true
	}
	return false
}

// open edits a file; a new file is made from content when it does not
// exist.
func (e *editor) open(path string, content []byte) bool {
	if !e.confirmLeave() {
		return false
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && content != nil {
		b, err = content, nil
	}
	if err != nil {
		e.w.errorf("open %s: %v", path, err)
		return false
	}
	e.path, e.saved = path, string(b)
	if !strings.HasSuffix(e.saved, "\n") {
		e.saved += "\n"
	}
	if content != nil && !fileExists(path) {
		e.saved = "" // new: not saved yet
	}
	e.kind = fileKindOf(path, b)
	e.history, e.future = nil, nil
	e.text.set(strings.TrimSuffix(string(b), "\n"))
	e.text.t.EditReset()
	if a := autosavePath(path); a != "" {
		if st, err := os.Stat(a); err == nil {
			if fst, err := os.Stat(path); err != nil || st.ModTime().After(fst.ModTime()) {
				if kept, err := os.ReadFile(a); err == nil && string(kept) != e.saved {
					if tk.MessageBox(tk.Title("Recover edits"), tk.Msg("There are edits to "+filepath.Base(path)+" that were not saved."),
						tk.Detail("Autosaved "+st.ModTime().Format("2006-01-02 15:04")+". Recover them?"), tk.Type("yesno")) == "yes" {
						e.text.set(strings.TrimSuffix(string(kept), "\n"))
					} else {
						e.dropAutosave()
					}
				}
			}
		}
	}
	e.extraButtons()
	e.textEdited()
	e.tabs.Select(0)
	return true
}

func (e *editor) extraButtons() {
	for _, c := range tk.WinfoChildren(e.extra.Window) {
		tk.Destroy(c)
	}
	for _, a := range e.actions[e.kind] {
		b := e.extra.TButton(tk.Txt(a.name), tk.Command(func() { a.do(e) }))
		tip(b, a.help)
		tk.Pack(b, tk.Side("left"), tk.Padx("0 0.5m"))
	}
	e.kindL.Configure(tk.Txt(map[string]string{kindCase: "a case", kindSet: "an eval set", kindFlow: "a flow (the Flow tab draws it)",
		kindRubric: "a rubric", kindJudge: "a judge", kindJSON: "JSON"}[e.kind]))
}

// textEdited follows the JSON: the form, the checks, the title.
func (e *editor) textEdited() {
	if e.path == "" {
		return
	}
	cur := e.current()
	if n := len(e.history); n == 0 || e.history[n-1] != cur {
		if n == 0 || !e.pending {
			e.history = append(e.history, cur)
		} else {
			e.history[n-1] = cur // typing: one step per pause
		}
		e.pending = true
		tk.TclAfter(1200*time.Millisecond, func() { e.pending = false })
		e.future = nil
	}
	e.refresh()
}

// refresh redraws the form, checks and title from the JSON.
func (e *editor) refresh() {
	cur := e.current()
	if n, err := parseJSON([]byte(cur)); err == nil {
		e.root = n
		e.fillForm()
	}
	e.showIssues(checkKind(e.kind, e.path, []byte(cur)))
	mark := ""
	if e.dirty() {
		mark = " ●"
	}
	e.title.Configure(tk.Txt(filepath.Base(e.path) + mark))
	tip(e.title, e.path)
	if e.changed != nil {
		e.changed()
	}
}

func (e *editor) showIssues(is []issue) {
	b := e.issues.t
	b.Configure(tk.State("normal"))
	b.Delete("1.0", "end")
	if len(is) == 0 {
		b.Insert("end", "✓ "+map[bool]string{true: "checks out, as dcide would read it", false: "valid JSON"}[e.kind != kindJSON]+"\n", "ok")
	}
	for _, i := range is {
		if i.warning {
			b.Insert("end", "⚠ "+i.text+"\n", "warn")
		} else {
			b.Insert("end", "✗ "+i.text+"\n", "error")
		}
	}
	b.Configure(tk.State("disabled"))
}

// fillForm lists the tree, keeping what was open and selected.
func (e *editor) fillForm() {
	sel := e.form.selected()
	open := map[string]bool{}
	var walk func(id string)
	walk = func(id string) {
		for _, k := range e.form.tv.Children(id) {
			if tcl("%s item %s -open", e.form.tv, k) == "1" || tcl("%s item %s -open", e.form.tv, k) == "true" {
				open[k] = true
			}
			walk(k)
		}
	}
	walk("")
	first := len(open) == 0 && sel == ""
	e.form.clear()
	var add func(parent string, n *jnode, path []int, label string)
	add = func(parent string, n *jnode, path []int, label string) {
		id := pathKey(path)
		e.form.add(parent, id, label, []string{n.kind, n.summary()})
		if open[id] || (first && len(path) < 2) {
			tcl("%s item %s -open 1", e.form.tv, id)
		}
		for i, k := range n.kids {
			l := k.key
			if n.kind == "array" {
				l = fmt.Sprintf("[%d]", i)
				if k.kind == "object" {
					if idn := k.get("id"); idn != nil {
						l += " " + idn.text()
					} else if idn := k.get("key"); idn != nil {
						l += " " + idn.text()
					}
				}
			}
			add(id, k, append(append([]int{}, path...), i), l)
		}
	}
	add("", e.root, nil, filepath.Base(e.path))
	if sel != "" && e.form.has(sel) {
		e.form.tv.Selection("set", sel)
	}
}

// selectedNode is the node selected in the form, its parent and index.
func (e *editor) selectedNode() (n, parent *jnode, i int, path []int) {
	if e.root == nil {
		return nil, nil, -1, nil
	}
	id := e.form.selected()
	if id == "" {
		return nil, nil, -1, nil
	}
	path = keyPath(id)
	n = e.root.at(path)
	if len(path) > 0 {
		parent, i = e.root.at(path[:len(path)-1]), path[len(path)-1]
	}
	return n, parent, i, path
}

// pick shows the selected field in the edit row.
func (e *editor) pick() {
	n, parent, _, _ := e.selectedNode()
	if n == nil {
		return
	}
	e.keyE.Configure(tk.Textvariable(n.key))
	if parent != nil && parent.kind == "object" {
		e.keyE.Configure(tk.State("normal"))
	} else {
		e.keyE.Configure(tk.State("disabled"))
	}
	kind := n.kind
	if kind == "object" || kind == "array" {
		kind = "json"
	}
	e.typeC.Configure(tk.Textvariable(kind))
	e.valueB.set(n.text())
	e.editL.Configure(tk.Txt(e.fieldHelp(n)))
}

// fieldHelp says what a field is for, where the kind knows.
func (e *editor) fieldHelp(n *jnode) string {
	help := map[string]map[string]string{
		kindSet:  {"name": "the set's name", "cases": "the folder of its case folders, relative to this file", "ids": "the cases it runs, by id", "expected": "each case's expected outcome: the outcome's fields that must match", "labels": "rubric-judge's labels file (JSON lines)"},
		kindFlow: {"start": "the node a run starts at", "nodes": "the flow's nodes; the Flow tab draws and edits them", "limits": "steps and requests a run may take", "task": "what the model is told the work is", "show": "the state paths the model reads", "next": "the node it goes on to", "yes": "where a rule goes when it holds", "no": "where it goes when it does not", "store": "the variable that keeps the answers", "routes": "a picked key's own next node", "outcome": "the variables an end node reports"},
		kindCase: {"domain": "the domain that runs the case", "id": "the case's id, as runs and sets name it", "input": "what the case gives the domain"},
		kindRubric: {"items": "the rubric's items, each checked by its own questions", "checks": "the questions that decide an item", "rule": "how the checks' answers decide the item: all, any, not, if-then, at least",
			"category": "the item's category, for the report"},
		kindJudge: {"scope": "what a pass checks: the whole answer, or each item", "limits": "steps and requests a case may take"},
	}
	if h := help[e.kind][n.key]; h != "" {
		return n.key + ": " + h
	}
	return ""
}

// change replaces the JSON with the form's, as one undo step.
func (e *editor) change() {
	e.text.set(strings.TrimSuffix(string(e.root.encode()), "\n"))
	e.pending = false
	e.textEdited()
}

func (e *editor) apply() {
	n, parent, _, _ := e.selectedNode()
	if n == nil {
		return
	}
	if err := n.setText(e.typeC.Textvariable(), e.valueB.text()); err != nil {
		e.editL.Configure(tk.Txt(err.Error()), tk.Style("Error.TLabel"))
		return
	}
	if parent != nil && parent.kind == "object" {
		n.key = strings.TrimSpace(e.keyE.Textvariable())
	}
	e.editL.Configure(tk.Style("Muted.TLabel"))
	e.change()
}

func (e *editor) newNode(in *jnode) *jnode {
	n := &jnode{kind: "string", value: `""`}
	if in.kind == "object" {
		n.key = "new"
		for i := 2; in.get(n.key) != nil; i++ {
			n.key = fmt.Sprintf("new%d", i)
		}
	}
	if in.kind == "array" && len(in.kids) > 0 {
		// A copy of the last item, so a list of objects grows by its shape.
		last := in.kids[len(in.kids)-1]
		if c, err := parseJSON(last.encode()); err == nil {
			return c
		}
	}
	return n
}

func (e *editor) addInside() {
	n, _, _, path := e.selectedNode()
	if n == nil || (n.kind != "object" && n.kind != "array") {
		return
	}
	n.kids = append(n.kids, e.newNode(n))
	e.change()
	e.form.selectID(pathKey(append(path, len(n.kids)-1)))
}

func (e *editor) addAfter() {
	_, parent, i, path := e.selectedNode()
	if parent == nil {
		return
	}
	nn := e.newNode(parent)
	parent.kids = append(parent.kids[:i+1], append([]*jnode{nn}, parent.kids[i+1:]...)...)
	e.change()
	path[len(path)-1] = i + 1
	e.form.selectID(pathKey(path))
}

func (e *editor) duplicate() {
	n, parent, i, path := e.selectedNode()
	if parent == nil {
		return
	}
	c, err := parseJSON(n.encode())
	if err != nil {
		return
	}
	c.key = n.key
	if parent.kind == "object" {
		c.key = n.key + "-copy"
	}
	parent.kids = append(parent.kids[:i+1], append([]*jnode{c}, parent.kids[i+1:]...)...)
	e.change()
	path[len(path)-1] = i + 1
	e.form.selectID(pathKey(path))
}

func (e *editor) remove() {
	_, parent, i, _ := e.selectedNode()
	if parent == nil {
		return
	}
	parent.kids = append(parent.kids[:i], parent.kids[i+1:]...)
	e.change()
}

func (e *editor) move(by int) {
	_, parent, i, path := e.selectedNode()
	if parent == nil || i+by < 0 || i+by >= len(parent.kids) {
		return
	}
	parent.kids[i], parent.kids[i+by] = parent.kids[i+by], parent.kids[i]
	e.change()
	path[len(path)-1] = i + by
	e.form.selectID(pathKey(path))
}

func (e *editor) undo() {
	if len(e.history) < 2 {
		return
	}
	e.future = append(e.future, e.history[len(e.history)-1])
	e.history = e.history[:len(e.history)-1]
	e.text.set(strings.TrimSuffix(e.history[len(e.history)-1], "\n"))
	e.refresh()
}

func (e *editor) redo() {
	if len(e.future) == 0 {
		return
	}
	next := e.future[len(e.future)-1]
	e.future = e.future[:len(e.future)-1]
	e.history = append(e.history, next)
	e.text.set(strings.TrimSuffix(next, "\n"))
	e.refresh()
}

func (e *editor) format() {
	n, err := parseJSON([]byte(e.current()))
	if err != nil {
		e.w.errorf("format: %v", err)
		return
	}
	e.root = n
	e.change()
}

// save writes the file; false when it could not.
func (e *editor) save() bool {
	if e.path == "" {
		return false
	}
	return e.saveTo(e.path)
}

func (e *editor) saveTo(path string) bool {
	cur := e.current()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.w.errorf("save: %v", err)
		return false
	}
	if err := os.WriteFile(path, []byte(cur), 0o644); err != nil {
		e.w.errorf("save: %v", err)
		return false
	}
	e.dropAutosave()
	e.path, e.saved = path, cur
	e.w.infof("saved %s", path)
	e.refresh()
	return true
}

func (e *editor) saveAs() {
	if e.path == "" {
		return
	}
	saveFile("Save as", filepath.Base(e.path), func(p string) { e.saveTo(p) })
}

func (e *editor) revert() {
	if e.path == "" {
		return
	}
	e.text.set(strings.TrimSuffix(e.saved, "\n"))
	e.dropAutosave()
	e.textEdited()
}

func (e *editor) autosave() {
	if !e.dirty() {
		return
	}
	if a := autosavePath(e.path); a != "" {
		_ = os.MkdirAll(filepath.Dir(a), 0o755)
		_ = os.WriteFile(a, []byte(e.current()), 0o600)
	}
}

func (e *editor) dropAutosave() {
	if a := autosavePath(e.path); a != "" {
		_ = os.Remove(a)
	}
}

// compare shows the lines that differ between this file and another.
func (e *editor) compare() {
	if e.path == "" {
		return
	}
	openFiles("Compare with", false, jsonFilters, func(p []string) {
		b, err := os.ReadFile(p[0])
		if err != nil {
			e.w.errorf("compare: %v", err)
			return
		}
		norm := func(s []byte) []string {
			if n, err := parseJSON(s); err == nil {
				s = n.encode()
			}
			return strings.Split(strings.TrimSuffix(string(s), "\n"), "\n")
		}
		lines := diffLines(norm(b), norm([]byte(e.current())))
		top := tk.Toplevel()
		top.WmTitle("Compare: " + filepath.Base(p[0]) + " → " + filepath.Base(e.path))
		box := newTextBox(top.Window, 30, tk.Font("TkFixedFont"), tk.Wrap("none"), tk.Width(100))
		box.t.TagConfigure("add", tk.Foreground(pal.ok))
		box.t.TagConfigure("del", tk.Foreground(pal.err))
		for _, l := range lines {
			tag := ""
			switch l[0] {
			case '+':
				tag = "add"
			case '-':
				tag = "del"
			}
			if tag != "" {
				box.t.Insert("end", l+"\n", tag)
			} else {
				box.t.Insert("end", l+"\n")
			}
		}
		box.readOnly()
		tk.Grid(box.frame, tk.Row(0), tk.Column(0), tk.Sticky("news"))
		tk.GridRowConfigure(top, 0, tk.Weight(1))
		tk.GridColumnConfigure(top, 0, tk.Weight(1))
	})
}

// insertJSON adds a JSON value inside the selected object or list, under
// key in an object.
func (e *editor) insertJSON(key, value string) {
	n, _, _, path := e.selectedNode()
	if n == nil {
		n, path = e.root, nil
	}
	if n == nil || (n.kind != "object" && n.kind != "array") {
		e.w.errorf("select an object or a list to add to")
		return
	}
	v, err := parseJSON([]byte(value))
	if err != nil {
		e.w.errorf("%v", err)
		return
	}
	if n.kind == "object" {
		if old := n.get(key); old != nil {
			*old = *v
			old.key = key
			e.change()
			return
		}
		v.key = key
	}
	n.kids = append(n.kids, v)
	e.change()
	e.form.selectID(pathKey(append(path, len(n.kids)-1)))
}

// indentJSON is b indented as the editors save it.
func indentJSON(b []byte) []byte {
	if n, err := parseJSON(b); err == nil {
		return n.encode()
	}
	var out bytes.Buffer
	if json.Indent(&out, b, "", "  ") == nil {
		return out.Bytes()
	}
	return b
}
