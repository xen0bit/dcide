package webui

import (
	"net/http"
	"strings"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/flow"
	"github.com/xen0bit/dcide/internal/helptext"
	"github.com/xen0bit/dcide/internal/session"
)

// questionKinds are the question types as the builder offers them, as the
// window's builder does: a number with a range is an estimate.
var questionKinds = []map[string]string{
	{"label": "Yes/No", "type": prompt.Noul, "help": "The probability that the answer is yes."},
	{"label": "Choice", "type": prompt.Choice, "help": "One of the options (or several, with Multiple), with each one's probability."},
	{"label": "Score", "type": prompt.Score, "help": "A level on a scale, lowest first, with the distribution over levels."},
	{"label": "Number", "type": prompt.Number, "help": "A number read from the input, and where it was read."},
	{"label": "Estimate", "type": "estimate", "help": "A number estimated in a range, with an 80% interval."},
	{"label": "Text", "type": prompt.Text, "help": "A piece of the input's text, and where it is."},
	{"label": "Date", "type": prompt.Date, "help": "A date read from the input, as YYYY-MM-DD."},
	{"label": "Box", "type": prompt.Box, "help": "Where one thing is in the picture (one picture only)."},
	{"label": "Boxes", "type": prompt.Boxes, "help": "Where each of up to 16 things is in the picture (one picture only)."},
}

// devices are what a decision model may be loaded on.
var devices = []string{d1.Auto, d1.CPU, d1.GPU, d1.CUDA, d1.WebGPU, d1.CoreML}

// info is GET /ui/api/info: what the page needs once, as it opens.
func (h *Handler) info(w http.ResponseWriter, _ *http.Request) {
	nodeKinds := make([]map[string]string, 0, len(flow.Kinds))
	for _, k := range flow.Kinds {
		nodeKinds = append(nodeKinds, map[string]string{"kind": k, "help": flow.KindHelp[k]})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":        h.o.Version,
		"model":          h.o.Model.Model(),
		"speech":         h.o.Model.Transcribe != nil,
		"auth":           h.o.Auth,
		"public":         h.o.Public,
		"load":           h.o.Model.Load != nil,
		"converters":     h.o.Converters,
		"activity":       h.o.Model.Activity != nil,
		"max_body":       h.o.MaxBody,
		"question_kinds": questionKinds,
		"node_kinds":     nodeKinds,
		"ask_examples":   session.AskExamples,
		"devices":        devices,
		"node":           map[string]any{"width": flow.NodeWidth, "height": flow.NodeHeight, "port_top": portTop, "port_row": portRow, "colors": flow.KindColor},
		"help": map[string]string{
			"ask": helptext.Ask, "flows": helptext.Flows, "agent": helptext.WebAgent, "batch": helptext.WebBatch,
			"transcribe": helptext.Transcribe, "models": helptext.WebModels, "settings": helptext.WebSettings,
			"glossary": helptext.Glossary,
		},
	})
}

// status is GET /ui/api/status: the daemon's, and the settings it was
// started with that the page shows.
func (h *Handler) status(w http.ResponseWriter, _ *http.Request) {
	st := h.o.Model.Status()
	st.Paths = daemon.Paths{} // where the server keeps its files is not the page's business
	o := h.o.Model.Options()
	writeJSON(w, http.StatusOK, map[string]any{
		"status": st,
		"settings": map[string]any{
			"model": o.Model, "device": o.Device, "model_dir": o.ModelDir != "", "cache_dir": o.CacheDir != "",
			"offline": o.Offline, "fetch_gpu": o.FetchGPU, "threads": o.Threads, "gpu_id": o.GPUID, "max_tokens": o.MaxTokens,
		},
	})
}

// models is GET /ui/api/models: every decision model this dcide could
// load, whether it is downloaded and how big it is.
func (h *Handler) models(w http.ResponseWriter, _ *http.Request) {
	o := h.o.Model.Options()
	ao := assets.Options{Model: o.Model, CacheDir: o.CacheDir, Offline: true}
	held := h.o.Model.Model()
	var out []map[string]any
	for _, r := range session.DecisionModels(ao, held) {
		m := r.JSON()
		m["loaded"] = r.Name == held
		out = append(out, m)
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": out, "devices": devices, "offline": o.Offline})
}

// loadModel is POST /ui/api/models/load {"model", "device"}: another
// decision model in place of the one held.
func (h *Handler) loadModel(w http.ResponseWriter, r *http.Request) {
	if h.o.Model.Load == nil {
		fail(w, http.StatusForbidden, "this server does not load or download models for its callers: its operator allows it with --http-allow-model-changes")
		return
	}
	var req struct {
		Model  string `json:"model"`
		Device string `json:"device"`
	}
	if !h.readJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Model) == "" {
		fail(w, http.StatusBadRequest, "name the model to load: dcide models lists them")
		return
	}
	if err := h.o.Model.Load(req.Model, req.Device); err != nil {
		fail(w, http.StatusConflict, "%v", err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"state": "loading"})
}

func (h *Handler) cancelLoad(w http.ResponseWriter, _ *http.Request) {
	if h.o.Model.CancelLoad == nil {
		fail(w, http.StatusForbidden, "this server does not load models for its callers: its operator allows it with --http-allow-model-changes")
		return
	}
	h.o.Model.CancelLoad()
	w.WriteHeader(http.StatusNoContent)
}
