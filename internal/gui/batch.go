package gui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/session"
)

// batchView is `dcide --each`: the Ask tab's questions about many items.
type batchView struct {
	w     *window
	frame *tk.TFrameWidget

	source  *tk.TComboboxWidget
	srcNote *tk.TLabelWidget
	list    *textBox
	folder  *tk.TEntryWidget
	glob    *tk.TEntryWidget
	recurse *tk.TCheckbuttonWidget
	follow  *tk.TEntryWidget
	asJSON  *tk.TCheckbuttonWidget
	folderF *tk.TFrameWidget
	followF *tk.TFrameWidget
	listF   *tk.TFrameWidget

	shared    *tk.TCheckbuttonWidget
	jobs      *tk.TSpinboxWidget
	unordered *tk.TCheckbuttonWidget
	failFast  *tk.TCheckbuttonWidget
	filter    *tk.TComboboxWidget

	runBtn    *tk.TButtonWidget
	cancelBtn *tk.TButtonWidget
	progress  *tk.TProgressbarWidget
	stats     *tk.TLabelWidget
	tv        *tk.TTreeviewWidget
	detail    *textBox

	srcRow    int
	cancelRun context.CancelFunc
	rows      []batchRow
	names     []string
}

// batchRow is one item's outcome, kept for export and the detail view.
type batchRow struct {
	oc      session.Outcome
	matched bool
}

var batchSources = []string{"Files", "A folder", "Lines of text", "JSON lines", "Lines of a growing file"}

func newBatchView(w *window, parent *tk.Window) *batchView {
	b := &batchView{w: w, frame: parent.TFrame()}
	pw := b.frame.TPanedwindow(tk.Orient("horizontal"))
	left := pw.TFrame(tk.Padding("1m"))
	right := pw.TFrame(tk.Padding("1m"))
	pw.Add(left.Window, tk.Weight(2))
	pw.Add(right.Window, tk.Weight(5))
	tk.Grid(pw, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(b.frame, 0, tk.Weight(1))
	tk.GridColumnConfigure(b.frame, 0, tk.Weight(1))

	l := left.Window
	row := 0
	grid := func(wd tk.Widget, opts ...tk.Opt) {
		tk.Grid(wd, append([]tk.Opt{tk.Row(row), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m")}, opts...)...)
		row++
	}
	grid(label(l, "Items", "Heading"))
	grid(label(l, "Each item is asked the questions on the Ask tab, on its own.", "Muted", tk.Wraplength("70m")))
	b.source = combo(l, batchSources[0], 22, batchSources...)
	tk.Bind(b.source, "<<ComboboxSelected>>", tk.Command(func() { b.sourceChanged() }))
	grid(b.source)
	b.srcNote = label(l, "", "Muted", tk.Wraplength("70m"))
	grid(b.srcNote)

	b.listF = l.TFrame()
	lbar := b.listF.TFrame()
	lbar.TButton(tk.Txt("Add files…"), tk.Command(func() { b.addFiles() }))
	lbar.TButton(tk.Txt("Load a list…"), tk.Command(func() { b.loadList() }))
	lbar.TButton(tk.Txt("Paste"), tk.Command(func() {
		if s := tk.ClipboardGet(); tk.Error == nil {
			b.list.t.Insert("end", s)
		}
		tk.Error = nil
	}))
	lbar.TButton(tk.Txt("Clear"), tk.Command(func() { b.list.set("") }))
	for i, c := range tk.WinfoChildren(lbar.Window) {
		tk.Grid(c, tk.Row(0), tk.Column(i), tk.Padx("0.3m"))
	}
	b.list = newTextBox(b.listF.Window, 12, tk.Wrap("none"))
	b.asJSON = b.listF.TCheckbutton(tk.Txt("Read each line as JSON (-t json)"), tk.Variable(false))
	tk.Grid(lbar, tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(b.list.frame, tk.Row(1), tk.Column(0), tk.Sticky("news"), tk.Pady("0.5m"))
	tk.GridRowConfigure(b.listF, 1, tk.Weight(1))
	tk.GridColumnConfigure(b.listF, 0, tk.Weight(1))

	b.folderF = l.TFrame()
	b.folder = b.folderF.TEntry(tk.Textvariable(""), tk.Width(24))
	b.glob = b.folderF.TEntry(tk.Textvariable("*"), tk.Width(12))
	b.recurse = b.folderF.TCheckbutton(tk.Txt("Folders inside too"), tk.Variable(true))
	tk.Grid(label(b.folderF.Window, "Folder", "Muted"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(b.folder, tk.Row(0), tk.Column(1), tk.Sticky("we"))
	tk.Grid(b.folderF.TButton(tk.Txt("Choose…"), tk.Command(func() {
		chooseFolder("Ask about each file in", func(d string) { b.folder.Configure(tk.Textvariable(d)) })
	})), tk.Row(0), tk.Column(2), tk.Padx("0.5m"))
	tk.Grid(label(b.folderF.Window, "Names like", "Muted"), tk.Row(1), tk.Column(0), tk.Sticky("w"))
	tk.Grid(b.glob, tk.Row(1), tk.Column(1), tk.Sticky("w"), tk.Pady("0.5m"))
	tip(b.glob, "A pattern, e.g. *.png or *.txt; several with spaces: *.jpg *.png")
	tk.Grid(b.recurse, tk.Row(2), tk.Column(1), tk.Sticky("w"))
	tk.GridColumnConfigure(b.folderF, 1, tk.Weight(1))

	b.followF = l.TFrame()
	b.follow = b.followF.TEntry(tk.Textvariable(""), tk.Width(24))
	tk.Grid(label(b.followF.Window, "File", "Muted"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(b.follow, tk.Row(0), tk.Column(1), tk.Sticky("we"))
	tk.Grid(b.followF.TButton(tk.Txt("Choose…"), tk.Command(func() {
		openFiles("Follow a file", false, nil, func(p []string) { b.follow.Configure(tk.Textvariable(p[0])) })
	})), tk.Row(0), tk.Column(2), tk.Padx("0.5m"))
	tk.GridColumnConfigure(b.followF, 1, tk.Weight(1))

	b.srcRow = row
	row++
	tk.GridRowConfigure(l, b.srcRow, tk.Weight(1))

	opts := l.TLabelframe(tk.Txt(" How "), tk.Padding("1m"))
	o := opts.Window
	b.shared = o.TCheckbutton(tk.Txt("Give each item the Ask tab's inputs too"), tk.Variable(false))
	tip(b.shared, "Like -f FILE or --state beside --each: a reference picture or text that goes with every item, after it")
	b.jobs = o.TSpinbox(tk.From(1), tk.To(64), tk.Width(4), tk.Textvariable("1"))
	b.unordered = o.TCheckbutton(tk.Txt("Show as they finish (--unordered)"), tk.Variable(false))
	b.failFast = o.TCheckbutton(tk.Txt("Stop at the first failure (--fail-fast)"), tk.Variable(false))
	b.filter = combo(o, "Every answer", 14, "Every answer", "Mark yes", "Mark no")
	tip(b.filter, "With one yes/no question: mark the items whose answer is yes (or no), as -e and --invert-match pick them; the threshold is the Ask tab's")
	tk.Grid(b.shared, tk.Row(0), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
	tk.Grid(label(o, "At once (-j)", "Muted"), tk.Row(1), tk.Column(0), tk.Sticky("w"))
	tk.Grid(b.jobs, tk.Row(1), tk.Column(1), tk.Sticky("w"), tk.Pady("0.3m"))
	tk.Grid(b.unordered, tk.Row(2), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
	tk.Grid(b.failFast, tk.Row(3), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
	tk.Grid(label(o, "Filter", "Muted"), tk.Row(4), tk.Column(0), tk.Sticky("w"))
	tk.Grid(b.filter, tk.Row(4), tk.Column(1), tk.Sticky("w"), tk.Pady("0.3m"))
	grid(opts)

	bar := l.TFrame()
	b.runBtn = bar.TButton(tk.Txt("Run batch  (Ctrl+Enter)"), tk.Style("Accent.TButton"), tk.Command(func() { b.run() }))
	b.cancelBtn = bar.TButton(tk.Txt("Cancel"), tk.State("disabled"), tk.Command(func() { b.cancel() }))
	tk.Grid(b.runBtn, tk.Row(0), tk.Column(0))
	tk.Grid(b.cancelBtn, tk.Row(0), tk.Column(1), tk.Padx("1m"))
	grid(bar, tk.Sticky("w"))
	tk.GridColumnConfigure(l, 0, tk.Weight(1))

	// Results.
	r := right.Window
	head := r.TFrame()
	tk.Grid(label(head.Window, "Results", "Heading"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	b.stats = label(head.Window, "", "Muted")
	tk.Grid(b.stats, tk.Row(0), tk.Column(1), tk.Sticky("w"), tk.Padx("2m"))
	ex := head.TMenubutton(tk.Txt("Export"))
	exMenu := ex.Menu(tk.Tearoff(false))
	exMenu.AddCommand(tk.Lbl("JSON lines, as dcide --each prints them…"), tk.Command(func() { b.export("ndjson") }))
	exMenu.AddCommand(tk.Lbl("TSV of the answers, as --each -a prints them…"), tk.Command(func() { b.export("tsv") }))
	exMenu.AddCommand(tk.Lbl("The marked items, as --each -e prints them…"), tk.Command(func() { b.export("matches") }))
	ex.Configure(tk.Mnu(exMenu))
	tk.Grid(ex, tk.Row(0), tk.Column(3))
	tk.GridColumnConfigure(head, 2, tk.Weight(1))
	tk.Grid(head, tk.Row(0), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	b.progress = r.TProgressbar(tk.Mode("determinate"), tk.Maximum(1), tk.Value(0))
	tk.Grid(b.progress, tk.Row(1), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))

	tf := r.TFrame()
	var sb, sx *tk.TScrollbarWidget
	b.tv = tf.TTreeview(tk.Columns("status"), tk.Show("tree headings"), tk.Selectmode("browse"),
		tk.Yscrollcommand(func(e *tk.Event) { e.ScrollSet(sb) }), tk.Xscrollcommand(func(e *tk.Event) { e.ScrollSet(sx) }))
	sb = tf.TScrollbar(tk.Command(func(e *tk.Event) { e.Yview(b.tv) }))
	sx = tf.TScrollbar(tk.Orient("horizontal"), tk.Command(func(e *tk.Event) { e.Xview(b.tv) }))
	tk.Grid(b.tv, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.Grid(sb, tk.Row(0), tk.Column(1), tk.Sticky("ns"))
	tk.Grid(sx, tk.Row(1), tk.Column(0), tk.Sticky("we"))
	tk.GridRowConfigure(tf, 0, tk.Weight(1))
	tk.GridColumnConfigure(tf, 0, tk.Weight(1))
	tk.Bind(b.tv, "<<TreeviewSelect>>", tk.Command(func() { b.showDetail() }))
	restyle = append(restyle, func() {
		b.tv.TagConfigure("failed", tk.Foreground(pal.err))
		b.tv.TagConfigure("matched", tk.Foreground(pal.ok))
		b.tv.TagConfigure("dim", tk.Foreground(pal.muted))
	})
	tk.Grid(tf, tk.Row(2), tk.Column(0), tk.Sticky("news"))
	b.detail = newTextBox(r, 7, tk.Font("TkFixedFont")).readOnly()
	tk.Grid(b.detail.frame, tk.Row(3), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	tk.GridRowConfigure(r, 2, tk.Weight(1))
	tk.GridColumnConfigure(r, 0, tk.Weight(1))

	b.setColumns(nil)
	b.sourceChanged()
	return b
}

func (b *batchView) sourceChanged() {
	for _, f := range []*tk.TFrameWidget{b.listF, b.folderF, b.followF} {
		tk.GridRemove(f.Window)
	}
	show, note := b.listF, ""
	tk.GridRemove(b.asJSON.Window)
	switch b.source.Textvariable() {
	case "Files":
		note = "Paths, one a line (--each paths); each file is one item: a text, picture, video or sound."
	case "A folder":
		show, note = b.folderF, "Every file in the folder whose name matches, as find … | dcide --each paths."
	case "Lines of text":
		note = "Each line is one text to ask about (--each lines)."
		tk.Grid(b.asJSON, tk.Row(2), tk.Column(0), tk.Sticky("w"))
	case "JSON lines":
		note = "Each line is one JSON value to ask about (--each jsonl)."
	case "Lines of a growing file":
		show, note = b.followF, "Each line added to the file is asked about as it arrives, as tail -f FILE | dcide --each lines, until Cancel."
	}
	b.srcNote.Configure(tk.Txt(note))
	tk.Grid(show, tk.Row(b.srcRow), tk.Column(0), tk.Sticky("news"), tk.Pady("0.5m"))
}

func (b *batchView) addFiles() {
	openFiles("Ask about each of", true, inputFilters, func(paths []string) {
		cur := b.list.text()
		if cur != "" && !strings.HasSuffix(cur, "\n") {
			cur += "\n"
		}
		b.list.set(cur + strings.Join(paths, "\n"))
	})
}

func (b *batchView) loadList() {
	openFiles("Load a list", false, []filter{{"Lists", textExts}, allFiles}, func(paths []string) {
		data, err := os.ReadFile(paths[0])
		if err != nil {
			b.w.errorf("%v", err)
			return
		}
		b.list.set(strings.TrimSuffix(string(data), "\n"))
	})
}

// spec is the batch the form describes, with how many items it has (-1:
// not known).
func (b *batchView) spec(ctx context.Context) (session.BatchSpec, int, error) {
	spec := session.BatchSpec{Jobs: max(atoi(b.jobs.Textvariable()), 1), Unordered: checked(b.unordered.Variable()), FailFast: checked(b.failFast.Variable())}
	lines := func() []string {
		var out []string
		for _, l := range strings.Split(b.list.text(), "\n") {
			if strings.TrimSpace(l) != "" {
				out = append(out, l)
			}
		}
		return out
	}
	switch b.source.Textvariable() {
	case "Files":
		spec.Mode, spec.Files = session.EachFiles, lines()
		for i, f := range spec.Files {
			spec.Files[i] = strings.TrimSpace(f)
		}
		return spec, len(spec.Files), nil
	case "A folder":
		files, err := walk(b.folder.Textvariable(), b.glob.Textvariable(), checked(b.recurse.Variable()))
		if err != nil {
			return spec, 0, err
		}
		if len(files) == 0 {
			return spec, 0, errors.New("no file in the folder matches")
		}
		spec.Mode, spec.Files = session.EachFiles, files
		return spec, len(files), nil
	case "Lines of text", "JSON lines":
		ls := lines()
		spec.Mode, spec.List = session.EachLines, strings.NewReader(b.list.text()+"\n")
		if b.source.Textvariable() == "JSON lines" {
			spec.Mode = session.EachJSONL
		} else if checked(b.asJSON.Variable()) {
			spec.Kind = input.JSON
		}
		return spec, len(ls), nil
	default:
		path := strings.TrimSpace(b.follow.Textvariable())
		f, err := os.Open(path)
		if err != nil {
			return spec, 0, err
		}
		spec.Mode, spec.List = session.EachLines, &tail{ctx: ctx, f: f}
		return spec, -1, nil
	}
}

// walk is the files under dir whose names match one of globs.
func walk(dir, globs string, recurse bool) ([]string, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("choose a folder")
	}
	pats := strings.Fields(globs)
	if len(pats) == 0 {
		pats = []string{"*"}
	}
	var out []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != dir && (!recurse || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		for _, p := range pats {
			if ok, _ := filepath.Match(p, d.Name()); ok {
				out = append(out, path)
				break
			}
		}
		return nil
	})
	return out, err
}

// tail reads a file and then what is added to it, until ctx ends: tail -f.
type tail struct {
	ctx context.Context
	f   *os.File
}

func (t *tail) Read(p []byte) (int, error) {
	for {
		n, err := t.f.Read(p)
		if n > 0 {
			return n, nil
		}
		if err != nil && err != io.EOF {
			return 0, err
		}
		select {
		case <-t.ctx.Done():
			_ = t.f.Close()
			return 0, io.EOF
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// setColumns makes the table's columns: the status, then one a question.
func (b *batchView) setColumns(names []string) {
	b.names = names
	cols := append([]string{"status"}, names...)
	cols = append(cols, "seconds")
	ids := make([]string, len(cols))
	for i := range cols {
		ids[i] = "c" + strconv.Itoa(i)
	}
	b.tv.Configure(tk.Columns(tclList(ids)))
	b.tv.Heading("#0", tk.Txt("item"), tk.Anchor("w"))
	b.tv.Column("#0", tk.Width(260), tk.Stretch(true))
	for i, c := range cols {
		b.tv.Heading(ids[i], tk.Txt(c), tk.Anchor("w"))
		b.tv.Column(ids[i], tk.Width(110), tk.Stretch(false))
	}
}

func (b *batchView) run() {
	if b.cancelRun != nil {
		return
	}
	a := b.w.ask
	work, qs, err := a.questionsWork()
	if err != nil {
		b.fail(fmt.Errorf("the questions on the Ask tab: %w", err))
		return
	}
	filter := b.filter.Textvariable()
	if filter != "Every answer" && (len(qs) != 1 || qs[0].Question.Type != "noul") {
		b.fail(session.ErrExitCode)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	spec, total, err := b.spec(ctx)
	if err != nil {
		cancel()
		b.fail(err)
		return
	}
	if checked(b.shared.Variable()) {
		spec.Shared = a.in.sources()
	}
	b.cancelRun = cancel
	for _, id := range b.tv.Children("") {
		b.tv.Delete(id)
	}
	b.rows = nil
	names := make([]string, len(qs))
	for i, q := range qs {
		names[i] = q.Name
	}
	b.setColumns(names)
	b.busy(true, total)
	threshold := a.thresholdValue()
	settings := b.w.settingsNow()
	base := work.Job
	jobOf := func(sources []input.Source) session.Work {
		j := base
		j.Sources = sources
		return session.Work{Job: j, Schema: work.Schema}
	}
	began := time.Now()
	var done, failed, matched int
	go func() {
		asker, err := b.w.getAsker(ctx, settings)
		if err == nil {
			local := asker.Daemon() == nil
			err = session.RunBatch(ctx, asker, spec, jobOf, func(oc session.Outcome) {
				if local && oc.Err == nil {
					b.w.setLocalDevice(oc.Result.Device)
				}
				m := false
				if oc.Err == nil && filter != "Every answer" {
					yes, verr := session.Verdict(oc.Result.Answers[oc.Result.Names[0]], threshold)
					if verr != nil {
						oc.Err = verr
					} else {
						m = yes == (filter == "Mark yes")
					}
				}
				post(func() {
					done++
					if oc.Err != nil {
						failed++
					}
					if m {
						matched++
					}
					b.addRow(batchRow{oc: oc, matched: m}, filter != "Every answer")
					b.showStats(done, failed, matched, total, began, filter != "Every answer")
				})
			})
		}
		post(func() {
			b.cancelRun = nil
			cancel()
			b.busy(false, 0)
			b.w.refreshStatus()
			b.showStats(done, failed, matched, total, began, filter != "Every answer")
			if err != nil {
				b.fail(err)
				return
			}
			b.w.statusRunf("Batch: %d done, %d failed in %.1f s", done, failed, time.Since(began).Seconds())
		})
	}()
}

func (b *batchView) fail(err error) {
	b.stats.Configure(tk.Txt(err.Error()), tk.Style("Error.TLabel"))
	b.w.errorf("batch: %v", err)
}

func (b *batchView) busy(on bool, total int) {
	if on {
		b.runBtn.Configure(tk.State("disabled"))
		b.cancelBtn.Configure(tk.State("normal"))
		if total < 0 {
			b.progress.Configure(tk.Mode("indeterminate"))
			b.progress.Start(15)
		} else {
			b.progress.Configure(tk.Mode("determinate"), tk.Maximum(max(total, 1)), tk.Value(0))
		}
		return
	}
	b.progress.Stop()
	b.progress.Configure(tk.Mode("determinate"))
	b.runBtn.Configure(tk.State("normal"))
	b.cancelBtn.Configure(tk.State("disabled"))
}

func (b *batchView) cancel() {
	if b.cancelRun != nil {
		b.cancelRun()
	}
}

func (b *batchView) showStats(done, failed, matched, total int, began time.Time, filtering bool) {
	s := fmt.Sprintf("%d done", done)
	if total >= 0 {
		s = fmt.Sprintf("%d of %d done", done, total)
		b.progress.Configure(tk.Value(done))
	}
	if failed > 0 {
		s += fmt.Sprintf(", %d failed", failed)
	}
	if filtering {
		s += fmt.Sprintf(", %d marked", matched)
	}
	if done > 0 {
		per := time.Since(began).Seconds() / float64(done)
		s += fmt.Sprintf(" · %.2f s an item", per)
		if total > done && b.cancelRun != nil {
			s += fmt.Sprintf(" · about %s left", (time.Duration(per*float64(total-done)) * time.Second).Round(time.Second))
		}
	}
	b.stats.Configure(tk.Txt(s), tk.Style("Muted.TLabel"))
}

func (b *batchView) addRow(r batchRow, filtering bool) {
	b.rows = append(b.rows, r)
	oc := r.oc
	vals := []string{"ok"}
	tag := ""
	if oc.Err != nil {
		vals[0], tag = "failed: "+strings.TrimPrefix(oc.Err.Error(), oc.Name+": "), "failed"
		for range b.names {
			vals = append(vals, "")
		}
		vals = append(vals, "")
	} else {
		if filtering {
			if r.matched {
				vals[0], tag = "✓ marked", "matched"
			} else {
				tag = "dim"
			}
		}
		for _, n := range oc.Result.Names {
			s, err := session.Scalar(oc.Result.Answers[n])
			if err != nil {
				s = "?"
			}
			if f, err := strconv.ParseFloat(s, 64); err == nil && strings.Contains(s, ".") {
				s = strconv.FormatFloat(f, 'f', 3, 64)
			}
			vals = append(vals, s)
		}
		vals = append(vals, fmt.Sprintf("%.2f", oc.Result.Seconds))
	}
	shown := oc.Shown
	if oc.Line == 0 {
		shown = filepath.Base(shown) // a file: its path is in the detail below
	}
	if len([]rune(shown)) > 200 {
		shown = string([]rune(shown)[:199]) + "…"
	}
	opts := []tk.Opt{tk.Id(strconv.Itoa(len(b.rows) - 1)), tk.Txt(strings.ReplaceAll(shown, "\n", " ")), tk.Values(tclList(vals))}
	if tag != "" {
		opts = append(opts, tk.Tags(tag))
	}
	b.tv.Insert("", "end", opts...)
	b.tv.See(strconv.Itoa(len(b.rows) - 1))
}

func (b *batchView) showDetail() {
	sel := b.tv.Selection("")
	if len(sel) == 0 {
		return
	}
	i := atoi(sel[0])
	if i < 0 || i >= len(b.rows) {
		return
	}
	line, _ := recordLine(b.rows[i].oc, true)
	var out bytes.Buffer
	if json.Indent(&out, []byte(line), "", "  ") == nil {
		line = out.String()
	}
	b.detail.set(line)
}

// recordLine is an outcome as one line of `dcide --each`.
func recordLine(oc session.Outcome, full bool) (string, error) {
	var rec session.BatchRecord
	if oc.Err != nil {
		rec = session.BatchRecord{Input: oc.Shown, Line: oc.Line, Error: strings.TrimPrefix(oc.Err.Error(), oc.Name+": ")}
	} else {
		answers, err := oc.Result.MarshalAnswers()
		if err != nil {
			return "", err
		}
		rec = session.BatchRecord{Input: oc.Shown, Line: oc.Line, Answers: answers}
		if full {
			rec.InputTokens, rec.Seconds = &oc.Result.InputTokens, &oc.Result.Seconds
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rec); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func (b *batchView) export(format string) {
	if len(b.rows) == 0 {
		b.w.warnf("nothing to export yet: run a batch first")
		return
	}
	ext := map[string]string{"ndjson": ".jsonl", "tsv": ".tsv", "matches": ".txt"}[format]
	saveFile("Export", "results"+ext, func(path string) { b.write(path, format) })
}

func (b *batchView) write(path, format string) {
	var out strings.Builder
	for _, r := range b.rows {
		oc := r.oc
		switch format {
		case "ndjson":
			line, err := recordLine(oc, true)
			if err == nil {
				out.WriteString(line + "\n")
			}
		case "tsv":
			if oc.Err != nil {
				continue
			}
			fields := []string{session.TSVEscape(oc.Shown)}
			for _, n := range oc.Result.Names {
				s, _ := session.Scalar(oc.Result.Answers[n])
				fields = append(fields, session.TSVEscape(s))
			}
			out.WriteString(strings.Join(fields, "\t") + "\n")
		case "matches":
			if r.matched {
				out.WriteString(oc.Shown + "\n")
			}
		}
	}
	if err := os.WriteFile(path, []byte(out.String()), 0o644); err != nil {
		b.w.errorf("%v", err)
		return
	}
	b.w.infof("exported %s", path)
}
