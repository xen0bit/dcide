package gui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	tk "modernc.org/tk9.0"
	"modernc.org/tk9.0/extensions/eval"
)

// Tk is used from the main goroutine only. Work happens in goroutines,
// which hand their results back through post.

// post runs f on the GUI thread.
func post(f func()) { tk.PostEvent(f, false) }

// pacer lets the GUI keep up with quick work that posts after each of many
// items, which would otherwise keep it from all but the posts.
type pacer struct{ last time.Time }

// wait waits, at most every 100 ms, until the GUI has run what was posted,
// painted, and taken the clicks waiting.
func (p *pacer) wait(ctx context.Context) {
	if time.Since(p.last) < 100*time.Millisecond {
		return
	}
	defer func() { p.last = time.Now() }()
	done := make(chan struct{})
	post(func() { tk.TclAfterIdle(func() { close(done) }) })
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// throttle runs f on the GUI thread at most every 100 ms; calls between
// are dropped, except that the last one always runs (flush).
type throttle struct {
	mu   sync.Mutex
	last time.Time
	f    func()
}

func (t *throttle) do(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.f = f
	if time.Since(t.last) < 100*time.Millisecond {
		return
	}
	t.last = time.Now()
	tk.PostEvent(f, true)
}

func (t *throttle) flush() {
	t.mu.Lock()
	f := t.f
	t.mu.Unlock()
	if f != nil {
		post(f)
	}
}

// tcl evaluates a Tcl script, for what the Go API does not cover.
func tcl(format string, args ...any) string {
	r, _ := eval.Eval(fmt.Sprintf(format, args...))
	return r
}

// quote is s as one Tcl word.
func quote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `{`, `\{`, `}`, `\}`, `[`, `\[`, `]`, `\]`, `$`, `\$`, `"`, `\"`, "\n", `\n`, "\t", `\t`, ";", `\;`, " ", `\ `)
	return r.Replace(s)
}

// palette is a theme's colours for the classic widgets (Text, Canvas),
// which ttk themes do not reach.
type palette struct {
	bg, fg, field, muted, border, accent, err, warn, ok, sel string
	marks                                                    []string // one per question
}

var (
	light = palette{bg: "#ffffff", fg: "#1c1c1c", field: "#ffffff", muted: "#6b6b6b", border: "#d0d0d0",
		accent: "#007fff", err: "#c62828", warn: "#a86200", ok: "#2e7d32", sel: "#cfe3ff",
		marks: []string{"#ffd54f", "#81d4fa", "#a5d6a7", "#f48fb1", "#ce93d8", "#ffab91"}}
	dark = palette{bg: "#333333", fg: "#e6e6e6", field: "#2a2a2a", muted: "#9a9a9a", border: "#4a4a4a",
		accent: "#3fa0ff", err: "#ff6b6b", warn: "#ffb74d", ok: "#81c784", sel: "#2f4f70",
		marks: []string{"#8d6e00", "#01579b", "#1b5e20", "#880e4f", "#4a148c", "#bf360c"}}
)

// pal is the theme in use.
var pal = light

var activeTheme string

// classic widgets are restyled when the theme changes.
var (
	texts    []*tk.TextWidget
	canvases []*tk.CanvasWidget
	restyle  []func()
)

func styleText(t *tk.TextWidget) {
	t.Configure(tk.Background(pal.field), tk.Foreground(pal.fg), tk.Insertbackground(pal.fg),
		tk.Selectbackground(pal.sel), tk.Highlightthickness(1), tk.Highlightcolor(pal.accent),
		tk.Highlightbackground(pal.border), tk.Relief("flat"), tk.Borderwidth(0))
}

// applyTheme switches the ttk theme and restyles the classic widgets.
func applyTheme(isDark bool) {
	name := "azure light"
	pal = light
	if isDark {
		name, pal = "azure dark", dark
	}
	if name != activeTheme {
		if err := tk.ActivateTheme(name); err == nil {
			if activeTheme != "" {
				// The theme's tk_setPalette wrote its colour into every
				// label, over their styles: take it out again.
				tcl(`proc dcideClearFg {w} {
					if {[winfo class $w] eq "TLabel"} { $w configure -foreground {} }
					foreach c [winfo children $w] { dcideClearFg $c }
				}; dcideClearFg .`)
			}
			activeTheme = name
		}
	}
	for _, t := range texts {
		styleText(t)
	}
	for _, c := range canvases {
		c.Configure(tk.Background(pal.field))
	}
	styles()
	for _, f := range restyle {
		f()
	}
}

// styles are the label styles of the theme in use.
func styles() {
	tk.StyleConfigure("Muted.TLabel", tk.Foreground(pal.muted))
	tk.StyleConfigure("Error.TLabel", tk.Foreground(pal.err))
	tk.StyleConfigure("Warn.TLabel", tk.Foreground(pal.warn))
	tk.StyleConfigure("OK.TLabel", tk.Foreground(pal.ok))
	if tcl("lsearch [font names] DcideHeading") == "-1" {
		tcl("font create DcideHeading {*}[font actual TkDefaultFont] -weight bold")
		tcl("font configure DcideHeading -size [expr {[font actual TkDefaultFont -size] + 1}]")
	}
	tk.StyleConfigure("Heading.TLabel", tk.Font("DcideHeading"))
	// Small buttons, for toolbars.
	tcl("ttk::style configure Small.TButton -padding {6 2}")
}

// textBox is a Text with a scrollbar, in a frame.
type textBox struct {
	frame *tk.TFrameWidget
	t     *tk.TextWidget
}

func newTextBox(parent *tk.Window, height int, opts ...tk.Opt) *textBox {
	f := parent.TFrame()
	var sb *tk.TScrollbarWidget
	o := append([]tk.Opt{tk.Height(height), tk.Width(30), tk.Wrap("word"), tk.Undo(true), tk.Padx("1m"), tk.Pady("1m"),
		tk.Yscrollcommand(func(e *tk.Event) { e.ScrollSet(sb) })}, opts...)
	t := f.Text(o...)
	sb = f.TScrollbar(tk.Command(func(e *tk.Event) { e.Yview(t) }))
	tk.Grid(t, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.Grid(sb, tk.Row(0), tk.Column(1), tk.Sticky("ns"))
	tk.GridRowConfigure(f, 0, tk.Weight(1))
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
	styleText(t)
	texts = append(texts, t)
	return &textBox{f, t}
}

func (b *textBox) text() string { return strings.TrimSuffix(b.t.Text(), "\n") }

func (b *textBox) set(s string) {
	ro := tcl("%s cget -state", b.t) == "disabled"
	if ro {
		b.t.Configure(tk.State("normal"))
	}
	b.t.Delete("1.0", "end")
	b.t.Insert("end", s)
	if ro {
		b.t.Configure(tk.State("disabled"))
	}
}

func (b *textBox) readOnly() *textBox { b.t.Configure(tk.State("disabled")); return b }

// appendLine adds a line with tags to a read-only text, keeping the end in
// view.
func (b *textBox) appendLine(s string, tags ...string) {
	b.t.Configure(tk.State("normal"))
	b.t.Insert("end", s+"\n", tags...)
	b.t.Configure(tk.State("disabled"))
	b.t.See("end")
}

// scrollArea is a frame that scrolls vertically: put widgets in inner.
type scrollArea struct {
	outer *tk.TFrameWidget
	inner *tk.TFrameWidget
	c     *tk.CanvasWidget
	// onResize is called when the visible area changes size.
	onResize func()
}

var scrollAreas []*scrollArea

func newScrollArea(parent *tk.Window) *scrollArea {
	s := &scrollArea{outer: parent.TFrame()}
	var sb *tk.TScrollbarWidget
	s.c = s.outer.Canvas(tk.Highlightthickness(0), tk.Borderwidth(0), tk.Background(pal.bg),
		tk.Yscrollcommand(func(e *tk.Event) { e.ScrollSet(sb) }))
	sb = s.outer.TScrollbar(tk.Command(func(e *tk.Event) { e.Yview(s.c) }))
	s.inner = s.c.TFrame()
	s.c.CreateWindow(0, 0, tk.Anchor("nw"), tk.ItemWindow(s.inner.Window), tk.Tags("inner"))
	tk.Grid(s.c, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.Grid(sb, tk.Row(0), tk.Column(1), tk.Sticky("ns"))
	tk.GridRowConfigure(s.outer, 0, tk.Weight(1))
	tk.GridColumnConfigure(s.outer, 0, tk.Weight(1))
	tk.Bind(s.inner, "<Configure>", tk.Command(func() { s.refresh() }))
	tk.Bind(s.c, "<Configure>", tk.Command(func(e *tk.Event) {
		tcl("%s itemconfigure inner -width %s", s.c, e.Width)
		s.refresh()
		if s.onResize != nil {
			s.onResize()
		}
	}))
	restyle = append(restyle, func() { s.c.Configure(tk.Background(pal.bg)) })
	scrollAreas = append(scrollAreas, s)
	return s
}

// refresh fits the scroll region to the content, and to the view at
// least, so content shorter than the view stays at its top.
func (s *scrollArea) refresh() {
	tcl(`set bb [%[1]s bbox all]; if {$bb ne ""} {
		%[1]s configure -scrollregion [list 0 0 [lindex $bb 2] [expr {max([lindex $bb 3], [winfo height %[1]s])}]]
	}`, s.c)
}

// wheel scrolls the scroll area under the pointer: bound once on the
// toplevel, which every widget's bindings reach.
func wheel(e *tk.Event) {
	under := tcl("winfo containing %d %d", e.XRoot, e.YRoot)
	if under == "" {
		return
	}
	// A Text or Treeview scrolls itself.
	switch tcl("winfo class %s", under) {
	case "Text", "Treeview", "Listbox":
		return
	}
	for _, s := range scrollAreas {
		if p := s.c.String(); under == p || strings.HasPrefix(under, p+".") {
			units := -1
			if e.Delta < 0 {
				units = 1
			}
			tcl("%s yview scroll %d units", s.c, units)
			return
		}
	}
}

// checked reports a checkbutton's state.
func checked(v string) bool { return v == "1" || v == "true" }

func atoi(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}

func atof(s string) (float64, error) { return strconv.ParseFloat(strings.TrimSpace(s), 64) }

// label is a ttk label in a style ("" plain, "Muted", "Error", ...).
func label(parent *tk.Window, text, style string, opts ...tk.Opt) *tk.TLabelWidget {
	o := []tk.Opt{tk.Txt(text)}
	if style != "" {
		o = append(o, tk.Style(style+".TLabel"))
	}
	if style == "Heading" {
		o = append(o, tk.Font("DcideHeading")) // the style's font is not taken up
	}
	return parent.TLabel(append(o, opts...)...)
}

// combo is a read-only drop-down of values, showing value.
func combo(parent *tk.Window, value string, width int, values ...string) *tk.TComboboxWidget {
	return parent.TCombobox(tk.Values(tclList(values)), tk.State("readonly"), tk.Textvariable(value), tk.Width(width))
}

// humanBytes is n bytes, rounded.
func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f kB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// tclList is items as one Tcl list: the binding writes a Go slice with
// its spaces escaped as \x20, which Tk then shows.
func tclList(items []string) string {
	out := make([]string, len(items))
	for i, it := range items {
		if it == "" {
			out[i] = "{}"
			continue
		}
		out[i] = quote(it)
	}
	return strings.Join(out, " ")
}

// tip sets a widget's tooltip; text that starts with a dash would be read
// as an option, so it is said in words first.
func tip(w tk.Widget, text string) {
	if strings.HasPrefix(text, "-") {
		text = "Flag " + text
	}
	tk.Tooltip(w, text)
}
