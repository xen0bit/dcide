package gui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/session"
)

// humanDevice is what an answer given by the person at the window says it
// ran on.
const humanDevice = "you"

// errNotAnswered is a question dialog closed without answering.
var errNotAnswered error = notAnswered{}

// notAnswered ends a run, an each node's too, rather than go on to the next
// item with another dialog.
type notAnswered struct{}

func (notAnswered) Error() string { return "not answered: the question dialog was closed" }
func (notAnswered) StopsRun()     {}

// humanAsker answers each request with a dialog: the person at the window
// is the model, to try a flow's branches, or to answer what no model can.
type humanAsker struct{ w *window }

var _ session.Asker = humanAsker{}

func (humanAsker) Close()                 {}
func (humanAsker) Daemon() *daemon.Status { return nil }

func (h humanAsker) Ask(ctx context.Context, work session.Work) (*engine.Result, error) {
	type reply struct {
		raw json.RawMessage
		err error
	}
	ch := make(chan reply, 1)
	var closeDialog func()
	post(func() {
		closeDialog = answerDialog("Answer the questions", "You answer instead of the model (Run ▸ Answer questions myself). The run goes on with your answers.",
			work.Job.Questions, nil, work.Job.Sources, func(raw json.RawMessage, err error) { ch <- reply{raw, err} })
	})
	select {
	case <-ctx.Done():
		post(func() {
			if closeDialog != nil {
				closeDialog()
			}
		})
		return nil, ctx.Err()
	case r := <-ch:
		if r.err != nil {
			return nil, r.err
		}
		res := &engine.Result{Answers: map[string]any{}, Device: humanDevice}
		v, err := prompt.DecodeOrdered(r.raw)
		if err != nil {
			return nil, err
		}
		o, _ := v.(prompt.Object)
		var m map[string]any
		if err := json.Unmarshal(r.raw, &m); err != nil {
			return nil, err
		}
		for _, kv := range o {
			res.Names = append(res.Names, kv.Key)
			res.Answers[kv.Key] = m[kv.Key]
		}
		return res, nil
	}
}

// setHuman switches who answers: the person at the window, or the model.
func (w *window) setHuman(on bool) {
	w.mu.Lock()
	w.human = on
	w.mu.Unlock()
	for _, b := range w.humanBoxes {
		b.Configure(tk.Variable(on))
	}
	if w.humanVar != "" {
		tcl("set %s %d", w.humanVar, boolInt(on))
	}
	if on {
		w.statusRunf("You answer the questions now, in a dialog, instead of the model (Run ▸ Answer questions myself)")
	} else {
		w.statusRunf("The model answers the questions again")
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// answerField is one question's part of the answer dialog: it reads what
// was picked back as an answer in the model's shape.
type answerField struct {
	q    prompt.Named
	read func() (map[string]any, error)
}

// answerDialog asks the person for answers to qs, prefilled from current
// (an earlier answer, by name) and showing the text they are about. done
// is called once, with the answers as a JSON object in qs' order, or with
// errNotAnswered. It returns a function that closes the dialog.
func answerDialog(title, note string, qs []prompt.Named, current map[string]any, sources []input.Source, done func(json.RawMessage, error)) func() {
	top := tk.Toplevel()
	top.WmTitle(title)
	finished := false
	finish := func(raw json.RawMessage, err error) {
		if finished {
			return
		}
		finished = true
		tk.Destroy(top)
		done(raw, err)
	}
	tk.WmProtocol(top.Window, "WM_DELETE_WINDOW", func() { finish(nil, errNotAnswered) })
	f := top.TFrame(tk.Padding("3m"))
	tk.Grid(f, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(top, 0, tk.Weight(1))
	tk.GridColumnConfigure(top, 0, tk.Weight(1))
	row := 0
	tk.Grid(label(f.Window, note, "Muted", tk.Wraplength("120m"), tk.Justify("left")), tk.Row(row), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
	row++
	if about := sourcesText(sources); about != "" {
		box := newTextBox(f.Window, 8, tk.Width(80))
		box.set(about)
		box.readOnly()
		tk.Grid(box.frame, tk.Row(row), tk.Column(0), tk.Columnspan(2), tk.Sticky("news"), tk.Pady("1m"))
		tk.GridRowConfigure(f, row, tk.Weight(1))
		row++
	}
	var fields []answerField
	for _, q := range qs {
		text := q.Question.Instructions
		if text == "" {
			text = q.Name
		}
		lf := f.TLabelframe(tk.Txt(" "+q.Name+" · "+typeWord(questionKind(q.Question))+" "), tk.Padding("1m"))
		tk.Grid(lf, tk.Row(row), tk.Column(0), tk.Columnspan(2), tk.Sticky("we"), tk.Pady("0.5m"))
		row++
		tk.Grid(label(lf.Window, text, "", tk.Wraplength("115m"), tk.Justify("left")), tk.Row(0), tk.Column(0), tk.Columnspan(4), tk.Sticky("w"))
		var cur map[string]any
		if a, ok := current[q.Name].(map[string]any); ok {
			cur = a
		}
		fields = append(fields, answerForm(lf.Window, q, cur))
	}
	errL := label(f.Window, "", "Error", tk.Wraplength("120m"))
	tk.Grid(errL, tk.Row(row), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
	row++
	bar := f.TFrame()
	ok := bar.TButton(tk.Txt("Answer"), tk.Style("Accent.TButton"), tk.Command(func() {
		var b bytes.Buffer
		b.WriteByte('{')
		for i, fl := range fields {
			a, err := fl.read()
			if err != nil {
				errL.Configure(tk.Txt(fl.q.Name + ": " + err.Error()))
				return
			}
			k, _ := json.Marshal(fl.q.Name)
			v, _ := json.Marshal(a)
			if i > 0 {
				b.WriteByte(',')
			}
			b.Write(k)
			b.WriteByte(':')
			b.Write(v)
		}
		b.WriteByte('}')
		finish(b.Bytes(), nil)
	}))
	cancel := bar.TButton(tk.Txt("Cancel"), tk.Command(func() { finish(nil, errNotAnswered) }))
	tk.Pack(ok, tk.Side("left"), tk.Padx("0 1m"))
	tk.Pack(cancel, tk.Side("left"))
	tk.Grid(bar, tk.Row(row), tk.Column(0), tk.Columnspan(2), tk.Sticky("e"), tk.Pady("2m 0"))
	tk.Bind(top, "<Escape>", tk.Command(func() { finish(nil, errNotAnswered) }))
	tk.Focus(ok)
	return func() { finish(nil, errNotAnswered) }
}

// questionKind is a question's type as branches name it: an estimate is a
// number with a range.
func questionKind(q prompt.Question) string {
	if q.Type == prompt.Number && q.Estimate != nil {
		return "estimate"
	}
	return q.Type
}

// sourcesText is what the inputs say, for the person answering: texts
// whole (to a point), other files by name.
func sourcesText(sources []input.Source) string {
	var parts []string
	for _, s := range sources {
		switch {
		case s.Path != "" && (s.Kind == "" || s.Kind == input.Text || s.Kind == input.JSON) && input.IsDocument(s.Path):
			parts = append(parts, s.Name+": a document, "+s.Path)
		case s.Path != "":
			b, err := os.ReadFile(s.Path)
			if err == nil && len(b) < 64<<10 && isText(b) {
				parts = append(parts, "── "+s.Name+" ──\n"+string(b))
			} else {
				parts = append(parts, s.Name+": "+s.Path)
			}
		case len(s.Data) > 0 && isText(s.Data):
			parts = append(parts, "── "+s.Name+" ──\n"+clip(string(s.Data), 8000))
		}
	}
	return strings.Join(parts, "\n\n")
}

func isText(b []byte) bool { return !bytes.ContainsRune(b, 0) }

// answerForm is the widgets answering one question.
func answerForm(f *tk.Window, q prompt.Named, cur map[string]any) answerField {
	qq := q.Question
	fl := answerField{q: q}
	switch qq.Type {
	case prompt.Noul:
		val := "yes"
		if p, ok := cur["noul"].(float64); ok && p < 0.5 {
			val = "no"
		}
		cb := combo(f, val, 6, "yes", "no")
		sure := entry(f, "1", 5)
		if p, ok := cur["noul"].(float64); ok {
			sure.Configure(tk.Textvariable(strconv.FormatFloat(math.Round(math.Max(p, 1-p)*100)/100, 'g', -1, 64)))
		}
		tip(sure, "how sure, from 0.5 to 1: branches that test the probability of yes read it")
		tk.Grid(cb, tk.Row(1), tk.Column(0), tk.Sticky("w"), tk.Pady("0.5m"))
		tk.Grid(label(f, "how sure", "Muted"), tk.Row(1), tk.Column(1), tk.Padx("2m 0.5m"))
		tk.Grid(sure, tk.Row(1), tk.Column(2), tk.Sticky("w"))
		fl.read = func() (map[string]any, error) {
			p, err := atof(sure.Textvariable())
			if err != nil || p < 0 || p > 1 {
				return nil, errors.New("how sure is a number from 0.5 to 1")
			}
			p = math.Max(p, 1-p)
			if cb.Textvariable() == "no" {
				p = 1 - p
			}
			return map[string]any{"type": prompt.Noul, "noul": p}, nil
		}
	case prompt.Choice:
		names := make([]string, len(qq.Options))
		for i, o := range qq.Options {
			names[i] = o.Name
		}
		if qq.Multiple {
			var boxes []*tk.TCheckbuttonWidget
			picked := map[string]bool{}
			if cs, ok := cur["choices"].([]any); ok {
				for _, c := range cs {
					picked[fmt.Sprint(c)] = true
				}
			}
			for i, n := range names {
				b := f.TCheckbutton(tk.Txt(n), tk.Variable(picked[n]))
				tk.Grid(b, tk.Row(1+i/3), tk.Column(i%3), tk.Sticky("w"), tk.Padx("0 2m"))
				boxes = append(boxes, b)
			}
			fl.read = func() (map[string]any, error) {
				chosen, probs := []any{}, map[string]any{}
				for i, b := range boxes {
					on := checked(b.Variable())
					probs[names[i]] = float64(boolInt(on))
					if on {
						chosen = append(chosen, names[i])
					}
				}
				return map[string]any{"type": prompt.Choice, "choices": chosen, "probabilities": probs}, nil
			}
			break
		}
		val := ""
		if len(names) > 0 {
			val = names[0]
		}
		if c, ok := cur["choice"].(string); ok {
			val = c
		}
		cb := combo(f, val, 20, names...)
		tk.Grid(cb, tk.Row(1), tk.Column(0), tk.Sticky("w"), tk.Pady("0.5m"))
		fl.read = func() (map[string]any, error) {
			pick := cb.Textvariable()
			probs := map[string]any{}
			for _, n := range names {
				probs[n] = 0.0
			}
			probs[pick] = 1.0
			return map[string]any{"type": prompt.Choice, "choice": pick, "confidence": 1.0, "probabilities": probs}, nil
		}
	case prompt.Score:
		val := ""
		if len(qq.Levels) > 0 {
			val = qq.Levels[0]
		}
		if s, ok := cur["score"].(float64); ok {
			if i := int(math.Round(s)); i >= 0 && i < len(qq.Levels) {
				val = qq.Levels[i]
			}
		}
		cb := combo(f, val, 20, qq.Levels...)
		tk.Grid(cb, tk.Row(1), tk.Column(0), tk.Sticky("w"), tk.Pady("0.5m"))
		fl.read = func() (map[string]any, error) {
			probs, legend := map[string]any{}, map[string]any{}
			level := 0
			for i, l := range qq.Levels {
				k := strconv.Itoa(i)
				legend[k] = l
				probs[k] = 0.0
				if l == cb.Textvariable() {
					level = i
				}
			}
			probs[strconv.Itoa(level)] = 1.0
			return map[string]any{"type": prompt.Score, "score": float64(level), "confidence": 1.0, "probabilities": probs, "legend": legend}, nil
		}
	case prompt.Number, prompt.Text, prompt.Date:
		val := ""
		if v, ok := cur[qq.Type]; ok && v != nil {
			val = fmt.Sprint(v)
		}
		e := entry(f, val, 24)
		hint := "empty: not found"
		if qq.Type == prompt.Date {
			hint = "as YYYY-MM-DD; empty: not found"
		}
		if qq.Unit != nil {
			hint = *qq.Unit + "; " + hint
		}
		tk.Grid(e, tk.Row(1), tk.Column(0), tk.Sticky("w"), tk.Pady("0.5m"))
		tk.Grid(label(f, hint, "Muted"), tk.Row(1), tk.Column(1), tk.Sticky("w"), tk.Padx("1m"))
		fl.read = func() (map[string]any, error) {
			s := strings.TrimSpace(e.Textvariable())
			if s == "" {
				return map[string]any{"type": qq.Type, "found": 0.0}, nil
			}
			if qq.Type == prompt.Number {
				n, err := strconv.ParseFloat(s, 64)
				if err != nil {
					return nil, fmt.Errorf("%q is not a number", s)
				}
				return map[string]any{"type": qq.Type, qq.Type: n, "found": 1.0}, nil
			}
			return map[string]any{"type": qq.Type, qq.Type: s, "found": 1.0}, nil
		}
	case prompt.Box:
		found := cur == nil || cur["box"] != nil
		b := f.TCheckbutton(tk.Txt("found (the box is the whole picture)"), tk.Variable(found))
		tk.Grid(b, tk.Row(1), tk.Column(0), tk.Sticky("w"), tk.Pady("0.5m"))
		fl.read = func() (map[string]any, error) {
			if !checked(b.Variable()) {
				return map[string]any{"type": prompt.Box, "box": nil, "found": 0.0, "confidence": 0.0}, nil
			}
			return map[string]any{"type": prompt.Box, "box": wholeBox(), "found": 1.0, "confidence": 1.0}, nil
		}
	case prompt.Boxes:
		n := 0
		if bs, ok := cur["boxes"].([]any); ok {
			n = len(bs)
		}
		sp := f.TSpinbox(tk.From(0), tk.To(99), tk.Width(4), tk.Textvariable(strconv.Itoa(n)))
		tk.Grid(label(f, "how many", "Muted"), tk.Row(1), tk.Column(0), tk.Sticky("w"))
		tk.Grid(sp, tk.Row(1), tk.Column(1), tk.Sticky("w"), tk.Padx("1m"), tk.Pady("0.5m"))
		fl.read = func() (map[string]any, error) {
			k := atoi(sp.Textvariable())
			boxes := make([]any, k)
			for i := range boxes {
				boxes[i] = wholeBox()
			}
			return map[string]any{"type": prompt.Boxes, "boxes": boxes, "count": float64(k)}, nil
		}
	default:
		tk.Grid(label(f, "dcide has no form for this type", "Muted"), tk.Row(1), tk.Column(0), tk.Sticky("w"))
		fl.read = func() (map[string]any, error) { return map[string]any{"type": qq.Type}, nil }
	}
	return fl
}

func wholeBox() map[string]any {
	return map[string]any{"top": 0.0, "bottom": 1.0, "left": 0.0, "right": 1.0}
}

// clip shortens s to n runes, with an ellipsis.
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:max(n-1, 0)]) + "…"
}
