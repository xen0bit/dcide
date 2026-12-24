// Package flow is Ask with branches. A flow is a graph whose ask nodes are
// what the Ask tab composes: typed questions of any kind, asked about the
// run's inputs in one model call. Each node's branches test its answers
// (or earlier ones, or variables) and pick the node that runs next; rule,
// set, sub-flow and end nodes run between them without the model.
//
// A run of a flow over some inputs is a Run: every step, its answers and
// the branch it took. Runs are kept in a History, which the Ask tab's
// single questions share, and replayed or forked from any step. A Suite is
// saved inputs, each with the ending its run should reach.
package flow

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/files"
)

// Node kinds.
const (
	KindStart = "start"
	KindAsk   = "ask"
	KindRule  = "rule"
	KindSet   = "set"
	KindFlow  = "flow"
	KindEach  = "each"
	KindJQ    = "jq"
	KindEnd   = "end"
)

// Kinds are the node kinds, in the order a palette shows them.
var Kinds = []string{KindStart, KindAsk, KindRule, KindSet, KindFlow, KindEach, KindJQ, KindEnd}

// KindHelp says what each kind of node does.
var KindHelp = map[string]string{
	KindStart: "where a run begins",
	KindAsk:   "asks the model typed questions about the inputs, as the Ask tab does, and branches on the answers",
	KindRule:  "branches on answers so far and variables, without asking the model",
	KindSet:   "sets variables, adds to them, or computes them: counters, scores, flags, lists",
	KindFlow:  "runs another flow file on the same inputs and branches on how it ended",
	KindEach:  "runs another flow file once for each file, or each item of a list, and collects what the runs give",
	KindJQ:    "reshapes variables and answers with a jq program: groups, joins, pairs, totals",
	KindEnd:   "ends the run with an ending, such as approve or escalate",
}

// DefaultMaxSteps bounds a run whose flow sets no max_steps: a loop that
// never ends stops there.
const DefaultMaxSteps = 100

// Flow is a flow file, NAME.flow.json.
type Flow struct {
	Name    string `json:"name"`
	Summary string `json:"summary,omitempty"`
	Start   string `json:"start"`
	// MaxSteps stops a run that takes more steps (0: DefaultMaxSteps).
	MaxSteps int    `json:"max_steps,omitempty"`
	Nodes    []Node `json:"nodes"`
	// Inputs are sample inputs to try the flow on, as a test case's are:
	// paths relative to the flow file, or text.
	Inputs []Input `json:"inputs,omitempty"`

	// Params are the variables a run is given when it begins: by the node
	// that runs this flow as a sub-flow, a test case, or --var.
	Params []string `json:"params,omitempty"`
	// Result is an expression, worked out as a run ends: what an each node
	// collects from it, and a sub-flow node's answer "result".
	Result string `json:"result,omitempty"`
	// Outputs are the files a run makes as it ends, by name: a report.
	Outputs map[string]Output `json:"outputs,omitempty"`
	// Files are the files a run takes of a folder it is given: patterns
	// such as "**/*.c", and "!**/test/**" for those it does not. Without
	// one that takes, it takes every text file.
	Files []string `json:"files,omitempty"`

	// Subflows are flows that its nodes run, and those that these run, by
	// the name the nodes give: with them the flow needs no other file. A
	// name is looked up here before it is looked for on disk.
	Subflows map[string]*Flow `json:"subflows,omitempty"`
	// Tests are cases to try the flow on, for one that is shared as one
	// file; else they are in NAME.tests.json.
	Tests []Case `json:"tests,omitempty"`
}

// Output is a file a run makes: a template filled in, or an expression's
// value as JSON.
type Output struct {
	Template Lines  `json:"template,omitempty"`
	Value    string `json:"value,omitempty"`
}

// Lines is text that a flow file can hold as a list of its lines.
type Lines string

// UnmarshalJSON reads text, or a list of lines.
func (l *Lines) UnmarshalJSON(b []byte) error {
	var lines []string
	if json.Unmarshal(b, &lines) == nil {
		*l = Lines(strings.Join(lines, "\n"))
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return errors.New("this is text, or a list of lines")
	}
	*l = Lines(s)
	return nil
}

// MarshalJSON writes one line as text, and more as a list.
func (l Lines) MarshalJSON() ([]byte, error) {
	if s := string(l); !strings.Contains(s, "\n") {
		return json.Marshal(s)
	}
	return json.Marshal(strings.Split(string(l), "\n"))
}

// Node is one node of a flow.
type Node struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	// Title is a label for people; the model never sees it.
	Title string `json:"title,omitempty"`
	// X and Y place the node on the canvas.
	X float64 `json:"x,omitempty"`
	Y float64 `json:"y,omitempty"`

	// Questions are an ask node's: the d1 question object, name to
	// question, exactly as dcide --schema and the Ask tab's JSON take it.
	Questions json.RawMessage `json:"questions,omitempty"`
	// Inputs are the names of the run's inputs an ask node reads; all of
	// them when empty. d1 reads one text a call, so a flow over two texts
	// asks about each in nodes of its own.
	Inputs []string `json:"inputs,omitempty"`

	// Branches are tried in order; the first whose conditions all hold is
	// taken, else Next.
	Branches []Branch `json:"branches,omitempty"`
	Next     string   `json:"next,omitempty"`

	// Let gives variables what expressions work out, once the node has
	// done its own work and before its branches are tried: an ask node's
	// can use its answers. None of a node's sees another's.
	Let map[string]string `json:"let,omitempty"`

	// Set gives variables values; Add adds numbers to them.
	Set map[string]any     `json:"set,omitempty"`
	Add map[string]float64 `json:"add,omitempty"`

	// Flow is the flow a sub-flow or each node runs: a name under the
	// flow's subflows, or a file, relative to this one.
	Flow string `json:"flow,omitempty"`
	// With gives the sub-flow's params values: expressions.
	With map[string]string `json:"with,omitempty"`

	// Over is what an each node runs its flow over: an expression that
	// gives a list. inputs is the run's files; an item with a file is run
	// on that file alone (its window of lines, when it has one), any other
	// on every input.
	Over string `json:"over,omitempty"`
	// As is the param an item is given as (default "item").
	As string `json:"as,omitempty"`
	// Collect is the variable the runs' results are listed in. A run that
	// results in a list adds its items, and one in nil nothing.
	Collect string `json:"collect,omitempty"`
	// OnError is what a run that fails does: OnErrorFail (the default),
	// OnErrorSkip or OnErrorCollect.
	OnError string `json:"on_error,omitempty"`

	// JQ is a jq node's program, given {"vars", "answers", "inputs",
	// "path"}, and Into the variable its one value is kept in.
	JQ   Lines  `json:"jq,omitempty"`
	Into string `json:"into,omitempty"`

	// Ending is how a run that ends at an end node ended (its id when "").
	Ending string `json:"ending,omitempty"`
}

// What an each node does when one of its runs fails: stop there with the
// error; go on without it; or go on, with {"item", "error"} collected.
// Skipped or collected, the node's answers count and list the failures.
const (
	OnErrorFail    = "fail"
	OnErrorSkip    = "skip"
	OnErrorCollect = "collect"
)

// AsName is the param an each node's item is given as.
func (n Node) AsName() string {
	if n.As != "" {
		return n.As
	}
	return "item"
}

// RunsFlow reports whether nodes of a kind run another flow file.
func RunsFlow(kind string) bool { return kind == KindFlow || kind == KindEach }

// Branch is a way out of a node: To, when every condition holds.
type Branch struct {
	When []Cond `json:"when"`
	To   string `json:"to"`
}

// Label is the text of the branch's conditions.
func (b Branch) Label() string {
	if len(b.When) == 0 {
		return "always"
	}
	parts := make([]string, len(b.When))
	for i, c := range b.When {
		parts[i] = c.String()
	}
	return strings.Join(parts, " and ")
}

// Label is the text a node's box shows: its title, else its id.
func (n Node) Label() string {
	if n.Title != "" {
		return n.Title
	}
	return n.ID
}

// EndingName is how a run that ends at n ended.
func (n Node) EndingName() string {
	if n.Ending != "" {
		return n.Ending
	}
	return n.ID
}

// Branches reports whether nodes of a kind take branches.
func Branches(kind string) bool {
	return kind == KindAsk || kind == KindRule || RunsFlow(kind)
}

// Port is one way out of a node: branch i, or Next as PortNext.
type Port struct {
	Index int // the branch, or -1 for Next
	Label string
	To    string
}

// PortNext is Next's index among a node's ports.
const PortNext = -1

// Ports are the node's ways out: its branches, then next (labelled
// "otherwise" after branches). An end node has none.
func (n Node) Ports() []Port {
	if n.Kind == KindEnd {
		return nil
	}
	var out []Port
	if Branches(n.Kind) {
		for i, b := range n.Branches {
			out = append(out, Port{Index: i, Label: b.Label(), To: b.To})
		}
	}
	label := "next"
	if len(out) > 0 {
		label = "otherwise"
	}
	return append(out, Port{Index: PortNext, Label: label, To: n.Next})
}

// SetTarget points port i (or PortNext) at a node.
func (n *Node) SetTarget(i int, to string) {
	if i == PortNext || i >= len(n.Branches) {
		n.Next = to
		return
	}
	n.Branches[i].To = to
}

// Node is the node called id, or nil.
func (f *Flow) Node(id string) *Node {
	for i := range f.Nodes {
		if f.Nodes[i].ID == id {
			return &f.Nodes[i]
		}
	}
	return nil
}

// Endings are the endings of the flow's end nodes, in order.
func (f *Flow) Endings() []string {
	var out []string
	seen := map[string]bool{}
	for _, n := range f.Nodes {
		if n.Kind == KindEnd && !seen[n.EndingName()] {
			seen[n.EndingName()] = true
			out = append(out, n.EndingName())
		}
	}
	return out
}

// ParsedQuestions are an ask node's questions, parsed: in order, and as
// written.
func (n Node) ParsedQuestions() ([]prompt.Named, prompt.Object, error) {
	if len(bytes.TrimSpace(n.Questions)) == 0 {
		return nil, nil, errors.New("no questions")
	}
	v, err := prompt.DecodeOrdered(n.Questions)
	if err != nil {
		return nil, nil, fmt.Errorf("the questions are not JSON: %w", err)
	}
	qs, err := prompt.ParseQuestions(v)
	if err != nil {
		return nil, nil, err
	}
	o, _ := v.(prompt.Object)
	return qs, o, nil
}

// QuestionTypes are an ask node's questions by name, with their type as
// conditions see it (an estimate is "estimate"), and each choice's options
// or score's levels; nil when they do not parse.
func (n Node) QuestionTypes() []QuestionType {
	qs, _, err := n.ParsedQuestions()
	if err != nil {
		return nil
	}
	out := make([]QuestionType, len(qs))
	for i, q := range qs {
		t := QuestionType{Name: q.Name, Type: q.Question.Type, Text: q.Question.Instructions}
		if q.Question.Estimate != nil {
			t.Type = "estimate"
		}
		for _, o := range q.Question.Options {
			t.Values = append(t.Values, o.Name)
		}
		t.Values = append(t.Values, q.Question.Levels...)
		if t.Type == prompt.Noul {
			t.Values = []string{"yes", "no"}
		}
		t.Multiple = q.Question.Multiple
		out[i] = t
	}
	return out
}

// QuestionType is what conditions on a question can test.
type QuestionType struct {
	Name, Type, Text string
	// Values are a choice's options, a score's levels, yes and no.
	Values   []string
	Multiple bool
}

// Issue is one thing wrong with a flow, at a node when Node is not "".
type Issue struct {
	Node    string `json:"node,omitempty"`
	Message string `json:"message"`
	// Warning is an issue that does not stop a run.
	Warning bool `json:"warning,omitempty"`
}

func (i Issue) String() string {
	s := i.Message
	if i.Node != "" {
		s = i.Node + ": " + s
	}
	if i.Warning {
		s = "warning: " + s
	}
	return s
}

// Check lists what is wrong with the flow and those embedded in it; a flow
// with an issue that is not a warning does not run. The files it runs are
// not looked at: CheckFiles does that.
func (f *Flow) Check() []Issue { return f.checkAll("", nil) }

// checkOwn is Check of the flow alone.
func (f *Flow) checkOwn() []Issue {
	var out []Issue
	bad := func(node, format string, args ...any) {
		out = append(out, Issue{Node: node, Message: fmt.Sprintf(format, args...)})
	}
	warn := func(node, format string, args ...any) {
		out = append(out, Issue{Node: node, Message: fmt.Sprintf(format, args...), Warning: true})
	}
	if strings.TrimSpace(f.Name) == "" {
		bad("", "the flow has no name")
	}
	if f.MaxSteps < 0 {
		bad("", "max_steps is 0 (the default, %d) or more", DefaultMaxSteps)
	}
	for _, p := range f.Files {
		if err := files.CheckPattern(strings.TrimPrefix(p, "!")); err != nil {
			bad("", "files: %v", err)
		}
	}
	seen := map[string]bool{}
	for _, n := range f.Nodes {
		if strings.TrimSpace(n.ID) == "" || strings.ContainsAny(n.ID, `./\ `) {
			bad(n.ID, "a node's id is a word without spaces, dots or slashes, not %q", n.ID)
		}
		if seen[n.ID] {
			bad(n.ID, "two nodes share this id")
		}
		seen[n.ID] = true
	}
	if s := f.Node(f.Start); s == nil || s.Kind != KindStart {
		bad("", "add a start node: runs begin there")
	}
	starts := 0
	for _, n := range f.Nodes {
		if n.Kind == KindStart {
			starts++
		}
	}
	if starts > 1 {
		bad("", "a flow has one start node, not %d", starts)
	}
	// What each ask node asks, for the conditions that test it.
	asked := map[string][]QuestionType{}
	for _, n := range f.Nodes {
		if n.Kind == KindAsk {
			asked[n.ID] = n.QuestionTypes()
		}
	}
	vars := f.VarNames()
	f.checkExprs(asked, vars, bad)
	for _, n := range f.Nodes {
		for _, p := range n.Ports() {
			if p.To != "" && f.Node(p.To) == nil {
				bad(n.ID, "%q goes to %q, which is no node", p.Label, p.To)
			}
			if p.To == n.ID && n.Kind != KindSet && n.Kind != KindJQ {
				warn(n.ID, "%q goes back to the node itself", p.Label)
			}
		}
		if !Branches(n.Kind) && len(n.Branches) > 0 {
			bad(n.ID, "a %s node has no branches; it goes on to next", n.Kind)
		}
		switch n.Kind {
		case KindStart, KindSet, KindJQ:
			if n.Kind == KindJQ && !validVar(n.Into) {
				bad(n.ID, "say which variable the program's value goes into: a word of letters, digits and _, not %q", n.Into)
			}
			if n.Next == "" {
				bad(n.ID, "connect it to the node that runs next")
			}
			if n.Kind == KindSet && len(n.Set)+len(n.Add)+len(n.Let) == 0 {
				warn(n.ID, "it sets nothing")
			}
			for name := range n.Set {
				if !validVar(name) {
					bad(n.ID, "%q is not a variable name: a word of letters, digits and _", name)
				}
			}
			for name := range n.Add {
				if !validVar(name) {
					bad(n.ID, "%q is not a variable name: a word of letters, digits and _", name)
				}
			}
		case KindAsk:
			qs, _, err := n.ParsedQuestions()
			if err != nil {
				bad(n.ID, "questions: %v", err)
			} else if len(qs) == 0 {
				bad(n.ID, "add a question")
			}
			for _, in := range n.Inputs {
				if len(f.Inputs) > 0 && !strings.EqualFold(in, ItemName) && !hasInput(f.Inputs, in) {
					warn(n.ID, "it reads an input named %q, which the flow's sample inputs do not have", in)
				}
			}
		case KindFlow, KindEach:
			if strings.TrimSpace(n.Flow) == "" {
				bad(n.ID, "pick the flow file it runs")
			}
			if n.Kind == KindEach {
				if strings.TrimSpace(n.Over) == "" {
					bad(n.ID, "say what it runs over: inputs, for the run's files, or a list such as vars.findings")
				}
				if !validVar(n.AsName()) {
					bad(n.ID, "%q is not a variable name: a word of letters, digits and _", n.As)
				}
				if n.Collect != "" && !validVar(n.Collect) {
					bad(n.ID, "%q is not a variable name: a word of letters, digits and _", n.Collect)
				}
				if n.OnError == OnErrorSkip && !f.readsFailures(n.ID) {
					warn(n.ID, "it goes on without the items that fail, and nothing in the flow says how many did: put answers.%s.failed in a branch or a report", n.ID)
				}
				if !slices.Contains([]string{"", OnErrorFail, OnErrorSkip, OnErrorCollect}, n.OnError) {
					bad(n.ID, "on_error is fail, skip or collect, not %q", n.OnError)
				}
			}
		case KindEnd:
			if len(n.Branches) > 0 || n.Next != "" {
				bad(n.ID, "an end node goes nowhere")
			}
		case KindRule:
			if len(n.Branches) == 0 {
				warn(n.ID, "a rule without branches always goes on to next")
			}
		default:
			bad(n.ID, "no node kind %q; the kinds are %s", n.Kind, strings.Join(Kinds, ", "))
		}
		if Branches(n.Kind) {
			for i, b := range n.Branches {
				if b.To == "" {
					bad(n.ID, "branch %d (%s) goes nowhere: connect it", i+1, b.Label())
				}
				for _, c := range b.When {
					if msg := checkCond(f, n, c, asked); msg != "" {
						bad(n.ID, "branch %d: %s", i+1, msg)
						continue
					}
					for _, msg := range warnCond(f, n, b, c, asked, vars) {
						warn(n.ID, "branch %d: %s", i+1, msg)
					}
				}
			}
			if n.Next == "" {
				if len(n.Branches) == 0 {
					bad(n.ID, "connect it to the node that runs next")
				} else {
					warn(n.ID, "when no branch holds there is no next node, and the run stops there with an error")
				}
			}
		}
	}
	// Nodes no path reaches.
	reached := map[string]bool{}
	var walk func(id string)
	walk = func(id string) {
		n := f.Node(id)
		if n == nil || reached[id] {
			return
		}
		reached[id] = true
		for _, p := range n.Ports() {
			walk(p.To)
		}
	}
	walk(f.Start)
	for _, n := range f.Nodes {
		if !reached[n.ID] && f.Node(f.Start) != nil {
			warn(n.ID, "no path from the start reaches this node")
		}
	}
	if len(f.Tests) > 0 {
		if err := (&Suite{Cases: f.Tests}).check(); err != nil {
			bad("", "tests: %v", err)
		}
	}
	if len(f.Nodes) > 0 && len(f.Endings()) == 0 {
		bad("", "add an end node: a run ends there, with its ending")
	}
	return out
}

func hasInput(ins []Input, name string) bool {
	for _, in := range ins {
		if in.Label() == name || path.Base(in.Label()) == name {
			return true
		}
	}
	return false
}

func validVar(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// Err is the flow's issues that are not warnings, or nil.
func (f *Flow) Err() error {
	var msgs []string
	for _, i := range f.Check() {
		if !i.Warning {
			msgs = append(msgs, i.String())
		}
	}
	if len(msgs) == 0 {
		return nil
	}
	return errors.New(strings.Join(msgs, "; "))
}

// Parse reads a flow file's bytes strictly.
func Parse(b []byte) (*Flow, error) {
	var f Flow
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, err
	}
	return &f, nil
}

// Load reads a flow file, without checking it.
func Load(path string) (*Flow, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f, err := Parse(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return f, nil
}

// LoadChecked reads a flow file and refuses one that would not run.
func LoadChecked(path string) (*Flow, error) {
	f, err := Load(path)
	if err != nil {
		return nil, err
	}
	if err := f.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return f, nil
}

// Marshal is the flow as stable, indented JSON, as files keep it.
func (f *Flow) Marshal() ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(f); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Save writes the flow to path.
func (f *Flow) Save(path string) error {
	b, err := f.Marshal()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// Clone is a deep copy of the flow.
func (f *Flow) Clone() *Flow {
	b, err := json.Marshal(f)
	if err != nil {
		return nil
	}
	var out Flow
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return &out
}

// New is a flow to start from: a start, one yes-or-no question, and an end
// for each answer.
func New(name string) *Flow {
	return &Flow{
		Name: name, Start: "start",
		Nodes: []Node{
			{ID: "start", Kind: KindStart, Next: "ask", X: 40, Y: 120},
			{ID: "ask", Kind: KindAsk, Title: "Ask", X: 240, Y: 110,
				Questions: json.RawMessage(`{"ok": {"type": "noul", "instructions": "Is this what it should be?"}}`),
				Branches:  []Branch{{When: []Cond{{Ref: "ok", Is: "yes"}}, To: "yes"}}, Next: "no"},
			{ID: "yes", Kind: KindEnd, Ending: "yes", X: 480, Y: 60},
			{ID: "no", Kind: KindEnd, Ending: "no", X: 480, Y: 200},
		},
	}
}

// FromQuestions is a flow of one ask node: questions as the Ask tab has
// them, asked once, ending "done". It is how an ask becomes a flow, and how
// an ask is kept in the history.
func FromQuestions(name string, schema []byte, inputs []Input) *Flow {
	return &Flow{
		Name: name, Start: "start", Inputs: inputs,
		Nodes: []Node{
			{ID: "start", Kind: KindStart, Next: "ask", X: 40, Y: 120},
			{ID: "ask", Kind: KindAsk, Title: name, Questions: json.RawMessage(schema), Next: "done", X: 240, Y: 110},
			{ID: "done", Kind: KindEnd, Ending: "done", X: 480, Y: 120},
		},
	}
}

// AskRun is an ask - questions answered once - as a run of the flow
// FromQuestions makes of them, which is how the history keeps it.
func AskRun(name string, res *engine.Result, schema []byte, inputs []Input, model string, began time.Time) *Run {
	answers, err := res.MarshalAnswers()
	if err != nil {
		answers = []byte("{}")
	}
	return &Run{
		ID: NewID(began), Kind: RunAsk, Name: name, Flow: FromQuestions(name, schema, inputs), Inputs: inputs, Model: model,
		Started: began, Seconds: time.Since(began).Seconds(), Ending: "done",
		Steps: []Step{
			{Node: "start", Kind: KindStart, Took: "next", Next: "ask"},
			{Node: "ask", Kind: KindAsk, Title: name, Answers: json.RawMessage(bytes.TrimSpace(answers)), Took: "next", Next: "done", Tokens: res.InputTokens, Seconds: res.Seconds},
			{Node: "done", Kind: KindEnd, Ending: "done"},
		},
	}
}

// NewID is an id for a new node of a kind that no node has yet.
func (f *Flow) NewID(kind string) string {
	id := kind
	for i := 2; f.Node(id) != nil; i++ {
		id = fmt.Sprintf("%s%d", kind, i)
	}
	return id
}

// Rename gives node from the id to, following it in every edge.
func (f *Flow) Rename(from, to string) error {
	if from == to {
		return nil
	}
	if f.Node(to) != nil {
		return fmt.Errorf("another node is %q", to)
	}
	n := f.Node(from)
	if n == nil {
		return fmt.Errorf("no node %q", from)
	}
	n.ID = to
	for i := range f.Nodes {
		m := &f.Nodes[i]
		if m.Next == from {
			m.Next = to
		}
		for j := range m.Branches {
			b := &m.Branches[j]
			if b.To == from {
				b.To = to
			}
			for k := range b.When {
				c := &b.When[k]
				if node, rest, ok := strings.Cut(c.Ref, "."); ok && node == from {
					c.Ref = to + "." + rest
				} else if c.Answered != nil && !ok && c.Ref == from {
					c.Ref = to
				}
			}
		}
	}
	if f.Start == from {
		f.Start = to
	}
	f.renameExprs(from, to)
	return nil
}

// Remove deletes a node and every edge to it.
func (f *Flow) Remove(id string) {
	out := f.Nodes[:0]
	for _, n := range f.Nodes {
		if n.ID != id {
			out = append(out, n)
		}
	}
	f.Nodes = out
	for i := range f.Nodes {
		n := &f.Nodes[i]
		if n.Next == id {
			n.Next = ""
		}
		for j := range n.Branches {
			if n.Branches[j].To == id {
				n.Branches[j].To = ""
			}
		}
	}
	if f.Start == id {
		f.Start = ""
	}
}
