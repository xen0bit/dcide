package gui

import (
	"fmt"
	"time"

	tk "modernc.org/tk9.0"
)

// logView is the GUI's stderr: warnings, -v lines and errors, timestamped.
type logView struct {
	frame  *tk.TFrameWidget
	box    *textBox
	hidden bool
}

func newLogView(parent *tk.Window) *logView {
	l := &logView{frame: parent.TFrame()}
	head := l.frame.TFrame()
	label(head.Window, "Log", "Muted").Configure(tk.Font("TkSmallCaptionFont"))
	clear := head.TButton(tk.Txt("Clear"), tk.Command(func() { l.box.set("") }))
	copyBtn := head.TButton(tk.Txt("Copy"), tk.Command(func() { tk.ClipboardClear(); tk.ClipboardAppend(l.box.text()) }))
	tk.Grid(tk.WinfoChildren(head.Window)[0], tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(copyBtn, tk.Row(0), tk.Column(2), tk.Padx("1m"))
	tk.Grid(clear, tk.Row(0), tk.Column(3))
	tk.GridColumnConfigure(head, 1, tk.Weight(1))
	l.box = newTextBox(l.frame.Window, 4, tk.Font("TkFixedFont")).readOnly()
	restyle = append(restyle, func() {
		l.box.t.TagConfigure("warn", tk.Foreground(pal.warn))
		l.box.t.TagConfigure("error", tk.Foreground(pal.err))
		l.box.t.TagConfigure("time", tk.Foreground(pal.muted))
	})
	tk.Grid(head, tk.Row(0), tk.Column(0), tk.Sticky("we"))
	tk.Grid(l.box.frame, tk.Row(1), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(l.frame, 1, tk.Weight(1))
	tk.GridColumnConfigure(l.frame, 0, tk.Weight(1))
	return l
}

func (l *logView) add(tag, format string, args ...any) {
	l.box.t.Configure(tk.State("normal"))
	l.box.t.Insert("end", time.Now().Format("15:04:05 "), "time")
	l.box.t.Insert("end", fmt.Sprintf(format, args...)+"\n", tag)
	l.box.t.Configure(tk.State("disabled"))
	l.box.t.See("end")
}

// toggle shows or hides the log pane.
func (l *logView) toggle(_ *tk.TPanedwindowWidget) {
	parent := tcl("winfo parent %s", l.frame)
	if l.hidden {
		tcl("%s add %s -weight 1", parent, l.frame)
	} else {
		tcl("%s forget %s", parent, l.frame)
	}
	l.hidden = !l.hidden
}
