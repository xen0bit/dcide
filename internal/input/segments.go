package input

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/video"
	"github.com/xen0bit/dcide/internal/d1/vision"
)

// Reading a video in segments. A pass reads a clip within one pixel budget
// (vision.VideoMaxPixels for d1), so the longer the clip the smaller its
// frames: twelve minutes of 1080p is 768 frames of about 128x64. Read in
// segments, each a clip of its own at the detail its length allows, a
// question is asked of each segment and the answers combined (see
// engine's combining). Measured in pwrq on three minutes of 1080p with
// "GATE 17" shown in 44-pixel text for four seconds: read whole, "is GATE
// 17 shown?" came back 0.71; in 2-second segments, 0.99.
//
// Options.Segment says how: SegmentAuto (the default) cuts the clip into
// the fewest equal pieces whose frames keep Options.MinFrameSide pixels on
// their short side, and reads a clip that keeps them whole in one pass, as
// before; SegmentWhole always reads it whole; a number of seconds cuts it
// into pieces that long.

const (
	// SegmentAuto picks segments by the frames' size.
	SegmentAuto = 0
	// SegmentWhole reads every video whole, in one pass.
	SegmentWhole = -1
	// DefaultMinFrameSide is the short side, in pixels, SegmentAuto keeps
	// each frame at: 360p.
	DefaultMinFrameSide = 360
)

// ParseSegment reads a --segment value: auto (or empty), whole (or 0), or
// a number of seconds.
func ParseSegment(s string) (float64, error) {
	switch s = strings.ToLower(strings.TrimSpace(s)); s {
	case "", "auto":
		return SegmentAuto, nil
	case "whole", "0", "off", "none":
		return SegmentWhole, nil
	}
	f, err := strconv.ParseFloat(strings.TrimSuffix(s, "s"), 64)
	if err != nil || !(f > 0) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("segments are auto, whole (0) or a number of seconds, not %q", s)
	}
	return f, nil
}

// FormatSegment is ParseSegment's inverse.
func FormatSegment(f float64) string {
	switch {
	case f == SegmentAuto:
		return "auto"
	case f < 0:
		return "whole"
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// MinFrameSideFromEnv is $DCIDE_MIN_FRAME_SIDE, or 0 when it is not set to
// a positive whole number.
func MinFrameSideFromEnv() int {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("DCIDE_MIN_FRAME_SIDE")))
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// minFrameSide is the short side auto segments keep: Options.MinFrameSide,
// else the environment's, else DefaultMinFrameSide.
func (o Options) minFrameSide() int {
	if o.MinFrameSide > 0 {
		return o.MinFrameSide
	}
	if n := MinFrameSideFromEnv(); n > 0 {
		return n
	}
	return DefaultMinFrameSide
}

// Plan is how a video file is read: the seconds into the file each pass
// starts and ends at (one pass when it is read whole), and the frames'
// size each pass reads them at.
type Plan struct {
	Starts, Ends  []float64
	Width, Height int // a pass's frames, as the model reads them
	// WholeWidth and WholeHeight are the frames' size were the clip read
	// in one pass.
	WholeWidth, WholeHeight int
	// SourceWidth and SourceHeight are the file's own frames, upright.
	SourceWidth, SourceHeight int
	Whole                     bool // read in one pass
}

// Len is how many passes read the file.
func (p Plan) Len() int { return len(p.Starts) }

// PlanVideo is how a question reads the video file at path, by o: its
// Start, End, Segment, MinFrameSide and the model's Video rules.
func PlanVideo(path string, o Options) (Plan, error) {
	c, err := video.Open(filepath.Clean(path))
	if err != nil {
		return Plan{}, err
	}
	defer func() { _ = c.Close() }()
	return planClip(c, filepath.Base(path), o)
}

func planClip(c *video.Clip, name string, o Options) (Plan, error) {
	info := c.Info()
	from := c.FirstAt(o.Start)
	stop := info.Duration
	if o.End > 0 && o.End < stop {
		stop = o.End
	}
	if from >= stop {
		return Plan{}, fmt.Errorf("%s: the start, %gs, is past the end (%.1fs)", name, o.Start, stop)
	}
	w, h, err := c.FrameSize()
	if err != nil {
		return Plan{}, fmt.Errorf("%s: %w", name, err)
	}
	p := Plan{SourceWidth: w, SourceHeight: h}
	dur := stop - from
	switch seg := o.Segment; {
	case seg < 0:
	case seg == SegmentAuto:
		if piece := o.Video.SegmentFor(dur, info.FPS, h, w, o.minFrameSide()); piece < dur-1e-6 {
			n := int(math.Round(dur / piece))
			for k := range n {
				p.Starts = append(p.Starts, from+dur*float64(k)/float64(n))
				p.Ends = append(p.Ends, from+dur*float64(k+1)/float64(n))
			}
		}
	default:
		p.Starts, p.Ends = windows(from, stop, seg)
	}
	if len(p.Starts) < 2 {
		p.Starts, p.Ends, p.Whole = []float64{o.Start}, []float64{o.End}, true
	}
	fps := info.FPS
	if fps <= 0 {
		fps = 2
	}
	size := func(span float64) (int, int) {
		total := max(int(math.Round(span*fps)), 2)
		th, tw, err := o.Video.Size(len(o.Video.Sample(total, fps)), h, w)
		if err != nil {
			return 0, 0
		}
		return tw, th
	}
	p.WholeWidth, p.WholeHeight = size(stop - from)
	p.Width, p.Height = p.WholeWidth, p.WholeHeight
	if !p.Whole {
		p.Width, p.Height = size(p.Ends[0] - p.Starts[0])
	}
	return p, nil
}

// windows cuts start..stop into seg-second pieces; a last piece under half
// a segment joins the one before rather than being read on its own.
func windows(start, stop, seg float64) (starts, ends []float64) {
	for s := start; s < stop-1e-6; s += seg {
		e := math.Min(s+seg, stop)
		if len(starts) > 0 && e-s < seg/2 {
			ends[len(ends)-1] = e
			break
		}
		starts = append(starts, s)
		ends = append(ends, e)
	}
	return starts, ends
}

// Segments is a video read a segment at a time: the media Load returned
// hold its first segment's frames (and, for a model that hears, its sound),
// and Media swaps in another's. Close it when done.
type Segments struct {
	Name         string
	Starts, Ends []float64 // seconds into the file
	at, soundAt  int       // the frames' place in the media, and the sound's (-1: none)
	sound        []float32 // the whole read's sound track, for a model that hears
	rate         int
	soundFrom    float64 // seconds into the file sound[0] is
	clip         *video.Clip
	rules        vision.VideoRules
	first        d1.Media
	cleanup      func()

	// Segments read are kept, up to keep bytes of frames, when asked
	// about again (KeepReads).
	mu    sync.Mutex
	kept  map[int]d1.Media
	keep  int64
	using int64
}

// KeepReads keeps the segments read, up to budget bytes of frames, so a
// segment asked about again is not read again.
func (s *Segments) KeepReads(budget int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keep = budget
}

// Len is how many segments there are.
func (s *Segments) Len() int { return len(s.Starts) }

// Media is media with the k'th segment in place of the first.
func (s *Segments) Media(k int, media []d1.Media) ([]d1.Media, error) {
	out := append([]d1.Media(nil), media...)
	m := s.first
	if k > 0 {
		var err error
		if m, err = s.readKept(k); err != nil {
			return nil, err
		}
	}
	out[s.at] = m
	if s.soundAt >= 0 {
		// The sound track may run past the frames: the last segment hears
		// it out, as the first hears it from its start.
		at := func(t float64) int {
			return min(max(int(math.Round((t-s.soundFrom)*float64(s.rate))), 0), len(s.sound))
		}
		lo, hi := 0, len(s.sound)
		if k > 0 {
			lo = at(s.Starts[k])
		}
		if k < s.Len()-1 {
			hi = max(at(s.Ends[k]), lo)
		}
		out[s.soundAt] = d1.Media{Sound: s.sound[lo:hi]}
	}
	return out, nil
}

// readKept is read(k), or what it read before when kept.
func (s *Segments) readKept(k int) (d1.Media, error) {
	s.mu.Lock()
	m, ok := s.kept[k]
	s.mu.Unlock()
	if ok {
		return m, nil
	}
	m, err := s.read(k)
	if err != nil {
		return m, err
	}
	var size int64
	for _, f := range m.Frames {
		size += int64(len(f.Pix))
	}
	s.mu.Lock()
	if s.keep > 0 && s.using+size <= s.keep {
		if s.kept == nil {
			s.kept = map[int]d1.Media{}
		}
		s.kept[k], s.using = m, s.using+size
	}
	s.mu.Unlock()
	return m, nil
}

func (s *Segments) read(k int) (d1.Media, error) {
	if s.clip == nil {
		return d1.Media{}, fmt.Errorf("%s: the video is closed", s.Name)
	}
	frames, err := s.clip.SampleBy(s.rules, s.Starts[k], s.Ends[k])
	if err != nil {
		return d1.Media{}, fmt.Errorf("%s, %.1fs to %.1fs: %w", s.Name, s.Starts[k], s.Ends[k], err)
	}
	m := d1.Media{Times: make([]float64, 0, len(frames))}
	for _, f := range frames {
		m.Frames = append(m.Frames, f.Picture)
		m.Times = append(m.Times, f.Time)
	}
	return m, nil
}

// Close lets the video file go.
func (s *Segments) Close() {
	if s == nil {
		return
	}
	if s.clip != nil {
		_ = s.clip.Close()
		s.clip = nil
	}
	if s.cleanup != nil {
		s.cleanup()
		s.cleanup = nil
	}
}

// openSegments reads a video file in segments, by o, when its plan cuts
// it: nil when it is read whole.
func openSegments(name, path string, o Options) (*Segments, error) {
	c, err := video.Open(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	p, err := planClip(c, name, o)
	if err != nil || p.Whole {
		_ = c.Close()
		return nil, err
	}
	s := &Segments{Name: name, Starts: p.Starts, Ends: p.Ends, soundAt: -1, clip: c, rules: o.Video}
	if s.first, err = s.read(0); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}
