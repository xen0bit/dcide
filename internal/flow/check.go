package flow

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xen0bit/dcide/internal/d1/prompt"
)

// eachAnswers are an each node's: how many runs it made, how many failed,
// how many results it collected, how the runs ended, and the failures.
var eachAnswers = []string{"count", "failed", "collected", "endings", "errors"}

// answerFields are what a question's answer has, by its type.
var answerFields = map[string][]string{
	prompt.Noul:   {"noul"},
	prompt.Choice: {"choice", "choices", "confidence", "probabilities"},
	prompt.Score:  {"score", "confidence", "probabilities", "legend"},
	prompt.Number: {"number", "text", "unit", "span", "lines", "path", "found"},
	"estimate":    {"number", "interval", "unit"},
	prompt.Text:   {"text", "span", "lines", "path", "found"},
	prompt.Date:   {"date", "text", "span", "lines", "path", "found"},
	prompt.Box:    {"box", "found", "confidence"},
	prompt.Boxes:  {"boxes", "count", "at_least", "presence"},
}

// site is an expression, or a template of them, somewhere in a flow.
type site struct {
	node string // "" for the flow's own
	what string // as a person would find it: "let severity"
	src  string
	tmpl bool
	set  func(string)
}

// sites are every expression of the flow, but its conditions' and
// questions'.
func (f *Flow) sites() []site {
	var out []site
	exprs := func(node, what string, m map[string]string) {
		for _, k := range sortedKeys(m) {
			out = append(out, site{node: node, what: what + " " + k, src: m[k], set: func(s string) { m[k] = s }})
		}
	}
	for i := range f.Nodes {
		n := &f.Nodes[i]
		exprs(n.ID, "let", n.Let)
		if RunsFlow(n.Kind) {
			exprs(n.ID, "with", n.With)
		}
		if n.Kind == KindEach && strings.TrimSpace(n.Over) != "" {
			out = append(out, site{node: n.ID, what: "over", src: n.Over, set: func(s string) { n.Over = s }})
		}
		for bi := range n.Branches {
			for ci := range n.Branches[bi].When {
				if c := &n.Branches[bi].When[ci]; c.Expr != "" {
					out = append(out, site{node: n.ID, what: fmt.Sprintf("branch %d", bi+1), src: c.Expr, set: func(s string) { c.Expr = s }})
				}
			}
		}
	}
	if f.Result != "" {
		out = append(out, site{what: "result", src: f.Result, set: func(s string) { f.Result = s }})
	}
	for _, name := range sortedKeys(f.Outputs) {
		o := f.Outputs[name]
		if o.Value != "" {
			out = append(out, site{what: "output " + name, src: o.Value, set: func(s string) { o.Value = s; f.Outputs[name] = o }})
		} else {
			out = append(out, site{what: "output " + name, src: string(o.Template), tmpl: true, set: func(s string) { o.Template = Lines(s); f.Outputs[name] = o }})
		}
	}
	return out
}

// VarNames are the variables a flow gives values, sorted.
func (f *Flow) VarNames() []string {
	seen := map[string]bool{}
	for _, p := range f.Params {
		seen[p] = true
	}
	for _, n := range f.Nodes {
		for k := range n.Set {
			seen[k] = true
		}
		for k := range n.Add {
			seen[k] = true
		}
		for k := range n.Let {
			seen[k] = true
		}
		if n.Kind == KindEach && n.Collect != "" {
			seen[n.Collect] = true
		}
		if n.Kind == KindJQ && n.Into != "" {
			seen[n.Into] = true
		}
	}
	return sortedKeys(seen)
}

// checkExprs checks every expression and template of the flow, and what
// else has names of variables or files.
func (f *Flow) checkExprs(asked map[string][]QuestionType, vars []string, bad func(node, format string, args ...any)) {
	e := newEvaluator(context.Background())
	check := func(node, what, src string, names []string) {
		if _, err := e.compile(src, names...); err != nil {
			bad(node, "%s: %v", what, err)
			return
		}
		refs, err := exprRefs(src)
		if err != nil {
			bad(node, "%s: %v", what, err)
			return
		}
		for _, r := range refs {
			if msg := f.checkRef(r, asked, vars); msg != "" {
				bad(node, "%s: %s", what, msg)
			}
		}
	}
	template := func(node, what, tmpl string) {
		if err := tmplExprs(tmpl, func(src string, names []string) { check(node, what, src, names) }); err != nil {
			bad(node, "%s: %v", what, err)
		}
	}
	for _, p := range f.Params {
		if !validVar(p) {
			bad("", "param %q is not a variable name: a word of letters, digits and _", p)
		}
	}
	for _, name := range sortedKeys(f.Outputs) {
		o := f.Outputs[name]
		if !validOutput(name) {
			bad("", "output %q: name a file, or one in a folder below: report.md, out/findings.json", name)
		}
		if (o.Template == "") == (strings.TrimSpace(o.Value) == "") {
			bad("", "output %s: give it a template or a value, one of them", name)
		}
	}
	for _, s := range f.sites() {
		if s.tmpl {
			template(s.node, s.what, s.src)
		} else {
			check(s.node, s.what, s.src, nil)
		}
	}
	for _, n := range f.Nodes {
		for k := range n.Let {
			if !validVar(k) {
				bad(n.ID, "%q is not a variable name: a word of letters, digits and _", k)
			}
		}
		if len(n.Let) > 0 && (n.Kind == KindStart || n.Kind == KindEnd) {
			bad(n.ID, "a %s node has no let: put it on the node before, or a set node", n.Kind)
		}
		if n.Kind == KindJQ {
			q, _, err := jqCompile(string(n.JQ))
			if err != nil {
				bad(n.ID, "%v", err)
				continue
			}
			refs, wrong := jqRefs(q)
			for _, w := range wrong {
				bad(n.ID, "jq: the program's input has no .%s: it has .%s", w, strings.Join(jqInput, ", ."))
			}
			for _, r := range refs {
				if msg := f.checkRef(r, asked, vars); msg != "" {
					bad(n.ID, "jq: %s", msg)
				}
			}
		}
		if n.Kind == KindAsk && isTemplate(string(n.Questions)) {
			if v, err := prompt.DecodeOrdered(n.Questions); err == nil {
				_, _ = mapQuestionText(v, func(s string) (string, error) {
					template(n.ID, "questions", s)
					return s, nil
				})
			}
		}
	}
}

func validOutput(name string) bool {
	return name != "" && name != "." && filepath.IsLocal(name) && !strings.ContainsAny(name, "\\:") && !strings.HasSuffix(name, "/")
}

// checkRef says what is wrong with something an expression names, or "".
func (f *Flow) checkRef(r exprRef, asked map[string][]QuestionType, vars []string) string {
	if r.root == "vars" {
		if !slices.Contains(vars, r.names[0]) {
			msg := fmt.Sprintf("nothing gives the variable %s a value", r.names[0])
			if len(vars) > 0 {
				msg += " (there are " + strings.Join(vars, ", ") + ")"
			}
			return msg + "; name it in params if a run is given it"
		}
		return ""
	}
	n := f.Node(r.names[0])
	if n == nil {
		return fmt.Sprintf("no node %q", r.names[0])
	}
	if r.root == "visited" {
		return ""
	}
	name := ""
	if len(r.names) > 1 {
		name = r.names[1]
	}
	switch n.Kind {
	case KindAsk:
		qs := asked[n.ID]
		if qs == nil || name == "" {
			return ""
		}
		for _, q := range qs {
			if q.Name != name {
				continue
			}
			if fields := answerFields[q.Type]; len(r.names) > 2 && r.names[2] != "type" && !slices.Contains(fields, r.names[2]) {
				return fmt.Sprintf("answers.%s.%s has no %s: a %s answer has %s", n.ID, name, r.names[2], q.Type, strings.Join(fields, ", "))
			}
			return ""
		}
		return fmt.Sprintf("%s asks no question %q", n.ID, name)
	case KindEach:
		if name != "" && !slices.Contains(eachAnswers, name) {
			return fmt.Sprintf("%s is an each node, whose answers are %s", n.ID, strings.Join(eachAnswers, ", "))
		}
	case KindFlow:
	default:
		return fmt.Sprintf("%s is a %s node, which has no answers", n.ID, n.Kind)
	}
	return ""
}

// readsFailures reports whether the flow anywhere looks at how many of each
// node id's items failed, or which.
func (f *Flow) readsFailures(id string) bool {
	of := func(refs []exprRef) bool {
		return slices.ContainsFunc(refs, func(r exprRef) bool {
			return r.root == "answers" && r.names[0] == id && (len(r.names) == 1 || r.names[1] == "failed" || r.names[1] == "errors")
		})
	}
	found := false
	look := func(src string, _ []string) {
		refs, _ := exprRefs(src)
		found = found || of(refs)
	}
	for _, s := range f.sites() {
		if s.tmpl {
			_ = tmplExprs(s.src, look)
		} else {
			look(s.src, nil)
		}
	}
	for _, n := range f.Nodes {
		for _, b := range n.Branches {
			for _, c := range b.When {
				node, name := splitRef(c.Ref)
				found = found || c.Expr == "" && (node == id || node == "" && n.ID == id) && (name == "failed" || name == "errors")
			}
		}
		if n.Kind == KindJQ { // its functions' arguments are not told apart
			found = found || strings.Contains(string(n.JQ), id) && (strings.Contains(string(n.JQ), "failed") || strings.Contains(string(n.JQ), "errors"))
		}
		if n.Kind == KindAsk && isTemplate(string(n.Questions)) {
			if v, err := prompt.DecodeOrdered(n.Questions); err == nil {
				_, _ = mapQuestionText(v, func(s string) (string, error) { return s, tmplExprs(s, look) })
			}
		}
	}
	return found
}

// warnCond are things about a condition of n's that are likely mistakes,
// though the flow runs.
func warnCond(f *Flow, n Node, b Branch, c Cond, asked map[string][]QuestionType, vars []string) []string {
	if c.Expr != "" {
		return nil
	}
	var out []string
	node, name := splitRef(c.Ref)
	if node == "vars" {
		if !slices.Contains(vars, name) {
			out = append(out, fmt.Sprintf("nothing gives the variable %s a value", name))
		}
		return out
	}
	if c.Above != nil && c.Below != nil && *c.Above >= *c.Below {
		out = append(out, fmt.Sprintf("%s is never both above %s and below %s", c.Ref, num(*c.Above), num(*c.Below)))
	}
	owner := n.ID
	if node != "" {
		owner = node
	}
	for _, q := range asked[owner] {
		if q.Name != name {
			continue
		}
		top := 1.0
		switch q.Type {
		case prompt.Noul, prompt.Choice, prompt.Box:
		case prompt.Score:
			top = float64(len(q.Values) - 1)
		default:
			continue
		}
		if c.Above != nil && *c.Above >= top {
			out = append(out, fmt.Sprintf("%s is never above %s", c.Ref, num(*c.Above)))
		}
		if c.Below != nil && *c.Below <= 0 {
			out = append(out, fmt.Sprintf("%s is never below %s", c.Ref, num(*c.Below)))
		}
	}
	if c.Not && c.Answered == nil && node != "" && f.canSkip(node, n.ID) {
		sure := slices.ContainsFunc(b.When, func(o Cond) bool {
			return o.Answered != nil && *o.Answered && !o.Not && (o.Ref == c.Ref || o.Ref == node)
		})
		if !sure {
			out = append(out, fmt.Sprintf("%s also holds when %s never ran; add {\"ref\": %q, \"answered\": true} if it should not", c, node, node))
		}
	}
	return out
}

// canSkip reports whether a run can reach node at without passing node.
func (f *Flow) canSkip(node, at string) bool {
	if node == at {
		return false
	}
	seen := map[string]bool{}
	var walk func(id string) bool
	walk = func(id string) bool {
		n := f.Node(id)
		if n == nil || id == node || seen[id] {
			return false
		}
		if id == at {
			return true
		}
		seen[id] = true
		return slices.ContainsFunc(n.Ports(), func(p Port) bool { return walk(p.To) })
	}
	return walk(f.Start)
}

// CheckFiles is Check, and checks of the flow files that the flow at path
// runs, and theirs: that they load and run, and that what is said of them
// is so. load reads one (nil: Load).
func (f *Flow) CheckFiles(path string, load func(string) (*Flow, error)) []Issue {
	if load == nil {
		load = Load
	}
	return f.checkAll(path, load)
}

// checkAll checks the flow and those it runs; without load, only the ones
// embedded.
func (f *Flow) checkAll(path string, load func(string) (*Flow, error)) []Issue {
	seen, used := map[string]bool{path: true}, map[*Flow]bool{}
	var check func(s *scope, depth int) []Issue
	check = func(s *scope, depth int) []Issue {
		out := s.f.checkOwn()
		for _, n := range s.f.Nodes {
			if !RunsFlow(n.Kind) || strings.TrimSpace(n.Flow) == "" || depth >= maxDepth {
				continue
			}
			add := func(warning bool, format string, args ...any) {
				out = append(out, Issue{Node: n.ID, Message: fmt.Sprintf(format, args...), Warning: warning})
			}
			in := s.embedded(n.Flow)
			if in == nil {
				if load == nil {
					continue
				}
				var err error
				if in, err = s.find(n.Flow, load); err != nil {
					add(false, "%v", err)
					continue
				}
			}
			sub := in.f
			used[sub] = true
			given := sortedKeys(n.With)
			if n.Kind == KindEach {
				given = append(given, n.AsName())
				if n.Collect != "" && sub.Result == "" {
					add(true, `%s has no "result", so %s collects each run's item, ending and vars`, n.Flow, n.Collect)
				}
			}
			for _, g := range given {
				if !slices.Contains(sub.Params, g) {
					add(true, "%s has no param %q", n.Flow, g)
				}
			}
			for _, want := range sub.Params {
				if !slices.Contains(given, want) {
					add(true, "%s's param %s is not given: say it in with", n.Flow, want)
				}
			}
			if n.Kind == KindFlow {
				s.f.checkSubNames(n, sub, func(msg string) { add(true, "%s", msg) })
			}
			if seen[in.key] {
				continue
			}
			seen[in.key] = true
			for _, i := range check(in, depth+1) {
				where := n.Flow
				if i.Node != "" {
					where += ": " + i.Node
				}
				add(i.Warning, "%s: %s", where, i.Message)
			}
		}
		// After those it runs, which may run what is embedded here.
		for _, name := range sortedKeys(s.f.Subflows) {
			if sub := s.f.Subflows[name]; sub == nil {
				out = append(out, Issue{Message: fmt.Sprintf("subflows: %s is empty", name)})
			} else if !used[sub] {
				out = append(out, Issue{Message: fmt.Sprintf("subflows: no node runs %s", name), Warning: true})
			}
		}
		return out
	}
	return check(&scope{f: f, path: path, key: path}, 0)
}

// checkSubNames warns of answers of sub-flow node n that sub does not give.
func (f *Flow) checkSubNames(n Node, sub *Flow, warn func(string)) {
	names := append(sub.VarNames(), "ending")
	if sub.Result != "" {
		names = append(names, "result")
	}
	said := map[string]bool{}
	say := func(name string) {
		if !slices.Contains(names, name) && !said[name] {
			said[name] = true
			warn(fmt.Sprintf("%s gives no %q: it gives %s", n.Flow, name, strings.Join(names, ", ")))
		}
	}
	for _, m := range f.Nodes {
		for _, b := range m.Branches {
			for _, c := range b.When {
				if node, name := splitRef(c.Ref); c.Expr == "" && (node == n.ID || node == "" && m.ID == n.ID && name != "") {
					say(name)
				}
			}
		}
	}
	for _, s := range f.sites() {
		look := func(src string, _ []string) {
			refs, _ := exprRefs(src)
			for _, r := range refs {
				if r.root == "answers" && r.names[0] == n.ID && len(r.names) > 1 {
					say(r.names[1])
				}
			}
		}
		if s.tmpl {
			_ = tmplExprs(s.src, look)
		} else {
			look(s.src, nil)
		}
	}
}

// subPath is where the flow file a node of the flow at path names is.
func subPath(path, name string) string {
	if !filepath.IsAbs(name) && path != "" {
		return filepath.Join(filepath.Dir(path), name)
	}
	return name
}

// renameExprs follows a node's new id in every expression.
func (f *Flow) renameExprs(from, to string) {
	for _, s := range f.sites() {
		if s.tmpl {
			s.set(renameInTemplate(s.src, from, to))
		} else {
			s.set(renameNode(s.src, from, to))
		}
	}
	for i := range f.Nodes {
		n := &f.Nodes[i]
		if n.Kind == KindJQ {
			n.JQ = Lines(renameInJQ(string(n.JQ), from, to))
		}
		if n.Kind != KindAsk || !isTemplate(string(n.Questions)) {
			continue
		}
		v, err := prompt.DecodeOrdered(n.Questions)
		if err != nil {
			continue
		}
		changed := false
		v, _ = mapQuestionText(v, func(s string) (string, error) {
			t := renameInTemplate(s, from, to)
			changed = changed || t != s
			return t, nil
		})
		if s, err := prompt.PythonJSON(v, 2); err == nil && changed {
			n.Questions = []byte(s)
		}
	}
}

// mapQuestionText is a questions object with fn applied to every text a
// template can be in: instructions, and what criteria say.
func mapQuestionText(v any, fn func(string) (string, error)) (any, error) {
	switch x := v.(type) {
	case string:
		if !isTemplate(x) {
			return x, nil
		}
		return fn(x)
	case prompt.Object:
		out := make(prompt.Object, len(x))
		for i, m := range x {
			y, err := mapQuestionText(m.Value, fn)
			if err != nil {
				return nil, err
			}
			out[i] = prompt.Member{Key: m.Key, Value: y}
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, m := range x {
			y, err := mapQuestionText(m, fn)
			if err != nil {
				return nil, err
			}
			out[i] = y
		}
		return out, nil
	}
	return v, nil
}
