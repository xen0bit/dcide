package gui

import (
	"fmt"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"strings"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/asr"
)

// settingsView is the model flags, kept between runs.
type settingsView struct {
	w      *window
	frame  *tk.TFrameWidget
	fields map[string]*tk.TEntryWidget
	combos map[string]*tk.TComboboxWidget
	checks map[string]*tk.TCheckbuttonWidget
	note   *tk.TLabelWidget
}

func newSettingsView(w *window, parent *tk.Window) *settingsView {
	s := &settingsView{w: w, frame: parent.TFrame(), fields: map[string]*tk.TEntryWidget{},
		combos: map[string]*tk.TComboboxWidget{}, checks: map[string]*tk.TCheckbuttonWidget{}}
	area := newScrollArea(s.frame.Window)
	tk.Grid(area.outer, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(s.frame, 0, tk.Weight(1))
	tk.GridColumnConfigure(s.frame, 0, tk.Weight(1))
	in := area.inner.Window
	tk.Grid(label(in, "Settings", "Heading"), tk.Row(0), tk.Column(0), tk.Sticky("w"), tk.Padx("2m"), tk.Pady("1m"))
	tk.Grid(label(in, "The command line's model flags. An empty field takes the environment's value (DCIDE_*), as a flag left out does. Kept in "+prefsPath()+"; the command line never reads them.", "Muted", tk.Wraplength("200m")),
		tk.Row(1), tk.Column(0), tk.Sticky("w"), tk.Padx("2m"))

	p := w.prefs
	row := 2
	section := func(title string) *tk.Window {
		f := in.TLabelframe(tk.Txt(" "+title+" "), tk.Padding("2m"))
		tk.Grid(f, tk.Row(row), tk.Column(0), tk.Sticky("we"), tk.Padx("2m"), tk.Pady("1m"))
		tk.GridColumnConfigure(f, 1, tk.Weight(1))
		row++
		return f.Window
	}
	type field struct {
		key, label, flag, env, value, browse string
	}
	addFields := func(f *tk.Window, fs []field) {
		for i, fd := range fs {
			tk.Grid(label(f, fd.label, ""), tk.Row(i), tk.Column(0), tk.Sticky("w"), tk.Padx("0 2m"))
			e := f.TEntry(tk.Textvariable(fd.value), tk.Width(40))
			s.fields[fd.key] = e
			tk.Grid(e, tk.Row(i), tk.Column(1), tk.Sticky("we"), tk.Pady("0.4m"))
			if fd.browse != "" {
				tk.Grid(f.TButton(tk.Txt("Choose…"), tk.Command(func() {
					set := func(v string) { e.Configure(tk.Textvariable(v)) }
					if fd.browse == "dir" {
						chooseFolder(fd.label, set)
					} else {
						openFiles(fd.label, false, nil, func(ps []string) { set(ps[0]) })
					}
				})), tk.Row(i), tk.Column(2), tk.Padx("1m"))
			}
			tk.Grid(label(f, "--"+fd.flag+"   "+envNote(fd.env, ""), "Muted"), tk.Row(i), tk.Column(3), tk.Sticky("w"), tk.Padx("1m"))
		}
	}
	addCombo := func(f *tk.Window, r int, key, text, flag, env, value string, values ...string) {
		tk.Grid(label(f, text, ""), tk.Row(r), tk.Column(0), tk.Sticky("w"), tk.Padx("0 2m"))
		c := combo(f, value, 18, values...)
		s.combos[key] = c
		tk.Grid(c, tk.Row(r), tk.Column(1), tk.Sticky("w"), tk.Pady("0.4m"))
		tk.Grid(label(f, "--"+flag+"   "+envNote(env, ""), "Muted"), tk.Row(r), tk.Column(3), tk.Sticky("w"), tk.Padx("1m"))
	}
	addCheck := func(f *tk.Window, r int, key, text, flag string, value bool) {
		c := f.TCheckbutton(tk.Txt(text), tk.Variable(value))
		s.checks[key] = c
		tk.Grid(c, tk.Row(r), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))
		tk.Grid(label(f, "--"+flag, "Muted"), tk.Row(r), tk.Column(3), tk.Sticky("w"), tk.Padx("1m"))
	}

	m := section("Decision model")
	addCombo(m, 0, "model", "Model", "model", "MODEL", orEnv(p.Model), append([]string{"environment"}, assets.DecisionVariants()...)...)
	addCombo(m, 1, "device", "Runs on", "device", "DEVICE", orEnv(p.Device), "environment", "auto", "cpu", "gpu", "cuda", "webgpu")
	addFields(m, nil)
	mf := m.TFrame()
	tk.Grid(mf, tk.Row(2), tk.Column(0), tk.Columnspan(4), tk.Sticky("we"))
	tk.GridColumnConfigure(mf, 1, tk.Weight(1))
	addFields(mf.Window, []field{
		{"threads", "Threads", "threads", "THREADS", itoaOrEmpty(p.Threads), ""},
		{"gpu-id", "GPU number", "gpu-id", "GPU_ID", itoaOrEmpty(p.GPUID), ""},
		{"max-tokens", "Longest input, in tokens", "max-tokens", "MAX_TOKENS", itoaOrEmpty(p.MaxTokens), ""},
		{"model-dir", "Model folder", "model-dir", "MODEL_DIR", p.ModelDir, "dir"},
		{"cache-dir", "Cache folder", "cache-dir", "CACHE_DIR", p.CacheDir, "dir"},
		{"ort-lib", "ONNX Runtime library", "ort-lib", "ORT_LIB", p.ORTLib, "file"},
	})

	vid := section("Video")
	vf := vid.TFrame()
	tk.Grid(vf, tk.Row(0), tk.Column(0), tk.Columnspan(4), tk.Sticky("we"))
	tk.GridColumnConfigure(vf, 1, tk.Weight(1))
	addFields(vf.Window, []field{{"min-frame-side", "Smallest frame, short side in pixels", "min-frame-side", "MIN_FRAME_SIDE", itoaOrEmpty(p.MinFrameSide), ""}})
	tk.Grid(label(vid, "A long video is read in segments, one pass each, so that its frames keep this size (360 when empty); the Ask tab can read it whole instead.", "Muted", tk.Wraplength("150m")),
		tk.Row(1), tk.Column(0), tk.Columnspan(4), tk.Sticky("w"))

	sp := section("Speech")
	addCombo(sp, 0, "asr-device", "Runs on", "asr-device", "ASR_DEVICE", orEnv(p.ASRDevice), "environment", "auto", "cpu", "gpu", "cuda", "webgpu")
	langs := append([]string{"environment", "detect"}, asr.Languages...)
	addCombo(sp, 1, "language", "Language", "language", "ASR_LANGUAGE", orEnv(p.Language), langs...)
	sf := sp.TFrame()
	tk.Grid(sf, tk.Row(2), tk.Column(0), tk.Columnspan(4), tk.Sticky("we"))
	tk.GridColumnConfigure(sf, 1, tk.Weight(1))
	addFields(sf.Window, []field{{"asr-dir", "Speech model folder", "asr-dir", "ASR_DIR", p.ASRDir, "dir"}})

	dm := section("Loaded model and network")
	daemonValue := p.Daemon
	if daemonValue == "" {
		daemonValue = "environment"
	}
	addCombo(dm, 0, "daemon", "Use a loaded model", "daemon", "DAEMON", daemonValue, "environment", "auto", "never")
	df := dm.TFrame()
	tk.Grid(df, tk.Row(1), tk.Column(0), tk.Columnspan(4), tk.Sticky("we"))
	tk.GridColumnConfigure(df, 1, tk.Weight(1))
	addFields(df.Window, []field{{"socket", "Socket", "socket", "SOCKET", p.Socket, ""}})
	addCheck(dm, 2, "offline", "Offline: never download", "offline", p.Offline)
	addCheck(dm, 3, "fetch-gpu", "Download what the GPU needs (CUDA or WebGPU) when it is missing", "fetch-gpu", p.FetchGPU)
	addCheck(dm, 4, "verbose", "Verbose: write where models load, and why, in the log", "verbose", p.Verbose)

	look := section("Look")
	theme := p.Theme
	if theme == "" {
		theme = "system"
	}
	addCombo(look, 0, "theme", "Theme", "", "", theme, "system", "light", "dark")

	bar := in.TFrame()
	bar.TButton(tk.Txt("Save"), tk.Style("Accent.TButton"), tk.Command(func() { s.save() }))
	bar.TButton(tk.Txt("Reset to the environment"), tk.Command(func() { s.reset() }))
	for i, c := range tk.WinfoChildren(bar.Window) {
		tk.Grid(c, tk.Row(0), tk.Column(i), tk.Padx("1m"))
	}
	tk.Grid(bar, tk.Row(row), tk.Column(0), tk.Sticky("w"), tk.Padx("2m"), tk.Pady("1m"))
	s.note = label(in, "", "Muted")
	tk.Grid(s.note, tk.Row(row+1), tk.Column(0), tk.Sticky("w"), tk.Padx("2m"))
	tk.GridColumnConfigure(in, 0, tk.Weight(1))
	return s
}

func orEnv(v string) string {
	if v == "" {
		return "environment"
	}
	return v
}

func (s *settingsView) save() {
	var p Prefs
	var bad []string
	str := func(key string) string { return strings.TrimSpace(s.fields[key].Textvariable()) }
	num := func(key string) int {
		v := str(key)
		if v == "" {
			return 0
		}
		n := atoi(v)
		if n <= 0 && v != "0" {
			bad = append(bad, fmt.Sprintf("%s is a whole number, not %q", key, v))
		}
		return n
	}
	cmb := func(key string) string {
		v := s.combos[key].Textvariable()
		if v == "environment" {
			return ""
		}
		return v
	}
	p.Device, p.ASRDevice, p.Daemon = cmb("device"), cmb("asr-device"), cmb("daemon")
	p.Model = cmb("model")
	p.Language = cmb("language")
	if p.Language == "detect" {
		p.Language = ""
	}
	p.Threads, p.GPUID, p.MaxTokens = num("threads"), num("gpu-id"), num("max-tokens")
	p.MinFrameSide = num("min-frame-side")
	p.ModelDir, p.CacheDir, p.ORTLib, p.ASRDir, p.Socket = str("model-dir"), str("cache-dir"), str("ort-lib"), str("asr-dir"), str("socket")
	p.Offline = checked(s.checks["offline"].Variable())
	p.FetchGPU = checked(s.checks["fetch-gpu"].Variable())
	p.Verbose = checked(s.checks["verbose"].Variable())
	p.Theme = s.combos["theme"].Textvariable()
	if p.Theme == "system" {
		p.Theme = ""
	}
	p.RecentFlows = s.w.prefs.RecentFlows
	if len(bad) > 0 {
		s.note.Configure(tk.Txt(strings.Join(bad, "; ")), tk.Style("Error.TLabel"))
		return
	}
	if err := p.settings().ASR.Check(); err != nil {
		s.note.Configure(tk.Txt(err.Error()), tk.Style("Error.TLabel"))
		return
	}
	themeChanged := p.Theme != s.w.prefs.Theme
	if p.Socket != s.w.prefs.Socket {
		s.w.agent.feed.follow(p.Socket)
	}
	s.w.prefs = p
	s.w.closeAsker() // the next question opens one with these settings
	if err := p.save(); err != nil {
		s.note.Configure(tk.Txt("Applied, but not saved: "+err.Error()), tk.Style("Error.TLabel"))
		return
	}
	if themeChanged {
		s.w.applyThemePref()
	}
	s.note.Configure(tk.Txt("Saved. The next question uses these settings."), tk.Style("OK.TLabel"))
	if s.w.ask != nil {
		s.w.ask.in.showSelected() // a video's frames, at the size now kept
	}
	s.w.refreshStatus()
}

func (s *settingsView) reset() {
	for _, e := range s.fields {
		e.Configure(tk.Textvariable(""))
	}
	for k, c := range s.combos {
		v := "environment"
		if k == "theme" {
			v = "system"
		}
		c.Configure(tk.Textvariable(v))
	}
	for _, c := range s.checks {
		c.Configure(tk.Variable(false))
	}
	s.note.Configure(tk.Txt("Reset: Save to apply."), tk.Style("Muted.TLabel"))
}
