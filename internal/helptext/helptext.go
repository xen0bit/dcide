// Package helptext is what the window and the web page say a view is for,
// and what dcide's words mean, so the two say the same.
package helptext

const Glossary = `Input     what a question is about: a file (text, a document, a picture, a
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
	Ask = `Typed questions about text, documents, pictures, video and sound, answered by the decision model with their probabilities. The same as dcide -s SCHEMA FILE.

1. Inputs, on the left: add files (or drop paths with Paste paths), or type text below them. Several files are asked about each on its own: select one to see its answer. Pick "together" for one answer about them all, such as two pictures to compare.
2. Questions, in the middle: add one per thing to know, and pick its type. Each type answers differently: yes/no gives a probability, choice picks an option, number reads a value, box points at where something is.
3. Ctrl+Enter asks. The answer, on the right, shows every question's answer with its probabilities; on a picture, the boxes it found.

Examples ▸ has a ready question for each type. Every answer is kept in the history (Flows tab ▸ History, with "Every run" ticked).

When the answer should decide what to ask next — is this a refund? then how much? — make a flow from the questions: "Make a flow" under the questions, or File ▸ Make a flow from these questions.`
	Flows = `Ask with branches: questions, and what to do with each answer, drawn as a graph. A flow takes inputs, asks the model about them, follows the branches its answers pick, and ends with an ending: approve, escalate, refund. The same as dcide flow run FLOW FILE.

Start from an example in the library on the left (support-triage, grade-memo, check-receipt): open it, then ▶ Run. Its sample inputs are already in the Inputs tab below; the path the run takes lights up, and the Result tab shows each step's answers.

Building: + Ask adds an Ask node, wired from the selected node. Select a node to edit it on the right: an Ask node's questions are the Ask tab's question builder; its branches are picked from its questions — "topic is billing", "total is above 100" — and go to the node picked. "Otherwise" is where it goes when no branch holds. Rule nodes branch on answers already given; Set nodes keep counts and flags; Sub-flow nodes run another flow; End nodes end the run. Drag a port (●) onto a node to wire it. The status at the top right says what would stop the flow running: click it to go there.

Several files: each is run over on its own, with the text box beside it, and Aggregate results, beside the graph, charts how they ended and each question's answers, a bar a file. Click a bar for its result; select a file in the Inputs tab for what it holds. Pick "together" to have one run read all the files, each Ask node the ones it names under Reads: a photo and a policy, say. In a run over each file, "item" under Reads is that file.

Checking: Save as test (Result tab) keeps a run's inputs with the ending it reached. ▶ Run tests (Tests tab) runs them all again, after a change to the flow or the model, and says which now end differently. History lists past runs: Show one, Replay it through the flow as it is now, or Compare two.

Trying the branches: tick "I answer" and you answer each question yourself in a dialog, instead of the model. Fork here and Edit answers… (Result tab) run on from a step, with the model's answers or yours.

Sharing: Copy command gives the dcide flow run command for these inputs; Export saves the drawing as SVG or Graphviz DOT. The HTTP API runs flows too: POST /v1/flows/run.`
	Batch      = "The Ask tab's questions over many items (files, a folder, lines, JSON lines, or a file followed as it grows), with each answer listed and filtered. The same as dcide --each."
	Transcribe = "What is said in sound and video, written down by the speech model, with each word's time. The same as dcide transcribe."
	Models     = "Download the models, load the decision model into a background process (the daemon) so later questions skip loading it, serve it over HTTP, and unload it."
	Settings   = "The model, device, folders, theme and the daemon this window uses; kept in the GUI's own settings file, never in the environment."
)

// The web page's own words, where it differs from the window: it lives in
// the daemon, so it neither starts nor stops one, and a browser cannot
// follow a file as it grows.
const (
	WebBatch    = "The Ask tab's questions over many items (files, a folder, lines or JSON lines), with each answer listed and filtered. The same as dcide --each."
	WebModels   = "The model this server holds, and the speech model. When the server was started with --http-allow-model-changes, load another decision model in its place: it is downloaded first when it is not yet, and the server keeps answering this page while it loads. Without it the page shows the models but changes none. Unloading and the default model are the command line's: dcide unload, dcide models use."
	WebSettings = "How this page looks and asks, kept in this browser only; and the server's own settings, which its command line or environment set. The flows, tests, saved asks and history this page keeps live in this browser too: Export keeps them anywhere else."
)
