package gui

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/session"
)

// view is one tab of the window.
type view struct {
	name  string
	frame *tk.TFrameWidget
	help  string
}

// views are the window's tabs, in order.
func (w *window) views() []view {
	return []view{
		{"Ask", w.ask.frame, helpAsk},
		{"Batch", w.batch.frame, helpBatch},
		{"Transcribe", w.tr.frame, helpTranscribe},
		{"Models", w.models.frame, helpModels},
		{"Settings", w.settings.frame, helpSettings},
		{"Run", w.run.frame, helpRun},
		{"Trace", w.trace.frame, helpTrace},
		{"Flow", w.flow.frame, helpFlow},
		{"Cases", w.cases.frame, helpCases},
	}
}

// selectView shows a tab.
func (w *window) selectView(f *tk.TFrameWidget) {
	for i, v := range w.views() {
		if v.frame == f {
			w.nb.Select(i)
			return
		}
	}
}

// showHelp is F1: what the tab shown does, and how.
func (w *window) showHelp() {
	cur := w.current()
	for _, v := range w.views() {
		if v.frame.String() == cur {
			top := tk.Toplevel()
			top.WmTitle("Help: " + v.name)
			box := newTextBox(top.Window, 24, tk.Width(90))
			box.set(v.help + "\n\nKeyboard shortcuts\n\n" + shortcutsText)
			box.readOnly()
			tk.Grid(box.frame, tk.Row(0), tk.Column(0), tk.Sticky("news"))
			tk.GridRowConfigure(top, 0, tk.Weight(1))
			tk.GridColumnConfigure(top, 0, tk.Weight(1))
			tk.Bind(top, "<Escape>", tk.Command(func() { tk.Destroy(top) }))
			return
		}
	}
	w.showShortcuts()
}

const (
	helpAsk        = "Ask: typed questions (yes/no, choice, score, number, text, box) about text, pictures, video and sound, answered by the decision model with their probabilities. Inputs go on the left, questions in the middle; Ctrl+Enter asks. The same as dcide -s SCHEMA FILE."
	helpBatch      = "Batch: the Ask tab's questions over many items (files, a folder, lines, JSON lines, or a file followed as it grows), with each answer listed and filtered. The same as dcide --each."
	helpTranscribe = "Transcribe: what is said in sound and video, written down by the speech model, with each word's time. The same as dcide transcribe."
	helpModels     = "Models: download the models, load the decision model into a background process (the daemon) so later questions skip loading it, serve it over HTTP, and unload it."
	helpSettings   = "Settings: the model, device, folders, theme and the daemon this window uses; kept in the GUI's own settings file, never in the environment."
	helpRun        = `Run: a domain's cases worked through by a decision model, step by step — the same as dcide run.

Pick the domain (its own flags show below it), the cases (case folders, or a folder of them; ; between several) or an eval set, and the model:
  local          dcide's own model, here or in the daemon
  human          you answer each step in a dialog
  fake/yes ...   a fake model, to try a domain without one
  typesafe/<id>  TypeSafe's API (API key… keeps its key in the keyring)
  http://host    any System One API

Each case's steps, answers and state are kept in the run folder: double-click a case to step through it in the Trace tab. Run again goes on where a run stopped; Rerun runs every case again. Estimate counts what a run would ask, without a model. Report… saves the scores as HTML or Markdown. Harness > Save run setup keeps the setup in a .dcide file.`
	helpTrace = `Trace: one case's run, step by step — the same as dcide runs show and dcide replay.

The slider and the list go through the steps; Find shows only the steps holding a text (★ the bookmarked ones). Each step shows the questions asked with the answers' probabilities as bars, a drawing of the state for chess, wikirace, rubric-judge and flow, what the answers changed in the state, and the state itself.

Note and ★ keep a note and a bookmark on a step, in notes.json beside the trace.
Fork here runs the case again: the steps before this one as recorded, then the model picked goes on.
Edit answer… changes this step's answers, then forks from them.
Replay runs the case again with the recorded answers, to check the domain still does the same.
Child sessions of a case are picked under Session.`
	helpFlow = `Flow: a flow drawn and edited as a graph, saved as the flow file dcide run --domain flow --flow FILE runs.

Nodes: start (where a run starts), question (typed questions to the model), pick (the model picks from a list, by priority, each pick routed to its own node), rule (all, any, not, if-then, at least over the answers so far), set (variables), child (a part of the flow run as a child session), end (the run's result and outcome).

Add a node from the palette: it goes in the middle of the view, wired to the selected node's free port. Drag nodes to move them. Click a port (●) and then a node to wire them; click a port and then empty space to unwire it. The panel on the right edits the selected node's fields (Apply keeps them), or the flow's own when none is selected. Checks lists what would stop the flow running: click one to go to its node.

Try it runs a case through the flow with a model and lights up the path it took, with the probabilities of the answers that chose each edge; the slider steps along it. Open trace… lights up a past run. SVG… and DOT… export the drawing.`
	helpCases = `Cases: the harness files in a folder — cases, eval sets, flows, rubrics, judges and runs — each opened in the editor on the right.

The editor shows a file two ways, kept in step: Form (the file as a tree: select a field, edit it below, Apply; add, duplicate, delete and move fields and list items) and JSON (the text itself). It checks the file as dcide would read it, as you type: a case by its domain, a set's missing cases, a flow's nodes, a rubric's items, a judge's fields. Undo and Redo go back and forth over every change; edits not saved are autosaved, and offered back after a crash. Compare… shows how the file differs from another.

New case makes a case of the domain picked from its template; New set an eval set; New flow a flow, opened in the Flow tab. Examples… copies every domain's starter cases, sets and files in; Ingest… makes a rubric-judge case from an input folder. Run (or a double-click) sets up the Run tab for a case, a set or a run.`
)

// openHarnessFile opens a file given on the command line in the harness
// tab it belongs to: a run folder, a trace, a flow.
func (w *window) openHarnessFile(p string) bool {
	st, err := os.Stat(p)
	if err != nil {
		return false
	}
	switch {
	case st.IsDir() && fileExists(filepath.Join(p, "run.json")):
		w.run.show(p)
		w.selectView(w.run.frame)
	case st.IsDir():
		w.cases.root.Configure(tk.Textvariable(p))
		w.cases.refresh()
		w.selectView(w.cases.frame)
	case strings.EqualFold(filepath.Ext(p), ".jsonl") && strings.Contains(filepath.Base(p), "trace"):
		w.trace.openFile(p)
		w.selectView(w.trace.frame)
	case strings.EqualFold(filepath.Ext(p), ".json"):
		b, err := os.ReadFile(p)
		if err != nil {
			return false
		}
		switch fileKindOf(p, b) {
		case kindFlow:
			w.flow.load(p)
			w.selectView(w.flow.frame)
		case kindJSON:
			return false
		default:
			w.cases.ed.open(p, nil)
			w.selectView(w.cases.frame)
		}
	default:
		return false
	}
	return true
}

// setup is the Run tab as a saved run.
func (r *runView) setup() *session.RunSetup {
	s := &session.RunSetup{Domain: r.domain.Textvariable(), Flags: r.flagValues(), Model: r.model.Textvariable(),
		Set: strings.TrimSpace(r.set.Textvariable()), Out: strings.TrimSpace(r.out.Textvariable()),
		Jobs: max(atoi(r.jobs.Textvariable()), 1), Rerun: checked(r.rerun.Variable())}
	s.Budget, _ = atof(r.budget.Textvariable())
	for _, c := range strings.Split(r.cases.Textvariable(), ";") {
		if c = strings.TrimSpace(c); c != "" {
			if abs, err := filepath.Abs(c); err == nil {
				c = abs
			}
			s.Cases = append(s.Cases, c)
		}
	}
	for _, p := range []*string{&s.Set, &s.Out} {
		if *p != "" {
			if abs, err := filepath.Abs(*p); err == nil {
				*p = abs
			}
		}
	}
	return s
}

// apply fills the Run tab from a saved run.
func (r *runView) apply(s *session.RunSetup) {
	r.setDomain(s.Domain, s.Flags)
	r.cases.Configure(tk.Textvariable(strings.Join(s.Cases, "; ")))
	r.set.Configure(tk.Textvariable(s.Set))
	if s.Model != "" {
		r.model.Configure(tk.Textvariable(s.Model))
	}
	r.out.Configure(tk.Textvariable(s.Out))
	r.jobs.Configure(tk.Textvariable(strconv.Itoa(max(s.Jobs, 1))))
	setCheck(r.rerun, s.Rerun)
	if s.Budget > 0 {
		r.budget.Configure(tk.Textvariable(fmt.Sprint(s.Budget)))
	} else {
		r.budget.Configure(tk.Textvariable(""))
	}
}

func (w *window) saveRunSetup() {
	s := session.Saved{Kind: session.SavedRun, Run: w.run.setup()}
	saveFile("Save run setup", "run"+session.SavedExt, func(path string) {
		if filepath.Ext(path) == "" {
			path += session.SavedExt
		}
		if err := session.WriteSaved(path, s); err != nil {
			w.errorf("saving %s: %v", path, err)
			return
		}
		w.infof("saved the run setup to %s: dcide gui %s opens it again", path, shellQuote(path))
	})
}
