package gui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/zalando/go-keyring"
	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/harness/deciders"
	"github.com/xen0bit/dcide/internal/harness/domains"
	_ "github.com/xen0bit/dcide/internal/harness/domains/all"
	"github.com/xen0bit/dcide/internal/session"
)

// What the harness tabs (Run, Trace, Cases, Flow) share: opening a model
// spec as the command line's --model does, the person answering for one
// (human), API keys kept in the system's keyring, and small widgets.

// modelSpecs are the specs the model drop-downs offer; any other can be
// typed.
var modelSpecs = []string{"local", "human", "fake/yes", "fake/no", "fake/first", "fake/last", "fake/random", "typesafe/jev", "http://127.0.0.1:8080"}

// keyringService names dcide's entries in the system's keyring.
const keyringService = "dcide"

// keyFor is the keyring entry of a spec's API key: one per provider, and
// per server for http specs.
func keyFor(spec deciders.Spec) string {
	if spec.Kind == deciders.KindHTTP {
		return "http:" + spec.URL
	}
	return spec.Kind
}

// savedKey is the key kept for a spec, "" for none.
func savedKey(spec deciders.Spec) string {
	if !spec.Remote() {
		return ""
	}
	k, err := keyring.Get(keyringService, keyFor(spec))
	if err != nil {
		return ""
	}
	return k
}

func saveKey(spec deciders.Spec, key string) error {
	if key == "" {
		err := keyring.Delete(keyringService, keyFor(spec))
		if errors.Is(err, keyring.ErrNotFound) {
			return nil
		}
		return err
	}
	return keyring.Set(keyringService, keyFor(spec), key)
}

// keptAsker shares the window's asker with a harness run without letting
// the run close it: the model stays loaded between runs, as the Ask tab
// keeps it.
type keptAsker struct{ session.Asker }

func (keptAsker) Close() {}

func (a keptAsker) Ask(ctx context.Context, w session.Work) (*engine.Result, error) {
	return a.Asker.Ask(ctx, w)
}

func (a keptAsker) Daemon() *daemon.Status { return a.Asker.Daemon() }

// deciderEnv is what opening a spec needs, from the window: its own model
// for local specs, a dialog for human, and the keyring's API key.
func (w *window) deciderEnv(ctx context.Context, spec deciders.Spec) deciders.Env {
	return deciders.Env{
		LocalAsker: func(model string) (session.Asker, error) {
			s := w.settingsNow()
			if model != "" {
				s.D1.Model = model
				s.Explicit = map[string]bool{"model": true}
			}
			a, err := w.getAsker(ctx, s)
			if err != nil {
				return nil, err
			}
			return keptAsker{a}, nil
		},
		Human:  w.humanAsker(),
		APIKey: savedKey(spec),
	}
}

// openDecider opens a model spec, in a worker goroutine.
func (w *window) openDecider(ctx context.Context, specText string) (harness.Decider, func(), error) {
	spec, err := deciders.ParseSpec(strings.TrimSpace(specText))
	if err != nil {
		return nil, nil, err
	}
	return deciders.Open(spec, w.deciderEnv(ctx, spec))
}

// humanAsker answers a request in a dialog, for the human spec: each
// question with its choices, and Skip to leave the request unanswered.
func (w *window) humanAsker() deciders.Asker {
	return func(ctx context.Context, req harness.Request) (harness.Answers, error) {
		type reply struct {
			as  harness.Answers
			err error
		}
		ch := make(chan reply, 1)
		post(func() {
			humanDialog(req, func(as harness.Answers, err error) { ch <- reply{as, err} })
		})
		select {
		case r := <-ch:
			return r.as, r.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// humanChoices are what a question's drop-down offers.
func humanChoices(q harness.Question) []string {
	switch q.Type {
	case harness.TypeBool:
		return []string{"yes", "no", "0.9", "0.75", "0.5", "0.25", "0.1"}
	case harness.TypeChoice:
		out := make([]string, len(q.Labels))
		for i, l := range q.Labels {
			out[i] = l.Label
		}
		return out
	case harness.TypeScore:
		return q.Levels
	}
	return nil
}

func humanDialog(req harness.Request, done func(harness.Answers, error)) {
	top := tk.Toplevel()
	top.WmTitle("Answer as the model")
	tk.WmTransient(top.Window, tk.App)
	f := top.TFrame(tk.Padding("3m"))
	tk.Grid(f, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(top, 0, tk.Weight(1))
	tk.GridColumnConfigure(top, 0, tk.Weight(1))
	row := 0
	state := newTextBox(f.Window, 10, tk.Font("TkFixedFont"), tk.Width(90))
	raw, _ := json.Marshal(req.State)
	shown := prettyJSON(raw)
	if len(req.Images) > 0 {
		shown += fmt.Sprintf("\n\n(and %d pictures)", len(req.Images))
	}
	state.set(shown)
	state.readOnly()
	tk.Grid(state.frame, tk.Row(row), tk.Column(0), tk.Columnspan(2), tk.Sticky("news"), tk.Pady("1m"))
	tk.GridRowConfigure(f, row, tk.Weight(1))
	row++
	boxes := map[string]*tk.TComboboxWidget{}
	for _, n := range req.Questions {
		q := n.Question
		text := q.Instructions
		if q.Type == harness.TypeChoice {
			var parts []string
			for _, l := range q.Labels {
				parts = append(parts, l.Label+": "+l.Text)
			}
			text += "\n" + strings.Join(parts, "\n")
		}
		if q.Type == harness.TypeBool && (q.True != "" || q.False != "") {
			text += "\nyes: " + q.True + "\nno: " + q.False
		}
		tk.Grid(label(f.Window, n.ID+" ("+q.Type+")", "Heading"), tk.Row(row), tk.Column(0), tk.Sticky("nw"), tk.Pady("1m"))
		tk.Grid(label(f.Window, text, "", tk.Wraplength("110m"), tk.Justify("left")), tk.Row(row), tk.Column(1), tk.Sticky("w"), tk.Pady("1m"))
		row++
		choices := humanChoices(q)
		first := ""
		if len(choices) > 0 {
			first = choices[0]
		}
		cb := f.TCombobox(tk.Values(tclList(choices)), tk.Textvariable(first), tk.Width(30))
		tk.Grid(cb, tk.Row(row), tk.Column(1), tk.Sticky("w"))
		boxes[n.ID] = cb
		row++
	}
	note := label(f.Window, "", "Error")
	tk.Grid(note, tk.Row(row), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
	row++
	bar := f.TFrame()
	finish := func(as harness.Answers, err error) {
		tk.Destroy(top)
		done(as, err)
	}
	ok := bar.TButton(tk.Txt("Answer"), tk.Command(func() {
		as := harness.Answers{}
		for _, n := range req.Questions {
			a, err := deciders.ParseHumanAnswer(n.Question, boxes[n.ID].Textvariable())
			if err != nil {
				note.Configure(tk.Txt(n.ID + ": " + err.Error()))
				return
			}
			as[n.ID] = a
		}
		finish(as, nil)
	}))
	skip := bar.TButton(tk.Txt("Skip"), tk.Command(func() { finish(nil, deciders.ErrSkipped) }))
	tk.Pack(skip, tk.Side("right"), tk.Padx("1m"))
	tk.Pack(ok, tk.Side("right"), tk.Padx("1m"))
	tk.Grid(bar, tk.Row(row), tk.Column(0), tk.Columnspan(2), tk.Sticky("e"), tk.Pady("1m"))
	tk.WmProtocol(top.Window, "WM_DELETE_WINDOW", func() { finish(nil, deciders.ErrSkipped) })
	tk.Focus(ok)
}

// prettyJSON indents JSON for reading; text that is not JSON is kept.
func prettyJSON(raw []byte) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return string(raw)
	}
	return string(b)
}

// tree is a Treeview with scrollbars, in a frame.
type tree struct {
	frame *tk.TFrameWidget
	tv    *tk.TTreeviewWidget
}

// newTree makes a tree whose first column is called first and the others
// columns, at widths (first's, then the others').
func newTree(parent *tk.Window, first string, columns []string, widths []int, opts ...tk.Opt) *tree {
	f := parent.TFrame()
	ids := make([]string, len(columns))
	for i := range columns {
		ids[i] = fmt.Sprintf("c%d", i)
	}
	var sb, sx *tk.TScrollbarWidget
	o := append([]tk.Opt{tk.Columns(strings.Join(ids, " ")), tk.Show("tree headings"), tk.Selectmode("browse"),
		tk.Yscrollcommand(func(e *tk.Event) { e.ScrollSet(sb) }), tk.Xscrollcommand(func(e *tk.Event) { e.ScrollSet(sx) })}, opts...)
	tv := f.TTreeview(o...)
	sb = f.TScrollbar(tk.Command(func(e *tk.Event) { e.Yview(tv) }))
	sx = f.TScrollbar(tk.Orient("horizontal"), tk.Command(func(e *tk.Event) { e.Xview(tv) }))
	tk.Grid(tv, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.Grid(sb, tk.Row(0), tk.Column(1), tk.Sticky("ns"))
	tk.Grid(sx, tk.Row(1), tk.Column(0), tk.Sticky("we"))
	tk.GridRowConfigure(f, 0, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
	tv.Heading("#0", tk.Txt(first), tk.Anchor("w"))
	if len(widths) > 0 {
		tv.Column("#0", tk.Width(widths[0]), tk.Stretch(true))
	}
	for i, c := range columns {
		tv.Heading(ids[i], tk.Txt(c), tk.Anchor("w"))
		if i+1 < len(widths) {
			tv.Column(ids[i], tk.Width(widths[i+1]), tk.Stretch(false))
		}
	}
	restyle = append(restyle, func() {
		tv.TagConfigure("failed", tk.Foreground(pal.err))
		tv.TagConfigure("ok", tk.Foreground(pal.ok))
		tv.TagConfigure("dim", tk.Foreground(pal.muted))
		tv.TagConfigure("mark", tk.Foreground(pal.accent))
	})
	tv.TagConfigure("failed", tk.Foreground(pal.err))
	tv.TagConfigure("ok", tk.Foreground(pal.ok))
	tv.TagConfigure("dim", tk.Foreground(pal.muted))
	tv.TagConfigure("mark", tk.Foreground(pal.accent))
	return &tree{f, tv}
}

func (t *tree) clear() {
	if kids := t.tv.Children(""); len(kids) > 0 {
		args := make([]any, len(kids))
		for i, k := range kids {
			args[i] = k
		}
		t.tv.Delete(args...)
	}
}

// add appends a row with an id, its first column's text, the others' and
// tags.
func (t *tree) add(parent, id, text string, values []string, tags ...string) {
	opts := []tk.Opt{tk.Id(id), tk.Txt(text), tk.Values(tclList(values))}
	if len(tags) > 0 {
		opts = append(opts, tk.Tags(strings.Join(tags, " ")))
	}
	t.tv.Insert(parent, "end", opts...)
}

// update rewrites a row's values and tags.
func (t *tree) update(id, text string, values []string, tags ...string) {
	tcl("%s item %s -text %s -values [list %s] -tags [list %s]", t.tv, quote(id), quote(text), tclList(values), strings.Join(tags, " "))
}

func (t *tree) has(id string) bool { return tcl("%s exists %s", t.tv, quote(id)) == "1" }

// selected is the selected row's id, "" for none.
func (t *tree) selected() string {
	sel := t.tv.Selection("")
	if len(sel) == 0 {
		return ""
	}
	return sel[0]
}

func (t *tree) selectID(id string) {
	if t.has(id) {
		t.tv.Selection("set", id)
		t.tv.See(id)
	}
}

// entry is a TEntry made with a Textvariable, so it can be read.
func entry(parent *tk.Window, value string, width int) *tk.TEntryWidget {
	return parent.TEntry(tk.Textvariable(value), tk.Width(width))
}

// domainNames are the registered domains, sorted.
func domainNames() []string {
	names := domains.Names()
	sort.Strings(names)
	return names
}

// fileExists says a path names a file.
func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// errText is an error's message for a label, "" for nil.
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
