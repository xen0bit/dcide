package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/xen0bit/dcide/internal/activity"
	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/audio"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/vision"
	"github.com/xen0bit/dcide/internal/engine"
)

// WebPrefix is where the web page and its API are served on the HTTP
// listener.
const WebPrefix = "/ui/"

// WebModel is the daemon as the web page uses it: the loaded model, the
// speech model, and loading another decision model in place.
type WebModel struct {
	// Ask answers a job, waiting for the model to load.
	Ask func(ctx context.Context, job engine.Job) (*engine.Result, error)
	// Transcribe writes down what a sound says with the daemon's speech
	// model, loading it on first use; nil when this daemon has none.
	Transcribe func(ctx context.Context, p audio.PCM) (asr.Transcript, error)
	// Status is the daemon's status, without its paths.
	Status func() Status
	// Model is the loaded model's name.
	Model func() string
	// VideoRules are how the loaded model samples video.
	VideoRules func() vision.VideoRules
	// Load loads the named decision model on device in place of the one
	// held, downloading it first if need be. It returns once the load has
	// started; Status reports how it goes. Nil unless the operator allowed
	// it (HTTPConfig.AllowModelChanges).
	Load func(model, device string) error
	// CancelLoad stops a load Load started.
	CancelLoad func()
	// Options are the model options the daemon was started with.
	Options func() d1.Options
	// Activity is what agents do over MCP. Nil unless the operator lets
	// the page show it (HTTPConfig.Activity).
	Activity *activity.Feed
}

// webModel is the daemon as the web page uses it.
func (s *server) webModel() WebModel {
	m := WebModel{
		Ask: func(ctx context.Context, job engine.Job) (*engine.Result, error) {
			res, _, e := s.run(ctx, job)
			if e != nil {
				if e.Code == CodeInput {
					return nil, &engine.InputError{Err: errors.New(e.Message)}
				}
				return nil, e
			}
			return res, nil
		},
		Status: s.httpStatus,
		Model:  s.modelID,
		VideoRules: func() vision.VideoRules {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.info != nil {
				return d1.VideoRules(s.info.Family)
			}
			return vision.D1Video
		},
		Options: func() d1.Options {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.cfg.Options
		},
	}
	if s.cfg.HTTP != nil && s.cfg.HTTP.Activity {
		m.Activity = s.activity
	}
	if s.cfg.HTTP != nil && s.cfg.HTTP.AllowModelChanges {
		m.Load, m.CancelLoad = s.reload, s.cancelReload
	}
	if s.speech != nil {
		m.Transcribe = func(ctx context.Context, p audio.PCM) (asr.Transcript, error) {
			t, err := s.speech.Get(ctx)
			if err != nil {
				return asr.Transcript{}, fmt.Errorf("loading the speech model: %w", err)
			}
			s.requests.Add(1)
			s.inFlight.Add(1)
			defer func() {
				s.inFlight.Add(-1)
				s.lastUsed.Store(time.Now().UnixNano())
			}()
			return t.Transcribe(ctx, p)
		}
	}
	return m
}

// reload loads another decision model in place of the one held: requests
// already running finish on the old one, new ones wait for the new one.
func (s *server) reload(model, device string) error {
	name, _, err := assets.DecisionVariantOf(model)
	if err != nil {
		return err
	}
	switch device {
	case "", d1.Auto, d1.CPU, d1.GPU, d1.CUDA, d1.WebGPU, d1.CoreML:
	default:
		return fmt.Errorf("device %q: one of auto, cpu, gpu, cuda, webgpu, coreml", device)
	}
	s.mu.Lock()
	switch s.state {
	case StateStopping:
		s.mu.Unlock()
		return errors.New("the daemon is unloading")
	case StateLoading:
		s.mu.Unlock()
		return errors.New("a model is loading already: wait for it, or cancel it")
	}
	o := s.cfg.Options
	o.Model, o.ModelDir = name, ""
	if device != "" {
		o.Device = device
	}
	ctx, cancel := context.WithCancel(s.baseCtx)
	s.cancelLoad = cancel
	s.cfg.Options = o
	s.state, s.err, s.fetch = StateLoading, "", nil
	s.ready = make(chan struct{})
	old := s.model
	s.model, s.info = nil, nil
	s.mu.Unlock()
	s.logf("loading %s on %s in place of the model held", name, firstNonEmptyString(o.Device, d1.Auto))
	go func() {
		defer cancel()
		// The old model goes once what it is answering is answered: new
		// requests wait for the new one meanwhile.
		if old != nil {
			s.use.Lock()
			old.Close()
			s.use.Unlock()
		}
		if err := s.load(ctx); err != nil {
			if ctx.Err() != nil {
				s.setState(StateError, "loading was cancelled")
			}
			s.logf("loading %s failed: %v", name, err)
		}
	}()
	return nil
}

// cancelReload stops a reload under way.
func (s *server) cancelReload() {
	s.mu.Lock()
	cancel := s.cancelLoad
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// SameOrigin reports whether a request comes from this server's own page,
// or from no page at all.
func SameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	return o == "" || sameOrigin(o, r)
}

// sameOrigin reports whether a request's Origin is the page's own: the
// address the request was sent to.
func sameOrigin(origin string, r *http.Request) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host) && (u.Scheme == "http" || u.Scheme == "https")
}

// webPublic reports whether a path is the web page's own files, which a
// browser fetches without the API key: the page asks for the key, and the
// files hold nothing of the model's.
func webPublic(p string) bool {
	if p == "/" || p == strings.TrimSuffix(WebPrefix, "/") {
		return true
	}
	rest, ok := strings.CutPrefix(p, WebPrefix)
	return ok && !strings.HasPrefix(rest, "api/")
}
