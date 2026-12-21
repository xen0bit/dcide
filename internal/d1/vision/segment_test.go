package vision

import (
	"math"
	"testing"
)

func TestSegmentFor(t *testing.T) {
	// Three minutes of 1080p read whole is 360 frames of about 160x96:
	// cut so each keeps 360 pixels on its short side.
	piece := D1Video.SegmentFor(180, 30, 1080, 1920, 360)
	if !(piece < 180) || piece < 2 {
		t.Fatalf("1080p, 3 min: a piece of %gs", piece)
	}
	n := int(math.Round(180 / piece))
	if math.Abs(float64(n)*piece-180) > 1e-6 {
		t.Errorf("pieces of %gs do not cut 180s evenly", piece)
	}
	size := func(d float64) int {
		h, w, err := D1Video.Size(len(D1Video.Sample(int(math.Round(d*30)), 30)), 1080, 1920)
		if err != nil {
			t.Fatal(err)
		}
		return min(h, w)
	}
	if s := size(piece); s < 352 {
		t.Errorf("a %gs piece's frames are %dpx on their short side, want about 360", piece, s)
	}
	// The fewest pieces: one more frame's worth of length would be too much.
	if n > 1 {
		if s := size(180 / float64(n-1)); s >= 352 && s >= 360 {
			t.Errorf("%d pieces would do (%dpx), not %d", n-1, s, n)
		}
	}

	// A short or small clip is read whole.
	if got := D1Video.SegmentFor(3, 25, 240, 320, 360); got != 3 {
		t.Errorf("3s of 320x240: %gs, want the whole 3s", got)
	}
	// Frames as large as the clip's own, but sampled more thinly than two
	// a second past 768: ten minutes is cut in two.
	if got := D1Video.SegmentFor(600, 25, 120, 160, 360); got != 300 {
		t.Errorf("10 min of 160x120: %gs, want 300", got)
	}
	// Never under two seconds (four frames) a piece: 3s too small to read
	// whole is still read whole.
	tiny := VideoRules{MaxFrames: 768, MaxPixels: 4 * 320 * 256}
	if got := tiny.SegmentFor(3, 30, 240, 320, 224); got != 3 {
		t.Errorf("3s: %gs, want it whole", got)
	}
	if got := tiny.SegmentFor(8, 30, 240, 320, 224); got >= 8 || got < 2 {
		t.Errorf("8s: %gs, want pieces of 2s to 8s", got)
	}

	// VLX-Decide reads 32 frames, each its own size: a minute is cut so
	// they stay two a second.
	if got := VLXVideo.SegmentFor(60, 30, 1080, 1920, 360); got > 16 || got < 2 {
		t.Errorf("VLX, 60s: pieces of %gs, want at most 16", got)
	}
}
