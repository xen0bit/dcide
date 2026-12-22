package webui

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/xen0bit/dcide/internal/activity"
	"github.com/xen0bit/dcide/internal/daemon"
)

// The Agent tab: what agents do over MCP, as they do it. Only a server
// started with --http-activity has it; without, these say so.

// watching reports whether the page may follow agents' work, and says why
// not. Another site's page never may, whatever --http-allow-origin lets
// it ask the model: what agents read is not the model's.
func (h *Handler) watching(w http.ResponseWriter, r *http.Request) bool {
	if h.o.Model.Activity == nil {
		fail(w, http.StatusForbidden, "this server does not show agents' work: start it with --http-activity")
		return false
	}
	if !daemon.SameOrigin(r) {
		fail(w, http.StatusForbidden, "only this server's own page may follow agents' work")
		return false
	}
	return true
}

// activityWatch is GET /ui/api/activity: a snapshot of the feed, then its
// updates, as newline-delimited JSON, until the page goes away.
func (h *Handler) activityWatch(w http.ResponseWriter, r *http.Request) {
	if !h.watching(w, r) {
		return
	}
	s := newStream(w)
	_ = h.o.Model.Activity.Watch(r.Context(), func(ls ...activity.Line) error {
		for _, l := range ls {
			if l.Snapshot != nil {
				red := l.Snapshot.Redacted()
				l.Snapshot = &red
			}
			if l.Update != nil {
				red := l.Update.Redacted()
				l.Update = &red
			}
			if err := s.sendErr(l); err != nil {
				return err
			}
		}
		return nil
	})
}

// activityClear is POST /ui/api/activity/clear {}: the calls that have
// ended are let go, for every watcher.
func (h *Handler) activityClear(w http.ResponseWriter, r *http.Request) {
	var req struct{}
	if !h.watching(w, r) || !h.readJSON(w, r, &req) {
		return
	}
	h.o.Model.Activity.Clear()
	w.WriteHeader(http.StatusNoContent)
}

// activityInput is GET /ui/api/activity/CALL/INPUT: an input an agent
// asked about, named by its call and place, never by a path. Its type is
// in X-Dcide-Type, and it is sent as plain bytes: nothing here is to be
// opened as a page, nor scrubbed as a message would be.
func (h *Handler) activityInput(w http.ResponseWriter, r *http.Request) {
	if !h.watching(w, r) {
		return
	}
	i, err := strconv.Atoi(r.PathValue("input"))
	if err != nil {
		fail(w, http.StatusBadRequest, "%q is not an input's place", r.PathValue("input"))
		return
	}
	in, err := h.o.Model.Activity.Input(r.PathValue("call"), i)
	if err != nil {
		fail(w, http.StatusNotFound, "%v", err)
		return
	}
	var body io.ReadSeeker = bytes.NewReader(in.Data)
	if in.Path != "" {
		f, err := os.Open(in.Path)
		if err != nil {
			fail(w, http.StatusNotFound, "the file is not there any more")
			return
		}
		defer func() { _ = f.Close() }()
		if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
			fail(w, http.StatusNotFound, "it is not a file")
			return
		}
		body = f
	}
	head := make([]byte, 512)
	n, _ := io.ReadFull(body, head)
	if _, err := body.Seek(0, io.SeekStart); err != nil {
		fail(w, http.StatusInternalServerError, "the file could not be read")
		return
	}
	w.Header().Set("X-Dcide-Type", http.DetectContentType(head[:n]))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, "", time.Time{}, body)
}
