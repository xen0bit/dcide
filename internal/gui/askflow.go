package gui

import (
	"strings"
	"time"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/flow"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/session"
)

// flowInputs are the panel's inputs as a flow run's: the files, then the
// text box.
func (p *inputsPanel) flowInputs() []flow.Input {
	var out []flow.Input
	for _, f := range p.files {
		out = append(out, flow.Input{Path: f.path})
	}
	if src := p.stateSource(); src != nil {
		out = append(out, flow.Input{Name: "text", Text: string(src.Data), Kind: string(src.Kind)})
	}
	return flow.AbsInputs(out)
}

// schemaJSON is the questions as the form has them, as JSON.
func (a *askView) schemaJSON() ([]byte, error) {
	_, obj, err := a.q.questions()
	if err != nil {
		return nil, err
	}
	return session.SchemaJSON(obj)
}

// askName names an ask by its questions.
func askName(names []string) string { return clip(strings.Join(names, ", "), 60) }

// makeFlow opens the Flows tab on a flow of the Ask tab's questions and
// inputs: one Ask node, to add branches to.
func (a *askView) makeFlow() {
	schema, err := a.schemaJSON()
	if err != nil {
		a.w.warnf("make a flow: %v", err)
		return
	}
	qs, _, _ := a.q.questions()
	names := make([]string, len(qs))
	for i, q := range qs {
		names[i] = q.Name
	}
	name := "my-flow"
	if len(names) > 0 {
		name = strings.Join(names[:min(len(names), 2)], "-")
	}
	f := flow.FromQuestions(name, schema, a.in.flowInputs())
	f.Summary = "Made from the Ask tab's questions: add branches to the Ask node, and an End node for each way it can go."
	// The ask ends "done" whatever it answers: branches come next.
	a.w.selectView(a.w.flows.frame)
	a.w.flows.openFlow(f)
	a.w.flows.selectNode("ask")
	a.w.statusRunf("A flow of the Ask tab's questions: add branches to its Ask node (on the right), then ▶ Run")
}

// keepAsk saves an answer in the history, as a run of a one-question flow.
func (a *askView) keepAsk(res *engine.Result, schema []byte, inputs []flow.Input, model string, began time.Time) {
	run := flow.AskRun(askName(res.Names), res, schema, inputs, model, began)
	go func() {
		if err := flow.DefaultHistory().Save(run); err != nil {
			post(func() { a.w.warnf("the answer was not kept in the history: %v", err) })
		}
	}()
}

// showRun puts a past ask back in the Ask tab: its inputs, questions and
// answer.
func (a *askView) showRun(run *flow.Run) {
	var step *flow.Step
	for i := range run.Steps {
		if run.Steps[i].Kind == flow.KindAsk {
			step = &run.Steps[i]
		}
	}
	if step == nil || run.Flow == nil {
		return
	}
	n := run.Flow.Node(step.Node)
	if n == nil {
		return
	}
	qs, ok := a.fill(run.Inputs, n, true)
	if !ok {
		return
	}
	res := &engine.Result{Names: step.AnswerNames(), Answers: map[string]any{}, InputTokens: step.Tokens, Seconds: step.Seconds, Device: run.Model}
	for k, v := range step.AnswerMap() {
		res.Answers[k] = v
	}
	var sources []input.Source
	for _, in := range run.Inputs {
		sources = append(sources, in.Source())
	}
	pic := ""
	if a.in.pictures() == 1 {
		pic = a.in.firstPicture()
	}
	a.last, a.lastErr, a.lastQs, a.lastSrc = res, nil, qs, sources
	a.res.show(res, qs, sources, "from "+run.Started.Local().Format(time.DateTime), pic, a.thresholdValue(), false)
	a.w.statusRunf("The ask of %s, from the history", run.Started.Local().Format(time.DateTime))
}

// fill puts inputs and the questions of the Ask node n in the tab, and
// shows it; together is whether one ask reads them all.
func (a *askView) fill(inputs []flow.Input, n *flow.Node, together bool) ([]prompt.Named, bool) {
	a.w.nb.Select(0)
	a.in.clear()
	a.in.state.set("")
	for _, in := range inputs {
		if in.Path != "" {
			a.in.add(in.Path)
		} else {
			a.in.state.set(in.Text)
		}
	}
	qs, obj, err := n.ParsedQuestions()
	if err != nil {
		a.w.errorf("%v", err)
		return nil, false
	}
	a.q.nb.Select(0)
	a.q.loadSchema(obj)
	a.in.setTogether(together)
	a.in.check()
	a.checkReady()
	return qs, true
}
