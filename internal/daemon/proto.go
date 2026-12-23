package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/progress"
)

// ProtocolVersion changes when a client and a daemon of different versions
// could no longer understand each other. A client refuses a daemon that
// speaks another, rather than guess.
const ProtocolVersion = 1

// Daemon states.
const (
	StateLoading  = "loading"
	StateReady    = "ready"
	StateError    = "error"
	StateStopping = "stopping"
)

// ModelOptions are what the daemon was loaded with: what decides whether it
// can serve a client that asks for a particular device or model.
type ModelOptions struct {
	// Model is the decision model's name in the lock; "" from an older
	// daemon, which held d1-2B.
	Model     string `json:"model,omitempty"`
	Device    string `json:"device"`
	ModelDir  string `json:"model_dir,omitempty"`
	ORTLib    string `json:"ort_lib,omitempty"`
	Threads   int    `json:"threads,omitempty"`
	GPUID     int    `json:"gpu_id,omitempty"`
	MaxTokens int    `json:"max_tokens,omitempty"`
	// ASRModel is the speech model sound is written down with, by name;
	// "" for a folder, a daemon that takes no sound, or an older daemon.
	ASRModel string `json:"asr_model,omitempty"`
}

// OptionsOf is o as the daemon reports it.
func OptionsOf(o d1.Options) ModelOptions {
	dev := o.Device
	if dev == "" {
		dev = d1.Auto
	}
	model, _, err := assets.DecisionVariantOf(o.Model)
	if err != nil {
		model = o.Model
	}
	return ModelOptions{Model: model, Device: dev, ModelDir: o.ModelDir, ORTLib: o.ORTLib, Threads: o.Threads, GPUID: o.GPUID, MaxTokens: o.MaxTokens}
}

// Fetch is a download in progress while the daemon loads.
type Fetch struct {
	File  string `json:"file"`
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
}

// Status is GET /v1/status.
type Status struct {
	Version  string       `json:"version"`
	Protocol int          `json:"protocol"`
	PID      int          `json:"pid"`
	State    string       `json:"state"`
	Error    string       `json:"error,omitempty"`
	Fetch    *Fetch       `json:"fetch,omitempty"`
	Options  ModelOptions `json:"options"`
	Info     *d1.Info     `json:"info,omitempty"`
	// ASR is the speech model, once a request with sound has loaded it.
	ASR         *asr.Info `json:"asr,omitempty"`
	Started     time.Time `json:"started"`
	LastUsed    time.Time `json:"last_used"`
	Requests    int64     `json:"requests"`
	InFlight    int64     `json:"in_flight"`
	IdleTimeout string    `json:"idle_timeout,omitempty"`
	// HTTP is the TCP address the System One API is served on, if any.
	HTTP  string `json:"http,omitempty"`
	Paths Paths  `json:"paths"`
	// MCP says MCP is served at /mcp of HTTP.
	MCP bool `json:"mcp,omitempty"`
	// Web says the web page is served at /ui/ of HTTP.
	Web bool `json:"web,omitempty"`
	// WebActivity says the web page shows what agents do over MCP.
	WebActivity bool `json:"web_activity,omitempty"`
}

// Input is one input of a request: a file the daemon reads, or bytes sent
// along (base64 in the JSON).
type Input struct {
	Name string `json:"name"`
	Path string `json:"path,omitempty"`
	Data []byte `json:"data,omitempty"`
	Kind string `json:"kind,omitempty"`
}

// AskRequest is POST /v1/ask.
type AskRequest struct {
	// Questions is the d1 question object, name to question, in order.
	Questions json.RawMessage `json:"questions"`
	Inputs    []Input         `json:"inputs"`
	Start     float64         `json:"start,omitempty"`
	End       float64         `json:"end,omitempty"`
	// NoAudio leaves videos' sound tracks unread.
	NoAudio bool `json:"no_audio,omitempty"`
	// Segment is how a video is cut into passes: auto (empty), whole, or
	// seconds a pass (see input.ParseSegment).
	Segment string `json:"segment,omitempty"`
	// MinFrameSide is the short side auto segments keep frames at (0: the
	// daemon's $DCIDE_MIN_FRAME_SIDE, else 360).
	MinFrameSide int `json:"min_frame_side,omitempty"`
	// Progress asks for the answer as newline-delimited JSON: a
	// {"progress": progress.Event} line as the work moves on, then one
	// {"result": AskResponse} or {"error": Error}. The status is 200 once
	// the request is read, whatever becomes of it.
	Progress bool `json:"progress,omitempty"`
	engine.Options
}

// AskLine is one line of a POST /v1/ask that asked for progress.
type AskLine struct {
	Progress *progress.Event `json:"progress,omitempty"`
	Result   *AskResponse    `json:"result,omitempty"`
	Error    *Error          `json:"error,omitempty"`
}

// AskResponse is a successful POST /v1/ask.
type AskResponse struct {
	// Answers is name to answer, in the questions' order.
	Answers     json.RawMessage `json:"answers"`
	InputTokens int             `json:"input_tokens"`
	Seconds     float64         `json:"seconds"`
	Device      string          `json:"device"`
	Fallback    string          `json:"fallback,omitempty"`
	// Segments is how many passes read a video in segments (0: none was).
	Segments int `json:"segments,omitempty"`
}

// Error codes.
const (
	CodeBadRequest = "bad_request" // the request itself is malformed
	CodeInput      = "input"       // an input could not be read
	CodeModel      = "model"       // the model failed, or could not load
	CodeStopping   = "stopping"    // the daemon is unloading
	CodeCanceled   = "canceled"
	CodeBusy       = "busy" // too many requests wait for the model already
)

// Error is a failed request, as the daemon reports it.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Reason tells apart failures a caller can do something about.
	Reason string `json:"reason,omitempty"`
}

// Reasons.
const (
	ReasonTooLong = "too_long" // the text is more than the model reads
	ReasonMemory  = "memory"   // the device had no room for it
)

func (e *Error) Error() string { return e.Message }

// Unwrap is the d1 error that the daemon met, when its reason says.
func (e *Error) Unwrap() error {
	switch e.Reason {
	case ReasonTooLong:
		return d1.ErrTooLong
	case ReasonMemory:
		return d1.ErrOutOfMemory
	}
	return nil
}

// because is e with the reason that err gives.
func (e *Error) because(err error) *Error {
	switch {
	case errors.Is(err, d1.ErrTooLong):
		e.Reason = ReasonTooLong
	case errors.Is(err, d1.ErrOutOfMemory):
		e.Reason = ReasonMemory
	}
	return e
}

type errorBody struct {
	Error *Error `json:"error"`
}

// IsInput reports whether err is a request's input being unreadable.
func IsInput(err error) bool {
	e, ok := err.(*Error)
	return ok && e.Code == CodeInput
}

func errorf(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}
