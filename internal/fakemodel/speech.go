package fakemodel

import (
	"context"
	"fmt"
	"sync"

	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/audio"
)

// Speech is a fake speech model: what it "hears" is how long the sound
// is, "yes, 1.0 seconds of sound", so a yes-or-no question about a sound
// comes out yes; silence (all zeros) it hears as nothing.
type Speech struct {
	mu     sync.Mutex
	heard  int
	closed bool
	opts   asr.Options
}

// OpenSpeech returns a new fake speech model.
func OpenSpeech(_ context.Context, o asr.Options) (*Speech, error) {
	return &Speech{opts: o}, nil
}

// Transcribe "writes down" p.
func (s *Speech) Transcribe(_ context.Context, p audio.PCM) (asr.Transcript, error) {
	s.mu.Lock()
	s.heard++
	s.mu.Unlock()
	silent := true
	for _, v := range p.Samples {
		if v != 0 {
			silent = false
			break
		}
	}
	if silent {
		return asr.Transcript{Words: []asr.Word{}}, nil
	}
	secs := fmt.Sprintf("%.1f", p.Seconds())
	return asr.Transcript{
		Text:  "yes, " + secs + " seconds of sound",
		Words: []asr.Word{{Text: "yes,", Start: 0, End: 0.5}, {Text: secs, Start: 0.5, End: 1}},
	}, nil
}

// Info says the fake is a fake.
func (s *Speech) Info() asr.Info { return asr.Info{Source: "fake", Revision: "fake"} }

// Close marks the fake closed.
func (s *Speech) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

// Heard is how many sounds the fake has transcribed.
func (s *Speech) Heard() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.heard
}
