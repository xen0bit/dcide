// Package flow is a domain defined by a file rather than by code: a graph
// of nodes that the window's Flow tab draws and edits. Question and pick
// nodes ask the model; set, rule, child and end nodes run on their own
// between them. A run walks the graph from its start node, keeping what the
// model answered in variables that later nodes show, test and route on.
package flow

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/xen0bit/dcide/internal/harness"
)

// Node kinds.
const (
	KindStart    = "start"
	KindQuestion = "question"
	KindPick     = "pick"
	KindRule     = "rule"
	KindSet      = "set"
	KindChild    = "child"
	KindEnd      = "end"
)

// Kinds are every node kind, in the order a palette shows them.
var Kinds = []string{KindStart, KindQuestion, KindPick, KindRule, KindSet, KindChild, KindEnd}

// Ports of the kinds that branch.
const (
	PortNext = "next"
	PortYes  = "yes"
	PortNo   = "no"
)

// Option is one of a pick node's fixed choices.
type Option struct {
	Key  string `json:"key"`
	Text string `json:"text"`
	// Priority: lower stays when the pick has too many choices.
	Priority int `json:"priority,omitempty"`
}

// Node is one node of a flow.
type Node struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	// Title is a label for people; the model never sees it.
	Title string `json:"title,omitempty"`
	// X and Y place the node on the Flow tab's canvas.
	X float64 `json:"x,omitempty"`
	Y float64 `json:"y,omitempty"`

	// Next is where a node goes on; a rule's are Yes and No.
	Next string `json:"next,omitempty"`
	Yes  string `json:"yes,omitempty"`
	No   string `json:"no,omitempty"`

	// Task is what a question or pick node tells the model the work is.
	Task string `json:"task,omitempty"`
	// Show are the paths of the state the model reads (input.x, vars.y);
	// all of input and vars when empty.
	Show []string `json:"show,omitempty"`
	// Questions are a question node's, by id.
	Questions harness.Questions `json:"questions,omitempty"`
	// Store is the variable that keeps a node's answers or result; the
	// node's id when empty.
	Store string `json:"store,omitempty"`

	// Instructions are a pick's question.
	Instructions string   `json:"instructions,omitempty"`
	Options      []Option `json:"options,omitempty"`
	// From is a path to a list of choices: strings, or {key, text}.
	From  string `json:"from,omitempty"`
	Limit int    `json:"limit,omitempty"`
	// Routes send a picked key to its own node; others go to Next.
	Routes map[string]string `json:"routes,omitempty"`

	// Rule is a rule node's test; its leaves are paths, true when the value
	// there is true, a number at or over Threshold, or a non-empty string,
	// or path=value for equality.
	Rule      *harness.Rule `json:"rule,omitempty"`
	Threshold *float64      `json:"threshold,omitempty"`

	// Set assigns JSON values to variables; Add adds numbers to them;
	// Copy copies a path's value into a variable.
	Set  map[string]json.RawMessage `json:"set,omitempty"`
	Add  map[string]float64         `json:"add,omitempty"`
	Copy map[string]string          `json:"copy,omitempty"`

	// Flow is the start node a child node runs as a child session; Input
	// is the path whose value is the child's input, all of input when "".
	Flow  string `json:"flow,omitempty"`
	Input string `json:"input,omitempty"`

	// Outcome are the variables an end node reports; all when empty.
	Outcome []string `json:"outcome,omitempty"`
	// Result names how a run ended at an end node, such as "escalated".
	Result string `json:"result,omitempty"`
}

// File is a flow file.
type File struct {
	Domain  string         `json:"domain"`
	Name    string         `json:"name"`
	Version string         `json:"version,omitempty"`
	Summary string         `json:"summary,omitempty"`
	Start   string         `json:"start"`
	Limits  harness.Limits `json:"limits"`
	Nodes   []Node         `json:"nodes"`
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

// Node is the node called id, or nil.
func (f *File) Node(id string) *Node {
	for i := range f.Nodes {
		if f.Nodes[i].ID == id {
			return &f.Nodes[i]
		}
	}
	return nil
}

// Edges are a node's ports and where they go, sorted by port.
func (n Node) Edges() [][2]string {
	var out [][2]string
	add := func(port, to string) {
		if to != "" {
			out = append(out, [2]string{port, to})
		}
	}
	switch n.Kind {
	case KindRule:
		add(PortYes, n.Yes)
		add(PortNo, n.No)
	case KindEnd:
	default:
		add(PortNext, n.Next)
	}
	keys := make([]string, 0, len(n.Routes))
	for k := range n.Routes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		add(k, n.Routes[k])
	}
	return out
}

// Ports are the out ports a node of its kind has, without pick routes.
func (n Node) Ports() []string {
	switch n.Kind {
	case KindRule:
		return []string{PortYes, PortNo}
	case KindEnd:
		return nil
	}
	return []string{PortNext}
}

// StoreName is the variable a node keeps its result in.
func (n Node) StoreName() string {
	if n.Store != "" {
		return n.Store
	}
	return n.ID
}

func validPath(p string) bool {
	if p == "" {
		return false
	}
	root, _, _ := strings.Cut(p, ".")
	return root == "input" || root == "vars"
}

func leafPath(leaf string) string {
	p, _, _ := strings.Cut(leaf, "=")
	return strings.TrimSpace(p)
}

// Check lists what is wrong with the flow; a flow with an issue that is not
// a warning does not run.
func (f *File) Check() []Issue {
	var out []Issue
	bad := func(node, format string, args ...any) {
		out = append(out, Issue{Node: node, Message: fmt.Sprintf(format, args...)})
	}
	warn := func(node, format string, args ...any) {
		out = append(out, Issue{Node: node, Message: fmt.Sprintf(format, args...), Warning: true})
	}
	if f.Domain != "" && f.Domain != Name {
		bad("", `a flow file's domain is "flow", not %q`, f.Domain)
	}
	if strings.TrimSpace(f.Name) == "" {
		bad("", "a flow has a name")
	}
	if f.Limits.WindowShare <= 0 || f.Limits.WindowShare > 1 {
		bad("", "limits.windowShare is above 0 and at most 1")
	}
	if f.Limits.Steps < 0 {
		bad("", "limits.steps is 0 (no limit) or more")
	}
	seen := map[string]bool{}
	for _, n := range f.Nodes {
		if strings.TrimSpace(n.ID) == "" || strings.ContainsAny(n.ID, `/\ `) {
			bad(n.ID, "a node's id is a word without spaces or slashes, not %q", n.ID)
		}
		if seen[n.ID] {
			bad(n.ID, "two nodes share this id")
		}
		seen[n.ID] = true
	}
	if s := f.Node(f.Start); s == nil || s.Kind != KindStart {
		bad("", "start names no start node: %q", f.Start)
	}
	known := func(n Node, port, to string) {
		if to != "" && f.Node(to) == nil {
			bad(n.ID, "its %s port goes to %q, which is no node", port, to)
		}
	}
	for _, n := range f.Nodes {
		for _, e := range n.Edges() {
			known(n, e[0], e[1])
		}
		switch n.Kind {
		case KindStart:
			if n.Next == "" {
				bad(n.ID, "a start node goes on to a node")
			}
			if n.Input != "" {
				bad(n.ID, "a start node takes its input from the case or a child node")
			}
		case KindQuestion:
			if len(n.Questions) == 0 {
				bad(n.ID, "a question node asks at least one question")
			}
			ids := map[string]bool{}
			for _, q := range n.Questions {
				if ids[q.ID] || q.ID == "" {
					bad(n.ID, "question ids are not empty and differ: %q", q.ID)
				}
				ids[q.ID] = true
				if err := q.Question.Check(); err != nil {
					bad(n.ID, "question %s: %v", q.ID, err)
				}
			}
			if n.Next == "" {
				bad(n.ID, "a question node goes on to a node")
			}
		case KindPick:
			if len(n.Options) == 0 && n.From == "" {
				bad(n.ID, "a pick has options, or a path to take them from")
			}
			if n.From != "" && !validPath(n.From) {
				bad(n.ID, "from is a path under input or vars, not %q", n.From)
			}
			keys := map[string]bool{}
			for _, o := range n.Options {
				if o.Key == "" || o.Text == "" || keys[o.Key] {
					bad(n.ID, "an option has a key of its own and a text: %q", o.Key)
				}
				keys[o.Key] = true
			}
			if n.Limit == 1 {
				bad(n.ID, "a pick shows at least two choices")
			}
			if n.Next == "" && len(n.Routes) == 0 {
				bad(n.ID, "a pick goes on to a node")
			}
			if n.Next == "" && len(n.Options) > 0 {
				for _, o := range n.Options {
					if n.Routes[o.Key] == "" {
						warn(n.ID, "option %s has no route and the pick no next; the run ends there", o.Key)
					}
				}
			}
		case KindRule:
			if n.Rule == nil {
				bad(n.ID, "a rule node has a rule")
			} else {
				for _, l := range n.Rule.Leaves() {
					if !validPath(leafPath(l)) {
						bad(n.ID, "a rule's leaf is a path under input or vars, not %q", l)
					}
				}
			}
			if n.Yes == "" || n.No == "" {
				bad(n.ID, "a rule node goes on by yes and by no")
			}
			if t := n.Threshold; t != nil && (*t < 0 || *t > 1) {
				bad(n.ID, "the threshold is from 0 to 1")
			}
		case KindSet:
			if len(n.Set)+len(n.Add)+len(n.Copy) == 0 {
				warn(n.ID, "a set node that sets nothing")
			}
			for v, p := range n.Copy {
				if !validPath(p) {
					bad(n.ID, "copy %s: %q is not a path under input or vars", v, p)
				}
			}
			if n.Next == "" {
				bad(n.ID, "a set node goes on to a node")
			}
		case KindChild:
			if s := f.Node(n.Flow); s == nil || s.Kind != KindStart {
				bad(n.ID, "a child node runs a start node, not %q", n.Flow)
			}
			if n.Input != "" && !validPath(n.Input) {
				bad(n.ID, "input is a path under input or vars, not %q", n.Input)
			}
			if n.Next == "" {
				bad(n.ID, "a child node goes on to a node")
			}
		case KindEnd:
		default:
			bad(n.ID, "no node kind %q; the kinds are %s", n.Kind, strings.Join(Kinds, ", "))
		}
		for _, p := range n.Show {
			if !validPath(p) {
				bad(n.ID, "show: %q is not a path under input or vars", p)
			}
		}
	}
	// Nodes no start reaches.
	reached := map[string]bool{}
	var walk func(id string)
	walk = func(id string) {
		if reached[id] {
			return
		}
		n := f.Node(id)
		if n == nil {
			return
		}
		reached[id] = true
		for _, e := range n.Edges() {
			walk(e[1])
		}
		if n.Kind == KindChild {
			walk(n.Flow)
		}
	}
	walk(f.Start)
	for _, n := range f.Nodes {
		if !reached[n.ID] {
			warn(n.ID, "no path from the start node reaches this node")
		}
	}
	return out
}

// Err is the flow's first issue that is not a warning, or nil.
func (f *File) Err() error {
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
func Parse(b []byte) (*File, error) {
	var f File
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, err
	}
	return &f, nil
}

// Load reads and checks a flow file.
func Load(path string) (*File, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f, err := Parse(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := f.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return f, nil
}

// New is a small flow to start from: a question, a rule on its answer, and
// two ends.
func New(name string) *File {
	th := 0.5
	return &File{
		Domain: Name, Name: name, Version: "1", Start: "start",
		Limits: harness.Limits{Steps: 20, WindowShare: 0.9},
		Nodes: []Node{
			{ID: "start", Kind: KindStart, Next: "ask", X: 60, Y: 120},
			{ID: "ask", Kind: KindQuestion, Task: "Read the input.", Next: "decide", X: 240, Y: 120,
				Questions: harness.Questions{{ID: "ok", Question: harness.BoolQuestion("Does the input do what it should?", "It does.", "It does not.")}}},
			{ID: "decide", Kind: KindRule, Rule: &harness.Rule{Kind: harness.RuleLeaf, Leaf: "vars.ask.ok"}, Threshold: &th, Yes: "pass", No: "fail", X: 420, Y: 120},
			{ID: "pass", Kind: KindEnd, Result: "pass", X: 600, Y: 60},
			{ID: "fail", Kind: KindEnd, Result: "fail", X: 600, Y: 180},
		},
	}
}

// Marshal is the flow as stable, indented JSON, as editors save it.
func (f *File) Marshal() ([]byte, error) {
	b, err := harness.MarshalJSON(f)
	if err != nil {
		return nil, err
	}
	return indent(b), nil
}

// Path utilities over the state's input and vars.

func get(root map[string]any, path string) (any, bool) {
	parts := strings.Split(path, ".")
	var cur any = root
	for _, p := range parts {
		switch c := cur.(type) {
		case map[string]any:
			v, ok := c[p]
			if !ok {
				return nil, false
			}
			cur = v
		case []any:
			i, err := strconv.Atoi(p)
			if err != nil || i < 0 || i >= len(c) {
				return nil, false
			}
			cur = c[i]
		default:
			return nil, false
		}
	}
	return cur, true
}

func clone(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}
