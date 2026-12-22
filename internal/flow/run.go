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
	"strings"
	"time"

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
	// Set are the variables a set node changed, with their new values.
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
	// Sub is a sub-flow node's run.
	Sub *Run `json:"sub,omitempty"`

	Tokens  int     `json:"tokens,omitempty"`
	Seconds float64 `json:"seconds,omitempty"`
	// Replayed answers came from an earlier run, not the model; Edited
	// ones were changed by hand before a fork.
	Replayed bool `json:"replayed,omitempty"`
	Edited   bool `json:"edited,omitempty"`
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
	Flow    *Flow          `json:"flow"`
	Inputs  []Input        `json:"inputs"`
	Model   string         `json:"model,omitempty"`
	Started time.Time      `json:"started"`
	Seconds float64        `json:"seconds"`
	Steps   []Step         `json:"steps"`
	Ending  string         `json:"ending,omitempty"`
	Vars    map[string]any `json:"vars,omitempty"`
	Error   string         `json:"error,omitempty"`
	Stopped bool           `json:"stopped,omitempty"`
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
	}
	return n
}

// Request is what an ask node asks: its questions about its inputs.
type Request struct {
	Node      string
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
	// Load reads a sub-flow's file (nil: Load).
	Load func(path string) (*Flow, error)
	// Script are steps whose answers are used instead of asking, while
	// the run passes the same nodes in the same order: how a run is
	// replayed or forked. Once the run leaves the script it asks.
	Script []Step
	// OnStep is called with each step as it is taken.
	OnStep func(Step)
	// OnOwnStep is OnStep for the flow's own steps alone: a sub-flow's come
	// with the step that ran it.
	OnOwnStep func(Step)
	// Model names who answers, in the record.
	Model string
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
	run := &Run{ID: NewID(time.Now()), Kind: RunFlow, Name: f.Name, Path: path, Flow: f.Clone(), Inputs: inputs, Model: r.Model, Started: time.Now(), Vars: map[string]any{}}
	k := facts{answers: map[string]map[string]any{}, vars: run.Vars}
	script := r.Script
	// Each input is read once a run, however many nodes ask about it.
	ctx, done := engine.WithReadCache(ctx)
	defer done()
	err := r.walk(ctx, f, path, inputs, run, k, &script, 0)
	run.Seconds = time.Since(run.Started).Seconds()
	if err != nil {
		if ctx.Err() != nil {
			run.Stopped = true
		}
		run.Error = err.Error()
	}
	if len(run.Vars) == 0 {
		run.Vars = nil
	}
	return run
}

// maxDepth bounds sub-flows running sub-flows.
const maxDepth = 8

func (r *Runner) walk(ctx context.Context, f *Flow, path string, inputs []Input, run *Run, k facts, script *[]Step, depth int) error {
	if err := f.Err(); err != nil {
		return err
	}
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
		if len(*script) > 0 {
			if s := (*script)[0]; s.Node == n.ID {
				scripted = &s
				*script = (*script)[1:]
			} else {
				*script = nil
			}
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
		case KindAsk:
			if scripted != nil && len(scripted.Answers) > 0 {
				step.Answers, step.Replayed, step.Edited = scripted.Answers, !scripted.Edited, scripted.Edited
			} else {
				res, err := r.ask(progress.Inside(ctx), *n, inputs)
				if err != nil {
					return fmt.Errorf("%s: %w", n.ID, err)
				}
				step.Tokens = res.InputTokens
				if step.Answers, err = normalize(res); err != nil {
					return fmt.Errorf("%s: %w", n.ID, err)
				}
			}
			k.answers[n.ID] = step.AnswerMap()
		case KindFlow:
			if depth >= maxDepth {
				return fmt.Errorf("%s: sub-flows nest more than %d deep", n.ID, maxDepth)
			}
			subPath := n.Flow
			if !filepath.IsAbs(subPath) && path != "" {
				subPath = filepath.Join(filepath.Dir(path), subPath)
			}
			load := r.Load
			if load == nil {
				load = Load
			}
			sf, err := load(subPath)
			if err != nil {
				return fmt.Errorf("%s: %w", n.ID, err)
			}
			sub := &Run{ID: run.ID + "/" + n.ID, Kind: RunFlow, Name: sf.Name, Path: subPath, Inputs: inputs, Model: r.Model, Started: time.Now(), Vars: map[string]any{}}
			var subScript []Step
			if scripted != nil && scripted.Sub != nil {
				subScript = scripted.Sub.Steps
			}
			sk := facts{answers: map[string]map[string]any{}, vars: sub.Vars}
			err = r.walk(progress.Inside(ctx), sf, subPath, inputs, sub, sk, &subScript, depth+1)
			sub.Seconds = time.Since(sub.Started).Seconds()
			if err != nil {
				return fmt.Errorf("%s (%s): %w", n.ID, sf.Name, err)
			}
			step.Sub = sub
			out := map[string]any{"ending": sub.Ending}
			maps.Copy(out, sub.Vars)
			step.Answers, _ = json.Marshal(out)
			k.answers[n.ID] = out
		case KindEnd:
			step.Ending = n.EndingName()
			run.Ending = step.Ending
			step.Seconds = time.Since(began).Seconds()
			r.record(run, step, depth)
			return nil
		}
		// Where it goes.
		next, took, prob := n.Next, "next", -1.0
		if len(n.Branches) > 0 {
			took = "otherwise"
			for _, b := range n.Branches {
				all, p0 := true, -1.0
				for i, c := range b.When {
					ok, p := c.holds(k, n.ID)
					if i == 0 {
						p0 = p
					}
					if !ok {
						all = false
						break
					}
				}
				if all {
					next, took, prob = b.To, b.Label(), p0
					break
				}
			}
		}
		step.Took, step.Next = took, next
		if prob >= 0 {
			step.Prob = &prob
		}
		step.Seconds = time.Since(began).Seconds()
		r.record(run, step, depth)
		if next == "" {
			return fmt.Errorf("%s: no branch holds and it has no next node", n.ID)
		}
		id = next
	}
}

func (r *Runner) record(run *Run, s Step, depth int) {
	run.Steps = append(run.Steps, s)
	if r.OnStep != nil {
		r.OnStep(s)
	}
	if r.OnOwnStep != nil && depth == 0 {
		r.OnOwnStep(s)
	}
}

func (r *Runner) ask(ctx context.Context, n Node, inputs []Input) (*engine.Result, error) {
	qs, _, err := n.ParsedQuestions()
	if err != nil {
		return nil, err
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, n.Questions); err != nil {
		return nil, err
	}
	req := Request{Node: n.ID, Questions: qs, Schema: compact.Bytes()}
	for _, in := range inputs {
		if in.ReadBy(n.Inputs) {
			req.Sources = append(req.Sources, in.Source())
		}
	}
	if len(req.Sources) == 0 {
		if len(n.Inputs) > 0 {
			return nil, fmt.Errorf("it reads %s, and the run has no such input", strings.Join(n.Inputs, ", "))
		}
		return nil, errors.New("the run has no inputs: add a file or text")
	}
	if r.Ask == nil {
		return nil, errors.New("no model to ask")
	}
	return r.Ask(ctx, req)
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
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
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
