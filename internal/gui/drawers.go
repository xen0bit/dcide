package gui

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	tk "modernc.org/tk9.0"
)

// Drawings of a step's state, by domain: a chess board, a wikirace route,
// a rubric's checks, a flow's path; others list the state's top fields.

// drawState draws the shown step's state.
func (t *traceView) drawState() {
	c := t.draw
	c.Delete("all")
	var state json.RawMessage
	switch {
	case t.cur >= 1 && t.cur <= len(t.all):
		state = t.all[t.cur-1].state
	case t.final != nil:
		state = t.final
	default:
		return
	}
	w := max(atoi(tcl("winfo width %s", c)), 100)
	h := max(atoi(tcl("winfo height %s", c)), 100)
	switch t.start.Domain {
	case "chess":
		drawChess(c, state, w, h)
	case "wikirace":
		drawRoute(c, state, w)
	case "rubric-judge":
		drawChecks(c, state, w)
	case "flow":
		drawFlowState(c, state, w)
	default:
		drawFields(c, state, w)
	}
}

var pieceGlyph = map[rune]string{
	'K': "♔", 'Q': "♕", 'R': "♖", 'B': "♗", 'N': "♘", 'P': "♙",
	'k': "♚", 'q': "♛", 'r': "♜", 'b': "♝", 'n': "♞", 'p': "♟",
}

// fenBoard is a FEN's pieces by rank (8 first) and file.
func fenBoard(fen string) [8][8]rune {
	var b [8][8]rune
	place, _, _ := strings.Cut(fen, " ")
	for r, rank := range strings.Split(place, "/") {
		if r >= 8 {
			break
		}
		f := 0
		for _, ch := range rank {
			if ch >= '1' && ch <= '8' {
				f += int(ch - '0')
				continue
			}
			if f < 8 {
				b[r][f] = ch
			}
			f++
		}
	}
	return b
}

func square(sq string) (file, rank int, ok bool) {
	if len(sq) < 2 || sq[0] < 'a' || sq[0] > 'h' || sq[1] < '1' || sq[1] > '8' {
		return 0, 0, false
	}
	return int(sq[0] - 'a'), 7 - int(sq[1]-'1'), true
}

func drawChess(c *tk.CanvasWidget, raw json.RawMessage, w, h int) {
	var s struct {
		You, Status, Last, FEN string
		SAN                    []string
		Check                  bool
	}
	_ = json.Unmarshal(raw, &s)
	size := max(min(w-20, h-50), 80) / 8
	x0, y0 := 10, 10
	board := fenBoard(s.FEN)
	from, to := "", ""
	if len(s.Last) >= 4 {
		from, to = s.Last[:2], s.Last[2:4]
	}
	for r := range 8 {
		for f := range 8 {
			color := "#eed8b0"
			if (r+f)%2 == 1 {
				color = "#b58863"
			}
			sq := fmt.Sprintf("%c%d", 'a'+f, 8-r)
			if sq == from || sq == to {
				color = "#cdd26a"
			}
			c.CreateRectangle(x0+f*size, y0+r*size, x0+(f+1)*size, y0+(r+1)*size, tk.Fill(color), tk.Outline(""))
			if p := board[r][f]; p != 0 {
				c.CreateText(x0+f*size+size/2, y0+r*size+size/2, tk.Txt(pieceGlyph[p]), tk.Fill("black"), tk.Font(sizedFont("DcideChess", "TkDefaultFont", -max(size*7/10, 8))))
			}
		}
	}
	for f := range 8 {
		c.CreateText(x0+f*size+size/2, y0+8*size+8, tk.Txt(string(rune('a'+f))), tk.Fill(pal.muted), tk.Font("TkSmallCaptionFont"))
	}
	if ff, fr, ok := square(from); ok {
		if tf, tr, ok := square(to); ok {
			c.CreateLine(x0+ff*size+size/2, y0+fr*size+size/2, x0+tf*size+size/2, y0+tr*size+size/2,
				tk.Fill("#2f6fdf"), tk.Width(3), tk.Linearrow("last"))
		}
	}
	caption := "you play " + s.You
	if s.Status != "" {
		caption += ", " + s.Status
	}
	if s.Check {
		caption += ", check"
	}
	if n := len(s.SAN); n > 0 {
		caption += fmt.Sprintf("; %d moves, last %s", n, s.SAN[n-1])
	}
	c.CreateText(x0, y0+8*size+22, tk.Anchor("nw"), tk.Txt(caption), tk.Fill(pal.fg), tk.Width(w-20))
}

func drawRoute(c *tk.CanvasWidget, raw json.RawMessage, w int) {
	var s struct {
		Target string
		Path   []struct{ Title, Via string }
		GaveUp bool
	}
	_ = json.Unmarshal(raw, &s)
	y := 12
	box := func(text, sub string, color string, dashed bool) {
		opts := []any{tk.Fill(pal.bg), tk.Outline(color), tk.Width(2)}
		if dashed {
			opts = append(opts, tk.Dash(4, 3))
		}
		c.CreateRectangle(20, y, w-20, y+30, opts...)
		c.CreateText(30, y+15, tk.Anchor("w"), tk.Txt(clip(text, 60)), tk.Fill(pal.fg))
		y += 30
		if sub != "" {
			c.CreateLine(40, y, 40, y+22, tk.Fill(pal.muted), tk.Linearrow("last"))
			c.CreateText(50, y+11, tk.Anchor("w"), tk.Txt("via “"+clip(sub, 50)+"”"), tk.Fill(pal.muted), tk.Font("TkSmallCaptionFont"))
			y += 22
		} else {
			y += 8
		}
	}
	for i, v := range s.Path {
		via := ""
		if i+1 < len(s.Path) {
			via = s.Path[i+1].Via
		}
		color := pal.accent
		if v.Title == s.Target {
			color = pal.ok
		}
		box(v.Title, via, color, false)
	}
	if len(s.Path) == 0 || s.Path[len(s.Path)-1].Title != s.Target {
		c.CreateText(30, y, tk.Anchor("nw"), tk.Txt("⋮"), tk.Fill(pal.muted))
		y += 16
		box("target: "+s.Target, "", pal.ok, true)
	}
	if s.GaveUp {
		c.CreateText(20, y, tk.Anchor("nw"), tk.Txt("gave up"), tk.Fill(pal.err))
	}
}

func drawChecks(c *tk.CanvasWidget, raw json.RawMessage, w int) {
	var s struct {
		Evidence []struct{ Key, Source string }
		Steps    int
		Gathered bool
		Checks   map[string]float64
	}
	_ = json.Unmarshal(raw, &s)
	y := 10
	c.CreateText(10, y, tk.Anchor("nw"), tk.Txt(fmt.Sprintf("%d pieces of evidence, %d steps; gathered: %v", len(s.Evidence), s.Steps, s.Gathered)), tk.Fill(pal.fg))
	y += 22
	keys := make([]string, 0, len(s.Checks))
	for k := range s.Checks {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	barX := min(w/2, 200)
	for _, k := range keys {
		p := s.Checks[k]
		color := pal.ok
		if p < 0.5 {
			color = pal.err
		}
		c.CreateText(barX-6, y+7, tk.Anchor("e"), tk.Txt(clip(k, 30)), tk.Fill(pal.fg), tk.Font("TkSmallCaptionFont"))
		c.CreateRectangle(barX, y+1, w-60, y+13, tk.Fill(pal.bg), tk.Outline(pal.border))
		c.CreateRectangle(barX, y+1, barX+int(float64(w-60-barX)*p), y+13, tk.Fill(color), tk.Outline(""))
		c.CreateText(w-54, y+7, tk.Anchor("w"), tk.Txt(fmt.Sprintf("%.2f", p)), tk.Fill(pal.muted), tk.Font("TkSmallCaptionFont"))
		y += 17
	}
	if len(keys) == 0 {
		for i, e := range s.Evidence {
			if i == 14 {
				c.CreateText(10, y, tk.Anchor("nw"), tk.Txt(fmt.Sprintf("… %d more", len(s.Evidence)-14)), tk.Fill(pal.muted))
				break
			}
			c.CreateText(10, y, tk.Anchor("nw"), tk.Txt("• "+clip(e.Key+"  "+e.Source, 70)), tk.Fill(pal.fg), tk.Font("TkSmallCaptionFont"))
			y += 16
		}
	}
}

func drawFlowState(c *tk.CanvasWidget, raw json.RawMessage, w int) {
	var s struct {
		Node   string
		Path   []string
		Vars   map[string]json.RawMessage
		Done   bool
		Result string
	}
	_ = json.Unmarshal(raw, &s)
	x, y := 10, 10
	for i, n := range s.Path {
		color := pal.border
		if i == len(s.Path)-1 {
			color = pal.accent
		}
		width := 10 + 7*len(n)
		if x+width > w-10 {
			x, y = 10, y+34
		}
		c.CreateRectangle(x, y, x+width, y+24, tk.Fill(pal.bg), tk.Outline(color), tk.Width(2))
		c.CreateText(x+width/2, y+12, tk.Txt(n), tk.Fill(pal.fg), tk.Font("TkSmallCaptionFont"))
		x += width + 16
		if i+1 < len(s.Path) {
			c.CreateLine(x-15, y+12, x-1, y+12, tk.Fill(pal.muted), tk.Linearrow("last"))
		}
	}
	y += 40
	keys := make([]string, 0, len(s.Vars))
	for k := range s.Vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		c.CreateText(10, y, tk.Anchor("nw"), tk.Txt(clip(k+" = "+string(s.Vars[k]), 90)), tk.Fill(pal.fg), tk.Font("TkFixedFont"))
		y += 16
	}
	if s.Done {
		c.CreateText(10, y+6, tk.Anchor("nw"), tk.Txt("ended: "+s.Result), tk.Fill(pal.ok))
	}
}

func drawFields(c *tk.CanvasWidget, raw json.RawMessage, w int) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		c.CreateText(10, 10, tk.Anchor("nw"), tk.Txt(clip(string(raw), 500)), tk.Fill(pal.fg), tk.Width(w-20), tk.Font("TkFixedFont"))
		return
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	y := 10
	for _, k := range keys {
		v := string(m[k])
		var list []json.RawMessage
		if json.Unmarshal(m[k], &list) == nil {
			v = fmt.Sprintf("[%d items] %s", len(list), v)
		}
		id := c.CreateText(10, y, tk.Anchor("nw"), tk.Txt(k+": "+clip(v, 160)), tk.Fill(pal.fg), tk.Width(w-20), tk.Font("TkSmallCaptionFont"))
		if bb := c.Bbox(id); len(bb) == 4 {
			y = atoi(bb[3]) + 4
		}
	}
}
