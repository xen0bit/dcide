package gui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/harness/domains"
	"github.com/xen0bit/dcide/internal/harness/domains/flow"
	"github.com/xen0bit/dcide/internal/harness/runs"
)

// harnessSmoke are the harness tabs' smoke scenarios, in a folder of
// starter examples (arg, or a new one):
//
//	run      the flow example set run with fake/yes on the Run tab
//	trace    then its first case opened in the Trace tab, stepped and forked
//	flow     the triage flow opened, a node added and wired, a case run through it
//	cases    a case opened in the editor, a field changed in the form, saved
func (w *window) harnessSmoke(name, arg string) (start func(), done func() (bool, error), report func(), view int, ok bool) {
	dir := arg
	if dir == "" {
		d, err := os.MkdirTemp("", "dcide-gui-smoke-")
		if err != nil {
			return nil, nil, nil, 0, false
		}
		dir = d
	}
	prepare := func() error {
		for _, s := range domains.All() {
			if _, err := s.CopyExamples(filepath.Join(dir, s.Name)); err != nil {
				return err
			}
		}
		return nil
	}
	fail := func(err error) {
		fmt.Fprintln(os.Stderr, "dcide gui: smoke:", err)
		os.Exit(1)
	}
	flowDir := filepath.Join(dir, "flow")
	setFile := filepath.Join(flowDir, "sets", "flow-triage.json")
	startRun := func() {
		if err := prepare(); err != nil {
			fail(err)
		}
		w.run.setDomain("flow", map[string]string{"flow": "triage"})
		w.run.set.Configure(tk.Textvariable(setFile))
		w.run.model.Configure(tk.Textvariable("fake/yes"))
		w.run.out.Configure(tk.Textvariable(filepath.Join(dir, "runs", "smoke")))
		w.run.run()
	}
	runDone := func() (bool, error) { return w.run.cancelRun == nil && w.run.last != nil, w.run.lastErr }
	switch name {
	case "run":
		view = 5
		start, done = startRun, runDone
		report = func() {
			fmt.Fprintln(os.Stderr, "dcide gui: smoke: command:", w.run.command())
			fmt.Print(w.run.last.Text())
		}
	case "trace":
		view = 6
		phase := 0
		start = startRun
		done = func() (bool, error) {
			switch phase {
			case 0:
				ok, err := runDone()
				if !ok || err != nil {
					return false, err
				}
				w.trace.open(w.run.lastOut, "billing-angry")
				w.selectView(w.trace.frame)
				w.trace.show(2)
				w.trace.forkTo.Configure(tk.Textvariable("fake/last"))
				w.trace.fork(nil)
				phase = 1
			case 1:
				if strings.Contains(w.trace.out, "-fork-") {
					return true, nil
				}
			}
			return false, nil
		}
		report = func() {
			fmt.Fprintln(os.Stderr, "dcide gui: smoke: forked into", w.trace.out)
			w.trace.show(1)
			res, err := runs.ReadResult(w.trace.out, "billing-angry")
			if err != nil {
				fail(err)
			}
			fmt.Printf("fork: %s after %d steps: %s\n", endingText(*res), res.Steps, res.Outcome)
		}
	case "flow":
		view = 7
		start = func() {
			if err := prepare(); err != nil {
				fail(err)
			}
			w.flow.load(filepath.Join(flowDir, "flows", "triage.json"))
			w.flow.caseE.Configure(tk.Textvariable(filepath.Join(flowDir, "cases", "billing-angry")))
			w.flow.modelC.Configure(tk.Textvariable("fake/yes"))
			w.flow.runCase()
		}
		done = func() (bool, error) { return len(w.flow.lit) > 0, nil }
		report = func() {
			fmt.Println("path:", strings.Join(w.flow.lit, " → "))
			issues := w.flow.f.Check()
			fmt.Println("issues:", len(issues))
			// Add a node, wired from the selected one, then undo it.
			w.flow.selectNode(w.flow.f.Start)
			n := len(w.flow.f.Nodes)
			w.flow.addNode(flow.KindEnd)
			if len(w.flow.f.Nodes) != n+1 {
				fail(fmt.Errorf("the node was not added"))
			}
			w.flow.doUndo()
			if len(w.flow.f.Nodes) != n {
				fail(fmt.Errorf("undo did not take the node out"))
			}
			w.flow.fit()
		}
	case "cases":
		view = 8
		var casePath string
		start = func() {
			if err := prepare(); err != nil {
				fail(err)
			}
			w.cases.root.Configure(tk.Textvariable(dir))
			w.cases.refresh()
			casePath = filepath.Join(flowDir, "cases", "feature-idea", "case.json")
			w.cases.ed.open(casePath, nil)
			// Select the id field and change it in the form.
			w.cases.ed.form.selectID(pathKey([]int{1}))
			w.cases.ed.pick()
			w.cases.ed.valueB.set("feature-idea-2")
			w.cases.ed.apply()
		}
		done = func() (bool, error) { return strings.Contains(w.cases.ed.current(), "feature-idea-2"), nil }
		report = func() {
			if !w.cases.ed.dirty() {
				fail(fmt.Errorf("the edit did not mark the file changed"))
			}
			w.cases.ed.undo()
			if strings.Contains(w.cases.ed.current(), "feature-idea-2") {
				fail(fmt.Errorf("undo did not take the edit back"))
			}
			w.cases.ed.redo()
			w.cases.ed.save()
			b, _ := os.ReadFile(casePath)
			fmt.Print(string(b))
			fmt.Println("issues:", strings.TrimSpace(w.cases.ed.issues.text()))
		}
	default:
		return nil, nil, nil, 0, false
	}
	return start, done, report, view, true
}
