package gui

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/session"
)

// Saving and opening an ask or a batch (session.Saved): File > Save ask…,
// Save batch…, Open ask or batch…, and `dcide gui FILE.dcide`.

var savedFilters = []filter{{"dcide asks and batches", []string{session.SavedExt}}, jsonFilters[0], allFiles}

// The batch sources' labels, by their names in a saved file.
var sourceLabels = map[string]string{
	session.SourceFiles:  batchSources[0],
	session.SourceFolder: batchSources[1],
	session.SourceLines:  batchSources[2],
	session.SourceJSONL:  batchSources[3],
	session.SourceFollow: batchSources[4],
}

var markLabels = map[string]string{"": "Every answer", "yes": "Mark yes", "no": "Mark no"}

func keyOf(m map[string]string, label string) string {
	for k, v := range m {
		if v == label {
			return k
		}
	}
	return ""
}

func fmtNum(v float64) string {
	if v == 0 {
		return ""
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// setCheck ticks c or clears it. Tk shows a checkbutton ticked when its
// variable holds its on-value, "1": tk.Variable(true) would store "true".
func setCheck(c *tk.TCheckbuttonWidget, on bool) {
	v := 0
	if on {
		v = 1
	}
	c.Configure(tk.Variable(v))
}

// saved is the Ask tab as a saved ask; a batch adds its own setup.
func (a *askView) saved() (session.Saved, error) {
	js := a.q.builderJSON()
	if a.q.onJSONTab() {
		js = a.q.json.text()
	}
	if _, err := session.ParseSchema([]byte(js)); err != nil {
		return session.Saved{}, fmt.Errorf("the questions: %w", err)
	}
	opts, err := a.options()
	if err != nil {
		return session.Saved{}, err
	}
	start, end, noAudio, err := a.in.mediaWindow()
	if err != nil {
		return session.Saved{}, err
	}
	s := session.Saved{Kind: session.SavedAsk, Questions: json.RawMessage(js), Options: session.SavedOptions{Options: opts}}
	if t := strings.TrimSpace(a.threshold.Textvariable()); t != "" && t != "0.5" {
		v, err := atof(t)
		if err != nil {
			return s, fmt.Errorf("yes from is a number, not %q", t)
		}
		s.Options.Threshold = &v
	}
	in := &s.Inputs
	for _, f := range a.in.files {
		in.Files = append(in.Files, f.path)
	}
	in.Text = a.in.state.text()
	if strings.TrimSpace(in.Text) == "" {
		in.Text = ""
	}
	if k := a.in.kind.Textvariable(); k != "auto" {
		in.ReadAs = k
	}
	in.Each = a.in.eachMode()
	in.Start, in.End, in.NoAudio = start, end, noAudio
	if seg, err := a.in.segment(); err == nil && seg != input.SegmentAuto {
		in.Segment = input.FormatSegment(seg)
	}
	return s, nil
}

// apply fills the Ask tab from a saved ask or batch.
func (a *askView) apply(s *session.Saved) error {
	sc, err := session.ParseSchema(s.Questions)
	if err != nil {
		return err
	}
	a.q.nb.Select(0)
	a.q.loadSchema(sc.Object)

	o := s.Options
	a.setSize.Configure(tk.Textvariable(itoaOrEmpty(o.SetSize)))
	setCheck(a.uncal, o.Uncalibrated)
	a.readout.Configure(tk.Textvariable(firstNonEmpty(o.ScoreReadout, "median")))
	abstain := ""
	if o.AbstainBelow != nil {
		abstain = strconv.FormatFloat(*o.AbstainBelow, 'g', -1, 64)
	}
	a.abstain.Configure(tk.Textvariable(abstain))
	threshold := "0.5"
	if o.Threshold != nil {
		threshold = strconv.FormatFloat(*o.Threshold, 'g', -1, 64)
	}
	a.threshold.Configure(tk.Textvariable(threshold))
	if (o.SetSize != 0 || o.Uncalibrated || o.ScoreReadout != "" || o.AbstainBelow != nil || o.Threshold != nil) && !a.advShown {
		a.toggleAdvanced()
	}

	in := s.Inputs
	a.in.clear()
	for _, f := range in.Files {
		a.in.add(f)
	}
	a.in.state.set(in.Text)
	a.in.kind.Configure(tk.Textvariable(firstNonEmpty(in.ReadAs, "auto")))
	mode := modeTogether
	if in.Each {
		mode = modeEach
	}
	a.in.mode.Configure(tk.Textvariable(mode))
	a.in.start.Configure(tk.Textvariable(fmtNum(in.Start)))
	a.in.end.Configure(tk.Textvariable(fmtNum(in.End)))
	setCheck(a.in.noAudio, in.NoAudio)
	seg, err := input.ParseSegment(in.Segment)
	if err != nil {
		return err
	}
	a.in.setSegment(seg)
	a.in.showSelected() // a video's frames, between the times opened
	a.in.showMode()
	a.in.check()
	a.perFile, a.last, a.lastErr, a.lastQs, a.lastSrc = nil, nil, nil, nil, nil
	a.in.clearAnswers()
	a.res.message("", "Opened: ask with Ctrl+Enter.")
	a.checkReady()
	return nil
}

// setup is the Batch tab's items and how they are run.
func (b *batchView) setup() *session.BatchSetup {
	s := &session.BatchSetup{
		Source: keyOf(sourceLabels, b.source.Textvariable()),
		Folder: strings.TrimSpace(b.folder.Textvariable()), Glob: strings.TrimSpace(b.glob.Textvariable()),
		Recurse: checked(b.recurse.Variable()), Follow: strings.TrimSpace(b.follow.Textvariable()),
		SharedInputs: checked(b.shared.Variable()), Jobs: max(atoi(b.jobs.Textvariable()), 1),
		Unordered: checked(b.unordered.Variable()), FailFast: checked(b.failFast.Variable()),
		Mark: keyOf(markLabels, b.filter.Textvariable()),
	}
	switch s.Source {
	case session.SourceFiles, session.SourceLines, session.SourceJSONL:
		for _, l := range strings.Split(b.list.text(), "\n") {
			if s.Source == session.SourceFiles {
				l = strings.TrimSpace(l)
			}
			if strings.TrimSpace(l) != "" {
				s.Items = append(s.Items, l)
			}
		}
		s.LinesAsJSON = s.Source == session.SourceLines && checked(b.asJSON.Variable())
	}
	if s.Source != session.SourceFolder {
		s.Folder, s.Glob, s.Recurse = "", "", false
	}
	if s.Source != session.SourceFollow {
		s.Follow = ""
	}
	return s
}

// apply fills the Batch tab from a saved batch.
func (b *batchView) apply(s *session.BatchSetup) {
	b.source.Configure(tk.Textvariable(sourceLabels[s.Source]))
	b.list.set(strings.Join(s.Items, "\n"))
	b.folder.Configure(tk.Textvariable(s.Folder))
	b.glob.Configure(tk.Textvariable(firstNonEmpty(s.Glob, "*")))
	setCheck(b.recurse, s.Recurse || s.Source != session.SourceFolder)
	b.follow.Configure(tk.Textvariable(s.Follow))
	setCheck(b.asJSON, s.LinesAsJSON)
	setCheck(b.shared, s.SharedInputs)
	b.jobs.Configure(tk.Textvariable(strconv.Itoa(max(s.Jobs, 1))))
	setCheck(b.unordered, s.Unordered)
	setCheck(b.failFast, s.FailFast)
	b.filter.Configure(tk.Textvariable(markLabels[s.Mark]))
	b.sourceChanged()
}

// saveWork saves the Ask tab, or with batch the Batch tab and the Ask
// tab's questions it asks.
func (w *window) saveWork(batch bool) {
	s, err := w.ask.saved()
	if err != nil {
		w.errorf("not saved: %v", err)
		return
	}
	name := "ask" + session.SavedExt
	if batch {
		s.Kind, s.Batch = session.SavedBatch, w.batch.setup()
		name = "batch" + session.SavedExt
		if !s.Batch.SharedInputs {
			s.Inputs = session.SavedInputs{} // not part of the batch
		}
	}
	saveFile("Save "+s.Kind, name, func(path string) {
		if filepath.Ext(path) == "" {
			path += session.SavedExt
		}
		if err := session.WriteSaved(path, s); err != nil {
			w.errorf("saving %s: %v", path, err)
			return
		}
		w.infof("saved the %s to %s; File > Open ask or batch opens it again, and dcide -s %s asks its questions", s.Kind, path, shellQuote(path))
	})
}

func (w *window) openWork() {
	openFiles("Open ask or batch", false, savedFilters, func(p []string) { w.openSaved(p[0]) })
}

// openSaved fills the Ask tab (and for a batch the Batch tab) from a file.
func (w *window) openSaved(path string) {
	s, err := session.ReadSaved(path)
	if err != nil {
		w.errorf("%v", err)
		tk.MessageBox(tk.Icon("error"), tk.Title("Open ask or batch"), tk.Msg("dcide cannot open this file."), tk.Detail(err.Error()))
		return
	}
	if err := w.ask.apply(s); err != nil {
		w.errorf("%s: %v", path, err)
		return
	}
	view := 0
	if s.Kind == session.SavedBatch {
		w.batch.apply(s.Batch)
		view = 1
	}
	w.nb.Select(view)
	var missing []string
	for _, f := range w.ask.in.files {
		if f.err != nil {
			missing = append(missing, filepath.Base(f.path))
		}
	}
	w.infof("opened the %s %s", s.Kind, path)
	if len(missing) > 0 {
		w.warnf("%s: cannot read %s", filepath.Base(path), strings.Join(missing, ", "))
	}
}
