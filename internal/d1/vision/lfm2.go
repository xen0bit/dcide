package vision

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
)

// LFM2 is LFM2-VL's image processor (transformers' Lfm2VlImageProcessor),
// as d1-3B and d1-omni-600M read pictures: a picture small enough is
// resized whole; a larger one is cut into a grid of 512-pixel tiles, read
// after a thumbnail of the whole. Each tile is a SigLIP2 call over its 16-pixel
// patches, and every 2x2 block of patches is one token.
type LFM2 struct {
	Downsample         int     `json:"downsample_factor"`
	MinTiles           int     `json:"min_tiles"`
	MaxTiles           int     `json:"max_tiles"`
	MinImageTokens     int     `json:"min_image_tokens"`
	MaxImageTokens     int     `json:"max_image_tokens"`
	PatchSize          int     `json:"encoder_patch_size"`
	TileSize           int     `json:"tile_size"`
	MaxPixelsTolerance float64 `json:"max_pixels_tolerance"`
	UseThumbnail       bool    `json:"use_thumbnail"`
	Splitting          bool    `json:"do_image_splitting"`
	// Bilinear resamples as d1-omni-600M's own vision.py does, rather than
	// with the processor's bicubic.
	Bilinear bool `json:"-"`
}

// DefaultLFM2 is d1-3B's preprocessor_config.json.
var DefaultLFM2 = LFM2{
	Downsample: 2, MinTiles: 2, MaxTiles: 10, MinImageTokens: 64, MaxImageTokens: 256,
	PatchSize: 16, TileSize: 512, MaxPixelsTolerance: 2.0, UseThumbnail: true, Splitting: true,
}

// ParseLFM2 reads a preprocessor_config.json (or processor_config.json's
// image_processor) over the defaults.
func ParseLFM2(raw []byte) (LFM2, error) {
	c := DefaultLFM2
	var wrapped struct {
		ImageProcessor json.RawMessage `json:"image_processor"`
	}
	if json.Unmarshal(raw, &wrapped) == nil && len(wrapped.ImageProcessor) > 0 {
		raw = wrapped.ImageProcessor
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, err
	}
	if c.PatchSize <= 0 || c.Downsample <= 0 || c.TileSize <= 0 || c.MinTiles > c.MaxTiles {
		return c, fmt.Errorf("an image processor this dcide cannot follow: %s", raw)
	}
	return c, nil
}

func roundByFactor(x float64, factor int) int { return int(pyRound(x/float64(factor))) * factor }

func (c LFM2) tooLarge(h, w int) bool {
	total := c.PatchSize * c.Downsample
	hBar := max(c.PatchSize, roundByFactor(float64(h), total))
	wBar := max(c.PatchSize, roundByFactor(float64(w), total))
	return float64(hBar*wBar) > float64(c.MaxImageTokens*c.PatchSize*c.PatchSize*c.Downsample*c.Downsample)*c.MaxPixelsTolerance
}

// smartResize is the size of a picture read whole, or of a split one's
// thumbnail: sides multiples of 32, the tokens within [min, max].
func (c LFM2) smartResize(h, w int) (int, int) {
	total := c.PatchSize * c.Downsample
	px := c.PatchSize * c.PatchSize * c.Downsample * c.Downsample
	minPx, maxPx := c.MinImageTokens*px, c.MaxImageTokens*px
	hBar := max(total, roundByFactor(float64(h), total))
	wBar := max(total, roundByFactor(float64(w), total))
	if hBar*wBar > maxPx {
		beta := math.Sqrt(float64(h*w) / float64(maxPx))
		hBar = max(total, int(math.Floor(float64(h)/beta/float64(total)))*total)
		wBar = max(total, int(math.Floor(float64(w)/beta/float64(total)))*total)
	} else if hBar*wBar < minPx {
		beta := math.Sqrt(float64(minPx) / float64(h*w))
		hBar = int(math.Ceil(float64(h)*beta/float64(total))) * total
		wBar = int(math.Ceil(float64(w)*beta/float64(total))) * total
	}
	return hBar, wBar
}

// grid is the tile layout of a split picture: columns and rows.
func (c LFM2) grid(h, w int) (cols, rows int) {
	type ratio struct{ w, h int }
	seen := map[ratio]bool{}
	var ratios []ratio
	for n := c.MinTiles; n <= c.MaxTiles; n++ {
		for i := 1; i <= n; i++ {
			for j := 1; j <= n; j++ {
				if r := (ratio{i, j}); i*j >= c.MinTiles && i*j <= c.MaxTiles && !seen[r] {
					seen[r] = true
					ratios = append(ratios, r)
				}
			}
		}
	}
	sort.SliceStable(ratios, func(a, b int) bool {
		if ratios[a].w*ratios[a].h != ratios[b].w*ratios[b].h {
			return ratios[a].w*ratios[a].h < ratios[b].w*ratios[b].h
		}
		return ratios[a].w < ratios[b].w
	})
	aspect := float64(w) / float64(h)
	best, bestDiff := ratio{1, 1}, math.Inf(1)
	area := float64(w * h)
	for _, r := range ratios {
		diff := math.Abs(aspect - float64(r.w)/float64(r.h))
		if diff < bestDiff {
			best, bestDiff = r, diff
		} else if diff == bestDiff && area > 0.5*float64(c.TileSize*c.TileSize*r.w*r.h) {
			best = r
		}
	}
	return best.w, best.h
}

// naflex lays out a picture's 16-pixel patches as SigLIP2 takes them: patch
// rows, patch columns, then each patch's rows, columns and channels.
func (c LFM2) naflex(p *Picture) Input {
	ps := c.PatchSize
	gh, gw := p.H/ps, p.W/ps
	in := Input{GH: gh / c.Downsample, GW: gw / c.Downsample, PatchRows: gh, PatchCols: gw, Pixels: make([]float32, 0, gh*gw*ps*ps*channels)}
	for py := 0; py < gh; py++ {
		for px := 0; px < gw; px++ {
			for y := 0; y < ps; y++ {
				row := ((py*ps+y)*p.W + px*ps) * 3
				for x := 0; x < ps*3; x++ {
					in.Pixels = append(in.Pixels, normalized(p.Pix[row+x]))
				}
			}
		}
	}
	return in
}

func (c LFM2) resize(p *Picture, w, h int) *Picture {
	if c.Bilinear {
		return p.ResizeTorchBilinear(w, h)
	}
	return p.ResizeTorch(w, h)
}

// crop is the w x h block of a picture at x0, y0.
func (p *Picture) crop(x0, y0, w, h int) *Picture {
	out := &Picture{W: w, H: h, Pix: make([]uint8, w*h*3)}
	for y := 0; y < h; y++ {
		copy(out.Pix[y*w*3:(y+1)*w*3], p.Pix[((y0+y)*p.W+x0)*3:((y0+y)*p.W+x0+w)*3])
	}
	return out
}

// ImageLFM2 prepares a picture as LFM2-VL's processor does, after capping it
// at maxPixels (d1-3B's runner caps at 1024x1024 first). imageToken is the
// placeholder token ("<image>").
func ImageLFM2(p *Picture, c LFM2, maxPixels int, imageToken string) (Media, error) {
	if maxPixels > 0 {
		p = p.CapPixels(maxPixels)
	}
	if p.W < 1 || p.H < 1 {
		return Media{}, fmt.Errorf("an empty picture")
	}
	minTiles, maxTiles := c.MinTiles, c.MaxTiles
	if !c.Splitting {
		minTiles, maxTiles = 1, 1
	}
	newH, newW := c.smartResize(p.H, p.W)
	var sb strings.Builder
	sb.WriteString("<|image_start|>")
	var inputs []Input
	if c.tooLarge(p.H, p.W) && !(minTiles == 1 && maxTiles == 1) {
		cc := c
		cc.MinTiles, cc.MaxTiles = minTiles, maxTiles
		cols, rows := cc.grid(p.H, p.W)
		big := c.resize(p, c.TileSize*cols, c.TileSize*rows)
		for r := 0; r < rows; r++ {
			for col := 0; col < cols; col++ {
				in := c.naflex(big.crop(col*c.TileSize, r*c.TileSize, c.TileSize, c.TileSize))
				inputs = append(inputs, in)
				if rows > 1 || cols > 1 {
					fmt.Fprintf(&sb, "<|img_row_%d_col_%d|>", r+1, col+1)
				}
				sb.WriteString(strings.Repeat(imageToken, in.Tokens()))
			}
		}
		if c.UseThumbnail && cols*rows != 1 {
			in := c.naflex(c.resize(p, newW, newH))
			inputs = append(inputs, in)
			sb.WriteString("<|img_thumbnail|>")
			sb.WriteString(strings.Repeat(imageToken, in.Tokens()))
		}
	} else {
		in := c.naflex(c.resize(p, newW, newH))
		inputs = append(inputs, in)
		sb.WriteString(strings.Repeat(imageToken, in.Tokens()))
	}
	sb.WriteString("<|image_end|>")
	return Media{Inputs: inputs, Markup: sb.String()}, nil
}
