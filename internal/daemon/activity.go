package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/xen0bit/dcide/internal/activity"
)

// What agents do over MCP is kept in the daemon's activity feed: `dcide
// mcp` servers post it to the socket, the /mcp endpoint publishes it from
// here, and the window follows it over the socket. The web page follows it
// too when the operator lets it (HTTPConfig.Activity).

// maxActivity bounds one post of updates: inputs given whole are in it.
const maxActivity = 256 << 20

func (s *server) activityRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/activity", s.handleActivityWatch)
	mux.HandleFunc("POST /v1/activity", s.handleActivityPublish)
	mux.HandleFunc("POST /v1/activity/clear", func(w http.ResponseWriter, _ *http.Request) {
		s.activity.Clear()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /v1/activity/{call}/{input}", s.handleActivityInput)
}

func (s *server) handleActivityPublish(w http.ResponseWriter, r *http.Request) {
	var us []activity.Update
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxActivity)).Decode(&us); err != nil {
		writeError(w, http.StatusBadRequest, errorf(CodeBadRequest, "reading the request: %v", err))
		return
	}
	s.activity.Publish(us...)
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleActivityWatch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	flusher, _ := w.(http.Flusher)
	_ = s.activity.Watch(r.Context(), func(ls ...activity.Line) error {
		for _, l := range ls {
			if err := enc.Encode(l); err != nil {
				return err
			}
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	})
}

func (s *server) handleActivityInput(w http.ResponseWriter, r *http.Request) {
	i, err := strconv.Atoi(r.PathValue("input"))
	if err != nil {
		writeError(w, http.StatusBadRequest, errorf(CodeBadRequest, "%q is not an input's place", r.PathValue("input")))
		return
	}
	in, err := s.activity.Input(r.PathValue("call"), i)
	if err != nil {
		writeError(w, http.StatusNotFound, errorf(CodeInput, "%v", err))
		return
	}
	if in.Path != "" {
		writeError(w, http.StatusBadRequest, errorf(CodeInput, "%s is a file: read it by its path", in.Name))
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(in.Data)
}

// ErrNoActivity is a daemon from before the activity feed.
var ErrNoActivity = errors.New("the running dcide daemon is older and keeps no record of agents' work; `dcide unload`, then load again")

// noActivity is err, or ErrNoActivity for a daemon without the endpoint.
func noActivity(err error) error {
	var se *statusError
	if errors.As(err, &se) && se.code == http.StatusNotFound {
		return ErrNoActivity
	}
	return err
}

// PublishActivity adds what an agent did to the daemon's feed.
func (c *Client) PublishActivity(ctx context.Context, us []activity.Update) error {
	return noActivity(c.do(ctx, http.MethodPost, "/v1/activity", us, nil))
}

// WatchActivity follows the daemon's feed, calling each with every line,
// until ctx ends or the daemon does.
func (c *Client) WatchActivity(ctx context.Context, each func(activity.Line)) error {
	return noActivity(c.stream(ctx, http.MethodGet, "/v1/activity", nil, func(dec *json.Decoder) error {
		for {
			var l activity.Line
			if err := dec.Decode(&l); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if errors.Is(err, io.EOF) {
					return ErrNotRunning
				}
				return fmt.Errorf("following the dcide daemon: %w", err)
			}
			each(l)
		}
	}))
}

// ClearActivity has the feed let go of the calls that have ended.
func (c *Client) ClearActivity(ctx context.Context) error {
	return noActivity(c.do(ctx, http.MethodPost, "/v1/activity/clear", nil, nil))
}

// ActivityInput is the bytes of a call's input that was given whole.
func (c *Client) ActivityInput(ctx context.Context, call string, input int) ([]byte, error) {
	var out []byte
	err := c.request(ctx, http.MethodGet, fmt.Sprintf("/v1/activity/%s/%d", call, input), nil, func(body io.Reader) (err error) {
		out, err = io.ReadAll(body)
		return err
	})
	return out, err
}
