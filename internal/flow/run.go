package flow

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/progress"
)

// Input is one of a run's inputs: a file, or text given inline.
type Input struct {
	// Name is how ask nodes' inputs lists name it (default: the file's
	// base name, or "text").
	Name string `json:"name,omitempty"`
	Path string `json:"path,omitempty"`
	Text string `json:"text,omitempty"`
	// Data are the bytes of an input given whole, as the HTTP API takes a
	// picture (base64 in JSON).
	Data []byte `json:"data,omitempty"`
	// Kind is what the input is read as: auto (default), text, json,
	// image, video or audio.
	Kind string `json:"kind,omitempty"`
	// Item says this is the file a run over each file is about, which ask
	// nodes can also name as ItemName.
	Item bool `json:"item,omitempty"`
	// Window is the lines of a text that are read, from and to, counted
	// from 1: an each node's run over part of a file.
	Window *[2]int `json:"window,omitempty"`
	// Chars is the characters that are read, from and to, counted from 1:
	// said beside Window when a line too long for the model is cut.
	Chars *[2]int `json:"chars,omitempty"`
}

// Label is the input's name.
func (in Input) Label() string {
	switch {
	case in.Name != "":
		return in.Name
	case in.Path != "":
		return filepath.Base(in.Path)
	}
	return "text"
}

// Resolve is the input with a relative path made relative to dir.
func (in Input) Resolve(dir string) Input {
	if in.Path != "" && !filepath.IsAbs(in.Path) && dir != "" {
		in.Path = filepath.Join(dir, in.Path)
	}
	return in
}

// Source is the input as engine.Job reads it.
func (in Input) Source() input.Source {
	src := input.Source{Name: in.Label(), Path: in.Path}
	switch {
	case in.Path != "":
	case in.Data != nil:
		src.Data = in.Data
	default:
		src.Data = []byte(in.Text)
	}
	if k, err := input.ParseKind(in.Kind); err == nil {
		src.Kind = k
	}
	return src
}

// Step is one node a run passed through.
type Step struct {
	Node  string `json:"node"`
	Kind  string `json:"kind"`
	Title string `json:"title,omitempty"`
	// Answers are an ask node's answers, by question, in order; a sub-flow
	// node's are its ending and variables.
	Answers json.RawMessage `json:"answers,omitempty"`
	// Questions are what an ask node asked, when its questions have
	// templates in them: filled in.
	Questions json.RawMessage `json:"questions,omitempty"`
	// Set are the variables the node changed, with their new values.
	Set map[string]any `json:"set,omitempty"`
	// Took is the label of the branch taken ("otherwise" or "next" for
	// Next), and Next the node it went to.
	Took string `json:"took,omitempty"`
	Next string `json:"next,omitempty"`
	// Prob is the probability behind the branch taken, when its first
	// condition tests an answer that has one.
	Prob *float64 `json:"prob,omitempty"`
	// Ending is an end node's.
	Ending string `json:"ending,omitempty"`
	// Missed are the branches tried before the one taken, and the
	// condition each failed on.
	Missed []Miss `json:"missed,omitempty"`
	// Sub is a sub-flow node's run, and Runs an each node's.
	Sub  *Run   `json:"sub,omitempty"`
	Runs []*Run `json:"runs,omitempty"`
	// Error is why a step that runs flows did not finish: Sub and Runs are
	// then as far as it got, and replaying the run goes on from there.
	Error string `json:"error,omitempty"`

	Tokens  int     `json:"tokens,omitempty"`
	Seconds float64 `json:"seconds,omitempty"`
	// Replayed answers came from an earlier run, not the model; Edited
	// ones were changed by hand before a fork.
	Replayed bool `json:"replayed,omitempty"`
	Edited   bool `json:"edited,omitempty"`
	// Fixed answers were given by a test case.
	Fixed bool `json:"fixed,omitempty"`
}

// Miss is a branch that was not taken: the condition that failed, and what
// there was instead.
type Miss struct {
	Branch int    `json:"branch"`
	To     string `json:"to"`
	Cond   string `json:"when"`
	Got    string `json:"got"`
}

// AnswerMap is the step's answers, decoded.
func (s Step) AnswerMap() map[string]any {
	if len(s.Answers) == 0 {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(s.Answers, &m) != nil {
		return nil
	}
	return m
}

// AnswerNames are the step's answers' names, in order.
func (s Step) AnswerNames() []string {
	v, err := prompt.DecodeOrdered(s.Answers)
	if err != nil {
		return nil
	}
	o, _ := v.(prompt.Object)
	out := make([]string, len(o))
	for i, m := range o {
		out[i] = m.Key
	}
	return out
}

// Run kinds.
const (
	RunFlow = "flow"
	RunAsk  = "ask"
)

// Run is one pass of a flow over its inputs.
type Run struct {
	ID   string `json:"id"`
	Kind string `json:"kind"` // RunFlow, or RunAsk for the Ask tab's
	// Name is the flow's; Path its file, when it has one.
	Name string `json:"name"`
	Path string `json:"path,omitempty"`
	// Flow is the flow as it ran.
	Flow    *Flow          `json:"flow,omitempty"`
	Inputs  []Input        `json:"inputs"`
	Model   string         `json:"model,omitempty"`
	Started time.Time      `json:"started"`
	Seconds float64        `json:"seconds"`
	Steps   []Step         `json:"steps"`
	Ending  string         `json:"ending,omitempty"`
	Vars    map[string]any `json:"vars,omitempty"`
	// Base is the folder its files are named from, as Runner.Base was: a
	// replay names them the same.
	Base string `json:"base,omitempty"`
	// Given are the variables the run began with.
	Given map[string]any `json:"given,omitempty"`
	// Item is what an each node made this run over.
	Item any `json:"item,omitempty"`
	// Result is what the flow's result expression gave, and Outputs the
	// files it made, by name.
	Result  any               `json:"result,omitempty"`
	Outputs map[string]string `json:"outputs,omitempty"`
	Error   string            `json:"error,omitempty"`
	Stopped bool              `json:"stopped,omitempty"`
	// Warnings are what to know of the ending: items an each node went on
	// without.
	Warnings []string `json:"warnings,omitempty"`
	// Parent is the run this one was forked or replayed from, at step
	// ForkStep (counted from 1).
	Parent   string `json:"parent,omitempty"`
	ForkStep int    `json:"fork_step,omitempty"`
	// Test is the test case this run was, in a suite.
	Test string `json:"test,omitempty"`
	// Batch is shared by the runs made together, one for each file.
	Batch string `json:"batch,omitempty"`
}

// PathIDs are the nodes the run passed, in order.
func (r *Run) PathIDs() []string {
	out := make([]string, len(r.Steps))
	for i, s := range r.Steps {
		out[i] = s.Node
	}
	return out
}

// Outcome is the run's ending, or why it has none.
func (r *Run) Outcome() string {
	switch {
	case r.Stopped:
		return "stopped"
	case r.Error != "":
		return "error"
	}
	return r.Ending
}

// Tokens are the input tokens the run's questions took.
func (r *Run) Tokens() int {
	n := 0
	for _, s := range r.Steps {
		n += s.Tokens
		if s.Sub != nil {
			n += s.Sub.Tokens()
		}
		for _, sub := range s.Runs {
			n += sub.Tokens()
		}
	}
	return n
}

// Request is what an ask node asks: its questions about its inputs.
type Request struct {
	Node string
	// At is where the node is: its id, after those of the nodes that run
	// the flow it is in ("review/scan").
	At        string
	Questions []prompt.Named
	// Schema is the questions as written, which a daemon is sent.
	Schema  []byte
	Sources []input.Source
}

// AskFunc answers a request: the model, the daemon, or a person.
type AskFunc func(ctx context.Context, r Request) (*engine.Result, error)

// Runner runs flows.
type Runner struct {
	Ask AskFunc
	// Load reads the file of a sub-flow that is not embedded (nil: Load;
	// NotGiven for a flow that has no file).
	Load func(path string) (*Flow, error)
	// Script are steps whose answers are used instead of asking, while
	// the run passes the same nodes in the same order: how a run is
	// replayed or forked. Once the run leaves the script it asks.
	Script []Step
	// Vars are variables the run begins with: its flow's params.
	Vars map[string]any
	// Fixed answers are used instead of asking, by where the node is
	// ("scan", or "review/scan" in the flow that node review runs): an
	// object of question to answer, or a list of them, a time it is asked.
	Fixed map[string]any
	// Base is the folder that files are named from in expressions and
	// findings; one outside it is named from the folder all share.
	Base string
	// Input is how inputs are read when expressions look at their text.
	Input input.Options
	// MaxItems bounds what an each node runs over (0: no bound).
	MaxItems int
	// OnCheckpoint is called now and then during a long each node, with
	// the run so far, to be kept in case the program ends.
	OnCheckpoint func(*Run)
	// OnStep is called with each step as it is taken, a sub-flow's too; the
	// steps of an each node's runs come with its own.
	OnStep func(Step)
	// OnOwnStep is OnStep for the flow's own steps alone: a sub-flow's come
	// with the step that ran it.
	OnOwnStep func(Step)
	// Model names who answers, in the record.
	Model string
	// Answers reports whether who answers does so for a type of question
	// (nil: any). A flow that asks one it does not is refused before it runs.
	Answers func(typ string) bool
	// Tokens is the most tokens who answers reads at once, questions and
	// all, which long files are cut to fit (0: not known).
	Tokens int
}

// NewID is a run id: the time, and a few random letters.
func NewID(t time.Time) string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return t.Format("20060102-150405") + "-" + hex.EncodeToString(b[:])
}

// Run runs f over inputs; path is the flow's file ("" for none), whose
// folder relative sub-flow paths are read from. The run is returned
// whether it ended, failed or was stopped.
func (r *Runner) Run(ctx context.Context, f *Flow, path string, inputs []Input) *Run {
	inputs, _, folders := f.takeFolders(inputs)
	run := &Run{ID: NewID(time.Now()), Kind: RunFlow, Name: f.Name, Path: path, Flow: f.Slim(), Inputs: inputs, Model: r.Model, Started: time.Now(), Vars: map[string]any{}, Given: r.Vars, Base: r.Base}
	// Each input is read once a run, however many nodes ask about it.
	ctx, done := engine.WithReadCache(ctx)
	defer done()
	w := &walker{r: r, ctx: ctx, e: newEvaluator(ctx), texts: map[string]*inputText{}, flows: map[string]*Flow{}, checked: map[string]bool{}, asked: map[string]int{}, top: run, saved: time.Now()}
	err := f.Err()
	if err == nil {
		err = folders
	}
	root := &scope{f: f, path: path, key: path}
	if err == nil {
		var given any
		if given, err = jsonValue(r.Vars); err == nil {
			if m, ok := given.(map[string]any); ok {
				maps.Copy(run.Vars, m)
			}
			if len(r.Script) == 0 {
				if err = w.complete(f, path); err == nil {
					err = w.answerable(root, "", 0)
				}
			}
		}
		if err == nil {
			err = w.walk(ctx, w.frame(root, inputs, run, append([]Step(nil), r.Script...), nil))
		}
	}
	run.Seconds = time.Since(run.Started).Seconds()
	if err != nil {
		if ctx.Err() != nil {
			run.Stopped = true
		}
		run.Error = err.Error()
	}
	run.Warnings = append(run.itemsFailed(), w.warnings...)
	if len(run.Vars) == 0 {
		run.Vars = nil
	}
	return run
}

// maxDepth bounds sub-flows running sub-flows.
const maxDepth = 8

// checkpointEvery is how often a long run is handed to OnCheckpoint.
const checkpointEvery = 10 * time.Second

// Stops is an error of an ask that ends the run, whatever an each node
// does with the runs that fail.
type Stops interface{ StopsRun() }

// stopping is an error made one of those.
type stopping struct{ error }

func (stopping) StopsRun()       {}
func (e stopping) Unwrap() error { return e.error }

// askError is an ask's error as an each node takes it. An input that cannot
// be read, or is too long, or of a kind the model does not read, is that
// item's own trouble; anything else is the model's or the machine's, which
// the next item would meet too.
func askError(err error) error {
	var in *engine.InputError
	if errors.As(err, &in) || errors.Is(err, d1.ErrUnsupported) || errors.Is(err, d1.ErrTooLong) || stopsRun(err) {
		return err
	}
	return stopping{err}
}

// cannotAnswer is what is wrong with asking node at the questions qs, or
// nil.
func (r *Runner) cannotAnswer(at string, qs []prompt.Named) error {
	if r.Answers == nil {
		return nil
	}
	for _, q := range qs {
		if !r.Answers(q.Question.Type) {
			model := r.Model
			if model == "" {
				model = "the model"
			}
			return stopping{fmt.Errorf("%s does not answer %s questions, and %s asks one (%s): run the flow with a model that does", model, q.Question.Type, at, q.Name)}
		}
	}
	return nil
}

// complete finds the flows that f runs and that are nowhere to be found,
// before anything is asked.
func (w *walker) complete(f *Flow, path string) error {
	var errs []string
	for _, n := range f.Needs(path, w.read) {
		var m *MissingError
		if errors.As(n.Err, &m) {
			errs = append(errs, n.At+": "+n.Err.Error())
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(errs, "; "))
}

// answerable finds a question the model does not answer in f or a flow it
// runs, before anything is asked. What is wrong with a flow it runs is left
// for the run to say.
func (w *walker) answerable(s *scope, at string, depth int) error {
	if w.r.Answers == nil || depth > maxDepth {
		return nil
	}
	for i := range s.f.Nodes {
		n := &s.f.Nodes[i]
		switch {
		case n.Kind == KindAsk:
			if _, fixed := w.r.Fixed[at+n.ID]; fixed {
				continue
			}
			qs, _, err := n.ParsedQuestions()
			if err != nil {
				continue
			}
			if err := w.r.cannotAnswer(at+n.ID, qs); err != nil {
				return err
			}
		case RunsFlow(n.Kind):
			if sub, err := w.load(s, n, depth); err == nil {
				if err := w.answerable(sub, at+n.ID+"/", depth+1); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// itemsFailed says, for each each node of the run, how many of its items
// failed, when some did and the run went on.
func (r *Run) itemsFailed() []string {
	type tally struct {
		failed, count int
		first         string
	}
	var order []string
	at := map[string]*tally{}
	var walk func(r *Run, in string)
	walk = func(r *Run, in string) {
		for _, s := range r.Steps {
			if s.Sub != nil {
				walk(s.Sub, in+s.Node+"/")
			}
			for _, sub := range s.Runs {
				t := at[in+s.Node]
				if t == nil {
					t = &tally{}
					at[in+s.Node] = t
					order = append(order, in+s.Node)
				}
				t.count++
				if sub.Error != "" {
					if t.failed++; t.first == "" {
						t.first = sub.ItemName() + ": " + clipText(sub.Error, 200)
					}
				}
				walk(sub, in+s.Node+"/")
			}
		}
	}
	walk(r, "")
	var out []string
	for _, n := range order {
		if t := at[n]; t.failed > 0 {
			out = append(out, fmt.Sprintf("%s: %d of %d items failed (%s)", n, t.failed, t.count, t.first))
		}
	}
	return out
}

func stopsRun(err error) bool {
	var s Stops
	return errors.As(err, &s)
}

// walker runs one run, its sub-flows' too.
type walker struct {
	r     *Runner
	ctx   context.Context
	e     *evaluator
	texts map[string]*inputText
	// warnings are what the run did other than its flow says.
	warnings []string
	flows    map[string]*Flow // read, by path
	checked  map[string]bool
	asked    map[string]int // asks answered with fixed answers, by place
	top      *Run
	saved    time.Time
}

// frame is a flow being walked: the run's, or a sub-flow's within it.
type frame struct {
	f      *Flow
	in     *scope
	inputs []Input
	run    *Run
	k      facts
	script []Step
	depth  int
	// at is where its nodes are: "review/" in the flow that node review
	// runs, "" in the run's own.
	at string
	// each says the frame is inside an each node's run.
	each bool
}

func (w *walker) frame(s *scope, inputs []Input, run *Run, script []Step, in *frame) *frame {
	fr := &frame{f: s.f, in: s, inputs: inputs, run: run, script: script}
	if in != nil {
		fr.depth, fr.each = in.depth+1, in.each
	}
	fr.k = facts{answers: map[string]map[string]any{}, vars: run.Vars, inputs: inputRecords(inputs, w.r.Base)}
	return fr
}

func (w *walker) walk(ctx context.Context, fr *frame) error {
	f, run, k := fr.f, fr.run, &fr.k
	limit := f.MaxSteps
	if limit == 0 {
		limit = DefaultMaxSteps
	}
	id := f.Start
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(run.Steps) >= limit {
			return fmt.Errorf("stopped after %d steps, the flow's max_steps: does it loop?", limit)
		}
		n := f.Node(id)
		if n == nil {
			return fmt.Errorf("no node %q", id)
		}
		step := Step{Node: n.ID, Kind: n.Kind, Title: n.Title}
		began := time.Now()
		label := n.Title
		if label == "" {
			label = n.ID
		}
		progress.Count(ctx, "step", len(run.Steps), 0, label)
		// The script's step for this node, while the run follows it.
		var scripted *Step
		if len(fr.script) > 0 {
			if s := fr.script[0]; s.Node == n.ID {
				scripted = &s
				fr.script = fr.script[1:]
			} else {
				fr.script = nil
			}
		}
		k.path = append(k.path, n.ID)
		w.focus(fr)
		// broken records a step that ran flows before it failed, so that
		// the run can be taken up again from there.
		broken := func(err error) error {
			step.Error, step.Seconds = err.Error(), time.Since(began).Seconds()
			w.record(fr, step)
			return fmt.Errorf("%s: %w", n.ID, err)
		}
		switch n.Kind {
		case KindStart, KindRule:
		case KindSet:
			step.Set = map[string]any{}
			for _, name := range sortedKeys(n.Set) {
				k.vars[name] = n.Set[name]
				step.Set[name] = n.Set[name]
			}
			for _, name := range sortedKeys(n.Add) {
				cur, _ := toNum(k.vars[name])
				k.vars[name] = cur + n.Add[name]
				step.Set[name] = k.vars[name]
			}
		case KindJQ:
			v, err := w.e.jq(string(n.JQ), *k)
			if err != nil {
				return fmt.Errorf("%s: %w", n.ID, err)
			}
			k.vars[n.Into] = v
			step.Set = map[string]any{n.Into: v}
		case KindAsk:
			if scripted != nil && len(scripted.Answers) > 0 {
				step.Answers, step.Questions, step.Replayed, step.Edited = scripted.Answers, scripted.Questions, !scripted.Edited, scripted.Edited
			} else if err := w.ask(progress.Inside(ctx), fr, *n, &step); err != nil {
				return fmt.Errorf("%s: %w", n.ID, err)
			}
			k.answers[n.ID] = step.AnswerMap()
		case KindFlow:
			sub, err := w.load(fr.in, n, fr.depth)
			if err != nil {
				return fmt.Errorf("%s: %w", n.ID, err)
			}
			vars, err := w.with(fr, n)
			if err != nil {
				return fmt.Errorf("%s: %w", n.ID, err)
			}
			var script []Step
			if scripted != nil && scripted.Sub != nil {
				script = scripted.Sub.Steps
			}
			sf := sub.f
			ran, err := w.sub(progress.Inside(ctx), fr, n, sub, run.ID+"/"+n.ID, fr.inputs, vars, script, false)
			step.Sub = ran
			if err != nil {
				return broken(fmt.Errorf("%s: %w", sf.Name, err))
			}
			out := map[string]any{"ending": ran.Ending}
			if sf.Result != "" {
				out["result"] = ran.Result
			}
			maps.Copy(out, ran.Vars)
			step.Answers, _ = json.Marshal(out)
			k.answers[n.ID] = out
		case KindEach:
			if err := w.each(ctx, fr, n, &step, scripted); err != nil {
				return broken(err)
			}
			k.answers[n.ID] = step.AnswerMap()
		case KindEnd:
			step.Ending = n.EndingName()
			run.Ending, k.ending = step.Ending, step.Ending
			step.Seconds = time.Since(began).Seconds()
			w.record(fr, step)
			return w.finish(fr)
		}
		w.focus(fr)
		if err := w.let(fr, n, &step); err != nil {
			return fmt.Errorf("%s: %w", n.ID, err)
		}
		// Where it goes.
		next, took, prob := n.Next, "next", -1.0
		if len(n.Branches) > 0 {
			took = "otherwise"
		}
		for i, b := range n.Branches {
			all, p0 := true, -1.0
			for j, c := range b.When {
				ok, p, got, err := w.e.evalCond(c, *k, n.ID)
				if err != nil {
					return fmt.Errorf("%s: branch %d: %w", n.ID, i+1, err)
				}
				if j == 0 {
					p0 = p
				}
				if !ok {
					all = false
					step.Missed = append(step.Missed, Miss{Branch: i + 1, To: b.To, Cond: c.String(), Got: got})
					break
				}
			}
			if all {
				next, took, prob = b.To, b.Label(), p0
				break
			}
		}
		step.Took, step.Next = took, next
		if prob >= 0 {
			step.Prob = &prob
		}
		step.Seconds = time.Since(began).Seconds()
		w.record(fr, step)
		if next == "" {
			return fmt.Errorf("%s: no branch holds and it has no next node", n.ID)
		}
		id = next
	}
}

// focus has the evaluator read the texts of fr's inputs.
func (w *walker) focus(fr *frame) {
	w.e.text = func(name string) (*inputText, int, int, error) {
		in, err := w.find(fr, name)
		if err != nil {
			return nil, 0, 0, err
		}
		t, err := w.inputText(in)
		if err != nil {
			return nil, 0, 0, err
		}
		from, to := t.span(in)
		return t, from, to, nil
	}
	w.e.pieces = func(item any, size, over int) ([]any, error) {
		most := w.r.Tokens
		if most <= 0 {
			most = unknownTokens
		}
		return w.pieces(fr, item, size, over, most), nil
	}
}

// let works out a node's variables: each from what was known before any.
func (w *walker) let(fr *frame, n *Node, step *Step) error {
	if len(n.Let) == 0 {
		return nil
	}
	vals := map[string]any{}
	for _, name := range sortedKeys(n.Let) {
		v, err := w.e.eval(n.Let[name], fr.k, nil)
		if err != nil {
			return fmt.Errorf("let %s: %w", name, err)
		}
		vals[name] = v
	}
	if step.Set == nil {
		step.Set = map[string]any{}
	}
	maps.Copy(fr.k.vars, vals)
	maps.Copy(step.Set, vals)
	return nil
}

// with is what a node gives the flow it runs.
func (w *walker) with(fr *frame, n *Node) (map[string]any, error) {
	out := map[string]any{}
	for _, name := range sortedKeys(n.With) {
		v, err := w.e.eval(n.With[name], fr.k, nil)
		if err != nil {
			return nil, fmt.Errorf("with %s: %w", name, err)
		}
		out[name] = v
	}
	return out, nil
}

// load is the flow that node n of s runs, read and checked once a run.
func (w *walker) load(s *scope, n *Node, depth int) (*scope, error) {
	if depth >= maxDepth {
		return nil, fmt.Errorf("sub-flows nest more than %d deep", maxDepth)
	}
	// Embedded ones were checked with the flow they are in.
	return s.find(n.Flow, func(p string) (*Flow, error) {
		f, err := w.read(p)
		if err == nil && !w.checked[p] {
			err = f.Err()
			w.checked[p] = err == nil
		}
		return f, err
	})
}

// read is a flow file, read once a run.
func (w *walker) read(p string) (*Flow, error) {
	if f := w.flows[p]; f != nil {
		return f, nil
	}
	load := w.r.Load
	if load == nil {
		load = Load
	}
	f, err := load(p)
	if err != nil {
		return nil, err
	}
	w.flows[p] = f
	return f, nil
}

// sub runs flow s for node n. The run is returned with its error too.
func (w *walker) sub(ctx context.Context, in *frame, n *Node, s *scope, id string, inputs []Input, vars map[string]any, script []Step, each bool) (*Run, error) {
	run := &Run{ID: id, Kind: RunFlow, Name: s.f.Name, Path: s.file(), Inputs: inputs, Model: w.r.Model, Started: time.Now(), Vars: vars}
	fr := w.frame(s, inputs, run, script, in)
	fr.at, fr.each = in.at+n.ID+"/", in.each || each
	if fr.each {
		// Which they were: what they say is in the run's own, once.
		run.Inputs = slices.Clone(inputs)
		for i := range run.Inputs {
			run.Inputs[i].Name = inputs[i].Label()
			run.Inputs[i].Text, run.Inputs[i].Data = "", nil
		}
	}
	err := w.walk(ctx, fr)
	run.Seconds = time.Since(run.Started).Seconds()
	if err != nil {
		run.Error, run.Stopped = err.Error(), ctx.Err() != nil
	}
	return run, err
}

// finish works out a run's result and outputs, once it has ended.
func (w *walker) finish(fr *frame) error {
	w.focus(fr)
	if fr.f.Result != "" {
		v, err := w.e.eval(fr.f.Result, fr.k, nil)
		if err != nil {
			return fmt.Errorf("result: %w", err)
		}
		fr.run.Result = v
	}
	if fr.depth > 0 || len(fr.f.Outputs) == 0 {
		return nil
	}
	fr.run.Outputs = map[string]string{}
	for _, name := range sortedKeys(fr.f.Outputs) {
		o := fr.f.Outputs[name]
		if o.Value == "" {
			s, err := w.e.render(string(o.Template), fr.k)
			if err != nil {
				return fmt.Errorf("output %s: %w", name, err)
			}
			fr.run.Outputs[name] = s
			continue
		}
		v, err := w.e.eval(o.Value, fr.k, nil)
		if err != nil {
			return fmt.Errorf("output %s: %w", name, err)
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(v); err != nil {
			return fmt.Errorf("output %s: %w", name, err)
		}
		fr.run.Outputs[name] = b.String()
	}
	return nil
}

func (w *walker) record(fr *frame, s Step) {
	fr.run.Steps = append(fr.run.Steps, s)
	if w.r.OnStep != nil && !fr.each {
		w.r.OnStep(s)
	}
	if w.r.OnOwnStep != nil && fr.depth == 0 {
		w.r.OnOwnStep(s)
	}
}

// checkpoint hands the run so far to OnCheckpoint, now and then: with step,
// which is still under way.
func (w *walker) checkpoint(fr *frame, step Step) {
	if w.r.OnCheckpoint == nil || fr.depth > 0 || time.Since(w.saved) < checkpointEvery {
		return
	}
	w.saved = time.Now()
	run := *w.top
	step.Error = "under way"
	run.Steps = append(append([]Step(nil), run.Steps...), step)
	run.Stopped, run.Error, run.Seconds = true, "under way", time.Since(run.Started).Seconds()
	w.r.OnCheckpoint(&run)
}

// ask has an ask node's questions answered, into step.
func (w *walker) ask(ctx context.Context, fr *frame, n Node, step *Step) error {
	raw := n.Questions
	if isTemplate(string(raw)) {
		v, err := prompt.DecodeOrdered(raw)
		if err != nil {
			return err
		}
		if v, err = mapQuestionText(v, func(s string) (string, error) { return w.e.render(s, fr.k) }); err != nil {
			return fmt.Errorf("questions: %w", err)
		}
		s, err := prompt.PythonJSON(v, -1)
		if err != nil {
			return err
		}
		raw = json.RawMessage(s)
		n.Questions, step.Questions = raw, raw
	}
	qs, _, err := n.ParsedQuestions()
	if err != nil {
		return err
	}
	at := fr.at + n.ID
	if fixed, ok := w.r.Fixed[at]; ok {
		step.Answers, err = fixedAnswers(qs, fixed, w.asked[at])
		w.asked[at]++
		step.Fixed = true
		return err
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return err
	}
	req := Request{Node: n.ID, At: at, Questions: qs, Schema: compact.Bytes()}
	shift := 0
	for _, in := range fr.inputs {
		if !in.ReadBy(n.Inputs) {
			continue
		}
		src := in.Source()
		if in.Window != nil || in.Chars != nil {
			t, err := w.inputText(in)
			if err != nil {
				return err
			}
			src.Path, src.Kind = "", input.Text
			from, to := t.span(in)
			src.Data = []byte(string(t.text[from:to]))
			shift = t.line(from) - 1
		}
		req.Sources = append(req.Sources, src)
	}
	if len(req.Sources) == 0 {
		if len(n.Inputs) > 0 {
			return fmt.Errorf("it reads %s, and the run has no such input", strings.Join(n.Inputs, ", "))
		}
		return errors.New("the run has no inputs: add a file or text")
	}
	if w.r.Ask == nil {
		return stopping{errors.New("no model to ask")}
	}
	if err := w.r.cannotAnswer(at, qs); err != nil {
		return err
	}
	res, err := w.r.Ask(ctx, req)
	if err != nil {
		return askError(longHint(err, fr.each))
	}
	if shift > 0 {
		shiftLines(res.Answers, shift)
	}
	step.Tokens = res.InputTokens
	step.Answers, err = normalize(res)
	return err
}

// shiftLines counts answers' lines from the start of the file a window was
// cut from.
func shiftLines(answers map[string]any, by int) {
	for _, a := range answers {
		m, ok := a.(map[string]any)
		if !ok {
			continue
		}
		if from, to, ok := linesOf(m); ok {
			m["lines"] = []any{from + float64(by), to + float64(by)}
		}
	}
}

// normalize is a result's answers as ordered JSON, whatever types the model
// gave them in.
func normalize(res *engine.Result) (json.RawMessage, error) {
	b, err := res.MarshalAnswers()
	if err != nil {
		return nil, err
	}
	return json.RawMessage(bytes.TrimSpace(b)), nil
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

// Fork is a script that replays run's steps before step (counted from 1)
// and asks from there on; with answers, step's answers are those instead,
// and the run goes on from them.
func Fork(run *Run, step int, answers json.RawMessage) ([]Step, error) {
	if step < 1 || step > len(run.Steps) {
		return nil, fmt.Errorf("the run has steps 1 to %d, not %d", len(run.Steps), step)
	}
	if answers == nil {
		return append([]Step(nil), run.Steps[:step-1]...), nil
	}
	if run.Steps[step-1].Kind != KindAsk {
		return nil, fmt.Errorf("step %d is a %s node, which has no answers to edit", step, run.Steps[step-1].Kind)
	}
	var obj map[string]any
	if err := json.Unmarshal(answers, &obj); err != nil {
		return nil, fmt.Errorf("the answers are not a JSON object: %w", err)
	}
	s := append([]Step(nil), run.Steps[:step]...)
	s[step-1].Answers, s[step-1].Edited = answers, true
	return s, nil
}

// ResolveInputs makes the inputs' relative paths relative to dir.
func ResolveInputs(ins []Input, dir string) []Input {
	out := make([]Input, len(ins))
	for i, in := range ins {
		out[i] = in.Resolve(dir)
	}
	return out
}

// InputsFromArgs are inputs from the command line's: paths, or "-" for
// text from stdin; name=PATH names one.
func InputsFromArgs(args []string, stdin func() ([]byte, error)) ([]Input, error) {
	var out []Input
	for _, a := range args {
		name := ""
		if n, p, ok := strings.Cut(a, "="); ok && n != "" && !strings.ContainsAny(n, `/\`) {
			if _, err := os.Stat(a); err != nil {
				name, a = n, p
			}
		}
		if a == "-" {
			b, err := stdin()
			if err != nil {
				return nil, err
			}
			out = append(out, Input{Name: name, Text: string(b)})
			continue
		}
		if _, err := os.Stat(a); err != nil {
			return nil, err
		}
		out = append(out, Input{Name: name, Path: a})
	}
	return out, nil
}
