package engine

import (
	"context"
	"sync"

	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/audio"
	"github.com/xen0bit/dcide/internal/progress"
)

// Transcriber writes down what is said: a loaded asr.Model, or a fake.
type Transcriber interface {
	Transcribe(ctx context.Context, p audio.PCM) (asr.Transcript, error)
	Info() asr.Info
	Close()
}

// Speech is a speech model opened on first use and kept: a run that reads
// no sound never loads one. A failed open is not remembered, so a download
// that failed for a moment can be tried again.
type Speech struct {
	// Open loads the model.
	Open func(ctx context.Context) (Transcriber, error)

	mu sync.Mutex
	t  Transcriber
}

// Get is the model, opened if it is not yet.
func (s *Speech) Get(ctx context.Context) (Transcriber, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.t != nil {
		return s.t, nil
	}
	t, err := s.Open(ctx)
	if err != nil {
		return nil, err
	}
	s.t = t
	return t, nil
}

// Loaded is the model if it is open.
func (s *Speech) Loaded() (Transcriber, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.t, s.t != nil
}

// Func is what input.Options.Transcribe takes, for one request: nil when
// s is, so sound is refused where there is no speech model.
func (s *Speech) Func(ctx context.Context) func(audio.PCM) (string, error) {
	if s == nil || s.Open == nil {
		return nil
	}
	return func(p audio.PCM) (string, error) {
		if _, ok := s.Loaded(); !ok {
			progress.Stage(ctx, progress.Loading)
		}
		t, err := s.Get(ctx)
		if err != nil {
			return "", err
		}
		progress.Stage(ctx, progress.Transcribe)
		tr, err := t.Transcribe(ctx, p)
		progress.Stage(ctx, progress.Reading)
		return tr.Text, err
	}
}

// Close frees the model.
func (s *Speech) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.t != nil {
		s.t.Close()
		s.t = nil
	}
}
