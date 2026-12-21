package gui

import (
	"fmt"
	"os"
	"strings"

	tk "modernc.org/tk9.0"
)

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
	// The last column takes the width left; the others keep theirs.
	if len(widths) > 0 {
		tv.Column("#0", tk.Width(widths[0]), tk.Stretch(len(columns) == 0))
	}
	for i, c := range columns {
		tv.Heading(ids[i], tk.Txt(c), tk.Anchor("w"))
		if i+1 < len(widths) {
			tv.Column(ids[i], tk.Width(widths[i+1]), tk.Stretch(i == len(columns)-1))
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

// fileExists says a path names a file.
func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
