package gui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/audio"
	"github.com/xen0bit/dcide/internal/engine"
)

var languageNames = map[string]string{"ar": "Arabic", "de": "German", "el": "Greek", "en": "English", "es": "Spanish", "fr": "French",
	"it": "Italian", "ja": "Japanese", "ko": "Korean", "nl": "Dutch", "pl": "Polish", "pt": "Portuguese", "vi": "Vietnamese", "zh": "Chinese"}

func languageChoices() []string {
	out := []string{"Detect"}
	for _, l := range asr.Languages {
		out = append(out, l+" — "+languageNames[l])
	}
	return out
}

// transcribed is one file written down, as `dcide transcribe --json`
// prints it.
type transcribed struct {
	Input   string     `json:"input"`
	Text    string     `json:"text"`
	Words   []asr.Word `json:"words"`
	Seconds float64    `json:"seconds"`
}

// transcribeView is `dcide transcribe`.
type transcribeView struct {
	w        *window
	frame    *tk.TFrameWidget
	files    *tk.TTreeviewWidget
	paths    []string
	language *tk.TComboboxWidget
	device   *tk.TComboboxWidget
	start    *tk.TEntryWidget
	end      *tk.TEntryWidget

	runBtn    *tk.TButtonWidget
	cancelBtn *tk.TButtonWidget
	progress  *tk.TProgressbarWidget
	note      *tk.TLabelWidget
	out       *textBox
	results   []transcribed

	cancelRun context.CancelFunc
	speech    *engine.Speech
	speechKey string
}

func newTranscribeView(w *window, parent *tk.Window) *transcribeView {
	t := &transcribeView{w: w, frame: parent.TFrame()}
	pw := t.frame.TPanedwindow(tk.Orient("horizontal"))
	left := pw.TFrame(tk.Padding("1m"))
	right := pw.TFrame(tk.Padding("1m"))
	pw.Add(left.Window, tk.Weight(2))
	pw.Add(right.Window, tk.Weight(5))
	tk.Grid(pw, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(t.frame, 0, tk.Weight(1))
	tk.GridColumnConfigure(t.frame, 0, tk.Weight(1))

	l := left.Window
	tk.Grid(label(l, "Sound and video", "Heading"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(label(l, "What is said, written down by Cohere Transcribe 2.", "Muted", tk.Wraplength("70m")), tk.Row(1), tk.Column(0), tk.Sticky("w"))
	bar := l.TFrame()
	bar.TButton(tk.Txt("Add files…"), tk.Command(func() { t.addDialog() }))
	bar.TButton(tk.Txt("Remove"), tk.Command(func() { t.remove() }))
	bar.TButton(tk.Txt("Clear"), tk.Command(func() {
		for _, id := range t.files.Children("") {
			t.files.Delete(id)
		}
		t.paths = nil
	}))
	for i, c := range tk.WinfoChildren(bar.Window) {
		tk.Grid(c, tk.Row(0), tk.Column(i), tk.Padx("0.3m"))
	}
	tk.Grid(bar, tk.Row(2), tk.Column(0), tk.Sticky("w"), tk.Pady("0.5m"))
	t.files = l.TTreeview(tk.Show("tree"), tk.Height(8), tk.Selectmode("extended"))
	tk.Grid(t.files, tk.Row(3), tk.Column(0), tk.Sticky("news"))

	opts := l.TLabelframe(tk.Txt(" How "), tk.Padding("1m"))
	o := opts.Window
	t.language = combo(o, "Detect", 16, languageChoices()...)
	t.device = combo(o, "auto", 7, "auto", "cpu", "gpu", "cuda", "webgpu")
	t.start = o.TEntry(tk.Width(7), tk.Textvariable(""))
	t.end = o.TEntry(tk.Width(7), tk.Textvariable(""))
	rows := []struct {
		text string
		w    tk.Widget
	}{{"Language", t.language}, {"Runs on", t.device}, {"From second", t.start}, {"To second", t.end}}
	for i, r := range rows {
		tk.Grid(label(o, r.text, "Muted"), tk.Row(i), tk.Column(0), tk.Sticky("w"), tk.Padx("0 2m"))
		tk.Grid(r.w, tk.Row(i), tk.Column(1), tk.Sticky("w"), tk.Pady("0.3m"))
	}
	tip(t.end, "Empty: to the end")
	tk.Grid(opts, tk.Row(4), tk.Column(0), tk.Sticky("we"), tk.Pady("1m"))

	rb := l.TFrame()
	t.runBtn = rb.TButton(tk.Txt("Transcribe  (Ctrl+Enter)"), tk.Style("Accent.TButton"), tk.Command(func() { t.run() }))
	t.cancelBtn = rb.TButton(tk.Txt("Cancel"), tk.State("disabled"), tk.Command(func() { t.cancel() }))
	tk.Grid(t.runBtn, tk.Row(0), tk.Column(0))
	tk.Grid(t.cancelBtn, tk.Row(0), tk.Column(1), tk.Padx("1m"))
	tk.Grid(rb, tk.Row(5), tk.Column(0), tk.Sticky("w"))
	t.progress = l.TProgressbar(tk.Mode("determinate"))
	tk.Grid(t.progress, tk.Row(6), tk.Column(0), tk.Sticky("we"), tk.Pady("1m"))
	t.note = label(l, "", "Muted", tk.Wraplength("70m"))
	tk.Grid(t.note, tk.Row(7), tk.Column(0), tk.Sticky("we"))
	tk.GridRowConfigure(l, 3, tk.Weight(1))
	tk.GridColumnConfigure(l, 0, tk.Weight(1))

	r := right.Window
	tk.Grid(label(r, "Transcript", "Heading"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	t.out = newTextBox(r, 20).readOnly()
	restyle = append(restyle, func() {
		t.out.t.TagConfigure("file", tk.Foreground(pal.accent), tk.Font("DcideHeading"))
		t.out.t.TagConfigure("meta", tk.Foreground(pal.muted))
		t.out.t.TagConfigure("error", tk.Foreground(pal.err))
	})
	tk.Grid(t.out.frame, tk.Row(1), tk.Column(0), tk.Sticky("news"), tk.Pady("0.5m"))
	ob := r.TFrame()
	ob.TButton(tk.Txt("Copy text"), tk.Command(func() {
		var b strings.Builder
		for _, x := range t.results {
			b.WriteString(x.Text + "\n")
		}
		tk.ClipboardClear()
		tk.ClipboardAppend(b.String())
	}))
	save := ob.TMenubutton(tk.Txt("Save"))
	sm := save.Menu(tk.Tearoff(false))
	sm.AddCommand(tk.Lbl("Text…"), tk.Command(func() { t.save("txt") }))
	sm.AddCommand(tk.Lbl("TSV: file and text, as for several files…"), tk.Command(func() { t.save("tsv") }))
	sm.AddCommand(tk.Lbl("JSON lines, with words, as --json…"), tk.Command(func() { t.save("jsonl") }))
	save.Configure(tk.Mnu(sm))
	ob.TButton(tk.Txt("Ask about these →"), tk.Command(func() {
		for _, p := range t.paths {
			w.ask.addFile(p)
		}
		w.nb.Select(0)
	}))
	for i, c := range tk.WinfoChildren(ob.Window) {
		tk.Grid(c, tk.Row(0), tk.Column(i), tk.Padx("0.5m"))
	}
	tk.Grid(ob, tk.Row(2), tk.Column(0), tk.Sticky("w"))
	tk.GridRowConfigure(r, 1, tk.Weight(1))
	tk.GridColumnConfigure(r, 0, tk.Weight(1))
	return t
}

func (t *transcribeView) addDialog() {
	openFiles("Transcribe", true, mediaFilters, func(paths []string) {
		for _, p := range paths {
			t.add(p)
		}
	})
}

func (t *transcribeView) add(p string) {
	t.paths = append(t.paths, p)
	t.files.Insert("", "end", tk.Txt(filepath.Base(p)))
}

func (t *transcribeView) remove() {
	sel := map[string]bool{}
	for _, id := range t.files.Selection("") {
		sel[id] = true
	}
	ids := t.files.Children("")
	var keep []string
	for i, id := range ids {
		if sel[id] {
			t.files.Delete(id)
			continue
		}
		keep = append(keep, t.paths[i])
	}
	t.paths = keep
}

func (t *transcribeView) run() {
	if t.cancelRun != nil {
		return
	}
	if len(t.paths) == 0 {
		t.note.Configure(tk.Txt("Add a sound or video file."), tk.Style("Error.TLabel"))
		return
	}
	var start, end float64
	var err error
	if s := strings.TrimSpace(t.start.Textvariable()); s != "" {
		if start, err = atof(s); err != nil {
			t.note.Configure(tk.Txt("The start is a number of seconds."), tk.Style("Error.TLabel"))
			return
		}
	}
	if s := strings.TrimSpace(t.end.Textvariable()); s != "" {
		if end, err = atof(s); err != nil {
			t.note.Configure(tk.Txt("The end is a number of seconds."), tk.Style("Error.TLabel"))
			return
		}
	}
	so := t.w.settingsNow().ASR
	so.Device = t.device.Textvariable()
	if l := t.language.Textvariable(); l != "Detect" {
		so.Language, _, _ = strings.Cut(l, " ")
	} else {
		so.Language = ""
	}
	if err := so.Check(); err != nil {
		t.note.Configure(tk.Txt(err.Error()), tk.Style("Error.TLabel"))
		return
	}
	if t.w.app.Openers.OpenASR == nil {
		t.note.Configure(tk.Txt("this dcide has no speech model"), tk.Style("Error.TLabel"))
		return
	}
	key := fmt.Sprintf("%s|%s|%s|%s", so.Dir, so.Device, so.Language, so.CacheDir)
	if t.speech == nil || key != t.speechKey {
		if t.speech != nil {
			t.speech.Close()
		}
		open := t.w.app.Openers.OpenASR
		t.speech = &engine.Speech{Open: func(ctx context.Context) (engine.Transcriber, error) { return open(ctx, so) }}
		t.speechKey = key
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.cancelRun = cancel
	t.busy(true)
	t.results = nil
	t.out.set("")
	paths := append([]string(nil), t.paths...)
	speech := t.speech
	verbose := t.w.prefs.Verbose
	t.progress.Configure(tk.Maximum(len(paths)), tk.Value(0))
	go func() {
		// Every input is decoded before the model loads, so a bad one is
		// refused before a download.
		pcms := make([]audio.PCM, len(paths))
		var err error
		for i, p := range paths {
			if pcms[i], err = audio.DecodeFile(p, start, end); err != nil {
				err = fmt.Errorf("%s: %w", filepath.Base(p), err)
				break
			}
		}
		var tr engine.Transcriber
		if err == nil {
			post(func() { t.note.Configure(tk.Txt("Loading the speech model…"), tk.Style("Muted.TLabel")) })
			if tr, err = speech.Get(ctx); err != nil {
				err = fmt.Errorf("loading the speech model: %w", err)
			} else if verbose {
				info := tr.Info()
				post(func() {
					t.w.infof("speech model (%s) on %s, loaded in %.1fs%s", info.Source, info.Device, info.LoadSeconds, info.FallbackNote())
				})
			}
		}
		for i := 0; err == nil && i < len(paths); i++ {
			began := time.Now()
			post(func() {
				t.note.Configure(tk.Txt(fmt.Sprintf("Transcribing %s (%d of %d)…", filepath.Base(paths[i]), i+1, len(paths))), tk.Style("Muted.TLabel"))
			})
			var x asr.Transcript
			if x, err = tr.Transcribe(ctx, pcms[i]); err != nil {
				err = fmt.Errorf("%s: %w", filepath.Base(paths[i]), err)
				break
			}
			rec := transcribed{Input: paths[i], Text: x.Text, Words: x.Words, Seconds: math.Round(time.Since(began).Seconds()*1000) / 1000}
			dur := pcms[i].Seconds()
			post(func() {
				t.results = append(t.results, rec)
				t.out.appendLine(filepath.Base(rec.Input), "file")
				t.out.appendLine(fmt.Sprintf("%.1f s of sound, written down in %.1f s", dur, rec.Seconds), "meta")
				t.out.appendLine(rec.Text + "\n")
				t.progress.Configure(tk.Value(len(t.results)))
			})
		}
		post(func() {
			t.cancelRun = nil
			cancel()
			t.busy(false)
			switch {
			case err != nil && ctx.Err() != nil:
				t.note.Configure(tk.Txt("Cancelled."), tk.Style("Muted.TLabel"))
			case err != nil:
				t.note.Configure(tk.Txt(err.Error()), tk.Style("Error.TLabel"))
				t.w.errorf("transcribe: %v", err)
			default:
				t.note.Configure(tk.Txt(fmt.Sprintf("Done: %d written down.", len(t.results))), tk.Style("OK.TLabel"))
				t.w.statusRunf("Transcribed %d", len(t.results))
			}
		})
	}()
}

func (t *transcribeView) busy(on bool) {
	if on {
		t.runBtn.Configure(tk.State("disabled"))
		t.cancelBtn.Configure(tk.State("normal"))
		return
	}
	t.runBtn.Configure(tk.State("normal"))
	t.cancelBtn.Configure(tk.State("disabled"))
}

func (t *transcribeView) cancel() {
	if t.cancelRun != nil {
		t.cancelRun()
	}
}

func (t *transcribeView) save(format string) {
	if len(t.results) == 0 {
		t.w.warnf("nothing to save yet: transcribe first")
		return
	}
	ext := map[string]string{"txt": ".txt", "tsv": ".tsv", "jsonl": ".jsonl"}[format]
	saveFile("Save transcript", "transcript"+ext, func(path string) { t.write(path, format) })
}

func (t *transcribeView) write(path, format string) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	for _, r := range t.results {
		switch format {
		case "txt":
			b.WriteString(r.Text + "\n")
		case "tsv":
			fmt.Fprintf(&b, "%s\t%s\n", tsv(r.Input), tsv(r.Text))
		case "jsonl":
			_ = enc.Encode(r)
		}
	}
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.w.errorf("%v", err)
		return
	}
	t.w.infof("saved %s", path)
}
