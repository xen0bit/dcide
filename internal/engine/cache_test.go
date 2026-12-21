package engine

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/xen0bit/dcide/internal/fakemodel"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/progress"
)

func TestReadCacheReadsOnceARun(t *testing.T) {
	pic := filepath.Join("..", "d1", "testdata", "circle.png")
	job := func(q string) Job {
		return Job{Questions: questions(t, q), Sources: []input.Source{{Name: "circle.png", Path: pic}}}
	}
	// Without a cache, each prepare reads the picture again.
	a, _ := PrepareCached(context.Background(), job("a"))
	b, _ := PrepareCached(context.Background(), job("b"))
	if a.Media[0].Picture == b.Media[0].Picture {
		t.Fatal("read once without a cache")
	}
	ctx, done := WithReadCache(context.Background())
	a, err := PrepareCached(ctx, job("a"))
	if err != nil {
		t.Fatal(err)
	}
	b, err = PrepareCached(ctx, job("b"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Media[0].Picture != b.Media[0].Picture {
		t.Error("read twice in one run")
	}
	if b.Questions[0].Name != "b" || a.Questions[0].Name != "a" {
		t.Errorf("questions: %s, %s", a.Questions[0].Name, b.Questions[0].Name)
	}
	// Read differently, it is read again.
	j := job("c")
	j.Input.Start = 1
	if c, _ := PrepareCached(ctx, j); c.Media[0].Picture == a.Media[0].Picture {
		t.Error("other options took the cached read")
	}
	// Other bytes are other inputs.
	x, _ := PrepareCached(ctx, Job{Questions: questions(t, "a"), Sources: []input.Source{{Name: "t", Data: []byte("one")}}})
	y, _ := PrepareCached(ctx, Job{Questions: questions(t, "a"), Sources: []input.Source{{Name: "t", Data: []byte("two")}}})
	if x.State == y.State {
		t.Error("different text, same state")
	}
	done()
	if c, _ := PrepareCached(ctx, job("a")); c.Media[0].Picture == a.Media[0].Picture {
		t.Error("kept after done")
	}
}

func TestReadCacheKeepsSegments(t *testing.T) {
	clip := filepath.Join("..", "audio", "testdata", "h264+sound.mp4")
	ctx, done := WithReadCache(context.Background())
	j := Job{Questions: questions(t, "seen"), Sources: []input.Source{{Name: "clip", Path: clip}}, Input: input.Options{Segment: 1}}
	a, err := PrepareCached(ctx, j)
	if err != nil {
		t.Fatal(err)
	}
	a.Close() // a cached request stays open until the run is done
	one, err := a.Segments.Media(1, a.Media)
	if err != nil {
		t.Fatal(err)
	}
	b, err := PrepareCached(ctx, j)
	if err != nil {
		t.Fatal(err)
	}
	if a.Segments == nil || a.Segments != b.Segments {
		t.Fatal("the video was read again")
	}
	two, err := b.Segments.Media(1, b.Media)
	if err != nil {
		t.Fatal(err)
	}
	if &one[0].Frames[0] != &two[0].Frames[0] {
		t.Error("a segment was decoded again")
	}
	done()
	if _, err := b.Segments.Media(2, b.Media); err == nil {
		t.Error("the video is still open after the run")
	}
}

// TestSegmentsReadAhead: reading ahead gives the answers reading one at
// a time does, and a cancelled ask waits for its reads before it returns.
func TestSegmentsReadAhead(t *testing.T) {
	clip := filepath.Join("..", "audio", "testdata", "h264+sound.mp4")
	job := Job{Questions: questions(t, "seen"), Sources: []input.Source{{Name: "clip", Path: clip}}, Input: input.Options{Segment: 1}}
	answers := map[int]string{}
	for _, ahead := range []int{0, 1, 5} {
		SegmentsAhead = ahead
		res, err := Run(context.Background(), &fakemodel.Model{}, job)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := res.MarshalAnswers()
		answers[ahead] = string(b)
	}
	SegmentsAhead = 2
	if answers[0] != answers[1] || answers[0] != answers[5] {
		t.Errorf("answers differ by read-ahead: %v", answers)
	}

	ctx, cancel := context.WithCancel(context.Background())
	m := &fakemodel.Model{DelayOf: func(any) time.Duration { cancel(); return 50 * time.Millisecond }}
	_, err := Run(ctx, m, job)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

func TestSegmentProgress(t *testing.T) {
	clip := filepath.Join("..", "audio", "testdata", "h264+sound.mp4")
	var counts []progress.Event
	ctx := progress.With(context.Background(), func(e progress.Event) {
		if e.Unit == "segment" {
			counts = append(counts, e)
		}
	})
	_, err := Run(ctx, &fakemodel.Model{}, Job{Questions: questions(t, "seen"), Sources: []input.Source{{Name: "clip", Path: clip}}, Input: input.Options{Segment: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != 4 {
		t.Fatalf("counts: %+v", counts)
	}
	for k, e := range counts {
		if e.Done != k || e.Total != 3 {
			t.Errorf("count %d: %+v", k, e)
		}
	}
}
