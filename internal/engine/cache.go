package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
)

// A flow asks one question node after another about the same inputs, and
// reading them - decoding a video, a document, a picture - can take
// longer than asking. A run's context can carry a cache of what was read,
// so each input is read once a run (see WithReadCache).
//
// What is kept is a prepared request without its questions: the state the
// inputs make and their media. A video read in segments is kept open, and
// the segments read are kept (up to KeepSegmentBytes of frames), until the
// run is done.

type cacheKey struct{}

// readCache is a run's read inputs, the last few by what was read and how.
type readCache struct {
	mu      sync.Mutex
	entries []cacheEntry
}

type cacheEntry struct {
	key string
	req Request
}

// cacheSize bounds a run's cache: a flow reads few different sets of
// inputs (one, unless its nodes read different ones).
const cacheSize = 4

// KeepSegmentBytes bounds the frames a run keeps of a video read in
// segments, a video.
var KeepSegmentBytes int64 = 512 << 20

// WithReadCache is ctx with a cache of read inputs, for the asks of one
// run made under it; done lets it go.
func WithReadCache(ctx context.Context) (_ context.Context, done func()) {
	c := &readCache{}
	return context.WithValue(ctx, cacheKey{}, c), func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, e := range c.entries {
			e.req.Segments.Close()
		}
		c.entries = nil
	}
}

// PrepareCached is Prepare, taking the inputs from ctx's read cache when
// they were read already this run, and keeping them there when not.
func PrepareCached(ctx context.Context, j Job) (Request, error) {
	c, _ := ctx.Value(cacheKey{}).(*readCache)
	if c == nil || len(j.Questions) == 0 {
		return Prepare(j)
	}
	key, ok := readKey(j)
	if !ok {
		return Prepare(j)
	}
	c.mu.Lock()
	for _, e := range c.entries {
		if e.key == key {
			c.mu.Unlock()
			r := e.req
			r.Questions = j.Questions
			r.SetSize, r.Uncalibrated = j.Options.SetSize, j.Options.Uncalibrated
			r.Answer = answerOptions(j.Options)
			return r, nil
		}
	}
	c.mu.Unlock()
	r, err := Prepare(j)
	if err != nil {
		return r, err
	}
	if r.Segments != nil {
		r.Segments.KeepReads(KeepSegmentBytes)
	}
	r.shared = true
	c.mu.Lock()
	c.entries = append(c.entries, cacheEntry{key, r})
	if len(c.entries) > cacheSize {
		// A run's asks are made one at a time: the oldest is not in use.
		c.entries[0].req.Segments.Close()
		c.entries = c.entries[1:]
	}
	c.mu.Unlock()
	return r, nil
}

// readKey says what a job reads and how, so two jobs with one key read
// the same state and media; false when that cannot be told.
func readKey(j Job) (string, bool) {
	h := sha256.New()
	for _, s := range j.Sources {
		if s.Path == "" && s.Data == nil {
			return "", false
		}
		sum := ""
		if s.Data != nil {
			d := sha256.Sum256(s.Data)
			sum = hex.EncodeToString(d[:])
		}
		_, _ = fmt.Fprintf(h, "%q %q %q %s\n", s.Name, s.Kind, s.Path, sum)
	}
	o := j.Input
	o.Transcribe, o.Warn = nil, nil
	_, _ = fmt.Fprintf(h, "%#v %v %v", o, j.Input.Transcribe != nil, j.Input.Warn != nil)
	return hex.EncodeToString(h.Sum(nil)), true
}
