package gui

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/config"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/session"
)

// modelsView is `dcide status`, `fetch`, `load` and `unload`.
type modelsView struct {
	w     *window
	frame *tk.TFrameWidget

	sys      *textBox
	report   *session.StatusReport
	probeBtn *tk.TButtonWidget

	fetchAudio *tk.TCheckbuttonWidget
	model      *tk.TComboboxWidget
	modelNote  *tk.TLabelWidget
	asrModel   *tk.TComboboxWidget
	asrNote    *tk.TLabelWidget
	fetchGPU   *tk.TCheckbuttonWidget
	fetchBtn   *tk.TButtonWidget
	fetchBar   *tk.TProgressbarWidget
	fetchNote  *tk.TLabelWidget

	loaded      *textBox
	loadDevice  *tk.TComboboxWidget
	loadThreads *tk.TSpinboxWidget
	loadGPUID   *tk.TSpinboxWidget
	loadTokens  *tk.TEntryWidget
	idle        *tk.TEntryWidget
	concurrent  *tk.TSpinboxWidget
	httpAddr    *tk.TEntryWidget
	activity    *tk.TCheckbuttonWidget
	loadBtn     *tk.TButtonWidget
	unloadBtn   *tk.TButtonWidget
	force       *tk.TCheckbuttonWidget
	unloadWait  *tk.TEntryWidget
	loadBar     *tk.TProgressbarWidget
	loadNote    *tk.TLabelWidget
	logTail     *textBox

	cancelFetch context.CancelFunc
	cancelLoad  context.CancelFunc
	polling     atomic.Bool
}

func newModelsView(w *window, parent *tk.Window) *modelsView {
	m := &modelsView{w: w, frame: parent.TFrame()}
	pw := m.frame.TPanedwindow(tk.Orient("horizontal"))
	left := pw.TFrame(tk.Padding("1m"))
	right := pw.TFrame(tk.Padding("1m"))
	pw.Add(left.Window, tk.Weight(1))
	pw.Add(right.Window, tk.Weight(1))
	tk.Grid(pw, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(m.frame, 0, tk.Weight(1))
	tk.GridColumnConfigure(m.frame, 0, tk.Weight(1))

	// This machine.
	l := left.Window
	head := l.TFrame()
	tk.Grid(label(head.Window, "This machine", "Heading"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.GridColumnConfigure(head, 1, tk.Weight(1))
	refresh := head.TButton(tk.Txt("Refresh"), tk.Command(func() { m.refresh(false) }))
	m.probeBtn = head.TButton(tk.Txt("Try loading here"), tk.Command(func() { m.refresh(true) }))
	tip(m.probeBtn, "Load the decision model for a moment to see where it would run, as dcide status does (seconds, and memory)")
	openCache := head.TButton(tk.Txt("Open cache folder"), tk.Command(func() {
		if m.report != nil {
			if err := openFolder(m.report.Cache); err != nil {
				w.errorf("%v", err)
			}
		}
	}))
	tk.Grid(refresh, tk.Row(0), tk.Column(2), tk.Padx("0.3m"))
	tk.Grid(m.probeBtn, tk.Row(0), tk.Column(3), tk.Padx("0.3m"))
	tk.Grid(openCache, tk.Row(0), tk.Column(4), tk.Padx("0.3m"))
	tk.Grid(head, tk.Row(0), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))
	m.sys = newTextBox(l, 14, tk.Font("TkFixedFont"), tk.Wrap("word")).readOnly()
	restyle = append(restyle, func() {
		for _, t := range []*textBox{m.sys, m.loaded} {
			if t == nil {
				continue
			}
			t.t.TagConfigure("yes", tk.Foreground(pal.ok))
			t.t.TagConfigure("no", tk.Foreground(pal.err))
			t.t.TagConfigure("key", tk.Foreground(pal.muted))
			t.t.TagConfigure("head", tk.Font("TkHeadingFont"))
		}
	})
	tk.Grid(m.sys.frame, tk.Row(1), tk.Column(0), tk.Sticky("news"))

	dl := l.TLabelframe(tk.Txt(" Downloads "), tk.Padding("1m"))
	d := dl.Window
	tk.Grid(label(d, "The decision model and ONNX Runtime are always fetched; once cached, everything runs offline.", "Muted", tk.Wraplength("100m")), tk.Row(0), tk.Column(0), tk.Columnspan(3), tk.Sticky("w"))
	dp := d.TFrame()
	m.model = combo(dp.Window, m.w.prefs.settings().D1.Model, 24, assets.DecisionVariants()...)
	if name, _, err := assets.DecisionVariantOf(m.model.Textvariable()); err == nil {
		m.model.Configure(tk.Textvariable(name))
	}
	tk.Bind(m.model, "<<ComboboxSelected>>", tk.Command(func() { m.modelChanged() }))
	useModel := dp.TButton(tk.Txt("Set as default"), tk.Command(func() { m.useModel() }))
	tip(useModel, "Answer questions with this model from now on, here, on the command line and in a daemon loaded after (dcide models use)")
	tk.Grid(label(dp.Window, "The decision model:", ""), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(m.model, tk.Row(0), tk.Column(1), tk.Padx("1m"))
	tk.Grid(useModel, tk.Row(0), tk.Column(2))
	m.modelNote = label(d, "", "Muted", tk.Wraplength("100m"))
	tk.Grid(dp, tk.Row(1), tk.Column(0), tk.Columnspan(3), tk.Sticky("w"))
	tk.Grid(m.modelNote, tk.Row(2), tk.Column(0), tk.Columnspan(3), tk.Sticky("w"), tk.Padx("6m"))
	m.modelChanged()
	sp := d.TFrame()
	m.fetchAudio = sp.TCheckbutton(tk.Txt("The speech model, for sound:"), tk.Variable(false))
	m.asrModel = combo(sp.Window, m.w.prefs.settings().ASR.Model, 24, assets.ASRVariants()...)
	if m.asrModel.Textvariable() == "" {
		m.asrModel.Configure(tk.Textvariable(assets.ASRVariants()[0]))
	}
	tk.Bind(m.asrModel, "<<ComboboxSelected>>", tk.Command(func() { m.asrChanged() }))
	useBtn := sp.TButton(tk.Txt("Set as default"), tk.Command(func() { m.useASR() }))
	tip(useBtn, "Write sound down with this model from now on, here, on the command line and in a daemon loaded after (dcide models use)")
	tk.Grid(m.fetchAudio, tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(m.asrModel, tk.Row(0), tk.Column(1), tk.Padx("1m"))
	tk.Grid(useBtn, tk.Row(0), tk.Column(2))
	m.asrNote = label(d, "", "Muted", tk.Wraplength("100m"))
	m.fetchGPU = d.TCheckbutton(tk.Txt("GPU support: CUDA on an NVIDIA GPU, else WebGPU for any GPU (AMD, Intel, integrated)"), tk.Variable(false))
	tk.Grid(sp, tk.Row(3), tk.Column(0), tk.Columnspan(3), tk.Sticky("w"))
	tk.Grid(m.asrNote, tk.Row(4), tk.Column(0), tk.Columnspan(3), tk.Sticky("w"), tk.Padx("6m"))
	tk.Grid(m.fetchGPU, tk.Row(5), tk.Column(0), tk.Columnspan(3), tk.Sticky("w"))
	m.asrChanged()
	m.fetchBtn = d.TButton(tk.Txt("Download"), tk.Style("Accent.TButton"), tk.Command(func() { m.fetch() }))
	cancel := d.TButton(tk.Txt("Cancel"), tk.Command(func() {
		if m.cancelFetch != nil {
			m.cancelFetch()
		}
	}))
	m.fetchBar = d.TProgressbar(tk.Mode("determinate"), tk.Maximum(1))
	m.fetchNote = label(d, "", "Muted", tk.Wraplength("100m"))
	tk.Grid(m.fetchBtn, tk.Row(6), tk.Column(0), tk.Pady("0.5m"))
	tk.Grid(cancel, tk.Row(6), tk.Column(1), tk.Padx("1m"))
	tk.Grid(m.fetchBar, tk.Row(6), tk.Column(2), tk.Sticky("we"))
	tk.Grid(m.fetchNote, tk.Row(7), tk.Column(0), tk.Columnspan(3), tk.Sticky("we"))
	tk.GridColumnConfigure(d, 2, tk.Weight(1))
	tk.Grid(dl, tk.Row(2), tk.Column(0), tk.Sticky("we"), tk.Pady("1m"))
	tk.GridRowConfigure(l, 1, tk.Weight(1))
	tk.GridColumnConfigure(l, 0, tk.Weight(1))

	// The loaded model.
	r := right.Window
	tk.Grid(label(r, "Loaded model (daemon)", "Heading"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(label(r, "Load the decision model picked under Downloads once, in the background, and every dcide — this window, the command line, scripts — asks it without loading its own.", "Muted", tk.Wraplength("110m")), tk.Row(1), tk.Column(0), tk.Sticky("w"))
	m.loaded = newTextBox(r, 9, tk.Font("TkFixedFont")).readOnly()
	tk.Grid(m.loaded.frame, tk.Row(2), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))

	lf := r.TLabelframe(tk.Txt(" Load "), tk.Padding("1m"))
	f := lf.Window
	st := w.prefs.settings()
	m.loadDevice = combo(f, firstNonEmpty(st.D1.Device, "auto"), 7, "auto", "cpu", "gpu", "cuda", "webgpu")
	m.loadThreads = f.TSpinbox(tk.From(0), tk.To(256), tk.Width(5), tk.Textvariable(itoaOrEmpty(st.D1.Threads)))
	m.loadGPUID = f.TSpinbox(tk.From(0), tk.To(16), tk.Width(5), tk.Textvariable(fmt.Sprint(st.D1.GPUID)))
	m.loadTokens = f.TEntry(tk.Width(7), tk.Textvariable(itoaOrEmpty(st.D1.MaxTokens)))
	m.idle = f.TEntry(tk.Width(7), tk.Textvariable(""))
	m.concurrent = f.TSpinbox(tk.From(1), tk.To(64), tk.Width(5), tk.Textvariable("4"))
	m.httpAddr = f.TEntry(tk.Width(16), tk.Textvariable(os.Getenv("DCIDE_HTTP")))
	m.activity = f.TCheckbutton(tk.Txt("agents' work"), tk.Variable(false), tk.Command(func() {}))
	fields := []struct {
		text string
		w    tk.Widget
		tip  string
	}{
		{"Runs on", m.loadDevice, "--device"},
		{"Threads", m.loadThreads, "--threads (empty or 0: the runtime decides)"},
		{"GPU", m.loadGPUID, "--gpu-id"},
		{"Max tokens", m.loadTokens, "--max-tokens: the longest input read (empty: the model's default)"},
		{"Unload when idle for", m.idle, "--idle-timeout, e.g. 30m or 2h (empty: never)"},
		{"Requests at once", m.concurrent, "--max-concurrent: read and answered at once; the model itself runs one at a time"},
		{"Serve HTTP on", m.httpAddr, "--http: also serve the System One API (POST /v1/systemone, as llama-server) on this address, e.g. 127.0.0.1:8080 (empty: none). Beyond 127.0.0.1 it needs DCIDE_API_KEY set"},
		{"Its page shows", m.activity, "--http-activity: with Serve HTTP on, let the web page's Agent tab show what agents ask over MCP, as they do, to anyone who may use the page. This window's Agent tab needs no setting"},
	}
	for i, fd := range fields {
		tk.Grid(label(f, fd.text, "Muted"), tk.Row(i/2), tk.Column((i%2)*2), tk.Sticky("w"), tk.Padx("0 1m"))
		tk.Grid(fd.w, tk.Row(i/2), tk.Column((i%2)*2+1), tk.Sticky("w"), tk.Pady("0.3m"), tk.Padx("0 3m"))
		tip(fd.w, fd.tip)
	}
	lb := f.TFrame()
	m.loadBtn = lb.TButton(tk.Txt("Load"), tk.Style("Accent.TButton"), tk.Command(func() { m.load() }))
	cancelLoad := lb.TButton(tk.Txt("Stop waiting"), tk.Command(func() {
		if m.cancelLoad != nil {
			m.cancelLoad()
		}
	}))
	m.loadBar = lb.TProgressbar(tk.Mode("indeterminate"), tk.Length(160))
	tk.Grid(m.loadBtn, tk.Row(0), tk.Column(0))
	tk.Grid(cancelLoad, tk.Row(0), tk.Column(1), tk.Padx("1m"))
	tk.Grid(m.loadBar, tk.Row(0), tk.Column(2), tk.Sticky("we"))
	tk.GridColumnConfigure(lb, 2, tk.Weight(1))
	tk.GridRemove(m.loadBar.Window)
	tk.Grid(lb, tk.Row(4), tk.Column(0), tk.Columnspan(4), tk.Sticky("we"), tk.Pady("0.5m"))
	m.loadNote = label(f, "", "Muted", tk.Wraplength("110m"))
	tk.Grid(m.loadNote, tk.Row(5), tk.Column(0), tk.Columnspan(4), tk.Sticky("we"))
	tk.Grid(lf, tk.Row(3), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))

	uf := r.TLabelframe(tk.Txt(" Unload "), tk.Padding("1m"))
	u := uf.Window
	m.unloadBtn = u.TButton(tk.Txt("Unload"), tk.Command(func() { m.unload() }))
	m.unloadWait = u.TEntry(tk.Width(6), tk.Textvariable("1m"))
	m.force = u.TCheckbutton(tk.Txt("Kill it if it has not stopped by then (--force)"), tk.Variable(false))
	tk.Grid(m.unloadBtn, tk.Row(0), tk.Column(0))
	tk.Grid(label(u, "Wait for questions in flight up to", "Muted"), tk.Row(0), tk.Column(1), tk.Padx("2m 1m"))
	tk.Grid(m.unloadWait, tk.Row(0), tk.Column(2))
	tk.Grid(m.force, tk.Row(1), tk.Column(1), tk.Columnspan(2), tk.Sticky("w"))
	tk.Grid(uf, tk.Row(4), tk.Column(0), tk.Sticky("we"), tk.Pady("0.5m"))

	lh := r.TFrame()
	tk.Grid(label(lh.Window, "Daemon log", "Muted"), tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(lh.TButton(tk.Txt("Refresh"), tk.Command(func() { m.refreshLog() })), tk.Row(0), tk.Column(1), tk.Sticky("e"))
	tk.GridColumnConfigure(lh, 0, tk.Weight(1))
	tk.Grid(lh, tk.Row(5), tk.Column(0), tk.Sticky("we"))
	m.logTail = newTextBox(r, 6, tk.Font("TkFixedFont"), tk.Wrap("none")).readOnly()
	tk.Grid(m.logTail.frame, tk.Row(6), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(r, 6, tk.Weight(1))
	tk.GridColumnConfigure(r, 0, tk.Weight(1))

	// Follow the daemon while this tab is in view.
	_, _ = tk.NewTicker(time.Second, func() {
		if w.current() == m.frame.String() {
			m.poll()
		}
	})
	return m
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

func (m *modelsView) cancel() {
	if m.cancelFetch != nil {
		m.cancelFetch()
	}
	if m.cancelLoad != nil {
		m.cancelLoad()
	}
}

// refresh redraws the status report; probe loads the model to see where
// it would run.
func (m *modelsView) refresh(probe bool) {
	s := m.w.prefs.settings()
	if probe {
		m.probeBtn.Configure(tk.State("disabled"))
		m.sys.appendLine("\nLoading "+m.w.modelName()+" to see where it runs…", "key")
	}
	app := m.w.app
	go func() {
		r, err := session.Status(context.Background(), s.D1, s.ASR, s.Socket, app.Version, app.Openers.Open, probe)
		post(func() {
			m.probeBtn.Configure(tk.State("normal"))
			if err != nil {
				m.sys.set(err.Error())
				return
			}
			m.report = r
			m.drawReport(r)
			m.drawLoaded(r.Daemon, r.DaemonError)
		})
	}()
	m.refreshLog()
}

func yesNo(t *textBox, ok bool, yes, no string) {
	if ok {
		t.t.Insert("end", "✓ "+yes, "yes")
	} else {
		t.t.Insert("end", "✗ "+no, "no")
	}
}

func (m *modelsView) drawReport(r *session.StatusReport) {
	t := m.sys
	t.t.Configure(tk.State("normal"))
	t.t.Delete("1.0", "end")
	kv := func(k, v string) {
		t.t.Insert("end", fmt.Sprintf("%-14s", k), "key")
		t.t.Insert("end", v+"\n")
	}
	kv("dcide", r.Version)
	kv("platform", r.Platform)
	kv("model", r.Model.Name+": "+r.Model.Repo+" @ "+short7(r.Model.Revision))
	kv("speech", r.ASR.Name+": "+r.ASR.Repo+" @ "+short7(r.ASR.Revision))
	kv("ONNX Runtime", r.ONNXRuntime)
	kv("cache", r.Cache)
	if r.PwrqCache != "" {
		kv("pwrq cache", r.PwrqCache)
	}
	t.t.Insert("end", "\n")
	t.t.Insert("end", fmt.Sprintf("%-14s", "downloaded"), "key")
	yesNo(t, r.Cached.CPU, "for the CPU", "not for the CPU")
	t.t.Insert("end", "   ")
	yesNo(t, r.Cached.GPU, "for the GPU", "not for the GPU")
	t.t.Insert("end", "   ")
	yesNo(t, r.Cached.ASR, r.ASR.Name, "not "+r.ASR.Name)
	t.t.Insert("end", "\n")
	t.t.Insert("end", fmt.Sprintf("%-14s", "GPU"), "key")
	switch {
	case r.GPU.Usable:
		yesNo(t, true, "usable (driver "+r.GPU.Driver+")", "")
	case r.GPU.Driver != "":
		yesNo(t, false, "", "driver "+r.GPU.Driver+", not usable: "+r.GPU.Why)
	default:
		yesNo(t, false, "", r.GPU.Why)
	}
	t.t.Insert("end", "\n")
	if len(r.GPU.Missing) > 0 {
		kv("missing", strings.Join(r.GPU.Missing, ", "))
	}
	t.t.Insert("end", fmt.Sprintf("%-14s", "WebGPU"), "key")
	switch {
	case r.WebGPU.Candidate && r.WebGPU.Cached:
		yesNo(t, true, "a GPU, and the WebGPU plugin is downloaded", "")
	case r.WebGPU.Candidate:
		yesNo(t, false, "", "a GPU, but the WebGPU plugin is not downloaded")
	default:
		yesNo(t, false, "", r.WebGPU.Why)
	}
	t.t.Insert("end", "\n")
	switch {
	case r.Local.Skipped != "":
		kv("here", r.Local.Skipped)
	case r.Local.Info != nil:
		i := r.Local.Info
		t.t.Insert("end", fmt.Sprintf("%-14s", "here"), "key")
		yesNo(t, true, fmt.Sprintf("loads on %s (%s), in %.1f s", i.Device, i.Variant, i.LoadSeconds), "")
		t.t.Insert("end", "\n")
		if i.Fallback != "" {
			kv("", i.Fallback)
		}
	case r.Local.Error != "":
		t.t.Insert("end", fmt.Sprintf("%-14s", "here"), "key")
		yesNo(t, false, "", r.Local.Error)
		t.t.Insert("end", "\n")
	}
	t.t.Configure(tk.State("disabled"))
	if !r.Cached.CPU && !r.Cached.GPU {
		m.fetchNote.Configure(tk.Txt(r.Model.Name+" is not downloaded yet: the first question downloads it, or download it here first."), tk.Style("Warn.TLabel"))
	}
	if r.GPU.Driver == "" && !r.WebGPU.Candidate {
		m.fetchGPU.Configure(tk.State("disabled"))
	} else {
		m.fetchGPU.Configure(tk.State("normal"))
	}
}

// modelChanged describes the decision model picked: what it reads, its
// size, whether it is downloaded, and whether it is the one in use.
func (m *modelsView) modelChanged() {
	name := m.model.Textvariable()
	s := m.w.prefs.settings()
	ao := assets.Options{CacheDir: s.D1.CacheDir}
	for _, r := range session.DecisionModels(ao, s.D1.Model) {
		if r.Name != name {
			continue
		}
		notes := []string{"reads " + strings.Join(r.Modalities, ", ")}
		if len(r.Questions) > 0 {
			notes = append(notes, "answers "+strings.Join(r.Questions, ", ")+" questions")
		}
		if r.Selected {
			notes = append(notes, "in use")
		}
		if r.Cached {
			notes = append(notes, "downloaded")
		} else {
			notes = append(notes, humanBytes(r.Size)+" to download")
		}
		m.modelNote.Configure(tk.Txt(r.Label + " (" + strings.Join(notes, "; ") + ")"))
	}
}

// useModel saves the decision model picked as the default, for every dcide.
func (m *modelsView) useModel() {
	name := m.model.Textvariable()
	c, err := config.Load()
	if err == nil {
		c.Model = name
		if name == assets.DefaultDecision() {
			c.Model = ""
		}
		err = config.Save(c)
	}
	if err != nil {
		m.w.errorf("%v", err)
		return
	}
	m.w.infof("questions are answered by %s from now on (%s)", name, config.Path())
	if m.w.prefs.Model != "" && m.w.prefs.Model != name {
		m.w.infof("Settings names %s, which this window still uses", m.w.prefs.Model)
	}
	m.w.closeAsker() // the next question opens the model chosen
	m.modelChanged()
	m.refresh(false)
}

// asrChanged describes the speech model picked: its size, whether it is
// downloaded, and whether it is the one in use.
func (m *modelsView) asrChanged() {
	name := m.asrModel.Textvariable()
	s := m.w.prefs.settings()
	ao := assets.Options{CacheDir: s.D1.CacheDir}
	for _, r := range session.ASRModels(ao, s.ASR.Model) {
		if r.Name != name {
			continue
		}
		var notes []string
		if r.Selected {
			notes = append(notes, "in use")
		}
		if r.Cached {
			notes = append(notes, "downloaded")
		} else {
			notes = append(notes, humanBytes(r.Size)+" to download")
		}
		m.asrNote.Configure(tk.Txt(r.Label + " (" + strings.Join(notes, ", ") + ")"))
	}
}

// useASR saves the speech model picked as the default, for every dcide.
func (m *modelsView) useASR() {
	name := m.asrModel.Textvariable()
	c, err := config.Load()
	if err == nil {
		c.ASRModel = name
		if name == assets.ASRVariants()[0] {
			c.ASRModel = ""
		}
		err = config.Save(c)
	}
	if err != nil {
		m.w.errorf("%v", err)
		return
	}
	m.w.infof("sound is written down with %s from now on (%s)", name, config.Path())
	if m.w.prefs.ASRDir != "" {
		m.w.infof("Settings names a speech model folder, which this window still uses")
	}
	m.asrChanged()
	m.refresh(false)
}

func short7(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

// poll redraws the loaded model, at most one request at a time.
func (m *modelsView) poll() {
	if !m.polling.CompareAndSwap(false, true) {
		return
	}
	socket := m.w.prefs.Socket
	go func() {
		defer m.polling.Store(false)
		st, err := session.DaemonStatus(context.Background(), socket)
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		post(func() { m.drawLoaded(st, msg) })
	}()
}

func (m *modelsView) drawLoaded(st *daemon.Status, problem string) {
	t := m.loaded
	t.t.Configure(tk.State("normal"))
	t.t.Delete("1.0", "end")
	defer t.t.Configure(tk.State("disabled"))
	kv := func(k, v string) {
		t.t.Insert("end", fmt.Sprintf("%-12s", k), "key")
		t.t.Insert("end", v+"\n")
	}
	if st == nil {
		if problem != "" {
			t.t.Insert("end", problem+"\n", "no")
		} else {
			t.t.Insert("end", "Nothing loaded. ", "head")
			t.t.Insert("end", "Each dcide loads its own model until one is loaded here.\n")
		}
		m.unloadBtn.Configure(tk.State("disabled"))
		return
	}
	m.unloadBtn.Configure(tk.State("normal"))
	dev := st.Options.Device
	if st.Info != nil {
		dev = st.Info.Device
	}
	tag := "yes"
	if st.State != daemon.StateReady {
		tag = "key"
	}
	t.t.Insert("end", fmt.Sprintf("● %s", st.State), tag)
	t.t.Insert("end", fmt.Sprintf("  on %s, pid %d, dcide %s\n", dev, st.PID, st.Version))
	if st.Error != "" {
		t.t.Insert("end", st.Error+"\n", "no")
	}
	if st.Fetch != nil {
		kv("download", fmt.Sprintf("%s %s", st.Fetch.File, progressText(st.Fetch.Done, st.Fetch.Total)))
	}
	kv("requests", fmt.Sprintf("%d (%d now)", st.Requests, st.InFlight))
	kv("started", ago(st.Started))
	if !st.LastUsed.IsZero() {
		kv("last asked", ago(st.LastUsed))
	}
	if st.IdleTimeout != "" {
		kv("idle unload", "after "+st.IdleTimeout)
	}
	if st.ASR != nil {
		kv("speech", "loaded on "+st.ASR.Device)
	} else {
		kv("speech", "not loaded (the first sound loads it)")
	}
	if st.Info != nil && st.Info.Fallback != "" {
		kv("note", st.Info.Fallback)
	}
	if st.HTTP != "" {
		kv("HTTP", "http://"+st.HTTP+"/v1/systemone")
	}
	kv("socket", st.Paths.Socket)
	kv("log", st.Paths.Log)
}

func ago(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format("15:04:05") + fmt.Sprintf(" (%s ago)", time.Since(t).Round(time.Second))
}

func (m *modelsView) refreshLog() {
	socket := m.w.prefs.Socket
	go func() {
		s, err := session.DaemonLogTail(socket, 200)
		if err != nil {
			s = err.Error()
		}
		post(func() {
			m.logTail.set(s)
			m.logTail.t.See("end")
		})
	}()
}

// fetch is `dcide fetch [--audio] [--gpu]`.
func (m *modelsView) fetch() {
	if m.cancelFetch != nil {
		return
	}
	s := m.w.prefs.settings()
	if s.D1.Offline {
		m.fetchNote.Configure(tk.Txt("Offline is on in Settings: downloads are off."), tk.Style("Error.TLabel"))
		return
	}
	spec := session.FetchSpec{Audio: checked(m.fetchAudio.Variable()), GPU: checked(m.fetchGPU.Variable())}
	s.ASR.Model = m.asrModel.Textvariable()
	s.D1.Model = m.model.Textvariable()
	ctx, cancel := context.WithCancel(context.Background())
	m.cancelFetch = cancel
	m.fetchBtn.Configure(tk.State("disabled"))
	m.fetchNote.Configure(tk.Txt("Starting…"), tk.Style("Muted.TLabel"))
	th := &throttle{}
	ao := assets.Options{Model: s.D1.Model, CacheDir: s.D1.CacheDir, Progress: func(e assets.Event) {
		th.do(func() {
			frac := 0.0
			if e.Total > 0 {
				frac = float64(e.Done) / float64(e.Total)
			}
			m.fetchBar.Configure(tk.Value(frac))
			m.fetchNote.Configure(tk.Txt(fmt.Sprintf("%s %s: %s", capitalize(e.Step), e.Name, progressText(e.Done, e.Total))), tk.Style("Muted.TLabel"))
		})
	}}
	w := m.w
	go func() {
		err := session.Fetch(ctx, s.D1, s.ASR, ao, spec, func(stage string) {
			msg := map[string]string{session.FetchedModel: s.D1.Model + " and ONNX Runtime are ready", session.FetchedSpeech: "the speech model is ready", session.FetchedGPU: "the CUDA libraries are ready", session.FetchedWebGPU: "the WebGPU plugin is ready"}[stage]
			post(func() { w.infof("fetch: %s", msg) })
		})
		th.flush()
		post(func() {
			m.cancelFetch = nil
			cancel()
			m.fetchBtn.Configure(tk.State("normal"))
			switch {
			case err != nil && ctx.Err() != nil:
				m.fetchNote.Configure(tk.Txt("Cancelled; what was fetched is kept, and the next download goes on from there."), tk.Style("Muted.TLabel"))
			case err != nil:
				m.fetchNote.Configure(tk.Txt(err.Error()), tk.Style("Error.TLabel"))
				w.errorf("fetch: %v", err)
			default:
				m.fetchBar.Configure(tk.Value(1))
				m.fetchNote.Configure(tk.Txt("Everything asked for is downloaded."), tk.Style("OK.TLabel"))
			}
			m.refresh(false)
		})
	}()
}

// serveArgs are `dcide load`'s flags for the form.
func (m *modelsView) serveArgs() ([]string, error) {
	var args []string
	if name := m.model.Textvariable(); name != "" {
		args = append(args, "--model", name)
	}
	if d := m.loadDevice.Textvariable(); d != "" {
		args = append(args, "--device", d)
	}
	if n := atoi(m.loadThreads.Textvariable()); n > 0 {
		args = append(args, "--threads", fmt.Sprint(n))
	}
	if n := atoi(m.loadGPUID.Textvariable()); n > 0 {
		args = append(args, "--gpu-id", fmt.Sprint(n))
	}
	if s := strings.TrimSpace(m.loadTokens.Textvariable()); s != "" {
		if atoi(s) <= 0 {
			return nil, fmt.Errorf("max tokens is a positive whole number, not %q", s)
		}
		args = append(args, "--max-tokens", s)
	}
	if s := strings.TrimSpace(m.idle.Textvariable()); s != "" {
		if _, err := time.ParseDuration(s); err != nil {
			return nil, fmt.Errorf("unload when idle for: a duration such as 30m or 2h, not %q", s)
		}
		args = append(args, "--idle-timeout", s)
	}
	if n := atoi(m.concurrent.Textvariable()); n > 0 && n != 4 {
		args = append(args, "--max-concurrent", fmt.Sprint(n))
	}
	if s := strings.TrimSpace(m.httpAddr.Textvariable()); s != "" {
		hc := daemon.HTTPConfig{Addr: s}
		if os.Getenv("DCIDE_API_KEY") != "" {
			hc.APIKeys = []string{"set"}
		}
		if err := hc.Check(); err != nil {
			return nil, err
		}
		args = append(args, "--http", s)
		if checked(m.activity.Variable()) {
			args = append(args, "--http-activity")
		}
	}
	p := m.w.prefs
	for _, kv := range [][2]string{{"model-dir", p.ModelDir}, {"cache-dir", p.CacheDir}, {"ort-lib", p.ORTLib}, {"asr-dir", p.ASRDir}, {"asr-device", p.ASRDevice}, {"language", p.Language}, {"socket", p.Socket}} {
		if kv[1] != "" {
			args = append(args, "--"+kv[0], kv[1])
		}
	}
	if p.Offline {
		args = append(args, "--offline")
	}
	if p.FetchGPU {
		args = append(args, "--fetch-gpu")
	}
	if p.Verbose {
		args = append(args, "--verbose")
	}
	return args, nil
}

// load is `dcide load`.
func (m *modelsView) load() {
	if m.cancelLoad != nil {
		return
	}
	args, err := m.serveArgs()
	if err != nil {
		m.loadNote.Configure(tk.Txt(err.Error()), tk.Style("Error.TLabel"))
		return
	}
	s := m.w.prefs.settings()
	want := s.D1
	want.Model = m.model.Textvariable()
	want.Device = m.loadDevice.Textvariable()
	if n := atoi(m.loadThreads.Textvariable()); n > 0 {
		want.Threads = n
	}
	want.GPUID = atoi(m.loadGPUID.Textvariable())
	if n := atoi(m.loadTokens.Textvariable()); n > 0 {
		want.MaxTokens = n
	}
	// This window's own model would hold memory the daemon needs.
	m.w.closeAsker()
	ctx, cancel := context.WithCancel(context.Background())
	m.cancelLoad = cancel
	m.loadBtn.Configure(tk.State("disabled"))
	tk.Grid(m.loadBar)
	m.loadBar.Start(15 * time.Millisecond)
	m.loadNote.Configure(tk.Txt("Starting the daemon…"), tk.Style("Muted.TLabel"))
	m.w.infof("load: dcide load %s", strings.Join(args, " "))
	exe := m.w.app.Exe
	th := &throttle{}
	go func() {
		var st *daemon.Status
		ls, err := session.StartDaemon(ctx, s.Socket, want, exe, args)
		if err == nil {
			defer ls.Client.Close()
			if ls.Ready != nil {
				st = ls.Ready
			} else {
				st, err = session.WaitLoaded(ctx, ls.Client, ls.Exited, func(st *daemon.Status) {
					msg := "Loading " + want.Model + "…"
					if st.Fetch != nil {
						msg = fmt.Sprintf("Downloading %s: %s", st.Fetch.File, progressText(st.Fetch.Done, st.Fetch.Total))
					}
					th.do(func() { m.loadNote.Configure(tk.Txt(msg), tk.Style("Muted.TLabel")) })
				})
			}
		}
		post(func() {
			m.cancelLoad = nil
			cancel()
			m.loadBar.Stop()
			tk.GridRemove(m.loadBar.Window)
			m.loadBtn.Configure(tk.State("normal"))
			switch {
			case err != nil && ctx.Err() != nil:
				m.loadNote.Configure(tk.Txt("Stopped waiting; the daemon goes on loading in the background."), tk.Style("Muted.TLabel"))
			case err != nil:
				m.loadNote.Configure(tk.Txt(err.Error()), tk.Style("Error.TLabel"))
				m.w.errorf("load: %v", err)
			default:
				dev := st.Options.Device
				if st.Info != nil {
					dev = st.Info.Device
				}
				m.loadNote.Configure(tk.Txt(fmt.Sprintf("%s loaded on %s (pid %d). Every dcide on this machine now asks it.", want.Model, dev, st.PID)), tk.Style("OK.TLabel"))
				m.drawLoaded(st, "")
			}
			m.w.refreshStatus()
			m.refreshLog()
		})
	}()
}

// unload is `dcide unload`.
func (m *modelsView) unload() {
	timeout, err := time.ParseDuration(strings.TrimSpace(m.unloadWait.Textvariable()))
	if err != nil {
		m.loadNote.Configure(tk.Txt("The wait is a duration such as 1m or 30s."), tk.Style("Error.TLabel"))
		return
	}
	force := checked(m.force.Variable())
	if force {
		if tk.MessageBox(tk.Icon("warning"), tk.Type("okcancel"), tk.Title("Unload"), tk.Msg("Kill the daemon if it has not stopped in "+timeout.String()+"?"),
			tk.Detail("Questions still being answered then fail.")) != "ok" {
			return
		}
	}
	socket := m.w.prefs.Socket
	m.w.closeAsker() // a remote asker holds a connection
	m.unloadBtn.Configure(tk.State("disabled"))
	m.loadNote.Configure(tk.Txt("Unloading…"), tk.Style("Muted.TLabel"))
	go func() {
		what, pid, err := session.Unload(context.Background(), socket, force, timeout)
		post(func() {
			if err != nil {
				m.loadNote.Configure(tk.Txt(err.Error()), tk.Style("Error.TLabel"))
				m.w.errorf("unload: %v", err)
			} else if what == session.NothingLoaded {
				m.loadNote.Configure(tk.Txt("Nothing was loaded."), tk.Style("Muted.TLabel"))
			} else {
				m.loadNote.Configure(tk.Txt(fmt.Sprintf("%s (pid %d)", strings.ToUpper(what[:1])+what[1:], pid)), tk.Style("OK.TLabel"))
			}
			m.poll()
			m.w.refreshStatus()
		})
	}()
}
