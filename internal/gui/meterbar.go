package gui

import (
	"context"
	"time"

	"github.com/xen0bit/dcide/internal/progress"
	tk "modernc.org/tk9.0"
)

// meterBar shows long work's progress (see package progress): a bar,
// determinate once the work says how far along it is, and a line saying
// what is being done, how far, for how long and about how long is left.
// Its clock keeps going between reports. Its methods are called on Tk's
// goroutine; the work reports through the context begin returns.
type meterBar struct {
	frame *tk.TFrameWidget
	bar   *tk.TProgressbarWidget
	text  *tk.TLabelWidget

	gen      int // the run whose reports are shown; a stale one's are dropped
	on       bool
	spinning bool
	last     progress.Snapshot
	at       time.Time
	meter    *progress.Meter
}

// newMeterBar makes the bar in parent, hidden until begin; the caller
// places m.frame.
func newMeterBar(parent *tk.Window, length int) *meterBar {
	m := &meterBar{frame: parent.TFrame()}
	m.bar = m.frame.TProgressbar(tk.Mode("indeterminate"), tk.Length(length), tk.Maximum(1000))
	m.text = label(m.frame.Window, "", "Muted", tk.Wraplength("75m"), tk.Justify("left"))
	tk.Grid(m.bar, tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(m.text, tk.Row(0), tk.Column(1), tk.Sticky("w"), tk.Padx("1m 0"))
	tk.GridColumnConfigure(m.frame, 1, tk.Weight(1))
	_, _ = tk.NewTicker(500*time.Millisecond, func() {
		if m.on {
			m.draw()
		}
	})
	return m
}

// begin shows the bar, saying stage until the work reports, and is ctx
// with the work's reports going to it.
func (m *meterBar) begin(ctx context.Context, stage string) context.Context {
	m.end()
	m.gen++
	gen := m.gen
	m.on = true
	m.last, m.at = progress.Snapshot{Stage: stage, Fraction: -1, ETA: -1}, time.Now()
	m.meter = progress.NewMeter(func(s progress.Snapshot) {
		post(func() {
			if gen == m.gen && m.on {
				m.last, m.at = s, time.Now()
				m.draw()
			}
		})
	})
	m.meter.Every = 250 * time.Millisecond
	m.draw()
	return progress.With(ctx, m.meter.Event)
}

// end hides the bar.
func (m *meterBar) end() {
	if m.meter != nil {
		m.meter.Close()
		m.meter = nil
	}
	m.on = false
	m.spin(false)
	m.text.Configure(tk.Txt(""))
	m.bar.Configure(tk.Mode("determinate"), tk.Value(0))
}

// line is the last report, its clock moved on to now.
func (m *meterBar) line() string {
	s := m.last
	dt := time.Since(m.at).Seconds()
	s.Elapsed += dt
	if s.ETA >= 0 {
		s.ETA = max(s.ETA-dt, 0)
	}
	return s.Line()
}

func (m *meterBar) draw() {
	if !m.on {
		return
	}
	if f := m.last.Fraction; f >= 0 {
		m.spin(false)
		m.bar.Configure(tk.Mode("determinate"), tk.Value(int(min(f, 1)*1000)))
	} else {
		m.spin(true)
	}
	m.text.Configure(tk.Txt(m.line()))
}

func (m *meterBar) spin(on bool) {
	if on == m.spinning {
		return
	}
	m.spinning = on
	if on {
		m.bar.Configure(tk.Mode("indeterminate"))
		m.bar.Start(15 * time.Millisecond)
		return
	}
	m.bar.Stop()
}
