package gui

import (
	"bufio"
	"context"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/flow"
	"github.com/xen0bit/dcide/internal/input"
)

// inputFile is one -f FILE.
type inputFile struct {
	path string
	root string     // the folder it was added with
	kind input.Kind // sniffed: what dcide will read it as
	info string
	err  error
}

// inputsPanel is what is asked about: files, and text given inline.
type inputsPanel struct {
	w     *window
	frame *tk.TFrameWidget
	files []*inputFile
	// wants is the flow whose files patterns say what a folder gives.
	wants     func() *flow.Flow
	folderBtn *tk.TButtonWidget
	roots     map[string]int // the folders added, and how many files each gave
	tv        *tk.TTreeviewWidget
	state     *textBox
	kind      *tk.TComboboxWidget
	start     *tk.TEntryWidget
	end       *tk.TEntryWidget
	noAudio   *tk.TCheckbuttonWidget
	// segMode is how a long video is cut into passes (auto, whole clip,
	// every N s), segSecs the N, and segNote what that makes of the video
	// shown.
	segMode *tk.TComboboxWidget
	segSecs *tk.TEntryWidget
	segNote *tk.TLabelWidget
	note    *tk.TLabelWidget
	preview *picture
	// shown is the video whose frames the preview is waiting for or
	// showing; retime counts edits of the start and end.
	shown  frameKey
	retime int
	modeF  *tk.TFrameWidget
	// modeLabel is what the choice of mode is of.
	modeLabel *tk.TLabelWidget
	// bar holds the list's buttons, list the list, textHead the text
	// box's heading.
	bar, list, textHead *tk.TFrameWidget
	modeRow             int
	mode                *tk.TComboboxWidget
	// onSelect is called with the selected file's path ("" for none).
	onSelect func(path string)
	// flow: the inputs of a flow run, which each Ask node picks from by
	// name; media holds the video times, which flows do not take.
	flow bool
	// clash is the flow's ask node that would read two of the texts given
	// at once, "" for none.
	clash func(texts []flow.Input) string
	// modeChosen: the user picked how the files are run over.
	modeChosen bool
	// textV shows a text file's content in place of preview, in a flow's
	// inputs; textOf is the file it shows or is reading.
	textV   *textBox
	textOf  string
	media   *tk.TFrameWidget
	heading *tk.TLabelWidget
}

// flowMode makes the panel a flow's inputs, with the selected file's
// content beside the list: the flow runs over each file on its own, or
// over all of them together, each Ask node reading the ones it names.
func (p *inputsPanel) flowMode(clash func(texts []flow.Input) string, wants func() *flow.Flow) {
	p.flow, p.clash, p.wants = true, clash, wants
	tk.Grid(p.folderBtn)
	tk.GridRemove(p.media.Window)
	p.preview.videoHeight = 0
	// The pane is short and wide: two columns, the list over the text's
	// heading and the mode, beside the content over the text and the note.
	p.textV = newTextBox(p.frame.Window, 4).readOnly()
	tcl("grid forget {*}[grid slaves %s]", p.frame)
	tcl("for {set i 0} {$i < 20} {incr i} { grid rowconfigure %s $i -weight 0 }", p.frame)
	at := func(wd tk.Widget, row, col, span int, sticky string) {
		padx := "0"
		if col == 1 {
			padx = "2m 0"
		}
		tk.Grid(wd, tk.Row(row), tk.Column(col), tk.Rowspan(span), tk.Sticky(sticky), tk.Padx(padx), tk.Pady("0.5m"))
	}
	at(p.bar, 0, 0, 1, "w")
	at(p.list, 1, 0, 1, "news")
	at(p.preview.c, 0, 1, 2, "news")
	at(p.textV.frame, 0, 1, 2, "news")
	tk.GridRemove(p.textV.frame.Window)
	at(p.textHead, 2, 0, 1, "nwe")
	at(p.state.frame, 2, 1, 1, "we")
	at(p.modeF, 3, 0, 1, "nw")
	at(p.note, 3, 1, 1, "nw")
	tcl("grid rowconfigure %s 1 -weight 1 -minsize 90", p.frame)
	tcl("grid columnconfigure %s {0 1} -weight 1 -uniform inputs", p.frame)
	p.preview.c.Configure(tk.Height(60))
	tcl("foreach b [winfo children %s] { $b configure -style Small.TButton -width -5 }", p.bar)
	p.tv.Column("kind", tk.Width(60))
	p.tv.Column("info", tk.Width(65))
	p.tv.Heading("answer", tk.Txt("ended"))
	p.modeLabel.Configure(tk.Txt("Run over the files"))
	tip(p.mode, "Each on its own: a run a file, with the text box beside each, as dcide flow run --each. Together: one run, whose Ask nodes read all the files, or the ones they name under Reads.")
	p.state.t.Configure(tk.Height(2))
	p.showMode()
	p.check()
}

// defaultMode picks how a flow's files are run over, until the user picks.
func (p *inputsPanel) defaultMode(each bool) {
	if !p.modeChosen {
		m := modeTogether
		if each {
			m = modeEach
		}
		if p.mode.Textvariable() != m {
			p.mode.Configure(tk.Textvariable(m))
		}
	}
	p.check()
}

// showText shows a text file's content, or a document's text, in place of
// the picture.
func (p *inputsPanel) showText(path string) {
	p.textOf = path
	tk.GridRemove(p.preview.c.Window)
	tk.Grid(p.textV.frame)
	p.textV.set("Reading " + filepath.Base(path) + "…")
	go func() {
		text, err := previewText(path)
		if err != nil {
			text = err.Error()
		}
		post(func() {
			if p.textOf == path {
				p.textV.set(text)
			}
		})
	}()
}

// previewText is the start of what is read of a text file or a document.
func previewText(path string) (string, error) {
	const most = 64 << 10
	var text string
	if input.IsDocument(path) {
		t, err := input.DocumentText(context.Background(), path)
		if err != nil {
			return "", err
		}
		text = t
	} else {
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		defer func() { _ = f.Close() }()
		b, err := io.ReadAll(io.LimitReader(f, most+1))
		if err != nil {
			return "", err
		}
		text = string(b)
	}
	if len(text) > most {
		text = text[:most] + "\n…"
	}
	// Tk takes no NUL, nor half a character.
	return strings.ReplaceAll(strings.ToValidUTF8(text, ""), "\x00", ""), nil
}

// previewHint is the preview with nothing to show.
const previewHint = "Pictures, and the frames read of videos, are shown here."

// The ways several files are asked about.
const (
	modeTogether = "together, as one input"
	modeEach     = "each on its own"
)

func newInputsPanel(w *window, parent *tk.Window) *inputsPanel {
	p := &inputsPanel{w: w, frame: parent.TFrame(tk.Padding("1m"))}
	f := p.frame.Window
	row := 0
	grid := func(wd tk.Widget, opts ...tk.Opt) {
		tk.Grid(wd, append([]tk.Opt{tk.Row(row), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m")}, opts...)...)
		row++
	}
	p.heading = label(f, "Inputs", "Heading")
	grid(p.heading)

	bar := f.TFrame()
	p.bar = bar
	bar.TButton(tk.Txt("Add files…"), tk.Command(func() { p.addDialog() }))
	p.folderBtn = bar.TButton(tk.Txt("Add folder…"), tk.Command(func() {
		chooseFolder("Run over the files in", p.addFolder)
	}))
	tip(p.folderBtn, "the files in a folder, such as a repository: those the flow's files patterns take, else every text file, but what git ignores and what is in dot folders, node_modules and vendor")
	bar.TButton(tk.Txt("Paste paths"), tk.Command(func() { p.pastePaths() }))
	bar.TButton(tk.Txt("Remove"), tk.Command(func() { p.removeSelected() }))
	bar.TButton(tk.Txt("Clear"), tk.Command(func() { p.clear() }))
	for i, c := range tk.WinfoChildren(bar.Window) {
		tk.Grid(c, tk.Row(0), tk.Column(i), tk.Padx("0.5m"))
	}
	tk.GridRemove(p.folderBtn.Window) // for flows: see flowMode
	grid(bar)

	tf := f.TFrame()
	p.list = tf
	var sb *tk.TScrollbarWidget
	p.tv = tf.TTreeview(tk.Columns("kind info answer"), tk.Show("tree headings"), tk.Height(5), tk.Selectmode("extended"),
		tk.Yscrollcommand(func(e *tk.Event) { e.ScrollSet(sb) }))
	sb = tf.TScrollbar(tk.Command(func(e *tk.Event) { e.Yview(p.tv) }))
	p.tv.Heading("#0", tk.Txt("file"), tk.Anchor("w"))
	p.tv.Heading("kind", tk.Txt("read as"), tk.Anchor("w"))
	p.tv.Heading("info", tk.Txt(""), tk.Anchor("w"))
	p.tv.Heading("answer", tk.Txt("answer"), tk.Anchor("w"))
	p.tv.Column("#0", tk.Width(140), tk.Stretch(true))
	p.tv.Column("kind", tk.Width(70), tk.Stretch(false))
	p.tv.Column("info", tk.Width(80), tk.Stretch(false))
	p.tv.Column("answer", tk.Width(90), tk.Stretch(false))
	tk.Grid(p.tv, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.Grid(sb, tk.Row(0), tk.Column(1), tk.Sticky("ns"))
	tk.GridColumnConfigure(tf, 0, tk.Weight(1))
	tk.GridRowConfigure(tf, 0, tk.Weight(1))
	tk.Bind(p.tv, "<<TreeviewSelect>>", tk.Command(func() { p.showSelected() }))
	tk.Bind(p.tv, "<Delete>", tk.Command(func() { p.removeSelected() }))
	grid(tf, tk.Sticky("news"))
	tk.GridRowConfigure(f, row-1, tk.Weight(1))

	// With several files: one question about all of them, or one each.
	p.modeF = f.TFrame()
	p.modeLabel = label(p.modeF.Window, "Several files are asked about", "")
	tk.Grid(p.modeLabel, tk.Row(0), tk.Column(0), tk.Sticky("w"))
	p.mode = combo(p.modeF.Window, modeEach, 20, modeTogether, modeEach)
	tk.Grid(p.mode, tk.Row(0), tk.Column(1), tk.Padx("1m"))
	tip(p.mode, "Each on its own: one answer a file, as dcide --each files; select a file to see its answer. Together: one answer about all the files at once, such as two pictures to compare, as dcide -f A -f B.")
	tk.Bind(p.mode, "<<ComboboxSelected>>", tk.Command(func() { p.modeChosen = true; p.check() }))
	tk.Grid(p.modeF, tk.Row(row), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	p.modeRow = row
	row++

	p.preview = newPicture(f, 300, 150)
	p.preview.videoHeight, p.preview.baseHeight = 230, 150
	grid(p.preview.c)
	tk.TclAfterIdle(func() {
		if p.preview.img == nil && p.shown.path == "" {
			p.preview.message(previewHint)
		}
	})

	sh := f.TFrame()
	p.textHead = sh
	tk.Grid(label(sh.Window, "Text to ask about", "Heading"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	p.kind = combo(sh.Window, "auto", 6, "auto", "text", "json")
	tk.Grid(label(sh.Window, "read as", "Muted"), tk.Row(0), tk.Column(2), tk.Padx("1m"))
	tk.Grid(p.kind, tk.Row(0), tk.Column(3))
	tk.GridColumnConfigure(sh, 1, tk.Weight(1))
	grid(sh)
	p.state = newTextBox(f, 6)
	tk.Bind(p.state.t, "<KeyRelease>", tk.Command(func() { p.check() }))
	grid(p.state.frame, tk.Sticky("news"))
	tk.GridRowConfigure(f, row-1, tk.Weight(2))

	media := f.TFrame()
	// Without a text variable, Textvariable reads "" whatever is typed.
	p.start = media.TEntry(tk.Width(6), tk.Textvariable(""))
	p.end = media.TEntry(tk.Width(6), tk.Textvariable(""))
	p.noAudio = media.TCheckbutton(tk.Txt("Frames only (no sound track)"), tk.Variable(false))
	tk.Grid(label(media.Window, "Video and sound, seconds from", ""), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(p.start, tk.Row(0), tk.Column(1), tk.Padx("0.5m"))
	tk.Grid(label(media.Window, "to", ""), tk.Row(0), tk.Column(2))
	tk.Grid(p.end, tk.Row(0), tk.Column(3), tk.Padx("0.5m"))
	tk.Grid(p.noAudio, tk.Row(1), tk.Column(0), tk.Columnspan(4), tk.Sticky("w"))
	tip(p.end, "Empty: to the end")
	segs := media.TFrame()
	p.segMode = combo(segs.Window, segAuto, 11, segAuto, segWhole, segEvery)
	p.segSecs = segs.TEntry(tk.Width(5), tk.Textvariable("10"))
	tk.Grid(label(segs.Window, "Long videos, read", ""), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(p.segMode, tk.Row(0), tk.Column(1), tk.Padx("0.5m"))
	tk.Grid(p.segSecs, tk.Row(0), tk.Column(2))
	tk.Grid(label(segs.Window, "s", ""), tk.Row(0), tk.Column(3))
	tk.Grid(segs, tk.Row(2), tk.Column(0), tk.Columnspan(4), tk.Sticky("w"), tk.Pady("0.3m 0"))
	tip(p.segMode, "auto: in equal segments, one pass each, so each frame keeps its minimum size (Settings); whole clip: one pass, frames shrinking as the clip gets longer")
	p.segNote = label(media.Window, "", "Muted", tk.Wraplength("75m"))
	tk.Grid(p.segNote, tk.Row(3), tk.Column(0), tk.Columnspan(4), tk.Sticky("w"))
	p.showSegSecs()
	tk.Bind(p.segMode, "<<ComboboxSelected>>", tk.Command(func() {
		p.showSegSecs()
		if p.shown.path != "" {
			p.showSelected()
		}
	}))
	// The frames shown are the frames read: they follow the times, once
	// typing pauses.
	for _, e := range []*tk.TEntryWidget{p.start, p.end, p.segSecs} {
		tk.Bind(e, "<KeyRelease>", tk.Command(func() {
			p.retime++
			n := p.retime
			tk.TclAfter(400*time.Millisecond, func() {
				if n == p.retime && p.shown.path != "" {
					p.showSelected()
				}
			})
		}))
	}
	grid(media)
	p.media = media

	p.note = label(f, "Add files or type text; then ask with Ctrl+Enter.", "Muted", tk.Wraplength("75m"))
	grid(p.note)
	tk.GridColumnConfigure(f, 0, tk.Weight(1))
	p.showMode()
	return p
}

// showMode shows the choice of how several files are asked about, when
// there are several.
func (p *inputsPanel) showMode() {
	if len(p.files) > 1 {
		tk.Grid(p.modeF)
	} else {
		tk.GridRemove(p.modeF.Window)
	}
}

// setTogether is how files brought back were asked about: with one or none
// there was nothing to choose.
func (p *inputsPanel) setTogether(on bool) {
	mode := modeEach
	if on && len(p.files) > 1 {
		mode = modeTogether
	}
	p.mode.Configure(tk.Textvariable(mode))
}

// eachMode reports whether each file is asked about on its own.
func (p *inputsPanel) eachMode() bool {
	return len(p.files) > 1 && p.mode.Textvariable() == modeEach
}

// setAnswer shows file i's answer beside it in the list.
func (p *inputsPanel) setAnswer(i int, answer string) {
	if ids := p.tv.Children(""); i < len(ids) {
		tcl("%s set %s answer %s", p.tv, ids[i], quote(answer))
	}
}

func (p *inputsPanel) clearAnswers() {
	for _, id := range p.tv.Children("") {
		tcl("%s set %s answer {}", p.tv, id)
	}
}

// stateSource is the text box as an input, nil when it is empty.
func (p *inputsPanel) stateSource() *input.Source {
	s := p.state.text()
	if strings.TrimSpace(s) == "" {
		return nil
	}
	src := input.Source{Name: "--state", Data: []byte(s)}
	if k := p.kind.Textvariable(); k == "text" || k == "json" {
		src.Kind = input.Kind(k)
	}
	return &src
}

func (p *inputsPanel) addDialog() {
	openFiles("Add inputs", true, inputFilters, func(paths []string) {
		for _, path := range paths {
			p.add(path)
		}
	})
}

// pastePaths adds the clipboard's paths: one a line, or file:// URIs, as
// file managers copy them.
func (p *inputsPanel) pastePaths() {
	clip := tk.ClipboardGet()
	if tk.Error != nil {
		tk.Error = nil
		p.w.warnf("the clipboard is empty")
		return
	}
	paths := parsePaths(clip)
	if len(paths) == 0 {
		p.w.warnf("the clipboard holds no file paths; paste text into the text box instead")
		return
	}
	for _, path := range paths {
		p.add(path)
	}
}

// parsePaths is the paths in text: lines that are file:// URIs or name
// existing files.
// uriPath is a file:// URI's path on this system: file:///C:/a%20b.png
// is C:\a b.png on Windows, whose URIs put a slash before the drive.
func uriPath(uri string) (string, bool) {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || u.Path == "" {
		return "", false
	}
	p := u.Path
	if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	return filepath.FromSlash(p), true
}

func parsePaths(text string) []string {
	var out []string
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || line == "copy" || line == "cut" {
			continue
		}
		if strings.HasPrefix(line, "file://") {
			if p, ok := uriPath(line); ok {
				line = p
			}
		}
		if st, err := os.Stat(line); err == nil && !st.IsDir() {
			out = append(out, line)
		}
	}
	return out
}

func (p *inputsPanel) add(path string) {
	if !p.insert(path) {
		return
	}
	p.showMode()
	p.showSelected()
	p.check()
}

// addFolder adds the files in dir that the flow wants, naming each by its
// path in dir.
func (p *inputsPanel) addFolder(dir string) {
	p.w.statusRunf("Looking through %s…", dir)
	want := p.wants()
	go func() {
		ins, notes, err := want.TakeFolders([]flow.Input{{Path: dir}}, nil, nil)
		post(func() {
			if err != nil {
				p.w.statusRunf("%v", err)
				p.w.warnf("%v", err)
				return
			}
			if len(ins) > maxListed {
				p.w.warnf("%s: %d files, and this list takes %d: say which under files in the flow's own panel, or use dcide flow run", dir, len(ins), maxListed)
				return
			}
			delete(p.roots, dir)
			for _, in := range ins {
				p.addFrom(dir, in.Path)
			}
			p.showMode()
			p.showSelected()
			p.check()
			p.w.statusRunf("%s", strings.Join(notes, "; "))
		})
	}()
}

// root is the folder every file in the list came from, "" when they did not
// come from one.
func (p *inputsPanel) root() string {
	if len(p.files) == 0 {
		return ""
	}
	for _, f := range p.files {
		if f.root != p.files[0].root {
			return ""
		}
	}
	return p.files[0].root
}

// whole reports whether the list still holds all that the folder root gave.
func (p *inputsPanel) whole(root string) bool {
	n := 0
	for _, f := range p.files {
		if f.root == root {
			n++
		}
	}
	return root != "" && n > 0 && n == p.roots[root]
}

// addFrom adds a file of the folder dir, named by its path in it.
func (p *inputsPanel) addFrom(dir, path string) {
	if !p.insert(path) {
		return
	}
	if p.roots == nil {
		p.roots = map[string]int{}
	}
	p.roots[dir]++
	p.files[len(p.files)-1].root = dir
	if rel, err := filepath.Rel(dir, path); err == nil {
		tcl("%s item %s -text %s", p.tv, p.tv.Children("")[len(p.files)-1], quote(filepath.ToSlash(rel)))
	}
}

// maxListed is how many files the list takes of a folder.
const maxListed = 2000

// insert adds a file to the list, unless it is there.
func (p *inputsPanel) insert(path string) bool {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	for _, f := range p.files {
		if f.path == path {
			return false
		}
	}
	f := sniffFile(path)
	p.files = append(p.files, f)
	kind := string(f.kind)
	if f.err != nil {
		kind = "?"
	}
	id := p.tv.Insert("", "end", tk.Txt(filepath.Base(path)), tk.Values(tclList([]string{kind, f.info})))
	p.tv.Selection("set", id)
	return true
}

// sniffFile says what dcide will read a file as, from its first bytes, as
// the command line does.
func sniffFile(path string) *inputFile {
	f := &inputFile{path: path}
	fh, err := os.Open(path)
	if err != nil {
		f.err, f.info = err, "unreadable"
		return f
	}
	defer func() { _ = fh.Close() }()
	st, _ := fh.Stat()
	if input.IsDocument(path) {
		f.kind, f.info = input.Text, humanBytes(st.Size())
		return f
	}
	head := make([]byte, 64<<10)
	n, _ := io.ReadFull(fh, head)
	head = head[:n]
	k, err := input.Sniff(head)
	switch {
	case err == nil:
	case len(head) == 64<<10:
		k = input.Text // a long text file: not all of it was read
	default:
		f.err, f.info = err, "unreadable"
		return f
	}
	f.kind = k
	f.info = humanBytes(st.Size())
	if k == input.Image {
		if _, err := fh.Seek(0, io.SeekStart); err == nil {
			if c, _, err := image.DecodeConfig(fh); err == nil {
				f.info = fmt.Sprintf("%d×%d", c.Width, c.Height)
			}
		}
	}
	if k == input.Video {
		switch strings.ToLower(filepath.Ext(path)) {
		case ".m4a", ".mka", ".aac":
			f.kind = input.Audio // a sound-only MP4 or Matroska: its tracks tell
		}
	}
	return f
}

func (p *inputsPanel) selectedIndexes() []int {
	sel := map[string]bool{}
	for _, id := range p.tv.Selection("") {
		sel[id] = true
	}
	var out []int
	for i, id := range p.tv.Children("") {
		if sel[id] {
			out = append(out, i)
		}
	}
	return out
}

func (p *inputsPanel) removeSelected() {
	idx := p.selectedIndexes()
	ids := p.tv.Children("")
	for i := len(idx) - 1; i >= 0; i-- {
		p.tv.Delete(ids[idx[i]])
		p.files = append(p.files[:idx[i]], p.files[idx[i]+1:]...)
	}
	p.showMode()
	p.showSelected()
	p.check()
}

func (p *inputsPanel) clear() {
	for _, id := range p.tv.Children("") {
		p.tv.Delete(id)
	}
	p.files = nil
	p.showMode()
	p.state.set("")
	p.shown = frameKey{}
	if p.textV != nil {
		p.showSelected()
	}
	p.preview.message(previewHint)
	p.check()
}

// showSelected previews the selected picture, or the frames d1 reads of
// the selected video; with nothing selected, the first picture, else the
// first video.
func (p *inputsPanel) showSelected() {
	p.shown = frameKey{}
	p.segNote.Configure(tk.Txt(""))
	if p.textV != nil {
		p.textOf = ""
		tk.GridRemove(p.textV.frame.Window)
		tk.Grid(p.preview.c)
	}
	idx := p.selectedIndexes()
	if p.onSelect != nil {
		path := ""
		if len(idx) > 0 {
			path = p.files[idx[0]].path
		}
		p.onSelect(path)
	}
	if len(idx) == 0 {
		if pic := p.firstPicture(); pic != "" {
			p.preview.show(pic, nil)
			return
		}
		if v := p.firstVideo(); v != "" {
			p.showVideo(v)
			return
		}
		p.preview.message(previewHint)
		return
	}
	f := p.files[idx[0]]
	switch {
	case f.err != nil:
		p.preview.message(f.err.Error())
	case f.kind == input.Image:
		p.preview.show(f.path, nil)
	case f.kind == input.Video:
		p.showVideo(f.path)
	case p.textV != nil && (f.kind == input.Text || f.kind == input.JSON):
		p.showText(f.path)
	default:
		p.preview.message(fmt.Sprintf("%s: %s, %s", filepath.Base(f.path), f.kind, f.info))
	}
}

// showVideo shows the frames a question reads of a video, between the
// start and end and cut into passes as asked, decoding them in the
// background.
func (p *inputsPanel) showVideo(path string) {
	start, end, _, err := p.mediaWindow()
	if err == nil {
		_, err = p.segment()
	}
	if err != nil {
		p.shown = frameKey{path: path} // still following the times
		p.segNote.Configure(tk.Txt(""))
		p.preview.message(err.Error())
		return
	}
	k, err := p.frameKey(path, start, end)
	if err != nil {
		p.preview.message(err.Error())
		return
	}
	if k == p.shown {
		return
	}
	p.shown = k
	p.preview.message("Reading the frames d1 reads of " + filepath.Base(path) + "…")
	p.preview.sizeFor(true)
	planVideo(k, func(vp *videoPlan) {
		if p.shown != k {
			return // another file, or other times, since
		}
		if vp.err != nil {
			p.segNote.Configure(tk.Txt(""))
			p.preview.message(vp.err.Error())
			return
		}
		p.segNote.Configure(tk.Txt(planNote(vp.plan)))
		p.preview.showVideo(k, vp.plan)
	})
}

// frameKey is how a question reads the video at path, by the form and
// the settings.
func (p *inputsPanel) frameKey(path string, start, end float64) (frameKey, error) {
	st, err := os.Stat(path)
	if err != nil {
		return frameKey{}, err
	}
	seg, _ := p.segment()
	k := frameKey{path: path, size: st.Size(), mod: st.ModTime(), start: start, end: end, segment: seg, minSide: p.w.prefs.minFrameSide()}
	if _, v, err := assets.DecisionVariantOf(p.w.prefs.settings().D1.Model); err == nil {
		k.rules = d1.VideoRules(v.Family)
	}
	return k, nil
}

// planNote says how a video is read: in how many passes, and how large
// its frames are, beside how large they would be read whole.
func planNote(pl input.Plan) string {
	if pl.Whole {
		return fmt.Sprintf("One pass: frames %d×%d", pl.Width, pl.Height)
	}
	return fmt.Sprintf("%d segments of %.1fs: frames %d×%d (whole, %d×%d)", pl.Len(), pl.Ends[0]-pl.Starts[0], pl.Width, pl.Height, pl.WholeWidth, pl.WholeHeight)
}

// The choices of how a long video is read.
const (
	segAuto  = "auto"
	segWhole = "whole clip"
	segEvery = "every"
)

// showSegSecs enables the seconds a segment when they are asked for.
func (p *inputsPanel) showSegSecs() {
	if p.segMode.Textvariable() == segEvery {
		p.segSecs.Configure(tk.State("normal"))
	} else {
		p.segSecs.Configure(tk.State("disabled"))
	}
}

// segment is input.Options.Segment, as the form says.
func (p *inputsPanel) segment() (float64, error) {
	switch p.segMode.Textvariable() {
	case segWhole:
		return input.SegmentWhole, nil
	case segEvery:
		s := strings.TrimSpace(p.segSecs.Textvariable())
		f, err := atof(s)
		if err != nil || !(f > 0) {
			return 0, fmt.Errorf("a segment is a positive number of seconds, not %q", s)
		}
		return f, nil
	}
	return input.SegmentAuto, nil
}

// setSegment shows a saved input.Options.Segment in the form.
func (p *inputsPanel) setSegment(seg float64) {
	switch {
	case seg == input.SegmentAuto:
		p.segMode.Configure(tk.Textvariable(segAuto))
	case seg < 0:
		p.segMode.Configure(tk.Textvariable(segWhole))
	default:
		p.segMode.Configure(tk.Textvariable(segEvery))
		p.segSecs.Configure(tk.Textvariable(fmtNum(seg)))
	}
	p.showSegSecs()
}

func (p *inputsPanel) firstVideo() string {
	for _, f := range p.files {
		if f.kind == input.Video && f.err == nil {
			return f.path
		}
	}
	return ""
}

func (p *inputsPanel) firstPicture() string {
	for _, f := range p.files {
		if f.kind == input.Image && f.err == nil {
			return f.path
		}
	}
	return ""
}

func (p *inputsPanel) pictures() int {
	n := 0
	for _, f := range p.files {
		if f.kind == input.Image {
			n++
		}
	}
	return n
}

// sources are the inputs as the command line orders them: the files, then
// the inline text.
func (p *inputsPanel) sources() []input.Source {
	var out []input.Source
	for _, f := range p.files {
		out = append(out, input.Source{Name: f.path, Path: f.path})
	}
	if src := p.stateSource(); src != nil {
		out = append(out, *src)
	}
	return out
}

// eachSources are the inputs of each file's own question: the file, then
// the text box, which goes with every file.
func (p *inputsPanel) eachSources() [][]input.Source {
	out := make([][]input.Source, len(p.files))
	for i, f := range p.files {
		out[i] = []input.Source{{Name: f.path, Path: f.path}}
		if src := p.stateSource(); src != nil {
			out[i] = append(out[i], *src)
		}
	}
	return out
}

// check says what is wrong with the inputs before asking.
func (p *inputsPanel) check() string {
	states := 0
	for _, f := range p.files {
		if f.kind == input.Text || f.kind == input.JSON {
			states++
		}
	}
	if strings.TrimSpace(p.state.text()) != "" {
		states++
	}
	msg, style := "", "Muted"
	inline := strings.TrimSpace(p.state.text()) != ""
	if p.flow {
		n := len(p.files) + boolInt(inline)
		switch n {
		case 0:
			msg = "Add the files to run the flow over, or type text; then ▶ Run (Ctrl+Enter)."
		case 1:
			msg = "Every Ask node reads this input."
		default:
			msg = fmt.Sprintf("One run reads all %d inputs: each Ask node reads the ones it names under Reads (a file's name, or text), or all of them. A node can read one text at a time, beside pictures and sound.", n)
		}
		if p.eachMode() {
			msg = fmt.Sprintf("▶ Run runs the flow %d times, once for each file", len(p.files))
			if inline {
				msg += ", with the text below beside it"
			}
			msg += ". Click a file, or its bar, for its result."
		}
		if node := p.textClash(); node != "" {
			msg = fmt.Sprintf("The %s node would read several texts at once, and the model reads one at a time: ", node)
			switch {
			case p.eachMode():
				msg = fmt.Sprintf("The %s node would read a file's text and the text box at once, and the model reads one text at a time: clear the text box, or say under the node's Reads which it reads (item is the file, text the box).", node)
			case len(p.files) > 1:
				msg += "run over each file on its own, or say under the node's Reads which it reads."
			default:
				msg += "say under the node's Reads which it reads."
			}
			p.note.Configure(tk.Txt(msg), tk.Style("Error.TLabel"))
			return msg
		}
		p.note.Configure(tk.Txt(msg), tk.Style("Muted.TLabel"))
		return ""
	}
	textFiles := states
	if inline {
		textFiles--
	}
	switch {
	case len(p.sources()) == 0:
		msg = "Add files or type text; then ask with Ctrl+Enter."
	case p.eachMode() && inline && textFiles > 0:
		msg, style = "Asked on its own, a text or JSON file and the text box would be two texts in one question: clear the text box.", "Error"
	case p.eachMode():
		msg = fmt.Sprintf("Asking about each of the %d files on its own", len(p.files))
		if inline {
			msg += ", each with the text below"
		}
		msg += ". Select a file to see its answer."
	case states > 1:
		msg, style = "One question reads one text or JSON input (sounds and pictures can be added beside it)", "Error"
		if len(p.files) > 1 {
			msg += ": ask about each file on its own"
		}
		msg += "."
	default:
		var parts []string
		if states == 1 {
			parts = append(parts, "a text")
		}
		for _, k := range []input.Kind{input.Image, input.Video, input.Audio} {
			if n := p.count(k); n > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", n, plural(string(k), n)))
			}
		}
		msg = "Asking about " + strings.Join(parts, ", ") + "."
		if len(p.files) > 1 {
			msg = "Asking one question about " + strings.Join(parts, ", ") + " together."
		}
	}
	p.note.Configure(tk.Txt(msg), tk.Style(style+".TLabel"))
	if style == "Error" {
		return msg
	}
	return ""
}

// textClash is the ask node that would read two texts at once in a run
// over the inputs, "" for none.
func (p *inputsPanel) textClash() string {
	var texts, box []flow.Input
	for _, f := range p.files {
		if f.kind == input.Text || f.kind == input.JSON {
			texts = append(texts, flow.Input{Path: f.path})
		}
	}
	if strings.TrimSpace(p.state.text()) != "" {
		box = []flow.Input{{Name: "text"}}
	}
	if !p.eachMode() {
		return p.clash(append(texts, box...))
	}
	for _, t := range texts {
		t.Item = true
		if node := p.clash(append([]flow.Input{t}, box...)); node != "" {
			return node
		}
	}
	return ""
}

func (p *inputsPanel) count(k input.Kind) int {
	n := 0
	for _, f := range p.files {
		if f.kind == k {
			n++
		}
	}
	return n
}

func plural(word string, n int) string {
	if n == 1 {
		return map[string]string{"image": "picture", "video": "video", "audio": "sound"}[word]
	}
	return map[string]string{"image": "pictures", "video": "videos", "audio": "sounds"}[word]
}

// mediaWindow is --start, --end and --no-audio.
func (p *inputsPanel) mediaWindow() (start, end float64, noAudio bool, err error) {
	if s := strings.TrimSpace(p.start.Textvariable()); s != "" {
		if start, err = atof(s); err != nil {
			return 0, 0, false, fmt.Errorf("the start is a number of seconds, not %q", s)
		}
	}
	if s := strings.TrimSpace(p.end.Textvariable()); s != "" {
		if end, err = atof(s); err != nil {
			return 0, 0, false, fmt.Errorf("the end is a number of seconds, not %q", s)
		}
	}
	return start, end, checked(p.noAudio.Variable()), nil
}

// picture is a canvas showing a picture scaled to fit, with boxes drawn
// over it.
type picture struct {
	c     *tk.CanvasWidget
	path  string
	img   image.Image
	boxes []drawnBox
	video *videoView // a video's frames, shown instead of img
	photo *tk.Img
	strip *tk.Img // a video's frames, small
	// videoBound: the keys and clicks that move through a video are bound.
	videoBound bool
	// videoHeight, when set, is the canvas's height while it shows a
	// video, and baseHeight otherwise.
	videoHeight, baseHeight int
	width                   int
	height                  int
	// maxHeight, when set, makes the canvas as tall as the picture needs
	// at its width, up to this many pixels: the picture fills its space.
	maxHeight func() int
}

// drawnBox is a box's edges as fractions of the picture.
type drawnBox struct {
	top, bottom, left, right float64
	label, color             string
	thick                    bool
}

func newPicture(parent *tk.Window, width, height int) *picture {
	p := &picture{c: parent.Canvas(tk.Width(width), tk.Height(height), tk.Highlightthickness(0), tk.Background(pal.field)),
		width: width, height: height}
	canvases = append(canvases, p.c)
	tk.Bind(p.c, "<Configure>", tk.Command(func(e *tk.Event) {
		p.width, p.height = atoi(e.Width), atoi(e.Height)
		if !p.fit() {
			p.redraw()
		}
	}))
	return p
}

// fit sets the canvas's height to show the whole picture at the canvas's
// width, within maxHeight; it reports whether it changed the height, after
// which Tk configures (and so redraws) the canvas again.
func (p *picture) fit() bool {
	if p.maxHeight == nil || p.img == nil || p.width < 10 {
		return false
	}
	b := p.img.Bounds()
	want := int(float64(p.width) * float64(b.Dy()) / float64(b.Dx()))
	if limit := p.maxHeight(); limit > 120 && want > limit {
		want = limit
	}
	want = max(want, 120)
	if d := want - p.height; d > 2 || d < -2 {
		p.c.Configure(tk.Height(want))
		return true
	}
	return false
}

var pictureCache = map[string]image.Image{}

func loadPicture(path string) (image.Image, error) {
	if img, ok := pictureCache[path]; ok {
		return img, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}
	pictureCache[path] = img
	return img, nil
}

func (p *picture) show(path string, boxes []drawnBox) {
	img, err := loadPicture(path)
	if err != nil {
		p.message(err.Error())
		return
	}
	p.path, p.img, p.boxes, p.video = path, img, boxes, nil
	p.sizeFor(false)
	if !p.fit() {
		p.redraw()
	}
}

func (p *picture) clear() { p.path, p.img, p.boxes, p.video = "", nil, nil, nil; p.c.Delete("all") }

// sizeFor makes the canvas as tall as a video, or anything else, wants.
func (p *picture) sizeFor(video bool) {
	if p.videoHeight == 0 {
		return
	}
	h := p.baseHeight
	if video {
		h = p.videoHeight
	}
	if atoi(p.c.Height()) != h {
		p.c.Configure(tk.Height(h))
	}
}

func (p *picture) message(s string) {
	p.clear()
	p.sizeFor(false)
	p.c.CreateText(p.width/2, p.height/2, tk.Txt(s), tk.Fill(pal.muted), tk.Width(max(p.width-20, 50)), tk.Justify("center"))
}

// redraw draws the picture as large as fits, and its boxes.
func (p *picture) redraw() {
	if p.video != nil {
		p.redrawFrames()
		return
	}
	if p.img == nil || p.width < 10 || p.height < 10 {
		return
	}
	p.c.Delete("all")
	b := p.img.Bounds()
	scale := min(float64(p.width)/float64(b.Dx()), float64(p.height)/float64(b.Dy()))
	w, h := max(int(float64(b.Dx())*scale), 1), max(int(float64(b.Dy())*scale), 1)
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), p.img, b, draw.Src, nil)
	for i := 3; i < len(dst.Pix); i += 4 {
		dst.Pix[i] = 255 // the fast path wants opaque pixels
	}
	if p.photo == nil {
		p.photo = tk.NewPhoto(tk.Width(w), tk.Height(h))
	} else {
		p.photo.Configure(tk.Width(w), tk.Height(h))
	}
	_ = p.photo.Put(dst)
	x0, y0 := (p.width-w)/2, (p.height-h)/2
	p.c.CreateImage(x0, y0, tk.Anchor("nw"), tk.Image(p.photo))
	for _, bx := range p.boxes {
		width := 2
		if bx.thick {
			width = 4
		}
		x1, y1 := x0+int(bx.left*float64(w)), y0+int(bx.top*float64(h))
		x2, y2 := x0+int(bx.right*float64(w)), y0+int(bx.bottom*float64(h))
		p.c.CreateRectangle(x1, y1, x2, y2, tk.Outline(bx.color), tk.Width(width))
		if bx.label != "" {
			ty, anchor := y1-2, "sw"
			if ty < 12 {
				ty, anchor = y1+2, "nw"
			}
			p.c.CreateText(x1+2, ty, tk.Anchor(anchor), tk.Txt(bx.label), tk.Fill(bx.color), tk.Font("TkSmallCaptionFont"))
		}
	}
}
