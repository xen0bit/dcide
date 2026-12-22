package gui

import (
	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/helptext"
)

// view is one tab of the window.
type view struct {
	name  string
	frame *tk.TFrameWidget
	help  string
}

// views are the window's tabs, in order.
func (w *window) views() []view {
	return []view{
		{"Ask", w.ask.frame, helptext.Ask},
		{"Flows", w.flows.frame, helptext.Flows},
		{"Batch", w.batch.frame, helptext.Batch},
		{"Transcribe", w.tr.frame, helptext.Transcribe},
		{"Models", w.models.frame, helptext.Models},
		{"Settings", w.settings.frame, helptext.Settings},
		{"Agent", w.agent.frame, helptext.Agent},
	}
}

// selectView shows a tab.
func (w *window) selectView(f *tk.TFrameWidget) {
	for i, v := range w.views() {
		if v.frame == f {
			w.nb.Select(i)
			return
		}
	}
}

// showHelp is F1: what the tab shown is for, how its parts fit, and what
// dcide's words mean.
func (w *window) showHelp() {
	cur := w.current()
	for _, v := range w.views() {
		if v.frame.String() != cur {
			continue
		}
		top := tk.Toplevel()
		top.WmTitle("Help: " + v.name)
		box := newTextBox(top.Window, 30, tk.Width(92))
		box.t.TagConfigure("h", tk.Font("TkHeadingFont"))
		box.appendLine(v.name, "h")
		box.appendLine("")
		box.appendLine(v.help)
		box.appendLine("")
		box.appendLine("Words", "h")
		box.appendLine("")
		box.appendLine(helptext.Glossary)
		box.appendLine("")
		box.appendLine("Keyboard shortcuts", "h")
		box.appendLine("")
		box.appendLine(shortcutsText)
		box.readOnly()
		tk.Grid(box.frame, tk.Row(0), tk.Column(0), tk.Sticky("news"))
		tk.GridRowConfigure(top, 0, tk.Weight(1))
		tk.GridColumnConfigure(top, 0, tk.Weight(1))
		tk.Bind(top, "<Escape>", tk.Command(func() { tk.Destroy(top) }))
		return
	}
	w.showShortcuts()
}
