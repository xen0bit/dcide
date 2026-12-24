// Package gui is `dcide gui`: everything the command line does, in a
// window. It draws with Tk (modernc.org/tk9.0, no cgo) and does its work
// through internal/session, the same code the command line runs, so the
// two cannot answer differently.
package gui

import (
	"context"
	"errors"
	"fmt"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/spf13/pflag"
	tk "modernc.org/tk9.0"
	_ "modernc.org/tk9.0/extensions/eval"
	"modernc.org/tk9.0/extensions/themedetector"
	_ "modernc.org/tk9.0/themes/azure"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/session"
)

// window is the application: its views and what they share.
type window struct {
	app   session.App
	prefs Prefs

	nb       *tk.TNotebookWidget
	ask      *askView
	batch    *batchView
	tr       *transcribeView
	models   *modelsView
	settings *settingsView
	flows    *flowsView
	agent    *agentView
	log      *logView

	// human: the person at the window answers the questions, in a
	// dialog, instead of the model. humanBoxes and humanVar show it.
	human      bool
	humanBoxes []*tk.TCheckbuttonWidget
	humanVar   string

	// scripted: a smoke test or screenshots drive the window, so quitting
	// asks nothing.
	scripted bool

	statusModel *tk.TLabelWidget
	statusRun   *tk.TLabelWidget
	statusAgent *tk.TButtonWidget // what an agent just did, on the other tabs
	statusWarn  *tk.TButtonWidget
	warnings    int

	// The asker is opened on the first question and kept, so the model
	// stays loaded between questions, as a daemon's would; changing
	// settings or loading a daemon closes it.
	mu       sync.Mutex
	asker    session.Asker
	askerKey string
	local    string // what the asker reports: "", "loading", the device
}

// Run runs `dcide gui [flags] [FILE...]`.
func Run(args []string, app session.App) error {
	fs := pflag.NewFlagSet("dcide gui", pflag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	help := fs.BoolP("help", "h", false, "show this help")
	shots := fs.String("screenshot", "", "save a picture of each view into this folder, then exit (for docs and tests)")
	smoke := fs.String("smoke", "", "run a scenario - ask, picture:FILE, batch:FILE,FILE..., transcribe:FILE - check it finishes, then exit (for tests)")
	fs.Lookup("smoke").NoOptDefVal = "ask"
	_ = fs.MarkHidden("screenshot")
	_ = fs.MarkHidden("smoke")
	if err := fs.Parse(args); err != nil {
		return session.UsageError{Err: err}
	}
	if *help {
		fmt.Print("Usage: dcide gui [FILE...]\n\nOpens dcide in a window: questions about text, pictures, video and sound,\nbatches, transcription, downloads and the loaded model. FILEs are added as\ninputs. Settings are kept in " + prefsPath() + ".\n\n" + fs.FlagUsages())
		return nil
	}
	if runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" {
		if os.Getenv("WAYLAND_DISPLAY") != "" {
			return errors.New("dcide gui needs X11 or XWayland, and DISPLAY is not set; the command line works without a display: dcide --help")
		}
		return errors.New("no display (DISPLAY is not set); the command line works without one: dcide --help")
	}
	if err := initTk(); err != nil {
		return err
	}
	prefs, perr := loadPrefs()
	w := &window{app: app, prefs: prefs}
	w.build()
	dialogWarn = func(err error) { w.warnf("%v; using Tk's file dialog instead", err) }
	if perr != nil {
		w.warnf("could not read %s: %v; using defaults", prefsPath(), perr)
	}
	for _, f := range fs.Args() {
		if strings.EqualFold(filepath.Ext(f), session.SavedExt) {
			w.openSaved(f)
			continue
		}
		if strings.HasSuffix(f, ".flow.json") {
			w.flows.open(f)
			w.selectView(w.flows.frame)
			continue
		}
		w.ask.addFile(f)
	}
	w.watchModel()
	w.refreshStatus()
	w.agent.feed.follow(w.prefs.Socket)
	defer w.agent.feed.stop()
	defer w.flows.close()
	// Tk errors are collected, not raised: show them rather than lose them.
	_, _ = tk.NewTicker(500*time.Millisecond, func() {
		if tk.Error != nil {
			err := tk.Error
			tk.Error = nil
			w.warnf("Tk: %v", err)
			if *smoke != "" || *shots != "" {
				fmt.Fprintln(os.Stderr, "dcide gui: Tk:", err)
			}
		}
	})
	w.scripted = *smoke != "" || *shots != ""
	switch {
	case *smoke != "":
		w.runSmoke(*smoke, *shots)
	case *shots != "":
		tk.TclAfter(400*time.Millisecond, func() { w.screenshots(*shots, nil) })
	}
	tk.App.Wait()
	w.closeAsker()
	return nil
}

// initTk starts Tk, turning its panics into an error that says what is
// missing.
func initTk() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("could not start the window: %v; on Linux it needs libX11, libXft and libXss (e.g. apt install libx11-6 libxft2 libxss1); the command line works without them: dcide --help", r)
		}
	}()
	tk.ErrorMode = tk.CollectErrors
	tk.Initialize()
	if tk.Error != nil {
		return fmt.Errorf("could not start the window: %w", tk.Error)
	}
	if err := tk.InitializeExtension("eval"); err != nil {
		return fmt.Errorf("could not start the window: %w", err)
	}
	tk.Error = nil
	return nil
}

func (w *window) build() {
	tk.App.WmTitle("dcide")
	tk.WmMinSize(tk.App, 900, 600)
	tk.WmGeometry(tk.App, "1400x880")
	w.applyThemePref() // the ttk styles, before the widgets that use them

	// Body: the views above, the log below, in a vertical pane.
	body := tk.TPanedwindow(tk.Orient("vertical"))
	w.nb = body.TNotebook()
	w.log = newLogView(body.Window)
	body.Add(w.nb.Window, tk.Weight(5))
	body.Add(w.log.frame.Window, tk.Weight(1))

	w.ask = newAskView(w, w.nb.Window)
	w.batch = newBatchView(w, w.nb.Window)
	w.tr = newTranscribeView(w, w.nb.Window)
	w.models = newModelsView(w, w.nb.Window)
	w.settings = newSettingsView(w, w.nb.Window)
	w.flows = newFlowsView(w, w.nb.Window)
	w.agent = newAgentView(w, w.nb.Window)
	for _, v := range w.views() {
		w.nb.Add(v.frame, tk.Txt(" "+v.name+" "), tk.Underline(1))
	}
	tk.Bind(w.nb, "<<NotebookTabChanged>>", tk.Command(func() {
		switch w.current() {
		case w.models.frame.String():
			w.models.refresh(false)
		case w.agent.frame.String():
			w.agentSeen()
		}
	}))

	// Status bar.
	bar := tk.TFrame()
	w.statusModel = label(bar.Window, "", "")
	w.statusRun = label(bar.Window, "", "Muted")
	w.statusAgent = bar.TButton(tk.Txt(""), tk.Style("Toolbutton"), tk.Command(func() { w.selectView(w.agent.frame) }))
	tip(w.statusAgent, "what an AI agent is doing with dcide: click to watch it")
	w.statusWarn = bar.TButton(tk.Txt("Log"), tk.Command(func() { w.log.toggle(body) }))
	tk.Grid(w.statusModel, tk.Row(0), tk.Column(0), tk.Sticky("w"), tk.Padx("2m"))
	tk.Grid(w.statusRun, tk.Row(0), tk.Column(1), tk.Sticky("w"), tk.Padx("2m"))
	tk.Grid(w.statusAgent, tk.Row(0), tk.Column(2), tk.Sticky("e"), tk.Padx("1m"))
	tk.GridRemove(w.statusAgent.Window)
	tk.Grid(w.statusWarn, tk.Row(0), tk.Column(3), tk.Sticky("e"), tk.Padx("1m"), tk.Pady("0.5m"))
	tk.GridColumnConfigure(bar, 1, tk.Weight(1))

	tk.Grid(body, tk.Row(0), tk.Column(0), tk.Sticky("news"), tk.Padx("1m"), tk.Pady("1m"))
	tk.Grid(bar, tk.Row(1), tk.Column(0), tk.Sticky("we"))
	tk.GridRowConfigure(tk.App, 0, tk.Weight(1))
	tk.GridColumnConfigure(tk.App, 0, tk.Weight(1))

	w.applyThemePref() // again, for the views' Text and Canvas colours
	w.menus()
	w.shortcuts()
	tk.Bind(tk.App, "<MouseWheel>", tk.Command(wheel))
	tk.WmProtocol(tk.App, "WM_DELETE_WINDOW", func() { w.quit() })
}

func (w *window) applyThemePref() {
	switch w.prefs.Theme {
	case "dark":
		applyTheme(true)
	case "light":
		applyTheme(false)
	default:
		applyTheme(systemDark())
	}
}

var systemTheme *bool

// systemDark reports whether the desktop prefers dark, asked once: the
// detector cannot be started twice.
func systemDark() bool {
	if systemTheme == nil {
		dark := false
		if err := tk.InitializeExtension("themedetector"); err == nil {
			p, err := themedetector.GetPreference()
			dark = err == nil && p == themedetector.DarkTheme
		}
		tk.Error = nil
		systemTheme = &dark
	}
	return *systemTheme
}

func (w *window) menus() {
	bar := tk.Menu()
	file := bar.Menu()
	file.AddCommand(tk.Lbl("Add files…"), tk.Accelerator("Ctrl+O"), tk.Command(func() { w.ask.addFiles() }))
	file.AddCommand(tk.Lbl("Paste paths"), tk.Command(func() { w.ask.pastePaths() }))
	file.AddSeparator()
	file.AddCommand(tk.Lbl("Open ask or batch…"), tk.Accelerator("Ctrl+Shift+O"), tk.Command(func() { w.openWork() }))
	file.AddCommand(tk.Lbl("Save ask…"), tk.Accelerator("Ctrl+Shift+S"), tk.Command(func() { w.saveWork(false) }))
	file.AddCommand(tk.Lbl("Save batch…"), tk.Command(func() { w.saveWork(true) }))
	file.AddSeparator()
	file.AddCommand(tk.Lbl("Open questions…"), tk.Command(func() { w.ask.q.importSchema() }))
	file.AddCommand(tk.Lbl("Save questions…"), tk.Command(func() { w.ask.q.exportSchema() }))
	file.AddCommand(tk.Lbl("Save answer…"), tk.Accelerator("Ctrl+S"), tk.Command(func() { w.ask.saveResult() }))
	file.AddSeparator()
	file.AddCommand(tk.Lbl("Make a flow from these questions"), tk.Command(func() { w.ask.makeFlow() }))
	file.AddCommand(tk.Lbl("Open flow…"), tk.Command(func() {
		openFiles("Open flow", false, flowFilters, func(p []string) { w.selectView(w.flows.frame); w.flows.open(p[0]) })
	}))
	file.AddCommand(tk.Lbl("Save flow"), tk.Command(func() { w.flows.save() }))
	file.AddCommand(tk.Lbl("History…"), tk.Command(func() {
		w.selectView(w.flows.frame)
		w.flows.bottom.Select(w.flows.histTab)
		w.flows.hist.all.Configure(tk.Variable(true))
		w.flows.hist.refresh()
	}))
	file.AddSeparator()
	file.AddCommand(tk.Lbl("Quit"), tk.Accelerator("Ctrl+Q"), tk.Command(func() { w.quit() }))
	bar.AddCascade(tk.Lbl("File"), tk.Underline(0), tk.Mnu(file))

	run := bar.Menu()
	run.AddCommand(tk.Lbl("Run"), tk.Accelerator("Ctrl+Enter"), tk.Command(func() { w.runCurrent() }))
	run.AddCommand(tk.Lbl("Cancel"), tk.Accelerator("Esc"), tk.Command(func() { w.cancelCurrent() }))
	run.AddSeparator()
	w.humanVar = "::dcideHuman"
	tcl("set %s 0", w.humanVar)
	run.AddCheckbutton(tk.Lbl("Answer questions myself"), tk.Command(func() { w.setHuman(checked(tcl("set %s", w.humanVar))) }))
	tcl("%s entryconfigure end -variable %s", run, w.humanVar)
	run.AddSeparator()
	run.AddCommand(tk.Lbl("Copy as command"), tk.Accelerator("Ctrl+Shift+C"), tk.Command(func() { w.ask.copyCommand() }))
	run.AddCommand(tk.Lbl("Copy as curl"), tk.Command(func() { w.ask.copyCurl() }))
	bar.AddCascade(tk.Lbl("Run"), tk.Underline(0), tk.Mnu(run))

	examples := bar.Menu()
	for _, ex := range examples_ {
		examples.AddCommand(tk.Lbl(ex.Title), tk.Command(func() { w.ask.loadExample(ex) }))
	}
	bar.AddCascade(tk.Lbl("Examples"), tk.Underline(0), tk.Mnu(examples))

	view := bar.Menu()
	for i, v := range w.views() {
		acc := ""
		if i < 9 {
			acc = fmt.Sprintf("Ctrl+%d", i+1)
		}
		view.AddCommand(tk.Lbl(v.name), tk.Accelerator(acc), tk.Command(func() { w.nb.Select(i) }))
	}
	view.AddSeparator()
	view.AddCommand(tk.Lbl("Log"), tk.Accelerator("Ctrl+L"), tk.Command(func() { w.log.toggle(nil) }))
	bar.AddCascade(tk.Lbl("View"), tk.Underline(0), tk.Mnu(view))

	help := bar.Menu()
	help.AddCommand(tk.Lbl("This tab"), tk.Accelerator("F1"), tk.Command(func() { w.showHelp() }))
	help.AddCommand(tk.Lbl("Keyboard shortcuts"), tk.Command(func() { w.showShortcuts() }))
	help.AddCommand(tk.Lbl("About dcide"), tk.Command(func() {
		tk.MessageBox(tk.Title("About dcide"), tk.Msg("dcide "+w.app.Version),
			tk.Detail("Typed questions about text, pictures, video and sound, answered on this machine by a decision model (LiquidAI's d1-2B unless another is picked); sound heard by d1-Omni-2B, or written down by Cohere Transcribe 2 for the others.\n\nEverything here is also on the command line: dcide --help."))
	}))
	bar.AddCascade(tk.Lbl("Help"), tk.Underline(0), tk.Mnu(help))
	tk.App.Configure(tk.Mnu(bar))
}

const shortcutsText = `Ctrl+Enter      run (ask, batch or transcribe, by the view)
Esc             cancel what is running
Ctrl+O          add input files
Ctrl+S          save the answer
Ctrl+Shift+O    open a saved ask or batch
Ctrl+Shift+S    save the ask (on the Batch tab: the batch)
Ctrl+Shift+C    copy the question as a dcide command
Ctrl+1 … 7      Ask, Flows, Batch, Transcribe, Models, Settings, Agent
Ctrl+L          show or hide the log
Ctrl+Q          quit
F1              help on the tab shown
Flows tab       Ctrl+S saves the flow, Delete removes the node
                selected, Esc stops wiring,
                Ctrl+Z and Ctrl+Y undo and redo, Ctrl+wheel zooms,
                the middle button drags the view`

func (w *window) showShortcuts() {
	tk.MessageBox(tk.Title("Keyboard shortcuts"), tk.Msg("Keyboard shortcuts"), tk.Detail(shortcutsText))
}

func (w *window) shortcuts() {
	bind := func(seq string, f func()) { tk.Bind(tk.App, seq, tk.Command(f)) }
	bind("<Control-Return>", w.runCurrent)
	bind("<Control-KP_Enter>", w.runCurrent)
	bind("<Escape>", w.cancelCurrent)
	bind("<Control-o>", func() { w.ask.addFiles() })
	bind("<Control-s>", func() {
		switch w.current() {
		case w.flows.frame.String():
			w.flows.save()
		default:
			w.ask.saveResult()
		}
	})
	bind("<Control-O>", func() { w.openWork() })
	bind("<Control-S>", func() { w.saveWork(w.current() == w.batch.frame.String()) })
	bind("<Control-C>", func() { w.ask.copyCommand() })
	bind("<Control-l>", func() { w.log.toggle(nil) })
	bind("<Control-q>", w.quit)
	bind("<F1>", w.showHelp)
	for i := range min(len(w.views()), 9) {
		bind(fmt.Sprintf("<Control-Key-%d>", i+1), func() { w.nb.Select(i) })
	}
}

func (w *window) current() string { return w.nb.Select(nil) }

func (w *window) runCurrent() {
	switch w.current() {
	case w.batch.frame.String():
		w.batch.run()
	case w.tr.frame.String():
		w.tr.run()
	case w.flows.frame.String():
		w.flows.run()
	default:
		w.nb.Select(0)
		w.ask.run()
	}
}

func (w *window) cancelCurrent() {
	w.ask.cancel()
	w.batch.cancel()
	w.tr.cancel()
	w.models.cancel()
	w.flows.cancel()
}

func (w *window) quit() {
	if !w.scripted && !w.flows.confirmLeave() {
		return
	}
	w.cancelCurrent()
	tk.Destroy(tk.App)
}

// infof, warnf and errorf report in the log; warnings and errors count on
// the status bar's log button.
func (w *window) infof(format string, args ...any) { w.log.add("", format, args...) }

func (w *window) warnf(format string, args ...any) {
	w.log.add("warn", format, args...)
	w.countWarning()
}

func (w *window) errorf(format string, args ...any) {
	w.log.add("error", format, args...)
	w.countWarning()
}

func (w *window) countWarning() {
	w.warnings++
	w.statusWarn.Configure(tk.Txt(fmt.Sprintf("Log (%d)", w.warnings)))
}

// hooks report into the log, from any goroutine.
func (w *window) hooks() session.Hooks {
	h := session.Hooks{Warn: func(f string, a ...any) { s := fmt.Sprintf(f, a...); post(func() { w.warnf("%s", s) }) }}
	if w.prefs.Verbose {
		h.Log = func(f string, a ...any) { s := fmt.Sprintf(f, a...); post(func() { w.infof("%s", s) }) }
	}
	return h
}

// settings are the session settings now, with the speech model's progress
// and log routed to the window.
func (w *window) settingsNow() session.Settings {
	s := w.prefs.settings()
	t := &throttle{}
	s.ASR.Progress = func(e assetsEvent) {
		msg := fmt.Sprintf("Downloading the speech model: %s %s", e.Name, progressText(e.Done, e.Total))
		t.do(func() { w.statusModel.Configure(tk.Txt(msg)) })
	}
	if w.prefs.Verbose {
		h := w.hooks()
		s.ASR.Log = h.Log
	}
	return s
}

// getAsker is the asker for the settings now, opening one if needed. It
// runs in a worker goroutine: finding a daemon asks its socket.
func (w *window) getAsker(ctx context.Context, s session.Settings) (session.Asker, error) {
	key := fmt.Sprintf("%+v|%v|%s|%s|%v", s.D1, s.ASR.Dir+s.ASR.Device+s.ASR.Language, s.Daemon, s.Socket, s.Explicit)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.human {
		return humanAsker{w}, nil
	}
	if w.asker != nil && w.askerKey == key {
		return w.asker, nil
	}
	if w.asker != nil {
		w.asker.Close()
		w.asker = nil
	}
	a, err := session.NewAsker(ctx, s, w.app.Openers, w.hooks())
	if err != nil {
		return nil, err
	}
	w.asker, w.askerKey = a, key
	return a, nil
}

// closeAsker frees this process's model: before loading a daemon, or when
// settings change.
func (w *window) closeAsker() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.asker != nil {
		w.asker.Close()
		w.asker = nil
	}
	w.local = ""
}

// watchModel follows this process's decision model as it downloads and loads.
func (w *window) watchModel() {
	t := &throttle{}
	d1.Watch(func(s d1.Status) {
		var msg string
		switch s.State {
		case d1.StateFetching:
			msg = fmt.Sprintf("Downloading %s: %s %s", w.modelName(), filepath.Base(s.File), progressText(s.Done, s.Total))
		case d1.StateLoading:
			msg = "Loading " + w.modelName() + "…"
		case d1.StateError:
			msg = w.modelName() + " did not load"
		default:
			t.do(func() { w.refreshStatus() })
			return
		}
		t.do(func() { w.statusModel.Configure(tk.Txt(msg)) })
	})
}

// refreshStatus redraws the model part of the status bar: the loaded
// model, or this process's, or neither.
func (w *window) refreshStatus() {
	socket := w.prefs.Socket
	local := w.localDevice()
	go func() {
		st, err := session.DaemonStatus(context.Background(), socket)
		post(func() {
			switch {
			case err == nil && st != nil:
				dev := st.Options.Device
				if st.Info != nil {
					dev = st.Info.Device
				}
				name := st.Options.Model
				if st.Info != nil && st.Info.Model != "" {
					name = st.Info.Model
				}
				if name == "" {
					name = assets.DefaultDecision()
				}
				w.statusModel.Configure(tk.Txt(fmt.Sprintf("● Loaded model (daemon pid %d): %s, %s on %s", st.PID, name, st.State, dev)))
			case local != "":
				w.statusModel.Configure(tk.Txt("● " + w.modelName() + " loaded in this window, on " + local))
			default:
				w.statusModel.Configure(tk.Txt("○ " + w.modelName() + " not loaded: the first question loads it"))
			}
		})
	}()
}

func (w *window) localDevice() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.local
}

func (w *window) setLocalDevice(dev string) {
	if dev == humanDevice {
		return
	}
	w.mu.Lock()
	w.local = dev
	w.mu.Unlock()
}

// openFolder shows a folder in the system's file manager.
func openFolder(path string) error {
	cmd := map[string]string{"linux": "xdg-open", "darwin": "open", "windows": "explorer"}[runtime.GOOS]
	if cmd == "" {
		return errors.New("no file manager known on " + runtime.GOOS)
	}
	return startProcess(cmd, path)
}

func progressText(done, total int64) string {
	if total <= 0 {
		return humanBytes(done)
	}
	return fmt.Sprintf("%.0f%% of %s", 100*float64(done)/float64(total), humanBytes(total))
}

// statusRunf shows what the last run did.
func (w *window) statusRunf(format string, args ...any) {
	w.statusRun.Configure(tk.Txt(strings.TrimSpace(fmt.Sprintf(format, args...))))
}

// modelName is the decision model this window asks.
func (w *window) modelName() string {
	name, _, err := assets.DecisionVariantOf(w.prefs.settings().D1.Model)
	if err != nil {
		return "the decision model"
	}
	return name
}
