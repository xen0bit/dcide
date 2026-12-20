package gui

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/harness/domains"
	"github.com/xen0bit/dcide/internal/harness/domains/judge"
	"github.com/xen0bit/dcide/internal/harness/runs"
)

// casesView is a folder of harness files: cases, sets, flows, judges,
// rubrics and runs, listed by kind, each opened in the editor beside, with
// new, duplicate and delete, and the starter examples of every domain.
type casesView struct {
	w     *window
	frame *tk.TFrameWidget

	root    *tk.TEntryWidget
	list    *tree
	newDom  *tk.TComboboxWidget
	ed      *editor
	paths   map[string]string // tree id → path
	runDirs map[string]string // tree id → run folder
}

func newCasesView(w *window, parent *tk.Window) *casesView {
	c := &casesView{w: w, frame: parent.TFrame(), paths: map[string]string{}, runDirs: map[string]string{}}
	pw := c.frame.TPanedwindow(tk.Orient("horizontal"))
	left := pw.TFrame(tk.Padding("1m"))
	right := pw.TFrame(tk.Padding("1m"))
	pw.Add(left.Window, tk.Weight(2))
	pw.Add(right.Window, tk.Weight(5))
	tk.Grid(pw, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(c.frame, 0, tk.Weight(1))
	tk.GridColumnConfigure(c.frame, 0, tk.Weight(1))

	l := left.Window
	top := l.TFrame()
	wd, _ := os.Getwd()
	c.root = entry(top.Window, wd, 30)
	tk.Bind(c.root, "<Return>", tk.Command(func() { c.refresh() }))
	tk.Pack(label(top.Window, "Folder", ""), tk.Side("left"))
	tk.Pack(c.root, tk.Side("left"), tk.Fill("x"), tk.Expand(true), tk.Padx("1m"))
	tk.Pack(top.TButton(tk.Txt("…"), tk.Width(2), tk.Command(func() {
		chooseFolder("Folder of cases", func(p string) { c.root.Configure(tk.Textvariable(p)); c.refresh() })
	})), tk.Side("left"))
	tk.Pack(top.TButton(tk.Txt("↻"), tk.Width(2), tk.Command(func() { c.refresh() })), tk.Side("left"))
	tk.Grid(top, tk.Row(0), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	c.list = newTree(l, "file", []string{"about"}, []int{230, 200})
	tk.Bind(c.list.tv, "<<TreeviewSelect>>", tk.Command(func() { c.openSelected() }))
	tk.Bind(c.list.tv, "<Double-1>", tk.Command(func() { c.runSelected() }))
	tk.Grid(c.list.frame, tk.Row(1), tk.Column(0), tk.Sticky("news"))

	nb := l.TFrame()
	c.newDom = combo(nb.Window, "flow", 12, domainNames()...)
	newCase := nb.TButton(tk.Txt("New case"), tk.Command(func() { c.newCase() }))
	tip(newCase, "a new case of the domain picked, from its template (dcide domains new)")
	newSet := nb.TButton(tk.Txt("New set"), tk.Command(func() { c.newSet() }))
	tip(newSet, "a new eval set of the cases selected, or of a folder's")
	newFlow := nb.TButton(tk.Txt("New flow"), tk.Command(func() { c.newFlow() }))
	tk.Pack(c.newDom, tk.Side("left"))
	for _, b := range []*tk.TButtonWidget{newCase, newSet, newFlow} {
		tk.Pack(b, tk.Side("left"), tk.Padx("0.5m 0"))
	}
	tk.Grid(nb, tk.Row(2), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	ab := l.TFrame()
	dup := ab.TButton(tk.Txt("Duplicate"), tk.Command(func() { c.duplicate() }))
	del := ab.TButton(tk.Txt("Delete…"), tk.Command(func() { c.deleteSelected() }))
	run := ab.TButton(tk.Txt("Run"), tk.Style("Accent.TButton"), tk.Command(func() { c.runSelected() }))
	tip(run, "set up the Run tab for the selected case, set or folder (double-click)")
	ex := ab.TButton(tk.Txt("Examples…"), tk.Command(func() { c.gallery() }))
	tip(ex, "copy the starter cases, sets and flows of the domains into the folder (dcide domains examples)")
	ing := ab.TButton(tk.Txt("Ingest…"), tk.Command(func() { c.ingest() }))
	tip(ing, "make a rubric-judge case from an input folder: request, rubric, answer and documents read into case.json (dcide judge ingest)")
	for _, b := range []*tk.TButtonWidget{run, dup, del, ex, ing} {
		tk.Pack(b, tk.Side("left"), tk.Padx("0 0.5m"))
	}
	tk.Grid(ab, tk.Row(3), tk.Column(0), tk.Sticky("we"))
	tk.GridRowConfigure(l, 1, tk.Weight(1))
	tk.GridColumnConfigure(l, 0, tk.Weight(1))

	c.ed = newEditor(w, right.Window)
	tk.Grid(c.ed.frame, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(right, 0, tk.Weight(1))
	tk.GridColumnConfigure(right, 0, tk.Weight(1))
	c.ed.actions[kindCase] = []editorAction{{"Run this case", "set up the Run tab for this case", func(e *editor) { c.runPath(filepath.Dir(e.path)) }}}
	c.ed.actions[kindSet] = []editorAction{
		{"Run this set", "set up the Run tab for this set", func(e *editor) { c.runPath(e.path) }},
		{"Add the folder's cases", "schedule every case of the set's folder", func(e *editor) { c.fillSet(e) }},
	}
	c.ed.actions[kindFlow] = []editorAction{{"Open in Flow tab", "draw and edit the flow as a graph", func(e *editor) {
		if e.save() {
			w.flow.load(e.path)
			w.selectView(w.flow.frame)
		}
	}}}
	c.ed.actions[kindRubric] = []editorAction{
		{"Add item", "add a rubric item with one check", func(e *editor) { c.addRubricItem(e) }},
		{"Insert rule…", "add a rule (all, any, not, if-then, at least) to the selected item or rule", func(e *editor) { c.ruleDialog(e) }},
	}
	c.refresh()
	return c
}

// refresh lists the folder's files by kind.
func (c *casesView) refresh() {
	root := strings.TrimSpace(c.root.Textvariable())
	c.list.clear()
	c.paths, c.runDirs = map[string]string{}, map[string]string{}
	groups := map[string][]string{}
	order := []string{kindCase, kindSet, kindFlow, kindRubric, kindJudge, "run"}
	titles := map[string]string{kindCase: "Cases", kindSet: "Sets", kindFlow: "Flows", kindRubric: "Rubrics", kindJudge: "Judges", "run": "Runs"}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if p != root && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor") {
				return filepath.SkipDir
			}
			if fileExists(filepath.Join(p, "run.json")) {
				groups["run"] = append(groups["run"], p)
				return filepath.SkipDir // its cases are results, not inputs
			}
			if rel, _ := filepath.Rel(root, p); strings.Count(rel, string(filepath.Separator)) > 6 {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(filepath.Ext(p), ".json") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil || len(b) > 8<<20 {
			return nil
		}
		k := fileKindOf(p, b)
		if k != kindJSON {
			groups[k] = append(groups[k], p)
		}
		return nil
	})
	for _, k := range order {
		files := groups[k]
		if len(files) == 0 {
			continue
		}
		sort.Strings(files)
		c.list.add("", "g-"+k, fmt.Sprintf("%s (%d)", titles[k], len(files)), []string{""})
		tcl("%s item %s -open 1", c.list.tv, "g-"+k)
		for i, p := range files {
			id := fmt.Sprintf("%s-%d", k, i)
			rel, err := filepath.Rel(root, p)
			if err != nil {
				rel = p
			}
			about := ""
			switch k {
			case kindCase:
				rel = filepath.Dir(rel)
				about = domains.DomainOfCase(filepath.Dir(p))
			case "run":
				c.runDirs[id] = p
				if s, err := runs.Summarize(p); err == nil && s.Record != nil {
					about = fmt.Sprintf("%s, %s, %d of %d", s.Record.Domain, s.Record.Model, s.Done, s.Cases)
				}
				c.list.add("g-"+k, id, rel, []string{about})
				continue
			}
			c.paths[id] = p
			c.list.add("g-"+k, id, rel, []string{about})
		}
	}
	if len(groups) == 0 {
		c.list.add("", "empty", "No cases here: Examples… copies starters in", []string{""}, "dim")
	}
}

// refreshRuns lists the folder again, after a run made a new folder.
func (c *casesView) refreshRuns() { c.refresh() }

func (c *casesView) openSelected() {
	id := c.list.selected()
	if p := c.paths[id]; p != "" && p != c.ed.path {
		c.ed.open(p, nil)
	}
}

func (c *casesView) runSelected() {
	id := c.list.selected()
	if d := c.runDirs[id]; d != "" {
		c.w.run.show(d)
		c.w.selectView(c.w.run.frame)
		return
	}
	p := c.paths[id]
	switch {
	case p == "":
		return
	case strings.HasPrefix(id, kindCase+"-"):
		c.runPath(filepath.Dir(p))
	case strings.HasPrefix(id, kindSet+"-"):
		c.runPath(p)
	case strings.HasPrefix(id, kindFlow+"-"):
		c.w.flow.load(p)
		c.w.selectView(c.w.flow.frame)
	}
}

// runPath sets up the Run tab for a case folder or a set file.
func (c *casesView) runPath(p string) {
	r := c.w.run
	if strings.EqualFold(filepath.Ext(p), ".json") {
		r.set.Configure(tk.Textvariable(p))
		r.cases.Configure(tk.Textvariable(""))
		if s, err := runs.LoadSet(p); err == nil && len(s.Folders) > 0 {
			c.setRunDomain(s.Folders[0])
		}
	} else {
		r.cases.Configure(tk.Textvariable(p))
		r.set.Configure(tk.Textvariable(""))
		c.setRunDomain(p)
	}
	c.w.selectView(r.frame)
}

// setRunDomain picks the case's domain in the Run tab, and the flow of a
// flow case from the examples beside it.
func (c *casesView) setRunDomain(folder string) {
	d := domains.DomainOfCase(folder)
	if d == "" {
		return
	}
	flags := map[string]string{}
	if d == "flow" {
		// A flow case's flow is usually in flows/ above its cases folder.
		for dir := folder; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
			if m, _ := filepath.Glob(filepath.Join(dir, "flows", "*.json")); len(m) == 1 {
				flags["flow"] = m[0]
				break
			}
		}
	}
	c.w.run.setDomain(d, flags)
}

func (c *casesView) folder() string { return strings.TrimSpace(c.root.Textvariable()) }

// askName asks for a name, then calls done with it.
func askName(title, prompt, value string, done func(string)) {
	top := tk.Toplevel()
	top.WmTitle(title)
	tk.WmTransient(top.Window, tk.App)
	f := top.TFrame(tk.Padding("3m"))
	tk.Grid(f, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.Grid(label(f.Window, prompt, ""), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	e := entry(f.Window, value, 36)
	tk.Grid(e, tk.Row(1), tk.Column(0), tk.Sticky("we"), tk.Pady("1m"))
	ok := func() {
		v := strings.TrimSpace(e.Textvariable())
		tk.Destroy(top)
		if v != "" {
			done(v)
		}
	}
	tk.Bind(e, "<Return>", tk.Command(ok))
	tk.Grid(f.TButton(tk.Txt("OK"), tk.Command(ok)), tk.Row(2), tk.Column(0), tk.Sticky("e"))
	tk.Focus(e)
}

func (c *casesView) newCase() {
	name := c.newDom.Textvariable()
	s, err := domains.Get(name)
	if err != nil || s.NewCase == nil {
		c.w.errorf("new case: %s has no case template", name)
		return
	}
	askName("New case", "The new "+name+" case's id:", "new-case", func(id string) {
		dir := filepath.Join(c.folder(), name, "cases", id)
		if fileExists(filepath.Join(dir, "case.json")) {
			c.w.errorf("new case: %s already exists", dir)
			return
		}
		p := filepath.Join(dir, "case.json")
		if c.ed.open(p, indentJSON(s.NewCase(id))) {
			c.ed.save()
			c.refresh()
		}
	})
}

func (c *casesView) newSet() {
	askName("New set", "The new set's name:", "my-set", func(name string) {
		dir := filepath.Join(c.folder(), "sets")
		p := filepath.Join(dir, name+".json")
		sf := runs.SetFile{Name: name, Cases: "../cases", IDs: []string{}}
		if sel := c.paths[c.list.selected()]; strings.HasSuffix(sel, "case.json") {
			caseDir := filepath.Dir(sel)
			rel, _ := filepath.Rel(dir, filepath.Dir(caseDir))
			sf.Cases = filepath.ToSlash(rel)
			if id, err := domains.CaseIDFromJSON(caseDir); err == nil {
				sf.IDs = []string{id}
			}
		}
		if err := runs.WriteSet(p, sf); err != nil {
			c.w.errorf("new set: %v", err)
			return
		}
		c.refresh()
		c.ed.open(p, nil)
	})
}

// fillSet schedules every case in the set's folder.
func (c *casesView) fillSet(e *editor) {
	n := e.root
	cases := n.get("cases")
	ids := n.get("ids")
	if cases == nil || ids == nil {
		return
	}
	root := filepath.Join(filepath.Dir(e.path), cases.text())
	have := map[string]bool{}
	for _, k := range ids.kids {
		have[k.text()] = true
	}
	for _, f := range runs.CaseFolders(root) {
		id, err := domains.CaseIDFromJSON(f)
		if err != nil {
			id = filepath.Base(f)
		}
		if !have[id] {
			v := &jnode{}
			_ = v.setText("string", id)
			ids.kids = append(ids.kids, v)
		}
	}
	e.change()
}

func (c *casesView) newFlow() {
	askName("New flow", "The new flow's name:", "my-flow", func(name string) {
		p := filepath.Join(c.folder(), "flows", name+".json")
		if fileExists(p) {
			c.w.errorf("new flow: %s already exists", p)
			return
		}
		c.w.flow.newFlow(p, name)
		c.w.selectView(c.w.flow.frame)
		c.refresh()
	})
}

func (c *casesView) duplicate() {
	id := c.list.selected()
	p := c.paths[id]
	if p == "" {
		return
	}
	if strings.HasPrefix(id, kindCase+"-") {
		dir := filepath.Dir(p)
		askName("Duplicate case", "The copy's id:", filepath.Base(dir)+"-copy", func(nid string) {
			to := filepath.Join(filepath.Dir(dir), nid)
			if err := copyDir(dir, to); err != nil {
				c.w.errorf("duplicate: %v", err)
				return
			}
			// The copy's id is its own.
			cp := filepath.Join(to, "case.json")
			if b, err := os.ReadFile(cp); err == nil {
				if n, err := parseJSON(b); err == nil {
					if idn := n.get("id"); idn != nil {
						_ = idn.setText("string", nid)
						_ = os.WriteFile(cp, n.encode(), 0o644)
					}
				}
			}
			c.refresh()
		})
		return
	}
	ext := filepath.Ext(p)
	askName("Duplicate", "The copy's file name:", strings.TrimSuffix(filepath.Base(p), ext)+"-copy"+ext, func(name string) {
		b, err := os.ReadFile(p)
		if err == nil {
			err = os.WriteFile(filepath.Join(filepath.Dir(p), name), b, 0o644)
		}
		if err != nil {
			c.w.errorf("duplicate: %v", err)
		}
		c.refresh()
	})
}

func copyDir(from, to string) error {
	if _, err := os.Stat(to); err == nil {
		return fmt.Errorf("%s already exists", to)
	}
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		dst := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	})
}

// deleteSelected deletes a case folder or a file, once confirmed.
func (c *casesView) deleteSelected() {
	id := c.list.selected()
	target := c.paths[id]
	isDir := false
	if strings.HasPrefix(id, kindCase+"-") {
		target, isDir = filepath.Dir(target), true
	}
	if d := c.runDirs[id]; d != "" {
		target, isDir = d, true
	}
	if target == "" {
		return
	}
	what := "the file"
	if isDir {
		what = "the folder and everything in it"
	}
	if tk.MessageBox(tk.Title("Delete"), tk.Msg("Delete "+target+"?"), tk.Detail("This deletes "+what+"."), tk.Type("yesno"), tk.Icon("warning")) != "yes" {
		return
	}
	var err error
	if isDir {
		err = os.RemoveAll(target)
	} else {
		err = os.Remove(target)
	}
	if err != nil {
		c.w.errorf("delete: %v", err)
	} else {
		c.w.infof("deleted %s", target)
	}
	c.refresh()
}

// gallery copies the domains' starter examples into the folder.
func (c *casesView) gallery() {
	top := tk.Toplevel()
	top.WmTitle("Starter examples")
	tk.WmTransient(top.Window, tk.App)
	f := top.TFrame(tk.Padding("3m"))
	tk.Grid(f, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.Grid(label(f.Window, "Each domain's starter cases, sets and files, copied into "+filepath.Join(c.folder(), "<domain>")+":", "", tk.Wraplength("120m")), tk.Row(0), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
	checks := map[string]*tk.TCheckbuttonWidget{}
	for i, s := range domains.All() {
		text := s.Name + ": " + s.Summary
		if ex := s.ExampleCases(); len(ex) > 0 {
			text += " (" + strings.Join(ex, ", ") + ")"
		}
		cb := f.TCheckbutton(tk.Txt(clip(text, 140)), tk.Variable(true))
		checks[s.Name] = cb
		tk.Grid(cb, tk.Row(i+1), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
	}
	n := len(domains.All()) + 1
	tk.Grid(f.TButton(tk.Txt("Copy"), tk.Command(func() {
		for _, s := range domains.All() {
			if !checked(checks[s.Name].Variable()) {
				continue
			}
			files, err := s.CopyExamples(filepath.Join(c.folder(), s.Name))
			if err != nil {
				c.w.errorf("examples of %s: %v", s.Name, err)
				continue
			}
			c.w.infof("copied %d example files of %s", len(files), s.Name)
		}
		tk.Destroy(top)
		c.refresh()
	})), tk.Row(n), tk.Column(1), tk.Sticky("e"), tk.Pady("1m"))
}

// ingest makes a rubric-judge case from an input folder.
func (c *casesView) ingest() {
	chooseFolder("Input folder (request, rubric.json, answer/, documents/)", func(in string) {
		out := filepath.Join(c.folder(), "rubric-judge", "cases", filepath.Base(in))
		c.w.statusRunf("Ingesting %s…", in)
		go func() {
			cs, err := judge.Ingest(context.Background(), in, out, judge.IngestOptions{Tools: judge.SystemTools{}})
			post(func() {
				if err != nil {
					c.w.errorf("ingest: %v", err)
					return
				}
				c.w.infof("ingested %s: %d files, %d rubric items", cs.ID, len(cs.Files), len(cs.Items))
				c.w.statusRunf("Ingested %s", out)
				c.refresh()
				c.ed.open(filepath.Join(out, "case.json"), nil)
			})
		}()
	})
}

func (c *casesView) addRubricItem(e *editor) {
	items := e.root.get("items")
	if items == nil {
		e.insertJSON("items", "[]")
		items = e.root.get("items")
	}
	n := len(items.kids) + 1
	item := fmt.Sprintf(`{"id": "item-%d", "text": "What the answer must do", "category": "accuracy", "checks": [{"id": "met", "instructions": "Does the answer do what the item asks?", "yes": "it does", "no": "it does not"}]}`, n)
	v, err := parseJSON([]byte(item))
	if err != nil {
		return
	}
	items.kids = append(items.kids, v)
	e.change()
}

// ruleDialog adds a rule of a kind to the selected node of a rubric.
func (c *casesView) ruleDialog(e *editor) {
	top := tk.Toplevel()
	top.WmTitle("Insert rule")
	tk.WmTransient(top.Window, tk.App)
	f := top.TFrame(tk.Padding("3m"))
	tk.Grid(f, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	templates := []struct{ name, help, json string }{
		{"all", "every part holds", `{"all": ["check-a", "check-b"]}`},
		{"any", "at least one part holds", `{"any": ["check-a", "check-b"]}`},
		{"not", "the part does not hold", `{"not": "check-a"}`},
		{"if-then", "when the first holds, the second must", `{"if": "check-a", "then": "check-b"}`},
		{"at least", "at least n of the parts hold", `{"atLeast": 2, "of": ["check-a", "check-b", "check-c"]}`},
	}
	tk.Grid(label(f.Window, "A rule decides from the checks' answers. Select a rubric item (to set its rule) or a rule's list (to add a part), then pick:", "", tk.Wraplength("110m")), tk.Row(0), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
	for i, t := range templates {
		b := f.TButton(tk.Txt(t.name), tk.Width(10), tk.Command(func() {
			e.insertJSON("rule", t.json)
			tk.Destroy(top)
		}))
		tk.Grid(b, tk.Row(i+1), tk.Column(0), tk.Sticky("w"), tk.Pady("0.3m"))
		tk.Grid(label(f.Window, t.help+"   "+t.json, "Muted"), tk.Row(i+1), tk.Column(1), tk.Sticky("w"), tk.Padx("2m"))
	}
}
