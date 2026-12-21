package progress

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }
func newTestMeter(c *clock) (*Meter, *[]Snapshot) {
	var got []Snapshot
	m := NewMeter(func(s Snapshot) { got = append(got, s) })
	m.now, m.began, m.stageAt, m.History = c.now, c.t, c.t, &History{}
	m.Every = 0
	return m, &got
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestNothingReceives(t *testing.T) {
	ctx := context.Background()
	if On(ctx) {
		t.Fatal("On without With")
	}
	Stage(ctx, Thinking) // no panic
	Count(Inside(ctx), "row", 1, 2, "")
	var n int
	ctx = With(ctx, func(Event) { n++ })
	if !On(ctx) || On(Detach(ctx)) {
		t.Fatal("On/Detach")
	}
	Stage(Detach(ctx), Thinking)
	if n != 0 {
		t.Fatal("a detached report arrived")
	}
}

func TestDepths(t *testing.T) {
	var got []Event
	ctx := With(context.Background(), func(e Event) { got = append(got, e) })
	Count(ctx, "row", 0, 3, "a.txt")
	in := Inside(ctx)
	Stage(in, Reading)
	Forward(in, Event{Depth: 1, Unit: "segment", Done: 1, Total: 4})
	want := []Event{
		{Unit: "row", Total: 3, Label: "a.txt"},
		{Depth: 1, Stage: Reading},
		{Depth: 2, Unit: "segment", Done: 1, Total: 4},
	}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("event %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestMeterCountedLoop(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	m, got := newTestMeter(c)
	m.Event(Event{Unit: "segment", Total: 4})
	if s := m.Snapshot(); s.Fraction != -1 || s.ETA != -1 {
		t.Fatalf("before any finished: %+v", s)
	}
	c.add(10 * time.Second)
	m.Event(Event{Unit: "segment", Done: 1, Total: 4})
	s := m.Snapshot()
	if !near(s.Fraction, 0.25) || !near(s.ETA, 30) {
		t.Fatalf("one of four after 10s: %+v", s)
	}
	// Five seconds into the second, which history says takes ten.
	c.add(5 * time.Second)
	s = m.Snapshot()
	if !near(s.Fraction, 1.5/4) || !near(s.ETA, 15*(1-1.5/4)/(1.5/4)) {
		t.Fatalf("halfway through the second: %+v", s)
	}
	m.Close()
	last := (*got)[len(*got)-1]
	if !last.Done || last.Fraction != 1 || last.ETA != 0 {
		t.Fatalf("last: %+v", last)
	}
	n := len(*got)
	m.Event(Event{Unit: "segment", Done: 4, Total: 4})
	if len(*got) != n {
		t.Fatal("an event after Close was sent")
	}
}

func TestMeterNested(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	m, _ := newTestMeter(c)
	m.Event(Event{Unit: "row", Total: 2})
	m.Event(Event{Depth: 1, Unit: "segment", Total: 4})
	c.add(time.Second)
	m.Event(Event{Depth: 1, Unit: "segment", Done: 2, Total: 4})
	s := m.Snapshot()
	if !near(s.Fraction, 0.25) {
		t.Fatalf("row 1 half done: %+v", s)
	}
	if len(s.Levels) != 2 || s.Levels[1].Unit != "segment" {
		t.Fatalf("levels: %+v", s.Levels)
	}
	// A stage at depth 1 ends the segment loop.
	m.Event(Event{Depth: 1, Stage: Combining})
	if s := m.Snapshot(); len(s.Levels) != 1 || s.Stage != Combining {
		t.Fatalf("after the loop: %+v", s)
	}
	// The next row clears what was inside the last.
	m.Event(Event{Unit: "row", Done: 1, Total: 2})
	if s := m.Snapshot(); len(s.Levels) != 1 || !near(s.Fraction, 0.5) {
		t.Fatalf("row 2: %+v", s)
	}
}

func TestMeterUnknownTotal(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	m, _ := newTestMeter(c)
	m.History.add("ask", 8)
	m.Event(Event{Unit: "step", Done: 2, Label: "classify"})
	m.Event(Event{Depth: 1, Unit: "ask", Total: 1})
	c.add(2 * time.Second)
	s := m.Snapshot()
	if s.Fraction != -1 || s.Scope != "step" || !near(s.ETA, 6) {
		t.Fatalf("a step of a flow: %+v", s)
	}
	if !strings.Contains(s.Line(), "step 3 (classify)") || !strings.Contains(s.Line(), "left in this step") {
		t.Fatalf("line: %q", s.Line())
	}
}

func TestMeterSingleAskFromHistory(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	m, _ := newTestMeter(c)
	m.Event(Event{Unit: "ask", Total: 1})
	c.add(4 * time.Second)
	m.Event(Event{Unit: "ask", Done: 1, Total: 1})
	if v, _ := m.History.Seconds("ask"); v != 4 {
		t.Fatalf("history: %v", v)
	}
	m2, _ := newTestMeter(c)
	m2.History = m.History
	m2.Event(Event{Unit: "ask", Total: 1})
	c.add(time.Second)
	if s := m2.Snapshot(); !near(s.Fraction, 0.25) || !near(s.ETA, 3) {
		t.Fatalf("second ask: %+v", s)
	}
}

func TestMeterWaitingNotCounted(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	m, _ := newTestMeter(c)
	m.Event(Event{Stage: Loading})
	c.add(30 * time.Second)
	m.Event(Event{Unit: "row", Total: 4})
	c.add(10 * time.Second)
	m.Event(Event{Unit: "row", Done: 2, Total: 4})
	// 10 active seconds for half: 10 left, not 40.
	if s := m.Snapshot(); !near(s.ETA, 10) {
		t.Fatalf("eta: %+v", s)
	}
}

func TestMeterThrottles(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	m, got := newTestMeter(c)
	m.Every = time.Second
	m.Event(Event{Unit: "row", Total: 4}) // a count moving: sent
	m.Event(Event{Depth: 1, Stage: Thinking})
	m.Event(Event{Depth: 1, Stage: Seeing})
	if len(*got) != 1 {
		t.Fatalf("sent %d, want 1", len(*got))
	}
	c.add(2 * time.Second)
	m.Event(Event{Depth: 1, Stage: Thinking})
	if len(*got) != 2 {
		t.Fatalf("sent %d, want 2", len(*got))
	}
}

func TestClock(t *testing.T) {
	for in, want := range map[float64]string{0: "0:00", 59.6: "1:00", 125: "2:05", 3725: "1:02:05", -3: "0:00"} {
		if got := Clock(in); got != want {
			t.Errorf("Clock(%v) = %q, want %q", in, got, want)
		}
	}
}
