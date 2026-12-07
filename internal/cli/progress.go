package cli

import (
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
)

// Adapted from pwrq's cli/d1.go: two gigabytes fetched in silence look like
// a hang, so a first run shows its download on stderr.

// watch reports the model's downloads on w while it loads; it returns the
// function that stops watching.
func watch(w io.Writer, tty bool) func() {
	p := &progress{w: w, tty: tty}
	stop := d1.Watch(func(s d1.Status) {
		if s.State == d1.StateFetching {
			p.asset(assets.Event{Step: "fetching", Name: s.File, Done: s.Done, Total: s.Total})
		} else {
			p.done()
		}
	})
	return func() { stop(); p.done() }
}

// progress draws one updating line per file on a terminal, and a line per
// file elsewhere.
type progress struct {
	mu   sync.Mutex
	w    io.Writer
	tty  bool
	name string
	last time.Time
	open bool
}

func (p *progress) asset(e assets.Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.tty {
		if e.Name != p.name {
			p.name = e.Name
			_, _ = fmt.Fprintf(p.w, "dcide: %s %s\n", e.Step, e.Name)
		}
		return
	}
	if e.Name == p.name && time.Since(p.last) < 100*time.Millisecond && e.Done != e.Total {
		return
	}
	p.name, p.last, p.open = e.Name, time.Now(), true
	line := fmt.Sprintf("%s %s", e.Step, e.Name)
	if e.Total > 0 {
		line += fmt.Sprintf("  %5.1f%%  %s / %s", 100*float64(e.Done)/float64(e.Total), assets.HumanBytes(e.Done), assets.HumanBytes(e.Total))
	}
	_, _ = fmt.Fprintf(p.w, "\r\033[K%s", line)
}

func (p *progress) done() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open {
		_, _ = fmt.Fprint(p.w, "\r\033[K")
		p.open = false
	}
}
