package gui

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	tk "modernc.org/tk9.0"
)

// viewIndex is a tab's index.
func (w *window) viewIndex(f *tk.TFrameWidget) int {
	for i, v := range w.views() {
		if v.frame == f {
			return i
		}
	}
	return 0
}

// flowSmoke are the Flows tab's scenarios, ARG an example's name:
//
//	flow       open the example, run it over its sample inputs
//	floweach   run support-triage over each of ARG's files (comma-separated),
//	           then click the chart's second bar
//	flowprogress  the same, done mid-run: the screenshot shows the bar
//	flowtests  open it, run its test set
//	flowedit   open it, select ARG2's node (flowedit:EXAMPLE/NODE)
//	flowfork   run it, then fork from its second step with "no" answers
//	makeflow   the Ask tab's first example made into a flow
//	answer     the answer dialog on the Ask tab's first example, answered
func (w *window) flowSmoke(name, arg string) (start func(), done func() (bool, error), report func()) {
	v := w.flows
	example, node, _ := strings.Cut(arg, "/")
	if example == "" {
		example = "support-triage"
	}
	open := func() { v.openExample(example) }
	ran := func() (bool, error) {
		if v.cancelRun != nil || v.res.run == nil {
			return false, nil
		}
		if v.res.run.Error != "" {
			return false, fmt.Errorf("run: %s", v.res.run.Error)
		}
		return true, nil
	}
	printRun := func() {
		r := v.res.run
		fmt.Printf("%s ended %s via %s\n", r.Name, r.Ending, strings.Join(r.PathIDs(), " → "))
		fmt.Fprintln(os.Stderr, "dcide gui: smoke: status:", tcl("%s cget -text", w.statusRun))
	}
	switch name {
	case "flow":
		start = func() { open(); v.run() }
		done, report = ran, printRun
	case "floweach", "flowprogress":
		files := strings.Split(arg, ",")
		start = func() {
			v.openExample("support-triage")
			v.in.clear()
			for _, f := range files {
				v.in.add(f)
			}
			v.run()
		}
		done = func() (bool, error) { return v.cancelRun == nil && len(v.chart.items) == len(files), nil }
		report = func() {
			for _, g := range groupRuns(v.chart.items, v.f.Endings(), nil) {
				fmt.Print(g.name, ":")
				for _, b := range g.bars {
					fmt.Printf(" %s", b.title)
				}
				fmt.Println()
			}
			tk.Update()
			s := v.chart.spots[min(1, len(v.chart.spots)-1)]
			tcl("event generate %s <ButtonPress-1> -x %d -y %d", v.chart.c, (s.x0+s.x1)/2, (s.y0+s.y1)/2)
			tk.Update()
			fmt.Fprintln(os.Stderr, "dcide gui: smoke: clicked", s.title, "| tab", tcl("%s index current", v.bottom),
				"| selected", v.in.selectedIndexes(), "| shown", clip(v.in.textV.text(), 40), "| result", tcl("%s cget -text", v.res.head))
			fmt.Fprintln(os.Stderr, "dcide gui: smoke: note:", tcl("%s cget -text", v.in.note))
		}
		if name == "flowprogress" {
			done = func() (bool, error) { return v.meter.on && len(v.chart.items) > 0, nil }
			report = func() {
				tk.Update()
				fmt.Fprintln(os.Stderr, "dcide gui: smoke: progress:", v.meter.line(), "| bar height", tk.WinfoHeight(v.meter.frame.Window), "in a row of", tcl("winfo height [winfo parent %s]", v.meter.frame), "| charts drawn in", v.chart.took, "| graph from", tcl("winfo y %s", v.c), "high", tcl("winfo height %s", v.c))
				v.cancel()
			}
		}
	case "flowfork":
		phase := 0
		start = func() { open(); v.run() }
		done = func() (bool, error) {
			ok, err := ran()
			if !ok || err != nil {
				return ok, err
			}
			if phase == 0 {
				phase = 1
				printRun()
				v.res.steps.selectID("1")
				v.res.fork(false)
				v.res.run = nil
				return false, nil
			}
			return v.res.run.Parent != "", nil
		}
		report = printRun
	case "flowtests":
		start = func() { open(); v.bottom.Select(v.testTab); v.tests.run() }
		done = func() (bool, error) {
			return v.tests.cancel == nil && v.cancelRun == nil && len(v.tests.last) > 0, nil
		}
		report = func() {
			for _, c := range v.tests.suite.Cases {
				r := v.tests.last[c.Name]
				fmt.Printf("%s expect %s got %s pass %v\n", c.Name, c.Expect, r.Got, r.Pass)
			}
			fmt.Fprintln(os.Stderr, "dcide gui: smoke: tests:", tcl("%s cget -text", v.tests.note))
		}
	case "flowedit":
		start = func() {
			open()
			if node != "" {
				v.selectNode(node)
			}
		}
		done = func() (bool, error) { return true, nil }
		report = func() {
			fmt.Fprintln(os.Stderr, "dcide gui: smoke: flow status:", tcl("%s cget -text", v.status))
			fmt.Print(v.f.Text())
		}
	case "answer":
		var got []byte
		var gotErr error
		answered := false
		start = func() {
			w.ask.loadExample(examples_[0])
			qs, _, err := w.ask.q.questions()
			if err != nil {
				gotErr = err
				return
			}
			answerDialog("Answer the questions", "smoke", qs, nil, w.ask.in.sources(), func(raw json.RawMessage, err error) {
				got, gotErr, answered = raw, err, true
			})
			tk.TclAfter(800*time.Millisecond, func() {
				tcl(`proc dcideFindButton {w text} {
					foreach c [winfo children $w] {
						if {[winfo class $c] eq "TButton" && [$c cget -text] eq $text} { return $c }
						set r [dcideFindButton $c $text]
						if {$r ne ""} { return $r }
					}
					return ""
				}
				[dcideFindButton . Answer] invoke`)
			})
		}
		done = func() (bool, error) { return answered, gotErr }
		report = func() { fmt.Printf("%s\n", got) }
	case "makeflow":
		start = func() {
			w.ask.loadExample(examples_[0])
			w.ask.makeFlow()
		}
		done = func() (bool, error) { return true, nil }
		report = func() {
			fmt.Fprintln(os.Stderr, "dcide gui: smoke: flow status:", tcl("%s cget -text", v.status))
			fmt.Print(v.f.Text())
		}
	}
	return start, done, report
}
