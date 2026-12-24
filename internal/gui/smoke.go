package gui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/session"
)

// screenshots saves a picture of each view into dir, calls then (if set),
// and quits.
func (w *window) screenshots(dir string, then func()) { w.shoot(dir, 0, then) }

// screenshotsFrom saves only view first's picture.
func (w *window) screenshotsFrom(dir string, first int) { w.shoot(dir, first, nil, first+1) }

func (w *window) shoot(dir string, first int, then func(), last ...int) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "dcide gui:", err)
	}
	var views []string
	for _, v := range w.views() {
		views = append(views, strings.ToLower(v.name))
	}
	var shoot func(i int)
	shoot = func(i int) {
		if i == len(views) || (len(last) > 0 && i == last[0]) {
			if then != nil {
				then()
			}
			w.quit()
			return
		}
		w.nb.Select(i)
		tk.TclAfter(700*time.Millisecond, func() {
			w.grab(filepath.Join(dir, views[i]+".png"))
			shoot(i + 1)
		})
	}
	shoot(first)
}

// grab saves a picture of the window as it is.
func (w *window) grab(path string) {
	tk.Update()
	var id uint64
	var width, height int
	_, _ = fmt.Sscanf(tcl("list [winfo id %s] [winfo width %s] [winfo height %s]", tk.App, tk.App, tk.App), "0x%x %d %d", &id, &width, &height)
	if err := grabWindow(id, width, height, path); err != nil {
		fmt.Fprintln(os.Stderr, "dcide gui: screenshot:", err)
		return
	}
	fmt.Fprintln(os.Stderr, "dcide gui: saved", path)
}

// runSmoke runs a scenario and checks that it finishes; with a
// screenshot folder, it saves the views after.
func (w *window) runSmoke(scenario, shots string) {
	name, arg, _ := strings.Cut(scenario, ":")
	var start func()
	var done func() (bool, error)
	var report func()
	view := 0
	switch name {
	case "ask", "picture":
		ex := examples_[0]
		if name == "picture" {
			ex = examples_[3]
			w.ask.addFile(arg)
		}
		w.ask.loadExample(ex)
		start = w.ask.run
		done = func() (bool, error) { return w.ask.last != nil, w.ask.lastErr }
		report = func() {
			fmt.Fprintln(os.Stderr, "dcide gui: smoke: answered:", strings.TrimSpace(w.ask.answersText()))
			if answers, err := w.ask.last.MarshalAnswers(); err == nil {
				fmt.Printf("%s\n", answers)
			}
			if cmd, err := w.ask.command(); err == nil {
				fmt.Fprintln(os.Stderr, "dcide gui: smoke: command:", cmd)
			}
			if name == "ask" {
				tcl("%s yview moveto 1", w.ask.res.area.c)
			}
		}
	case "daemon":
		// Load, ask through the loaded model, unload.
		w.ask.loadExample(examples_[0])
		view = w.viewIndex(w.models.frame)
		phase := 0
		start = w.models.load
		done = func() (bool, error) {
			switch phase {
			case 0:
				if w.models.cancelLoad == nil && strings.Contains(tcl("%s cget -text", w.models.loadNote), "loaded on") {
					phase = 1
					w.ask.run()
				} else if w.models.cancelLoad == nil && tcl("%s cget -style", w.models.loadNote) == "Error.TLabel" {
					return false, fmt.Errorf("load: %s", tcl("%s cget -text", w.models.loadNote))
				}
			case 1:
				if w.ask.lastErr != nil {
					return false, w.ask.lastErr
				}
				if w.ask.last != nil {
					fmt.Fprintln(os.Stderr, "dcide gui: smoke: answered by:", tcl("%s cget -text", w.ask.res.meta))
					phase = 2
					w.models.refresh(false)
				}
			case 2:
				phase = 3
				w.models.unload()
			case 3:
				note := tcl("%s cget -text", w.models.loadNote)
				if strings.HasPrefix(note, "Unloaded") || strings.HasPrefix(note, "Killed") {
					fmt.Fprintln(os.Stderr, "dcide gui: smoke: unload:", note)
					return true, nil
				}
			}
			return false, nil
		}
		report = func() {
			fmt.Fprintln(os.Stderr, "dcide gui: smoke: status bar:", tcl("%s cget -text", w.statusModel))
		}
	case "each":
		// Several pictures, each asked about on its own; then pick another.
		files := strings.Split(arg, ",")
		for _, f := range files {
			w.ask.addFile(f)
		}
		w.ask.loadExample(example{Schema: `{"round": {"type": "noul", "instructions": "Is there a circle in the picture?"}, "colour": {"type": "choice", "instructions": "Main colour?", "criteria": {"red": null, "green": null, "blue": null, "other": null}}}`})
		start = w.ask.run
		done = func() (bool, error) { return w.ask.cancelRun == nil && len(w.ask.perFile) == len(files), nil }
		report = func() {
			for _, f := range files {
				fa := w.ask.perFile[f]
				if fa.err != nil {
					fmt.Println(f, "error:", fa.err)
					continue
				}
				fmt.Print(f, " ", answerLines(fa.res))
			}
			// Select the second file, as a click does.
			w.ask.in.tv.Selection("set", w.ask.in.tv.Children("")[1])
			w.ask.in.showSelected()
			fmt.Fprintln(os.Stderr, "dcide gui: smoke: shown:", tcl("%s cget -text", w.ask.res.meta))
			if cmd, err := w.ask.command(); err == nil {
				fmt.Fprintln(os.Stderr, "dcide gui: smoke: command:", cmd)
			}
		}
	case "saved":
		// Open a saved ask or batch, then save the tabs as they now are
		// beside it (ARG.out), as File > Save does, to compare.
		start = func() { w.openSaved(arg) }
		done = func() (bool, error) { return true, nil }
		report = func() {
			s, err := w.ask.saved()
			if err != nil {
				fmt.Fprintln(os.Stderr, "dcide gui: smoke: saved:", err)
				os.Exit(1)
			}
			if w.current() == w.batch.frame.String() {
				s.Kind, s.Batch = session.SavedBatch, w.batch.setup()
				if !s.Batch.SharedInputs {
					s.Inputs = session.SavedInputs{}
				}
			}
			if err := session.WriteSaved(arg+".out", s); err != nil {
				fmt.Fprintln(os.Stderr, "dcide gui: smoke: saved:", err)
				os.Exit(1)
			}
			fmt.Fprintln(os.Stderr, "dcide gui: smoke: saved", arg+".out")
		}
		view = -1 // as the file says
	case "theme":
		// Switch to the other theme, as Settings does, for the screenshots.
		start = func() { applyTheme(activeTheme != "azure dark") }
		done = func() (bool, error) { return true, nil }
		report = func() {
			fmt.Fprintln(os.Stderr, "dcide gui: smoke: theme", tcl("ttk::style theme use"), "muted", tcl("ttk::style lookup Muted.TLabel -foreground"),
				"label fg", tcl("%s cget -foreground", w.ask.in.note), "style", tcl("%s cget -style", w.ask.in.note))
		}
	case "batch":
		w.ask.loadExample(example{Schema: `{"round": {"type": "noul", "instructions": "Is there a circle in the picture?"}, "colour": {"type": "choice", "instructions": "Main colour?", "criteria": {"red": null, "green": null, "blue": null, "other": null}}}`})
		w.batch.list.set(strings.ReplaceAll(arg, ",", "\n"))
		w.batch.filter.Configure(tk.Textvariable("Every answer"))
		view = w.viewIndex(w.batch.frame)
		start = w.batch.run
		done = func() (bool, error) { return w.batch.cancelRun == nil && len(w.batch.rows) > 0, nil }
		report = func() {
			for _, r := range w.batch.rows {
				line, _ := recordLine(r.oc, false)
				fmt.Println(line)
			}
			w.batch.tv.Selection("set", "0")
		}
	case "progress":
		// Mid-run: asks about a long file, and is done once the progress
		// line counts something; the screenshot shows the bar running.
		w.ask.loadExample(example{Schema: `{"moving": {"type": "noul", "instructions": "Is something moving?"}}`})
		w.ask.addFile(arg)
		start = w.ask.run
		done = func() (bool, error) {
			m := w.ask.meter
			return m.on && len(m.last.Levels) > 0 && m.last.Levels[0].Done > 0, w.ask.lastErr
		}
		report = func() { fmt.Fprintln(os.Stderr, "dcide gui: smoke: progress:", w.ask.meter.line()) }
	case "transcribe":
		w.tr.add(arg)
		view = w.viewIndex(w.tr.frame)
		start = w.tr.run
		done = func() (bool, error) { return w.tr.cancelRun == nil && len(w.tr.results) > 0, nil }
		report = func() {
			for _, r := range w.tr.results {
				fmt.Println(r.Text)
			}
		}
	case "flow", "floweach", "flowprogress", "flowtests", "flowedit", "flowfork", "makeflow", "answer":
		view = w.viewIndex(w.flows.frame)
		start, done, report = w.flowSmoke(name, arg)
	case "agent":
		start, done, report = w.agentSmoke(arg, shots)
	case "flowsub":
		view = w.viewIndex(w.flows.frame)
		start, done, report = w.subSmoke(arg)
	case "flowdisk":
		start, done, report = w.diskSmoke(arg)
	default:
		fmt.Fprintln(os.Stderr, "dcide gui: smoke: no scenario", name)
		os.Exit(2)
	}
	if view >= 0 {
		w.nb.Select(view)
	}
	deadline := time.Now().Add(3 * time.Minute)
	tk.TclAfter(300*time.Millisecond, start)
	started := false
	var check func()
	check = func() {
		ok, err := done()
		switch {
		case ok && started:
			report()
			if shots != "" {
				if view < 0 {
					view = atoi(tcl("%s index current", w.nb))
				}
				w.nb.Select(view)
				w.screenshotsFrom(shots, view)
				return
			}
			w.quit()
		case err != nil:
			fmt.Fprintln(os.Stderr, "dcide gui: smoke: failed:", err)
			os.Exit(1)
		case time.Now().After(deadline):
			fmt.Fprintln(os.Stderr, "dcide gui: smoke: did not finish in 3 minutes")
			os.Exit(1)
		default:
			started = true
			tk.TclAfter(200*time.Millisecond, check)
		}
	}
	tk.TclAfter(500*time.Millisecond, check)
}
