package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/progress"
)

// An each node's runs: what it runs over, which input each reads, and what
// they add up to.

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
		if in.Chars != nil {
			r["chars"] = []any{float64(in.Chars[0]), float64(in.Chars[1])}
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
	laidOut := 0
	if err == nil && state != nil {
		if _, isText := state.(string); !isText {
			if js, err := prompt.PythonJSON(state, 2); err == nil {
				laidOut = len(js)
			}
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
		t.set(s)
		t.size = max(len(s), laidOut)
	}
	return t, t.missing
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
	t, lo, hi, err := e.text(name)
	if err != nil {
		return nil, err
	}
	start, end := t.lines(int(from-around), int(to+around))
	start, end = max(start, lo), min(end, hi)
	if start >= end {
		return "", nil
	}
	lines := strings.Split(string(t.text[start:end]), "\n")
	for i, l := range lines {
		lines[i] = clipText(l, snippetLine)
	}
	return strings.Join(lines, "\n"), nil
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
	if v := m["chars"]; v != nil {
		from, to, ok := linesOf(v)
		if !ok || from < 1 || to < from {
			return nil, fmt.Errorf("%s: chars are [from, to], characters counted from 1, not %s", name, show(v))
		}
		in.Chars = &[2]int{int(from), int(to)}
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
	sub, err := w.load(fr.in, n, fr.depth)
	if err != nil {
		return err
	}
	sf := sub.f
	room, whole := w.room(fr, sub)
	w.e.pieces = func(item any, size, over int) ([]any, error) { return w.pieces(fr, item, size, over, room), nil }
	w.e.sized, w.e.lineSized = 0, 0
	v, err := w.e.eval(n.Over, fr.k, nil)
	w.focus(fr)
	if err != nil {
		return fmt.Errorf("over: %w", err)
	}
	items, err := list(v)
	if err != nil {
		return fmt.Errorf("over: %w", err)
	}
	if size := w.e.lineSized; size != 0 {
		w.warn(fmt.Sprintf("%s: windows are measured in characters, not lines: its size of %s was not used, and the pieces were fitted to the model. Write windows(inputs)", fr.at+n.ID, num(size)))
	}
	whole = min(room, max(whole, w.e.sized)) // a size the flow gives is its own
	items = w.fit(fr, items, room, whole)
	tooMany := func() error {
		if limit := w.r.MaxItems; limit > 0 && len(items) > limit {
			return fmt.Errorf("it would run over %d items: this server takes at most %d", len(items), limit)
		}
		return nil
	}
	if err := tooMany(); err != nil {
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
	held := 0                         // the bytes there is memory for, once that ran out
	for i := 0; i < len(items); i++ { // which grow, when one is cut
		item := items[i]
		if err := ctx.Err(); err != nil {
			return err
		}
		if held > 0 {
			if ps := w.over(fr, item, held); len(ps) > 0 {
				items = slices.Replace(items, i, i+1, ps...)
				if err := tooMany(); err != nil {
					return err
				}
				item = items[i]
			}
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
		asked := maps.Clone(w.asked)
		ins, err := w.itemInputs(fr, item)
		if err != nil {
			run = &Run{ID: id, Kind: RunFlow, Name: sf.Name, Path: sub.file(), Error: err.Error()}
		} else {
			run, err = w.sub(progress.Inside(ctx), fr, n, sub, id, ins, vars, script, true)
		}
		if err != nil && ctx.Err() == nil && tooBig(err) {
			if ps, most := w.smaller(fr, item, whole); len(ps) > 0 {
				if errors.Is(err, d1.ErrOutOfMemory) {
					held = most // running out again would cost more than shorter pieces
				}
				w.asked = asked
				items = slices.Replace(items, i, i+1, ps...)
				if err := tooMany(); err != nil {
					return err
				}
				w.focus(fr)
				i--
				continue
			}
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
					s = fmt.Sprintf("%s:%s-%s", s, num(from), num(to))
					if from, to, ok := linesOf(m["chars"]); ok {
						s += fmt.Sprintf(" (characters %s-%s)", num(from), num(to))
					}
					return s
				}
			}
			return s
		}
	}
	return clipText(show(item), 60)
}

// ItemName is an item an each node ran over, in a few words.
func (r *Run) ItemName() string { return itemName(r.Item) }
