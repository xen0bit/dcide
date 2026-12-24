package gui

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xen0bit/dcide/internal/activity"
	"github.com/xen0bit/dcide/internal/flow"
)

// diskSmoke has an agent's inline flow opened, changed by its agent, and
// saved in the folder dir with its sub-flow and tests; then the file changed
// behind the window's back. It prints how each went.
func (w *window) diskSmoke(dir string) (start func(), done func() (bool, error), report func()) {
	v := w.flows
	sub := flow.New("sub")
	f := flow.New("inline")
	f.Nodes[1].Kind, f.Nodes[1].Questions, f.Nodes[1].Flow = flow.KindFlow, nil, "sub.flow.json"
	doc := func() activity.Flow {
		return activity.Flow{Name: f.Name, Flow: f.Clone(), Subflows: map[string]*flow.Flow{"sub.flow.json": sub}}
	}
	suite := &flow.Suite{Cases: []flow.Case{{Name: "one", Inputs: []flow.Input{{Text: "hi"}}, Expect: "yes"}}}
	use := func() []activity.FlowUse {
		return []activity.FlowUse{{Call: &activity.Call{Session: activity.Session{ID: "s", Agent: "Agent"}, Flows: []activity.Flow{doc()}}}}
	}
	say := func(what string) {
		fmt.Printf("%s: banner %v, dirty %v, title %q\n", what, v.banner.shown, v.dirty(), tcl("%s cget -text", v.title))
	}
	path := filepath.Join(dir, "inline.flow.json")
	start = func() {
		key := use()[0].Call.Key(0)
		fmt.Println("opened:", v.openAgent(agentOrigin{key: key, agent: "Agent"}, doc(), suite), "sub-flow:", v.subflow(v.f.Node("ask")) != nil)
		v.agentChanged(use())
		say("same version")
		f.Summary = "changed"
		v.agentChanged(use())
		say("its new version")
		v.saveTo(path)
		say("saved")
		fmt.Println("files:", fileExists(path), heldOnDisk(path), fileExists(suitePath(path)))
		v.change()
		v.f.Summary = "mine"
		f.Summary = "the agent's"
		if err := f.Save(path); err != nil {
			fmt.Fprintln(os.Stderr, "dcide gui: smoke:", err)
			os.Exit(1)
		}
		fmt.Println("saved over it:", v.save())
		say("changed on disk")
	}
	done = func() (bool, error) { return v.banner.shown, nil }
	report = func() {
		v.reload()
		say("reloaded " + v.f.Summary)
		f.Summary = "again"
		_ = f.Save(path)
		fmt.Println("changed again:", v.diskChanged())
		v.keepMine()
		say("kept mine")
		fmt.Println("saved mine:", v.save())
		if b, err := os.ReadFile(path); err == nil {
			fmt.Println("on disk is mine:", strings.Contains(string(b), "the agent's"))
		}
	}
	return start, done, report
}

// heldOnDisk is the names of the flows that the one at path holds.
func heldOnDisk(path string) []string {
	f, err := flow.Load(path)
	if err != nil {
		return nil
	}
	return slices.Sorted(maps.Keys(f.Subflows))
}

// subSmoke opens the bundled example, edits a flow it holds and saves the
// two in dir, then opens a flow whose sub-flows are files and one of them.
func (w *window) subSmoke(dir string) (start func(), done func() (bool, error), report func()) {
	v := w.flows
	path := filepath.Join(dir, "whole.flow.json")
	say := func(what string) {
		fmt.Printf("%s: title %q, dirty %v, way back %v, tests %d, inputs %d, status %q\n", what, tcl("%s cget -text", v.title), v.dirty(), v.crumbs.shown, len(v.testCases()), len(v.in.files), tcl("%s cget -text", v.status))
	}
	held := func() *flow.Node {
		for i, n := range v.f.Nodes {
			if flow.RunsFlow(n.Kind) {
				return &v.f.Nodes[i]
			}
		}
		return nil
	}
	start = func() {
		v.openExample("review-repo-bundle")
		say("opened")
		n := held()
		v.selectNode(n.ID)
		v.openSub(n)
		say("in " + n.Flow)
		v.change()
		v.f.Summary = "changed in place"
		v.draw()
		v.saveTo(path)
		say("saved")
		if f, err := flow.Load(path); err == nil {
			fmt.Println("kept in it:", f.Subflows[n.Flow].Summary)
		}
		v.doUndo()
		say("undone")
		v.openExample("review-repo")
		say("with files")
		v.openSub(held())
		say("a file")
	}
	done = func() (bool, error) { return true, nil }
	report = func() { fmt.Println("held:", heldOnDisk(path)) }
	return start, done, report
}

// agentSmoke follows the daemon's feed until agents have made and ended ARG
// calls (default 1), then does what a person would with each: selects it,
// opens what it asked, runs its flows again. It prints what the window
// says, and with a screenshot folder saves a picture of each step.
func (w *window) agentSmoke(arg, shots string) (start func(), done func() (bool, error), report func()) {
	v := w.agent
	want := max(1, atoi(arg))
	shot := 0
	say := func(what string) {
		if shots != "" {
			_ = os.MkdirAll(shots, 0o755)
			shot++
			w.grab(filepath.Join(shots, fmt.Sprintf("%02d-%s.png", shot, strings.ReplaceAll(what, " ", "-"))))
		}
	}
	status := func() string { return tcl("%s cget -text", w.statusRun) }
	var steps []func() bool // each says whether it is done
	at := 0
	plan := func() {
		say("elsewhere")
		fmt.Println("status bar:", tcl("%s cget -text", w.statusAgent), "| tab:", tcl("%s tab %s -text", w.nb, v.frame), "| shown:", tcl("%s index current", w.nb))
		w.selectView(v.frame)
		steps = append(steps, func() bool { return true })
		for _, c := range v.snap.Calls {
			steps = append(steps, func() bool {
				v.calls.selectID(c.ID)
				return true
			}, func() bool {
				fmt.Println("call:", c.Line(), "|", tcl("%s cget -text", v.follow))
				if c.Tool == "ask_each" {
					fmt.Println("rows:", len(v.each.rows), "|", tcl("%s cget -text", v.each.count))
				}
				if len(c.Flows) > 0 {
					fmt.Println("lit:", strings.Join(v.flow.graph.lit, " → "), "| steps:", len(v.flow.steps.stepsShown()), "| issues:", len(v.flow.marks))
				}
				say(c.Tool)
				return true
			})
			if c.Tool == "ask" || c.Tool == "ask_each" {
				steps = append(steps, func() bool {
					v.openAsk(c, 0, c.Tool == "ask_each")
					return true
				}, func() bool {
					if !strings.HasPrefix(status(), "Opened what") {
						return false
					}
					fmt.Println("in Ask:", len(w.ask.in.files), "files, text", clip(w.ask.in.state.text(), 40))
					say("in ask")
					w.selectView(v.frame)
					return true
				})
			}
		}
		steps = append(steps, func() bool { v.lists.Select(v.flowsF); return true }, func() bool { say("flows"); return true })
		for i := range v.snap.Flows() {
			var u activity.FlowUse
			steps = append(steps, func() bool {
				u = v.uses[i]
				if !u.Doc().Runs() {
					return true
				}
				w.flows.res.clear()
				v.openFlow(u.Call, u.Flow, -1, "run")
				return true
			}, func() bool {
				if !u.Doc().Runs() {
					return true
				}
				run := w.flows.res.run
				if run == nil || w.flows.cancelRun != nil {
					return u.Ran == nil
				}
				fmt.Println("ran again:", run.Name, run.Outcome(), run.Error, "| tests:", w.flows.tests.suite != nil, "| file:", w.flows.path, "|", tcl("%s cget -text", w.flows.title))
				say("ran again")
				w.selectView(v.frame)
				return true
			})
		}
		steps = append(steps, func() bool { v.setFollow(true); return true })
	}
	start = func() { fmt.Fprintln(os.Stderr, "dcide gui: smoke: watching") }
	done = func() (bool, error) {
		if steps == nil {
			over := 0
			for _, c := range v.snap.Calls {
				if c.Over() {
					over++
				}
			}
			if over < want {
				return false, nil
			}
			plan()
		}
		if at < len(steps) {
			if steps[at]() {
				at++
			}
			return false, nil
		}
		return true, nil
	}
	report = func() { fmt.Fprintln(os.Stderr, "dcide gui: smoke: status:", status()) }
	return start, done, report
}
