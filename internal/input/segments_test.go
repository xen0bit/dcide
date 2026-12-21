package input

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/xen0bit/dcide/internal/d1/vision"
)

func TestParseSegment(t *testing.T) {
	for in, want := range map[string]float64{"": SegmentAuto, "auto": SegmentAuto, "Whole": SegmentWhole, "0": SegmentWhole, "10": 10, "2.5s": 2.5} {
		got, err := ParseSegment(in)
		if err != nil || got != want {
			t.Errorf("ParseSegment(%q) = %g, %v; want %g", in, got, err, want)
		}
		if back, _ := ParseSegment(FormatSegment(got)); back != got {
			t.Errorf("%q does not read back: %q is %g", in, FormatSegment(got), back)
		}
	}
	for _, bad := range []string{"-3", "soon", "inf"} {
		if _, err := ParseSegment(bad); err == nil {
			t.Errorf("ParseSegment(%q) was accepted", bad)
		}
	}
}

func TestWindows(t *testing.T) {
	for _, tc := range []struct {
		start, stop, seg float64
		starts, ends     []float64
	}{
		{0, 10, 2, []float64{0, 2, 4, 6, 8}, []float64{2, 4, 6, 8, 10}},
		{0, 10.5, 2, []float64{0, 2, 4, 6, 8}, []float64{2, 4, 6, 8, 10.5}}, // a short tail joins the last
		{0, 11.5, 2, []float64{0, 2, 4, 6, 8, 10}, []float64{2, 4, 6, 8, 10, 11.5}},
		{5, 6, 10, []float64{5}, []float64{6}}, // shorter than one segment: read whole
	} {
		s, e := windows(tc.start, tc.stop, tc.seg)
		if !reflect.DeepEqual(s, tc.starts) || !reflect.DeepEqual(e, tc.ends) {
			t.Errorf("windows(%g, %g, %g) = %v %v, want %v %v", tc.start, tc.stop, tc.seg, s, e, tc.starts, tc.ends)
		}
	}
}

// small is a model that reads few pixels a pass, so the 3-second test
// clip is too long to read whole at 224 pixels.
var small = vision.VideoRules{MaxFrames: 768, MaxPixels: 4 * 320 * 256}

func TestPlanVideo(t *testing.T) {
	path := filepath.Join(audioTestdata, "h264+sound.mp4")
	whole, err := PlanVideo(path, Options{Video: small, Segment: SegmentWhole})
	if err != nil {
		t.Fatal(err)
	}
	if !whole.Whole || whole.Len() != 1 || min(whole.Width, whole.Height) >= 224 {
		t.Fatalf("read whole: %+v, want one pass of frames under 224px", whole)
	}
	// Auto's pieces are two seconds at the least, and 3s is not two.
	if auto, err := PlanVideo(path, Options{Video: small, MinFrameSide: 224}); err != nil || !auto.Whole {
		t.Errorf("auto: %+v, %v; want it read whole", auto, err)
	}
	every, err := PlanVideo(path, Options{Video: small, Segment: 1})
	if err != nil {
		t.Fatal(err)
	}
	if every.Whole || every.Len() != 3 || min(every.Width, every.Height) < 224 {
		t.Fatalf("every 1s: %+v, want 3 segments of frames 224px or more", every)
	}
	if every.WholeWidth != whole.Width || every.SourceWidth != 320 {
		t.Errorf("every 1s: whole %dx%d, source %dx%d", every.WholeWidth, every.WholeHeight, every.SourceWidth, every.SourceHeight)
	}
	// d1's own budget reads the small clip whole.
	if p, err := PlanVideo(path, Options{}); err != nil || !p.Whole {
		t.Errorf("d1, auto: %+v, %v; want it read whole", p, err)
	}
	if _, err := PlanVideo(path, Options{Start: 30}); err == nil {
		t.Error("a start past the end was accepted")
	}
}

func TestLoadAllReadsAVideoInSegments(t *testing.T) {
	path := filepath.Join(audioTestdata, "h264+sound.mp4")
	o := Options{Video: small, Segment: 1, Hear: true}
	l, err := LoadAll([]Source{{Name: "clip", Path: path}}, o)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Segments.Close()
	s := l.Segments
	if s == nil || s.Len() < 2 {
		t.Fatalf("segments %+v", s)
	}
	if len(l.Media) != 2 || len(l.Media[0].Frames) == 0 || l.Media[1].Sound == nil {
		t.Fatalf("media %d: want the frames, then the sound track", len(l.Media))
	}
	var sounds []int
	for k := range s.Len() {
		m, err := s.Media(k, l.Media)
		if err != nil {
			t.Fatal(err)
		}
		if len(m[0].Frames) < 4 || min(m[0].Frames[0].W, m[0].Frames[0].H) < 224 {
			t.Errorf("segment %d: %d frames of %dx%d", k, len(m[0].Frames), m[0].Frames[0].W, m[0].Frames[0].H)
		}
		sounds = append(sounds, len(m[1].Sound))
	}
	total := 0
	for _, n := range sounds {
		if n == 0 {
			t.Errorf("a segment without sound: %v", sounds)
		}
		total += n
	}
	// The segments' sound is the whole track's, cut.
	whole, err := LoadAll([]Source{{Name: "clip", Path: path}}, Options{Video: small, Hear: true, Segment: SegmentWhole})
	if err != nil {
		t.Fatal(err)
	}
	if whole.Segments != nil {
		t.Error("read whole, but in segments")
	}
	if n := len(whole.Media[1].Sound); total != n {
		t.Errorf("the segments' sound is %d samples, the whole track's %d", total, n)
	}

	// Load reads whole, as it always has.
	if _, media, err := Load([]Source{{Name: "clip", Path: path}}, o); err != nil || len(media) != 2 {
		t.Errorf("Load: %d media, %v", len(media), err)
	}

	// From bytes, the spooled file lasts as long as the segments.
	b, err := LoadAll([]Source{{Name: "stdin", Data: read(t, path)}}, Options{Video: small, Segment: 1})
	if err != nil {
		t.Fatal(err)
	}
	if b.Segments == nil {
		t.Fatal("from bytes: read whole")
	}
	if _, err := b.Segments.Media(b.Segments.Len()-1, b.Media); err != nil {
		t.Errorf("from bytes, the last segment: %v", err)
	}
	b.Segments.Close()
}
