package gui

import (
	"os"
	"path/filepath"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/flow"
)

// A flow open here may be an agent's too: it edits the file while the
// person does. Neither's work is replaced without the person choosing.

// diskFile is a file as it was last seen.
type diskFile struct {
	text string
	mod  time.Time
	size int64
	ok   bool
}

func readDisk(path string) diskFile {
	if path == "" {
		return diskFile{}
	}
	st, err := os.Stat(path)
	if err != nil {
		return diskFile{}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return diskFile{}
	}
	return diskFile{string(b), st.ModTime(), st.Size(), true}
}

// diskChanged reports whether the open flow's file is not what this window
// last read or wrote, nor the flow as it is here.
func (v *flowsView) diskChanged() bool {
	if v.path == "" || !v.disk.ok {
		return false
	}
	if st, err := os.Stat(v.path); err != nil || st.ModTime().Equal(v.disk.mod) && st.Size() == v.disk.size {
		return false // the same, or gone: saving writes it again
	}
	now := readDisk(v.path)
	if !now.ok {
		return false
	}
	if now.text != v.disk.text {
		mine := v.marshal()
		if f, err := flow.Parse([]byte(now.text)); err != nil || !sameFlow(f, mine) {
			return true
		}
		v.saved = mine
	}
	v.disk = now
	return false
}

// sameFlow reports whether f is the flow marshalled as text.
func sameFlow(f *flow.Flow, text string) bool {
	f.Layout(false)
	b, err := f.Marshal()
	return err == nil && string(b) == text
}

// watchDisk looks at the open flow's file every so often.
func (v *flowsView) watchDisk() {
	tk.TclAfter(1500*time.Millisecond, func() {
		if v.cancelRun == nil && !v.banner.shown && v.diskChanged() {
			v.askDisk()
		}
		v.watchDisk()
	})
}

// askDisk offers the file as it is on disk, or the flow as it is here.
func (v *flowsView) askDisk() {
	name := filepath.Base(v.path)
	text := name + " has changed on disk since you opened it: your agent, or another program, wrote it."
	if v.dirty() {
		text += " Your changes here are not saved."
	}
	v.banner.show(text,
		bannerButton{"Reload", "open the file as it is now, in place of the flow here", v.reload},
		bannerButton{"Keep mine", "go on with the flow here; Save then replaces the file", v.keepMine},
		bannerButton{"Save mine as…", "keep the flow here in a file of its own", v.saveAs},
	)
}

// keepMine goes on with the flow here: Save then replaces the file.
func (v *flowsView) keepMine() {
	v.disk = readDisk(v.path)
	// What is here is not what the file has.
	if f, err := flow.Parse([]byte(v.disk.text)); err != nil || !sameFlow(f, v.marshal()) {
		v.saved = v.disk.text
	}
	v.banner.hide()
	v.draw()
}

// reload opens the file again, whatever is here.
func (v *flowsView) reload() {
	f, err := flow.Load(v.path)
	if err != nil {
		v.w.errorf("flows: %v", err)
		v.w.statusRunf("%s is not a flow dcide reads as it is now; yours is still here", filepath.Base(v.path))
		return
	}
	v.setFlow(f, v.path)
	v.tests.load()
	v.w.statusRunf("Opened %s as it is on disk", filepath.Base(v.path))
}

// agentOrigin is where a flow with no file came from: the agent's flow,
// and its version when it was opened.
type agentOrigin struct {
	key, agent, text string
}

// loader reads sub-flows: those an agent's flow came with, or files.
func (v *flowsView) loader() func(string) (*flow.Flow, error) {
	lent := v.lent
	return func(p string) (*flow.Flow, error) {
		if f := lent[filepath.Base(p)]; f != nil {
			return f.Clone(), nil
		}
		return flow.Load(p)
	}
}

// saveLent writes an agent's sub-flows beside the flow, now that it has a
// file, where its nodes look for them.
func (v *flowsView) saveLent() {
	lent := v.lent
	v.lent, v.agent = nil, nil
	seen := map[string]bool{}
	var walk func(f *flow.Flow, dir string)
	walk = func(f *flow.Flow, dir string) {
		for _, n := range f.Nodes {
			sub := lent[filepath.Base(n.Flow)]
			if n.Kind != flow.KindFlow || sub == nil || !filepath.IsLocal(n.Flow) {
				continue
			}
			p := filepath.Join(dir, n.Flow)
			if seen[p] {
				continue
			}
			seen[p] = true
			if fileExists(p) {
				v.w.infof("%s is there already, and was left as it is", p)
			} else if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				v.w.errorf("save the sub-flow: %v", err)
			} else if err := sub.Save(p); err != nil {
				v.w.errorf("save the sub-flow: %v", err)
			} else {
				v.w.infof("saved %s, which the flow runs", p)
			}
			walk(sub, filepath.Dir(p))
		}
	}
	walk(v.f, filepath.Dir(v.path))
}

// banner is a line above a view, with what to do about it.
type banner struct {
	frame *tk.TFrameWidget
	text  *tk.TLabelWidget
	bar   *tk.TFrameWidget
	btns  []*tk.TButtonWidget
	shown bool
}

type bannerButton struct {
	text, help string
	do         func()
}

func newBanner(f *tk.Window, row int) *banner {
	b := &banner{frame: f.TFrame(tk.Padding("2m 1m"))}
	b.text = label(b.frame.Window, "", "Warn", tk.Wraplength("230m"), tk.Justify("left"))
	b.bar = b.frame.TFrame()
	tk.Grid(b.text, tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(b.bar, tk.Row(0), tk.Column(1), tk.Sticky("e"), tk.Padx("2m 0"))
	tk.GridColumnConfigure(b.frame, 0, tk.Weight(1))
	tk.Grid(b.frame, tk.Row(row), tk.Column(0), tk.Sticky("we"))
	tk.GridRemove(b.frame.Window)
	return b
}

func (b *banner) show(text string, buttons ...bannerButton) {
	for _, w := range b.btns {
		tk.Destroy(w)
	}
	b.btns = nil
	b.text.Configure(tk.Txt(text))
	for _, x := range buttons {
		w := b.bar.TButton(tk.Txt(x.text), tk.Style("Small.TButton"), tk.Command(x.do))
		tip(w, x.help)
		tk.Pack(w, tk.Side("left"), tk.Padx("0 0.5m"))
		b.btns = append(b.btns, w)
	}
	tk.Grid(b.frame)
	b.shown = true
}

func (b *banner) hide() {
	if b.shown {
		tk.GridRemove(b.frame.Window)
		b.shown = false
	}
}
