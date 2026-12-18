package gui

import (
	"fmt"
	"image"
	"image/color"
	"strconv"
	"time"

	"golang.org/x/image/draw"
	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/d1/video"
	"github.com/xen0bit/dcide/internal/d1/vision"
	"github.com/xen0bit/dcide/internal/input"
)

// A video's frames are shown as d1 reads them: input.SampleVideo is what
// a question about the file decodes, so the frames here are the ones the
// model is given, at its size. Decoding is deterministic, so this second
// decode (the ask decodes its own, in the daemon or the asker) matches it.

// frameKey is which frames: a file, as it was when last changed, and the
// seconds of it read.
type frameKey struct {
	path       string
	size       int64
	mod        time.Time
	start, end float64
	rules      vision.VideoRules // the chosen model's
}

// sampledVideo is a video's frames as d1 reads them, or why they could not
// be read.
type sampledVideo struct {
	frames []video.Frame
	from   float64 // seconds into the clip the first frame is shown
	err    error
}

// frameCacheSize bounds the sampled videos kept: up to 768 frames each.
const frameCacheSize = 4

var (
	frameCache    = map[frameKey]*sampledVideo{}
	frameOrder    []frameKey                             // oldest first
	framesWaiting = map[frameKey][]func(*sampledVideo){} // decodes running
)

// sampleVideo calls done on the GUI thread with the frames d1 reads of k,
// decoding them in the background unless they are cached. Called on the GUI
// thread.
func sampleVideo(k frameKey, done func(*sampledVideo)) {
	if s, ok := frameCache[k]; ok {
		done(s)
		return
	}
	if waiting, ok := framesWaiting[k]; ok {
		framesWaiting[k] = append(waiting, done)
		return
	}
	framesWaiting[k] = []func(*sampledVideo){done}
	go func() {
		s := &sampledVideo{}
		s.frames, s.from, s.err = input.SampleVideoBy(k.rules, k.path, k.start, k.end)
		post(func() {
			frameCache[k] = s
			frameOrder = append(frameOrder, k)
			if len(frameOrder) > frameCacheSize {
				delete(frameCache, frameOrder[0])
				frameOrder = frameOrder[1:]
			}
			waiting := framesWaiting[k]
			delete(framesWaiting, k)
			for _, f := range waiting {
				f(s)
			}
		})
	}()
}

// showFrames shows a video's sampled frames in a grid, as large as fits,
// each with when it is shown, and a line saying what they are.
func (p *picture) showFrames(s *sampledVideo) {
	p.path, p.img, p.boxes = "", nil, nil
	p.video = s
	p.redraw()
}

// redrawFrames lays the frames out in the columns that make them largest.
func (p *picture) redrawFrames() {
	s := p.video
	n := len(s.frames)
	if n == 0 || p.width < 10 || p.height < 30 {
		return
	}
	p.c.Delete("all")
	const capH, gap = 18, 2
	fw, fh := s.frames[0].Picture.W, s.frames[0].Picture.H
	areaH := p.height - capH
	cols, cell := 1, 0.0
	for c := 1; c <= n; c++ {
		rows := (n + c - 1) / c
		wc := float64(p.width-gap*(c-1)) / float64(c)
		hc := float64(areaH-gap*(rows-1)) / float64(rows)
		if z := min(wc/float64(fw), hc/float64(fh)); z > cell {
			cols, cell = c, z
		}
	}
	tw, th := max(int(float64(fw)*cell), 1), max(int(float64(fh)*cell), 1)
	rows := (n + cols - 1) / cols
	gw, gh := cols*tw+(cols-1)*gap, rows*th+(rows-1)*gap
	dst := image.NewRGBA(image.Rect(0, 0, gw, gh))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(hexColor(pal.field)), image.Point{}, draw.Src)
	for i, f := range s.frames {
		x, y := (i%cols)*(tw+gap), (i/cols)*(th+gap)
		draw.ApproxBiLinear.Scale(dst, image.Rect(x, y, x+tw, y+th), rgbImage(f.Picture.W, f.Picture.H, f.Picture.Pix), image.Rect(0, 0, f.Picture.W, f.Picture.H), draw.Src, nil)
	}
	if p.photo == nil {
		p.photo = tk.NewPhoto(tk.Width(gw), tk.Height(gh))
	} else {
		p.photo.Configure(tk.Width(gw), tk.Height(gh))
	}
	_ = p.photo.Put(dst)
	x0, y0 := (p.width-gw)/2, (areaH-gh)/2
	p.c.CreateImage(x0, y0, tk.Anchor("nw"), tk.Image(p.photo))
	if tw >= 44 && th >= 24 {
		for i, f := range s.frames {
			x, y := x0+(i%cols)*(tw+gap), y0+(i/cols)*(th+gap)+th
			lbl := seconds(s.from + f.Time)
			p.c.CreateRectangle(x, y-14, x+6*len(lbl)+6, y, tk.Fill("black"), tk.Outline(""))
			p.c.CreateText(x+3, y-1, tk.Anchor("sw"), tk.Txt(lbl), tk.Fill("white"), tk.Font("TkSmallCaptionFont"))
		}
	}
	last := s.from + s.frames[n-1].Time
	caption := fmt.Sprintf("%d frames read, %s to %s, %d×%d each", n, seconds(s.from), seconds(last), fw, fh)
	p.c.CreateText(p.width/2, p.height-2, tk.Anchor("s"), tk.Txt(caption), tk.Fill(pal.muted), tk.Font("TkSmallCaptionFont"))
}

// seconds is a time in a frame's label: 12.5s.
func seconds(t float64) string { return strconv.FormatFloat(t, 'f', 1, 64) + "s" }

// rgbImage is packed 8-bit RGB as an image.
func rgbImage(w, h int, pix []uint8) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i, o := 0, 0; i+2 < len(pix); i, o = i+3, o+4 {
		img.Pix[o], img.Pix[o+1], img.Pix[o+2], img.Pix[o+3] = pix[i], pix[i+1], pix[i+2], 255
	}
	return img
}

// hexColor reads #rrggbb, opaque; anything else is black.
func hexColor(s string) color.RGBA {
	var r, g, b uint8
	if _, err := fmt.Sscanf(s, "#%02x%02x%02x", &r, &g, &b); err != nil {
		return color.RGBA{A: 255}
	}
	return color.RGBA{R: r, G: g, B: b, A: 255}
}
