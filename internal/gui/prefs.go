package gui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"

	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/session"
)

// Prefs are the GUI's own settings, kept in the user's config folder. A
// field left empty (or zero) takes the environment's value, as a flag left
// out does; the GUI never writes the environment or the CLI's state.
type Prefs struct {
	Model     string `json:"model,omitempty"` // the decision model; "" is $DCIDE_MODEL, else dcide's config
	Device    string `json:"device,omitempty"`
	Threads   int    `json:"threads,omitempty"`
	GPUID     int    `json:"gpu_id,omitempty"`
	MaxTokens int    `json:"max_tokens,omitempty"`
	ModelDir  string `json:"model_dir,omitempty"`
	CacheDir  string `json:"cache_dir,omitempty"`
	ORTLib    string `json:"ort_lib,omitempty"`
	ASRDir    string `json:"asr_dir,omitempty"`
	ASRDevice string `json:"asr_device,omitempty"`
	Language  string `json:"language,omitempty"`
	Offline   bool   `json:"offline,omitempty"`
	FetchGPU  bool   `json:"fetch_gpu,omitempty"`
	Verbose   bool   `json:"verbose,omitempty"`
	Daemon    string `json:"daemon,omitempty"` // auto, never; "" is $DCIDE_DAEMON, else auto
	Socket    string `json:"socket,omitempty"`
	Theme     string `json:"theme,omitempty"` // system (""), light, dark
	// MinFrameSide is the short side, in pixels, auto segments keep a
	// video's frames at; 0 is $DCIDE_MIN_FRAME_SIDE, else 360.
	MinFrameSide int `json:"min_frame_side,omitempty"`
	// RecentFlows are the flow files opened or saved last, newest first.
	RecentFlows []string `json:"recent_flows,omitempty"`
}

// addRecentFlow puts a flow file first in RecentFlows, and saves.
func (p *Prefs) addRecentFlow(path string) {
	out := []string{path}
	for _, q := range p.RecentFlows {
		if q != path && len(out) < 12 {
			out = append(out, q)
		}
	}
	p.RecentFlows = out
	_ = p.save()
}

// prefsPath is where Prefs are kept; DCIDE_GUI_CONFIG overrides it.
func prefsPath() string {
	if p := os.Getenv("DCIDE_GUI_CONFIG"); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "dcide", "gui.json")
}

func loadPrefs() (Prefs, error) {
	var p Prefs
	path := prefsPath()
	if path == "" {
		return p, nil
	}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal(b, &p)
}

func (p Prefs) save() error {
	path := prefsPath()
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// minFrameSide is the short side auto segments keep frames at, in effect.
func (p Prefs) minFrameSide() int {
	if p.MinFrameSide > 0 {
		return p.MinFrameSide
	}
	if n := input.MinFrameSideFromEnv(); n > 0 {
		return n
	}
	return input.DefaultMinFrameSide
}

// daemonMode is the daemon mode in effect.
func (p Prefs) daemonMode() string {
	switch {
	case p.Daemon != "":
		return p.Daemon
	case os.Getenv("DCIDE_DAEMON") != "":
		return os.Getenv("DCIDE_DAEMON")
	}
	return session.DaemonAuto
}

// settings are the environment's settings with these laid over them, as
// the CLI lays its flags over the environment.
func (p Prefs) settings() session.Settings {
	o := d1.OptionsFromEnv()
	a := asr.OptionsFromEnv()
	explicit := map[string]bool{}
	str := func(name string, v string, dst *string) {
		if v != "" {
			*dst, explicit[name] = v, true
		}
	}
	str("model", p.Model, &o.Model)
	str("device", p.Device, &o.Device)
	str("model-dir", p.ModelDir, &o.ModelDir)
	str("cache-dir", p.CacheDir, &o.CacheDir)
	str("ort-lib", p.ORTLib, &o.ORTLib)
	str("asr-dir", p.ASRDir, &a.Dir)
	str("asr-device", p.ASRDevice, &a.Device)
	str("language", p.Language, &a.Language)
	num := func(name string, v int, dst *int) {
		if v != 0 {
			*dst, explicit[name] = v, true
		}
	}
	num("threads", p.Threads, &o.Threads)
	num("gpu-id", p.GPUID, &o.GPUID)
	num("max-tokens", p.MaxTokens, &o.MaxTokens)
	if p.Offline {
		o.Offline, explicit["offline"] = true, true
	}
	if p.FetchGPU {
		o.FetchGPU, explicit["fetch-gpu"] = true, true
	}
	a = session.SpeechOptions(o, a)
	a.Verbose = p.Verbose
	return session.Settings{D1: o, ASR: a, Daemon: p.daemonMode(), Socket: p.Socket, Verbose: p.Verbose, Explicit: explicit}
}

// envNote is what the environment says for a setting, shown beside an
// empty field: "default: gpu (DCIDE_DEVICE)".
func envNote(name, fallback string) string {
	for _, prefix := range []string{"DCIDE_", "PWRQ_D1_"} {
		if v := os.Getenv(prefix + name); v != "" {
			return "default: " + v + " (" + prefix + name + ")"
		}
	}
	if fallback == "" {
		return ""
	}
	return "default: " + fallback
}

func itoaOrEmpty(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}
