package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/progress"
)

// An each node's runs: what it runs over, which input each reads, and what
// they add up to.

// inputText is an input's text, by lines; missing says why there is none.
type inputText struct {
	lines   []string
	missing error
}

// window is lines from to to, counted from 1, as far as there are any.
func (t *inputText) window(w *[2]int) []string {
	if w == nil {
		return t.lines
	}
	from, to := max(1, w[0]), min(len(t.lines), w[1])
	if from > to {
		return nil
	}
	return t.lines[from-1 : to]
}

// fileNames are the inputs' names in expressions and findings: the name
// given, else the path from base, so two files called util.c are told
// apart; else from the folder they share.
func fileNames(ins []Input, base string) []string {
	out := make([]string, len(ins))
	var rest []int
	for i, in := range ins {
		out[i] = in.Label()
		if in.Name != "" || in.Path == "" {
			continue
		}
		if base != "" {
			if rel, err := filepath.Rel(base, in.Path); err == nil && filepath.IsLocal(rel) {
				out[i] = filepath.ToSlash(rel)
				continue
			}
		}
		rest = append(rest, i)
	}
	if len(rest) < 2 {
		return out
	}
	shared := filepath.Dir(ins[rest[0]].Path)
	for _, i := range rest[1:] {
		for {
			if rel, err := filepath.Rel(shared, ins[i].Path); err == nil && filepath.IsLocal(rel) {
				break
			}
			up := filepath.Dir(shared)
			if up == shared {
				return out // on different drives
			}
			shared = up
		}
	}
	for _, i := range rest {
		if rel, err := filepath.Rel(shared, ins[i].Path); err == nil {
			out[i] = filepath.ToSlash(rel)
		}
	}
	return out
}

// inputRecords are the inputs as expressions see them: {"file"} a file, or
// a text when there are only texts.
func inputRecords(ins []Input, base string) []any {
	names := fileNames(ins, base)
	files := false
	for _, in := range ins {
		files = files || in.isFile()
	}
	out := []any{}
	for i, in := range ins {
		if files && !in.isFile() {
			continue // it goes with every file
		}
		r := map[string]any{"file": names[i]}
		if in.Window != nil {
			r["window"] = []any{float64(in.Window[0]), float64(in.Window[1])}
		}
		out = append(out, r)
	}
	return out
}

// find is the input that expressions call name.
func (w *walker) find(fr *frame, name string) (Input, error) {
	at := -1
	names := fileNames(fr.inputs, w.r.Base)
	for i, n := range names {
		if n != name {
			continue
		}
		if at >= 0 {
			return Input{}, fmt.Errorf("two inputs are called %s: name them apart", name)
		}
		at = i
	}
	if at < 0 {
		return Input{}, fmt.Errorf("the run has no input called %q (it has %s)", name, clipText(strings.Join(names, ", "), 200))
	}
	return fr.inputs[at], nil
}

// inputText is what in says as text, read once a run.
func (w *walker) inputText(in Input) (*inputText, error) {
	key := in.Path + "\x00" + in.Label()
	if t := w.texts[key]; t != nil {
		return t, t.missing
	}
	t := &inputText{}
	w.texts[key] = t
	src := in.Source()
	o := w.r.Input
	o.Warn = nil
	state, _, err := input.Load([]input.Source{src}, o)
	if err == nil && state != nil {
		if _, isText := state.(string); !isText {
			// JSON, which the model reads laid out anew: its own lines.
			src.Kind = input.Text
			state, _, err = input.Load([]input.Source{src}, o)
		}
	}
	s, isText := state.(string)
	switch {
	case err != nil:
		t.missing = err
	case !isText:
		t.missing = fmt.Errorf("%s has no text", in.Label())
	default:
		t.lines = strings.Split(s, "\n")
	}
	return t, t.missing
}

// text is the lines of the input called name that fr reads, and which line
// the first is.
func (w *walker) text(fr *frame, name string) ([]string, int, error) {
	in, err := w.find(fr, name)
	if err != nil {
		return nil, 0, err
	}
	t, err := w.inputText(in)
	if err != nil {
		return nil, 0, err
	}
	first := 1
	if in.Window != nil {
		first = max(1, in.Window[0])
	}
	return t.window(in.Window), first, nil
}

// windows is the expression function: files cut into pieces.
func (e *evaluator) windows(a []any) (any, error) {
	files, err := list(a[0])
	if err != nil {
		return nil, fmt.Errorf("windows: %w", err)
	}
	size, _ := number(a[1])
	over := 0.0
	if len(a) > 2 {
		over, _ = number(a[2])
	}
	if size < 1 || over < 0 || over >= size {
		return nil, errors.New("windows takes a size of 1 line or more, and an overlap less than that")
	}
	out := []any{}
	for _, x := range files {
		m, ok := x.(map[string]any)
		name, _ := m["file"].(string)
		if !ok || name == "" {
			return nil, fmt.Errorf("windows: %s is not a file: give it inputs, or some of them", clipText(show(x), 40))
		}
		lines, first, err := e.text(name)
		if err != nil || float64(len(lines)) <= size {
			out = append(out, m) // whole: short, or a picture, or an error to come
			continue
		}
		for from := 0; ; from += int(size - over) {
			to := min(len(lines), from+int(size))
			out = append(out, map[string]any{"file": name, "window": []any{float64(first + from), float64(first + to - 1)}})
			if to == len(lines) {
				break
			}
		}
	}
	return out, nil
}

// snippet is the expression function: some lines of a file.
func (e *evaluator) snippet(a []any) (any, error) {
	name, _ := a[0].(string)
	from, to, ok := linesOf(a[1])
	if name == "" || !ok {
		return "", nil // a finding with no lines has no snippet
	}
	around := 0.0
	if len(a) > 2 {
		around, _ = number(a[2])
	}
	lines, first, err := e.text(name)
	if err != nil {
		return nil, err
	}
	w := [2]int{int(from-around) - first + 1, int(to+around) - first + 1}
	return strings.Join((&inputText{lines: lines}).window(&w), "\n"), nil
}

// itemInputs are the inputs that a run over item reads: its file (or its
// window) and the texts, which go with every file; else every input.
func (w *walker) itemInputs(fr *frame, item any) ([]Input, error) {
	m, _ := item.(map[string]any)
	name, _ := m["file"].(string)
	if name == "" {
		return fr.inputs, nil
	}
	in, err := w.find(fr, name)
	if err != nil {
		return nil, err
	}
	shared := !in.isFile()
	in.Name, in.Item = name, true
	if v := m["window"]; v != nil {
		from, to, ok := linesOf(v)
		if !ok || from < 1 || to < from {
			return nil, fmt.Errorf("%s: a window is [from, to], lines counted from 1, not %s", name, show(v))
		}
		in.Window = &[2]int{int(from), int(to)}
	}
	out := []Input{in}
	if !shared {
		for _, x := range fr.inputs {
			if !x.isFile() {
				x.Item = false
				out = append(out, x)
			}
		}
	}
	return out, nil
}

// each runs a node's flow over every item of its list.
func (w *walker) each(ctx context.Context, fr *frame, n *Node, step *Step, scripted *Step) error {
	v, err := w.e.eval(n.Over, fr.k, nil)
	if err != nil {
		return fmt.Errorf("over: %w", err)
	}
	items, err := list(v)
	if err != nil {
		return fmt.Errorf("over: %w", err)
	}
	if limit := w.r.MaxItems; limit > 0 && len(items) > limit {
		return fmt.Errorf("it would run over %d items: this server takes at most %d", len(items), limit)
	}
	sf, path, err := w.load(fr, n)
	if err != nil {
		return err
	}
	with, err := w.with(fr, n)
	if err != nil {
		return err
	}
	// What an earlier run answered for the same item is used again,
	// wherever in the list it was.
	before := map[string][]*Run{}
	if scripted != nil {
		for _, r := range scripted.Runs {
			before[itemKey(r.Item)] = append(before[itemKey(r.Item)], r)
		}
	}
	collected, failures := []any{}, []any{}
	endings := map[string]any{}
	for i, item := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := itemName(item)
		progress.Count(ctx, "item", i, len(items), name)
		var script []Step
		if rs := before[itemKey(item)]; len(rs) > 0 {
			script, before[itemKey(item)] = rs[0].Steps, rs[1:]
		}
		vars := map[string]any{}
		for k, v := range with {
			vars[k] = v
		}
		vars[n.AsName()] = item
		id := fmt.Sprintf("%s/%s/%d", fr.run.ID, n.ID, i+1)
		var run *Run
		ins, err := w.itemInputs(fr, item)
		if err != nil {
			run = &Run{ID: id, Kind: RunFlow, Name: sf.Name, Path: path, Error: err.Error()}
		} else {
			run, err = w.sub(progress.Inside(ctx), fr, n, sf, path, id, ins, vars, script, true)
		}
		run.Item = item
		step.Runs = append(step.Runs, run)
		w.focus(fr)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if n.OnError == "" || n.OnError == OnErrorFail || stopsRun(err) {
				return fmt.Errorf("item %d of %d, %s: %w", i+1, len(items), name, err)
			}
			failure := map[string]any{"item": item, "error": err.Error()}
			failures = append(failures, failure)
			if n.OnError == OnErrorCollect {
				collected = append(collected, failure)
			}
			w.checkpoint(fr, *step)
			continue
		}
		c, _ := toNum(endings[run.Ending])
		endings[run.Ending] = c + 1
		switch r := run.Result.(type) {
		case nil:
			if sf.Result == "" {
				collected = append(collected, map[string]any{"item": item, "ending": run.Ending, "vars": run.Vars})
			}
		case []any:
			collected = append(collected, r...)
		default:
			collected = append(collected, r)
		}
		w.checkpoint(fr, *step)
	}
	progress.Count(ctx, "item", len(items), len(items), "")
	if n := len(failures); n > 0 && n == len(items) {
		first, _ := failures[0].(map[string]any)
		return fmt.Errorf("every item failed, %d of %d; the first, %s: %s", n, n, itemName(first["item"]), show(first["error"]))
	}
	if n.Collect != "" {
		// A copy: what the runs hold is not the variable's to share.
		v, err := jsonValue(collected)
		if err != nil {
			return err
		}
		fr.k.vars[n.Collect] = v
		step.Set = map[string]any{n.Collect: v}
	}
	step.Answers, err = json.Marshal(map[string]any{
		"count": len(items), "failed": len(failures), "collected": len(collected), "endings": endings, "errors": failures,
	})
	return err
}

func itemKey(item any) string {
	b, _ := json.Marshal(item)
	return string(b)
}

// itemName is an item in a few words.
func itemName(item any) string {
	m, ok := item.(map[string]any)
	if !ok {
		return clipText(show(item), 60)
	}
	for _, f := range []string{"file", "name", "title", "id"} {
		if s := show(m[f]); s != "" {
			for _, l := range []string{"window", "lines"} {
				if from, to, ok := linesOf(m[l]); ok {
					return fmt.Sprintf("%s:%s-%s", s, num(from), num(to))
				}
			}
			return s
		}
	}
	return clipText(show(item), 60)
}

// ItemName is an item an each node ran over, in a few words.
func (r *Run) ItemName() string { return itemName(r.Item) }
