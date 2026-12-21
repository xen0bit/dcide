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

// A video's frames are shown as d1 reads them: input.PlanVideo is how a
// question about the file cuts it into passes, and input.SampleVideoBy
// each pass's frames, so the frames here are the ones the model is given,
// at its size. Decoding is deterministic, so this second decode (the ask
// decodes its own, in the daemon or the asker) matches it. A pass's frames
// are decoded when it is first shown, and a few are kept.

// frameKey is how a video is read: a file, as it was when last changed,
// the seconds of it read, and how it is cut into passes.
type frameKey struct {
	path       string
	size       int64
	mod        time.Time
	start, end float64
	rules      vision.VideoRules // the chosen model's
	segment    float64           // input.Options.Segment
	minSide    int               // input.Options.MinFrameSide
}

func (k frameKey) options() input.Options {
	return input.Options{Start: k.start, End: k.end, Video: k.rules, Segment: k.segment, MinFrameSide: k.minSide}
}

// videoPlan is how a video is cut into passes, or why it cannot be read.
type videoPlan struct {
	plan input.Plan
	err  error
}

// passKey is one pass's frames.
type passKey struct {
	frameKey
	k int
}

// sampledVideo is a pass's frames as d1 reads them, or why they could not
// be read.
type sampledVideo struct {
	frames []video.Frame
	from   float64 // seconds into the clip the first frame is shown
	err    error
}

// bgCache holds the last few values made in the background, and calls back
// on the GUI thread whoever waits for one being made.
type bgCache[K comparable, V any] struct {
	size    int
	got     map[K]V
	order   []K // oldest first
	waiting map[K][]func(V)
}

func newBGCache[K comparable, V any](size int) *bgCache[K, V] {
	return &bgCache[K, V]{size: size, got: map[K]V{}, waiting: map[K][]func(V){}}
}

// get calls done on the GUI thread with k's value, made by fill in the
// background unless it is kept. Called on the GUI thread.
func (c *bgCache[K, V]) get(k K, fill func() V, done func(V)) {
	if v, ok := c.got[k]; ok {
		done(v)
		return
	}
	if w, ok := c.waiting[k]; ok {
		c.waiting[k] = append(w, done)
		return
	}
	c.waiting[k] = []func(V){done}
	go func() {
		v := fill()
		post(func() {
			c.got[k] = v
			c.order = append(c.order, k)
			if len(c.order) > c.size {
				delete(c.got, c.order[0])
				c.order = c.order[1:]
			}
			w := c.waiting[k]
			delete(c.waiting, k)
			for _, f := range w {
				f(v)
			}
		})
	}()
}

var (
	planCache = newBGCache[frameKey, *videoPlan](8)
	// passCache bounds the passes kept: a pass is at most 768 frames,
	// a few hundred kB each at the most a pass's frames are given.
	passCache = newBGCache[passKey, *sampledVideo](6)
)

// planVideo calls done on the GUI thread with how k is cut into passes.
func planVideo(k frameKey, done func(*videoPlan)) {
	planCache.get(k, func() *videoPlan {
		p, err := input.PlanVideo(k.path, k.options())
		return &videoPlan{p, err}
	}, done)
}

// samplePass calls done on the GUI thread with the frames of pass n of a
// video cut by plan.
func samplePass(k frameKey, plan input.Plan, n int, done func(*sampledVideo)) {
	passCache.get(passKey{k, n}, func() *sampledVideo {
		s := &sampledVideo{}
		start, end := plan.Starts[n], plan.Ends[n]
		s.frames, s.from, s.err = input.SampleVideoBy(k.rules, k.path, start, end)
		return s
	}, done)
}

// videoView is a video in the preview: one frame at a time, as large as
// fits, with its pass's frames in a strip below and the passes in a bar
// under that; or the pass's frames all at once, in a grid.
type videoView struct {
	key  frameKey
	plan input.Plan
	pass int           // the pass shown
	cur  *sampledVideo // its frames; nil while they are read
	at   int           // the frame shown; -1: the last, once read
	grid bool
	// hits are where a click does something, as last drawn.
	hits []hit
}

// hit is a region of the canvas a click acts on.
type hit struct {
	x0, y0, x1, y1 int
	do             func(x int)
}

// showVideo shows a video cut by plan, from its first pass.
func (p *picture) showVideo(k frameKey, plan input.Plan) {
	p.path, p.img, p.boxes = "", nil, nil
	grid := p.video != nil && p.video.grid
	p.video = &videoView{key: k, plan: plan, grid: grid}
	p.sizeFor(true)
	p.bindVideo()
	p.goPass(0, 0)
}

// seekTime shows the frame nearest t seconds into the file.
func (p *picture) seekTime(t float64) {
	v := p.video
	if v == nil {
		return
	}
	n := 0
	for i := range v.plan.Starts {
		if v.plan.Whole || t >= v.plan.Starts[i]-1e-9 {
			n = i
		}
	}
	p.goPass(n, 0)
	near := func(s *sampledVideo) {
		best := 0
		for i, f := range s.frames {
			if d, b := s.from+f.Time-t, s.from+s.frames[best].Time-t; d*d < b*b {
				best = i
			}
		}
		if p.video == v && v.pass == n {
			v.at = best
			p.redraw()
		}
	}
	if v.cur != nil {
		near(v.cur)
	} else {
		samplePass(v.key, v.plan, n, near)
	}
}

// goPass shows pass n at frame at (-1: its last), reading its frames.
func (p *picture) goPass(n, at int) {
	v := p.video
	if v == nil || n < 0 || n >= v.plan.Len() {
		return
	}
	v.pass, v.at = n, at
	if c, ok := passCache.got[passKey{v.key, n}]; ok {
		v.cur = c
	} else {
		v.cur = nil
	}
	p.redraw()
	samplePass(v.key, v.plan, n, func(s *sampledVideo) {
		if p.video != v || v.pass != n {
			return // another video or pass since
		}
		v.cur = s
		p.redraw()
	})
}

// step moves d frames, into the pass before or after at its ends.
func (p *picture) step(d int) {
	v := p.video
	if v == nil || v.cur == nil || len(v.cur.frames) == 0 {
		return
	}
	at := v.at + d
	switch {
	case at < 0 && v.pass > 0:
		p.goPass(v.pass-1, -1)
	case at >= len(v.cur.frames) && v.pass+1 < v.plan.Len():
		p.goPass(v.pass+1, 0)
	default:
		v.at = min(max(at, 0), len(v.cur.frames)-1)
		p.redraw()
	}
}

// bindVideo binds the keys and clicks that move through a video, once.
func (p *picture) bindVideo() {
	if p.videoBound {
		return
	}
	p.videoBound = true
	key := func(seq string, f func()) {
		tk.Bind(p.c, seq, tk.Command(func() {
			if p.video != nil {
				f()
			}
		}))
	}
	key("<Left>", func() { p.step(-1) })
	key("<Right>", func() { p.step(1) })
	key("<Prior>", func() { p.goPass(p.video.pass-1, 0) })
	key("<Next>", func() { p.goPass(p.video.pass+1, 0) })
	key("<Home>", func() { p.goPass(0, 0) })
	key("<End>", func() { p.goPass(p.video.plan.Len()-1, -1) })
	key("<g>", func() { p.video.grid = !p.video.grid; p.redraw() })
	tk.Bind(p.c, "<ButtonPress-1>", tk.Command(func(e *tk.Event) {
		if p.video == nil {
			return
		}
		tk.Focus(p.c)
		for _, h := range p.video.hits {
			if e.X >= h.x0 && e.X < h.x1 && e.Y >= h.y0 && e.Y < h.y1 {
				h.do(e.X)
				return
			}
		}
	}))
}

// Heights of the video view's bars, in pixels.
const (
	vBarH   = 22 // the buttons and what is shown, on top
	vStripH = 46 // the pass's frames, small
	vPassH  = 16 // the passes, along the clip
	vGap    = 3
)

// redrawFrames draws the video view.
func (p *picture) redrawFrames() {
	v := p.video
	if p.width < 60 || p.height < 80 {
		return
	}
	p.c.Delete("all")
	v.hits = nil
	s := v.cur
	ready := s != nil && s.err == nil && len(s.frames) > 0
	if ready && (v.at < 0 || v.at >= len(s.frames)) {
		v.at = len(s.frames) - 1
	}
	p.drawVideoBar()
	bottom := p.height
	if v.plan.Len() > 1 {
		p.drawPasses(p.height - vPassH)
		bottom -= vPassH + vGap
	}
	top := vBarH + vGap
	switch {
	case s == nil:
		p.c.CreateText(p.width/2, (top+bottom)/2, tk.Txt("Reading the frames d1 reads…"), tk.Fill(pal.muted))
	case s.err != nil:
		p.c.CreateText(p.width/2, (top+bottom)/2, tk.Txt(s.err.Error()), tk.Fill(pal.muted), tk.Width(max(p.width-20, 50)), tk.Justify("center"))
	case !ready:
	case v.grid:
		p.drawGrid(top, bottom)
	default:
		stripTop := bottom - vStripH
		p.drawFrame(top, stripTop-vGap)
		p.drawStrip(stripTop, bottom)
	}
}

// drawVideoBar draws the buttons and a line saying what is shown.
func (p *picture) drawVideoBar() {
	v := p.video
	button := func(x int, text string, do func()) int {
		w := 8*len([]rune(text)) + 12
		p.c.CreateRectangle(x, 2, x+w, vBarH-2, tk.Fill(pal.bg), tk.Outline(pal.border))
		p.c.CreateText(x+w/2, vBarH/2, tk.Txt(text), tk.Fill(pal.fg))
		v.hits = append(v.hits, hit{x, 0, x + w, vBarH, func(int) { do() }})
		return x + w + 4
	}
	x := button(2, "◀", func() { p.step(-1) })
	x = button(x, "▶", func() { p.step(1) })
	mode := "Grid"
	if v.grid {
		mode = "Single"
	}
	button(p.width-8*len(mode)-14, mode, func() { v.grid = !v.grid; p.redraw() })
	var parts []string
	if s := v.cur; s != nil && s.err == nil && len(s.frames) > 0 && v.at >= 0 && v.at < len(s.frames) {
		f := s.frames[v.at]
		parts = append(parts, fmt.Sprintf("frame %d/%d", v.at+1, len(s.frames)), seconds(s.from+f.Time), fmt.Sprintf("%d×%d", f.Picture.W, f.Picture.H))
	}
	if v.plan.Len() > 1 {
		parts = append(parts, fmt.Sprintf("segment %d/%d (%s–%s)", v.pass+1, v.plan.Len(), seconds(v.plan.Starts[v.pass]), seconds(v.plan.Ends[v.pass])))
	}
	line := ""
	for i, s := range parts {
		if i > 0 {
			line += " · "
		}
		line += s
	}
	p.c.CreateText(x+6, vBarH/2, tk.Anchor("w"), tk.Txt(line), tk.Fill(pal.muted), tk.Font("TkSmallCaptionFont"))
}

// drawFrame draws the frame shown, as large as fits between top and bottom.
func (p *picture) drawFrame(top, bottom int) {
	v := p.video
	f := v.cur.frames[v.at].Picture
	areaH := bottom - top
	if areaH < 10 {
		return
	}
	scale := min(float64(p.width)/float64(f.W), float64(areaH)/float64(f.H))
	w, h := max(int(float64(f.W)*scale), 1), max(int(float64(f.H)*scale), 1)
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), rgbImage(f.W, f.H, f.Pix), image.Rect(0, 0, f.W, f.H), draw.Src, nil)
	p.photo = putPhoto(p.photo, dst)
	x0, y0 := (p.width-w)/2, top+(areaH-h)/2
	p.c.CreateImage(x0, y0, tk.Anchor("nw"), tk.Image(p.photo))
	// A click on the left half steps back, on the right half forward.
	v.hits = append(v.hits, hit{0, top, p.width, bottom, func(x int) {
		if x < p.width/2 {
			p.step(-1)
		} else {
			p.step(1)
		}
	}})
}

// drawStrip draws the pass's frames small, the one shown outlined, as
// many as fit around it.
func (p *picture) drawStrip(top, bottom int) {
	v := p.video
	s := v.cur
	fw, fh := s.frames[0].Picture.W, s.frames[0].Picture.H
	th := bottom - top - 4
	tw := max(th*fw/max(fh, 1), 8)
	const gap = 2
	fit := max((p.width+gap)/(tw+gap), 1)
	n := len(s.frames)
	first := min(max(v.at-fit/2, 0), max(n-fit, 0))
	count := min(fit, n-first)
	gw := count*(tw+gap) - gap
	dst := image.NewRGBA(image.Rect(0, 0, gw, th))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(hexColor(pal.field)), image.Point{}, draw.Src)
	for i := range count {
		f := s.frames[first+i].Picture
		x := i * (tw + gap)
		draw.ApproxBiLinear.Scale(dst, image.Rect(x, 0, x+tw, th), rgbImage(f.W, f.H, f.Pix), image.Rect(0, 0, f.W, f.H), draw.Src, nil)
	}
	p.strip = putPhoto(p.strip, dst)
	x0 := (p.width - gw) / 2
	p.c.CreateImage(x0, top+2, tk.Anchor("nw"), tk.Image(p.strip))
	if k := v.at - first; k >= 0 && k < count {
		x := x0 + k*(tw+gap)
		p.c.CreateRectangle(x-1, top+1, x+tw+1, top+th+3, tk.Outline(pal.accent), tk.Width(2))
	}
	v.hits = append(v.hits, hit{x0, top, x0 + gw, bottom, func(x int) {
		if k := (x - x0) / (tw + gap); k >= 0 && k < count {
			v.at = first + k
			p.redraw()
		}
	}})
}

// drawGrid lays the pass's frames out in the columns that make them
// largest; a click on one shows it alone.
func (p *picture) drawGrid(top, bottom int) {
	v := p.video
	s := v.cur
	n := len(s.frames)
	const gap = 2
	fw, fh := s.frames[0].Picture.W, s.frames[0].Picture.H
	areaH := bottom - top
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
	p.photo = putPhoto(p.photo, dst)
	x0, y0 := (p.width-gw)/2, top+(areaH-gh)/2
	p.c.CreateImage(x0, y0, tk.Anchor("nw"), tk.Image(p.photo))
	if tw >= 44 && th >= 24 {
		for i, f := range s.frames {
			x, y := x0+(i%cols)*(tw+gap), y0+(i/cols)*(th+gap)+th
			lbl := seconds(s.from + f.Time)
			p.c.CreateRectangle(x, y-14, x+6*len(lbl)+6, y, tk.Fill("black"), tk.Outline(""))
			p.c.CreateText(x+3, y-1, tk.Anchor("sw"), tk.Txt(lbl), tk.Fill("white"), tk.Font("TkSmallCaptionFont"))
		}
	}
	for i := range s.frames {
		x, y := x0+(i%cols)*(tw+gap), y0+(i/cols)*(th+gap)
		v.hits = append(v.hits, hit{x, y, x + tw, y + th, func(int) {
			v.at, v.grid = i, false
			p.redraw()
		}})
	}
}

// drawPasses draws the clip's passes along a bar at y, the one shown
// filled; a click goes to the frame nearest where it is.
func (p *picture) drawPasses(y int) {
	v := p.video
	lo, hi := v.plan.Starts[0], v.plan.Ends[v.plan.Len()-1]
	if !(hi > lo) {
		return
	}
	const pad = 4
	span := float64(p.width - 2*pad)
	xOf := func(t float64) int { return pad + int((t-lo)/(hi-lo)*span) }
	for i := range v.plan.Starts {
		x0, x1 := xOf(v.plan.Starts[i]), xOf(v.plan.Ends[i])
		fill := pal.field
		if i == v.pass {
			fill = pal.accent
		}
		p.c.CreateRectangle(x0, y+3, max(x1-1, x0+1), y+vPassH-3, tk.Fill(fill), tk.Outline(pal.border))
	}
	if s := v.cur; s != nil && s.err == nil && v.at >= 0 && v.at < len(s.frames) {
		x := xOf(s.from + s.frames[v.at].Time)
		p.c.CreateLine(x, y, x, y+vPassH, tk.Fill(pal.warn), tk.Width(2))
	}
	v.hits = append(v.hits, hit{0, y, p.width, y + vPassH, func(x int) {
		p.seekTime(lo + float64(x-pad)/span*(hi-lo))
	}})
}

// putPhoto puts img into photo, made or resized to fit it.
func putPhoto(photo *tk.Img, img *image.RGBA) *tk.Img {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if photo == nil {
		photo = tk.NewPhoto(tk.Width(w), tk.Height(h))
	} else {
		photo.Configure(tk.Width(w), tk.Height(h))
	}
	_ = photo.Put(img)
	return photo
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
