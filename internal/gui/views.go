package gui

import (
	tk "modernc.org/tk9.0"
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
		{"Flows", w.flows.frame, helpFlows},
		{"Batch", w.batch.frame, helpBatch},
		{"Transcribe", w.tr.frame, helpTranscribe},
		{"Models", w.models.frame, helpModels},
		{"Settings", w.settings.frame, helpSettings},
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

// showHelp is F1: what the tab shown is for, how its parts fit, and what
// dcide's words mean.
func (w *window) showHelp() {
	cur := w.current()
	for _, v := range w.views() {
		if v.frame.String() != cur {
			continue
		}
		top := tk.Toplevel()
		top.WmTitle("Help: " + v.name)
		box := newTextBox(top.Window, 30, tk.Width(92))
		box.t.TagConfigure("h", tk.Font("TkHeadingFont"))
		box.appendLine(v.name, "h")
		box.appendLine("")
		box.appendLine(v.help)
		box.appendLine("")
		box.appendLine("Words", "h")
		box.appendLine("")
		box.appendLine(glossary)
		box.appendLine("")
		box.appendLine("Keyboard shortcuts", "h")
		box.appendLine("")
		box.appendLine(shortcutsText)
		box.readOnly()
		tk.Grid(box.frame, tk.Row(0), tk.Column(0), tk.Sticky("news"))
		tk.GridRowConfigure(top, 0, tk.Weight(1))
		tk.GridColumnConfigure(top, 0, tk.Weight(1))
		tk.Bind(top, "<Escape>", tk.Command(func() { tk.Destroy(top) }))
		return
	}
	w.showShortcuts()
}

const glossary = `Input     what a question is about: a file (text, a document, a picture, a
          video, a sound) or text typed in. The Ask tab's and the Flows
          tab's Inputs lists hold them.
Question  one typed question: yes/no, choice, score, number, estimate,
          text, date, box or boxes. The model answers each with its
          probabilities.
Flow      questions with branches: Ask nodes ask questions, branches go on
          by the answers, End nodes say how a run ended. Saved as
          NAME.flow.json; run with dcide flow run.
Run       one pass of a flow (or one ask) over inputs: each step's answers
          and the way it went. Every run is kept in the History.
Ending    how a run ended: the End node it reached, such as escalate.
Test set  inputs kept with the ending they should reach, NAME.tests.json
          beside the flow; run with ▶ Run tests or dcide flow test.
Fork      a run started again from one of its steps: the steps before as
          they were, the model asked from there on (or your answers).`

const (
	helpAsk = `Typed questions about text, documents, pictures, video and sound, answered by the decision model with their probabilities. The same as dcide -s SCHEMA FILE.

1. Inputs, on the left: add files (or drop paths with Paste paths), or type text below them.
2. Questions, in the middle: add one per thing to know, and pick its type. Each type answers differently: yes/no gives a probability, choice picks an option, number reads a value, box points at where something is.
3. Ctrl+Enter asks. The answer, on the right, shows every question's answer with its probabilities; on a picture, the boxes it found.

Examples ▸ has a ready question for each type. Every answer is kept in the history (Flows tab ▸ History, with "Every run" ticked).

When the answer should decide what to ask next — is this a refund? then how much? — make a flow from the questions: "Make a flow" under the questions, or File ▸ Make a flow from these questions.`
	helpFlows = `Ask with branches: questions, and what to do with each answer, drawn as a graph. A flow takes inputs, asks the model about them, follows the branches its answers pick, and ends with an ending: approve, escalate, refund. The same as dcide flow run FLOW FILE.

Start from an example in the library on the left (support-triage, grade-memo, check-receipt): open it, then ▶ Run. Its sample inputs are already in the Inputs tab below; the path the run takes lights up, and the Result tab shows each step's answers.

Building: + Ask adds an Ask node, wired from the selected node. Select a node to edit it on the right: an Ask node's questions are the Ask tab's question builder; its branches are picked from its questions — "topic is billing", "total is above 100" — and go to the node picked. "Otherwise" is where it goes when no branch holds. Rule nodes branch on answers already given; Set nodes keep counts and flags; Sub-flow nodes run another flow; End nodes end the run. Drag a port (●) onto a node to wire it. The status at the top right says what would stop the flow running: click it to go there.

Checking: Save as test (Result tab) keeps a run's inputs with the ending it reached. ▶ Run tests (Tests tab) runs them all again, after a change to the flow or the model, and says which now end differently. History lists past runs: Show one, Replay it through the flow as it is now, or Compare two.

Trying the branches: tick "I answer" and you answer each question yourself in a dialog, instead of the model. Fork here and Edit answers… (Result tab) run on from a step, with the model's answers or yours.

Sharing: Copy command gives the dcide flow run command for these inputs; Export saves the drawing as SVG or Graphviz DOT. The HTTP API runs flows too: POST /v1/flows/run.`
	helpBatch      = "The Ask tab's questions over many items (files, a folder, lines, JSON lines, or a file followed as it grows), with each answer listed and filtered. The same as dcide --each."
	helpTranscribe = "What is said in sound and video, written down by the speech model, with each word's time. The same as dcide transcribe."
	helpModels     = "Download the models, load the decision model into a background process (the daemon) so later questions skip loading it, serve it over HTTP, and unload it."
	helpSettings   = "The model, device, folders, theme and the daemon this window uses; kept in the GUI's own settings file, never in the environment."
)
