package gui

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/flow"
)

// A flow may hold the flows it runs. One of those is edited in place: the
// view shows it, and the way back up, and saving saves the flow that holds
// it. A sub-flow in a file of its own opens as that file.

// level is a flow left to edit one that it holds, as it was then.
type level struct {
	f     *flow.Flow
	chain []*flow.Flow
	owner *flow.Flow // holds the flow gone to, under name
	name  string

	undo, redo []string
	text, sel  string

	suite *flow.Suite
	tests string // the test set's file
	held  bool
	last  map[string]flow.Result
}

// whole is the open flow, though one that it holds is being edited.
func (v *flowsView) whole() *flow.Flow {
	if len(v.trail) > 0 {
		return v.trail[0].f
	}
	return v.f
}

// put replaces the flow being edited, in the one that holds it too.
func (v *flowsView) put(f *flow.Flow) {
	v.f, v.chain[0] = f, f
	if n := len(v.trail); n > 0 {
		v.trail[n-1].owner.Subflows[v.trail[n-1].name] = f
	}
}

// findHeld is the flow called name in chain: a flow, then those it is in,
// outwards. at is the place of the one that holds it.
func findHeld(chain []*flow.Flow, name string) (f *flow.Flow, at int) {
	for i, c := range chain {
		if s := c.Subflows[name]; s != nil {
			return s, i
		}
	}
	return nil, -1
}

// heldNames are the flows held here that a node can run.
func (v *flowsView) heldNames() []string {
	names := map[string]bool{}
	for _, c := range v.chain {
		for name := range c.Subflows {
			names[name] = true
		}
	}
	return slices.Sorted(maps.Keys(names))
}

// loader reads the flows that are in files, named from the open flow's.
func (v *flowsView) loader() func(string) (*flow.Flow, error) {
	path := v.path
	return func(p string) (*flow.Flow, error) {
		if !filepath.IsAbs(p) {
			if path == "" {
				return flow.NotGiven(p)
			}
			p = filepath.Join(filepath.Dir(path), p)
		}
		return flow.Load(p)
	}
}

// toRun is the flow being edited as it is checked and run, and its file:
// one inside another has the flows around it too, and no file of its own.
func (v *flowsView) toRun() (*flow.Flow, string) {
	if len(v.trail) == 0 {
		return v.f.Clone(), v.path
	}
	around := map[string]*flow.Flow{}
	for _, c := range v.chain[1:] {
		for name, s := range c.Subflows {
			if around[name] == nil {
				around[name] = s
			}
		}
	}
	return v.f.With(around).Clone(), ""
}

// issues are what is wrong with the flow and those it runs. They are kept a
// moment, since the view asks at every redraw and sub-flows may be files.
func (v *flowsView) issues() []flow.Issue {
	key := v.path + "\x00" + strconv.Itoa(len(v.trail)) + "\x00" + v.marshal()
	if key != v.checked.key || time.Since(v.checked.at) > 2*time.Second {
		f, path := v.toRun()
		v.checked.key, v.checked.at, v.checked.issues = key, time.Now(), f.CheckFiles(path, v.loader())
	}
	return v.checked.issues
}

// problem is why the flow does not run, nil when it does.
func (v *flowsView) problem() error {
	var msgs []string
	for _, is := range v.issues() {
		if !is.Warning {
			msgs = append(msgs, is.String())
		}
	}
	if len(msgs) == 0 {
		return nil
	}
	return errors.New(strings.Join(msgs, "; "))
}

// subflow is the flow that n runs, nil when it is not there.
func (v *flowsView) subflow(n *flow.Node) *flow.Flow {
	if n.Flow == "" {
		return nil
	}
	if f, _ := findHeld(v.chain, n.Flow); f != nil {
		return f
	}
	f, err := v.loader()(n.Flow)
	if err != nil {
		return nil
	}
	return f
}

// openSub opens the flow that n runs: in place, or as the file it is.
func (v *flowsView) openSub(n *flow.Node) {
	f, at := findHeld(v.chain, n.Flow)
	if f == nil {
		p := n.Flow
		if !filepath.IsAbs(p) && v.path != "" {
			p = filepath.Join(filepath.Dir(v.path), p)
		}
		if !fileExists(p) {
			v.w.statusRunf("There is no file %s", p)
			return
		}
		from := v.path
		if v.open(p); from != "" && v.path != from {
			v.crumbs.show("Opened from "+filepath.Base(from)+", which runs it.",
				bannerButton{"← " + filepath.Base(from), "back to the flow that runs this one", func() { v.open(from) }})
		}
		return
	}
	if v.cancelRun != nil {
		v.w.statusRunf("Wait for the run to end, or stop it")
		return
	}
	v.flushEdit()
	if up := slices.IndexFunc(v.trail, func(l level) bool { return l.f == f }); up >= 0 {
		v.back(up) // it runs one that it is in
		return
	}
	if f == v.f {
		return
	}
	t := v.tests
	v.trail = append(v.trail, level{f: v.f, chain: v.chain, owner: v.chain[at], name: n.Flow, undo: v.undo, redo: v.redo,
		text: v.marshal(), sel: v.sel, suite: t.suite, tests: t.path, held: t.held, last: t.last})
	v.chain = append([]*flow.Flow{f}, v.chain[at:]...)
	v.undo, v.redo = nil, nil
	v.turnTo(f, "")
	v.tests.load()
	v.w.statusRunf("Editing %s, which %s holds: Save keeps them together", n.Flow, v.whole().Name)
}

// back goes up to the flow at place i of the trail.
func (v *flowsView) back(i int) {
	if i >= len(v.trail) {
		return
	}
	v.flushEdit()
	l := v.trail[i]
	v.trail = v.trail[:i]
	v.chain, v.undo, v.redo = l.chain, l.undo, l.redo
	v.turnTo(l.f, l.sel)
	if v.marshal() != l.text { // what was changed below is one step to undo
		v.undo, v.redo = append(v.undo, l.text), nil
	}
	t := v.tests
	t.suite, t.path, t.held, t.last = l.suite, l.tests, l.held, l.last
	t.fill()
}

func (v *flowsView) turnTo(f *flow.Flow, sel string) {
	f.Layout(false)
	v.f, v.sel, v.connect, v.moved = f, sel, nil, false
	v.stable = v.marshal()
	v.clearLit()
	v.res.clear()
	v.closeChart()
	v.showCrumbs()
	v.showInspector()
	v.draw()
	v.fit()
	v.hist.refresh()
}

// showCrumbs says which flow is being edited in which, with the ways back.
func (v *flowsView) showCrumbs() {
	if len(v.trail) == 0 {
		v.crumbs.hide()
		return
	}
	var ways []bannerButton
	for i, l := range v.trail {
		ways = append(ways, bannerButton{"← " + l.f.Name, "back to " + l.f.Name, func() { v.back(i) }})
	}
	v.crumbs.show("Editing "+v.trail[len(v.trail)-1].name+", which "+v.whole().Name+" holds.", ways...)
}

// inSub reports whether a flow inside another is shown, saying that what is
// asked for is done from the one that holds it.
func (v *flowsView) inSub(what string) bool {
	if len(v.trail) > 0 {
		v.w.statusRunf("Go back to %s first: %s", v.whole().Name, what)
	}
	return len(v.trail) > 0
}

// exportWhole writes the flow as one file that needs no other.
func (v *flowsView) exportWhole(tests bool) {
	v.flushEdit()
	f := v.whole()
	saveFile("Export as one file", f.Name+".flow.json", func(p string) {
		if !strings.HasSuffix(p, ".json") {
			p += ".flow.json"
		}
		suite, at := v.tests.suite, v.tests.path
		if len(v.trail) > 0 {
			suite, at = v.trail[0].suite, v.trail[0].tests
		}
		if !tests {
			suite = nil
		}
		b, notes, err := f.Bundle(v.path, v.loader(), suite, at)
		if err == nil {
			if !tests {
				b.Tests = nil
			}
			err = b.Save(p)
		}
		if err != nil {
			v.w.errorf("export: %v", err)
			v.w.statusRunf("Not exported: %v", err)
			return
		}
		for _, n := range notes {
			v.w.warnf("%s: %s", filepath.Base(p), n)
		}
		v.w.infof("saved %s, with the flows it runs (%d) in it", p, len(b.Subflows))
	})
}

// addInputs puts a flow's or a case's inputs in the inputs list. Files that
// are in the flow itself are written to a folder of this window's.
func (v *flowsView) addInputs(ins []flow.Input) {
	v.in.clear()
	v.in.state.set("")
	root := ""
	for i, in := range ins {
		switch {
		case in.Path != "":
			v.in.add(in.Path)
		case in.Data != nil:
			if root == "" {
				d, err := v.heldFolder()
				if err != nil {
					v.w.errorf("sample inputs: %v", err)
					return
				}
				root = d
			}
			name := filepath.FromSlash(in.Name)
			if !filepath.IsLocal(name) {
				name = strconv.Itoa(i+1) + "-" + safeName(in.Name)
			}
			p := filepath.Join(root, name)
			err := os.MkdirAll(filepath.Dir(p), 0o700)
			if err == nil {
				err = os.WriteFile(p, in.Data, 0o600)
			}
			if err != nil {
				v.w.errorf("sample inputs: %v", err)
				continue
			}
			v.heldInputs[p] = in
			v.in.addFrom(root, p)
		case in.Text != "":
			v.in.state.set(in.Text)
		}
	}
	v.in.showMode()
	v.in.showSelected()
	v.in.check()
}

// heldFolder is a new folder for files that are in a flow.
func (v *flowsView) heldFolder() (string, error) {
	if v.heldDir == "" {
		d, err := os.MkdirTemp("", "dcide-flow-")
		if err != nil {
			return "", err
		}
		v.heldDir, v.heldInputs = d, map[string]flow.Input{}
	}
	return os.MkdirTemp(v.heldDir, "")
}

// close removes the files written for this window.
func (v *flowsView) close() {
	if v.heldDir != "" {
		_ = os.RemoveAll(v.heldDir) // made by heldFolder, for this window only
	}
}

// putBack has the inputs that came from the flow itself as they were in it.
func (v *flowsView) putBack(ins []flow.Input) []flow.Input {
	for i, in := range ins {
		if was, ok := v.heldInputs[in.Path]; ok {
			ins[i] = was
		}
	}
	return ins
}

// heldList is a box to type a flow file's name in, or pick one held here.
func (v *flowsView) heldList(b *tk.Window, n *flow.Node) *tk.TComboboxWidget {
	e := b.TCombobox(tk.Values(tclList(v.heldNames())), tk.Textvariable(n.Flow), tk.Width(24))
	tk.Bind(e, "<KeyRelease>", tk.Command(func() { n.Flow = strings.TrimSpace(e.Textvariable()); v.edited() }))
	tk.Bind(e, "<<ComboboxSelected>>", tk.Command(func() {
		v.change()
		n.Flow = e.Textvariable()
		v.showInspector()
		v.draw()
	}))
	return e
}
