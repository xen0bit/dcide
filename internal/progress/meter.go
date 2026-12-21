package progress

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
)

// Level is a counted loop as a Snapshot shows it.
type Level struct {
	Unit  string `json:"unit"`
	Done  int    `json:"done"`
	Total int    `json:"total,omitempty"`
	Label string `json:"label,omitempty"`
}

// Snapshot is how far along the work is.
type Snapshot struct {
	// Stage is what is being done now.
	Stage string `json:"stage,omitempty"`
	// Levels are the loops, outermost first.
	Levels []Level `json:"levels,omitempty"`
	// Elapsed is seconds since the Meter began.
	Elapsed float64 `json:"elapsed"`
	// Fraction is how much is done, 0 to 1, or -1 when not known.
	Fraction float64 `json:"fraction"`
	// ETA is about how many seconds are left, -1 when not known. When
	// the outermost loop's length is not known (a flow's steps), it is
	// what is left of the item Scope names.
	ETA   float64 `json:"eta"`
	Scope string  `json:"scope,omitempty"`
	// Done is set on the last snapshot.
	Done bool `json:"done,omitempty"`
}

// Line is s in one line: "segment 3/12 · thinking · 0:41 · ~1:20 left".
func (s Snapshot) Line() string {
	var parts []string
	for _, l := range s.Levels {
		if l.Unit == "" {
			continue
		}
		n := l.Done + 1
		if l.Total > 0 && n > l.Total {
			n = l.Total
		}
		p := fmt.Sprintf("%s %d", l.Unit, n)
		if l.Total > 0 {
			p += fmt.Sprintf("/%d", l.Total)
		}
		if l.Label != "" {
			p += " (" + l.Label + ")"
		}
		parts = append(parts, p)
	}
	if s.Stage != "" {
		parts = append(parts, s.Stage)
	}
	parts = append(parts, Clock(s.Elapsed))
	if s.ETA >= 0 {
		left := "~" + Clock(s.ETA) + " left"
		if s.Scope != "" {
			left += " in this " + s.Scope
		}
		parts = append(parts, left)
	}
	return strings.Join(parts, " · ")
}

// Clock is seconds as m:ss, or h:mm:ss.
func Clock(sec float64) string {
	t := int(math.Round(math.Max(sec, 0)))
	if t >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", t/3600, t/60%60, t%60)
	}
	return fmt.Sprintf("%d:%02d", t/60, t%60)
}

type level struct {
	Level
	began time.Time // when the running item began
}

// Meter turns Events into Snapshots, at most one every Every (the last
// always). An estimate is made from how long items took: in this run,
// and in earlier ones (History), so even one request has one.
type Meter struct {
	// Every is the least time between snapshots (default 100ms); a count
	// moving on is sent at once.
	Every   time.Duration
	History *History

	mu      sync.Mutex
	out     func(Snapshot)
	now     func() time.Time
	began   time.Time
	levels  []level
	stage   string
	stageAt time.Time
	stageIn int           // the stage's depth
	waited  time.Duration // in waiting stages
	sent    time.Time
	closed  bool
}

// NewMeter is a Meter sending its snapshots to out, from the goroutine
// reporting. History is Default.
func NewMeter(out func(Snapshot)) *Meter {
	return &Meter{Every: 100 * time.Millisecond, History: Default, out: out, now: time.Now, began: time.Now(), stageAt: time.Now()}
}

// Event takes one report.
func (m *Meter) Event(e Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	now := m.now()
	if e.Depth < 0 {
		e.Depth = 0
	}
	moved := false
	if e.Unit != "" {
		for len(m.levels) <= e.Depth {
			m.levels = append(m.levels, level{began: now})
		}
		l := &m.levels[e.Depth]
		if l.Unit == e.Unit && e.Done > l.Done && m.History != nil {
			m.History.add(e.Unit, now.Sub(l.began).Seconds()/float64(e.Done-l.Done))
		}
		if l.Unit != e.Unit || e.Done != l.Done {
			l.began, moved = now, true
		}
		l.Level = Level{Unit: e.Unit, Done: e.Done, Total: e.Total, Label: e.Label}
		m.levels = m.levels[:e.Depth+1]
		if m.stage != "" && m.stageIn >= e.Depth {
			m.setStage("", now) // a count at its level or above ends a stage
		}
	} else {
		if len(m.levels) > e.Depth {
			m.levels = m.levels[:e.Depth]
		}
		m.setStage(e.Stage, now)
		m.stageIn = e.Depth
	}
	if moved || now.Sub(m.sent) >= m.Every {
		m.send(now, false)
	}
}

func (m *Meter) setStage(s string, now time.Time) {
	if waiting[m.stage] {
		m.waited += now.Sub(m.stageAt)
	}
	m.stage, m.stageAt = s, now
}

// Close sends the last snapshot, marked done; later events are dropped.
func (m *Meter) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	now := m.now()
	m.setStage("", now)
	m.send(now, true)
}

// Snapshot is how far along the work is now.
func (m *Meter) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshot(m.now())
}

func (m *Meter) send(now time.Time, done bool) {
	s := m.snapshot(now)
	s.Done = done
	if done {
		s.Fraction, s.ETA, s.Scope = 1, 0, ""
	}
	m.sent = now
	if m.out != nil {
		m.out(s)
	}
}

func (m *Meter) snapshot(now time.Time) Snapshot {
	s := Snapshot{Stage: m.stage, Elapsed: now.Sub(m.began).Seconds(), Fraction: -1, ETA: -1}
	for _, l := range m.levels {
		s.Levels = append(s.Levels, l.Level)
	}
	waited := m.waited
	if waiting[m.stage] {
		waited += now.Sub(m.stageAt)
	}
	// The fraction of each level's running item, from the innermost out:
	// its loop's, or, past the innermost loop, how long such an item
	// usually takes.
	inner, known := 0.0, false
	if n := len(m.levels); n > 0 {
		inner, known = m.guess(m.levels[n-1], now)
	}
	scope := -1 // the outermost level whose fraction is known
	for i := len(m.levels) - 1; i >= 0; i-- {
		l := m.levels[i]
		if l.Total <= 0 {
			if i > 0 || known {
				scope = i
			}
			break
		}
		f := (float64(l.Done) + inner) / float64(l.Total)
		inner, known, scope = math.Min(f, 1), true, i-1
		if i == 0 {
			scope = -1
		}
	}
	switch {
	case len(m.levels) == 0:
		return s
	case scope < 0 && m.levels[0].Total > 0:
		s.Fraction = inner
		active := s.Elapsed - waited.Seconds()
		s.ETA = eta(active, inner)
		if inner == 0 && s.ETA < 0 {
			s.Fraction = -1 // nothing has finished, and nothing says how long it takes
		}
	case scope >= 0 && known:
		// The outermost loop's length is not known: the estimate is for
		// the item running in it.
		l := m.levels[scope]
		var f float64
		if scope+1 < len(m.levels) {
			f = inner
		} else {
			f, _ = m.guess(l, now)
		}
		s.Scope = l.Unit
		s.ETA = eta(now.Sub(l.began).Seconds(), f)
	}
	return s
}

// guess is how far along l's running item is, by how long its unit
// usually takes; false when nothing says.
func (m *Meter) guess(l level, now time.Time) (float64, bool) {
	if m.History == nil {
		return 0, false
	}
	avg, ok := m.History.Seconds(l.Unit)
	if !ok || avg <= 0 {
		return 0, false
	}
	return math.Min(now.Sub(l.began).Seconds()/avg, 0.95), true
}

// eta is the time left at fraction f after elapsed seconds, at the same
// rate; -1 before there is a rate to go by.
func eta(elapsed, f float64) float64 {
	if f <= 0.01 || elapsed <= 0 {
		return -1
	}
	return math.Max(elapsed*(1-f)/f, 0)
}

// History is how long a unit's items took, smoothed: what an estimate is
// made from before the run has finished one.
type History struct {
	mu   sync.Mutex
	secs map[string]float64
}

// Default is the History Meters keep by default, for this process.
var Default = &History{}

// Seconds is how long a unit's item usually takes.
func (h *History) Seconds(unit string) (float64, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.secs[unit]
	return v, ok
}

func (h *History) add(unit string, secs float64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.secs == nil {
		h.secs = map[string]float64{}
	}
	if v, ok := h.secs[unit]; ok {
		h.secs[unit] = 0.6*v + 0.4*secs
	} else {
		h.secs[unit] = secs
	}
}
