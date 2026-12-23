package flow

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/xen0bit/dcide/internal/d1"
)

// Windows: files read in pieces that the model takes. A model's limit is in
// tokens, which only it can count; but a text is no more tokens than it is
// bytes, so a piece of as many bytes as there is room for fits.

const (
	// windowSize is the characters of a piece unless a flow says: models
	// find less in longer texts, well before their limit.
	windowSize = 3000
	// windowLeast is the smallest size a flow may ask for. Sizes were once
	// lines: a smaller one is taken for those, and the usual size used.
	windowLeast = 1000
	// windowFloor is the bytes below which a piece that is refused is not
	// cut again: its length is not what is wrong.
	windowFloor = 200
	// unknownTokens is the limit of a model of which nothing is known: the
	// smallest that any has.
	unknownTokens = 4096
	// wholeTokens is the most a text is counted on to be when a flow does
	// not say a size. The memory a pass takes grows with the square of it,
	// so what a model reads in principle is more than a machine has room for.
	wholeTokens = 8192
	// snippetLine is the characters of a line that a snippet shows.
	snippetLine = 1000
)

// inputText is an input's text; missing says why there is none.
type inputText struct {
	text   []rune
	starts []int // where each line starts
	// size is the bytes the model reads for the whole input: more than the
	// text's when it is JSON, which is laid out anew.
	size    int
	missing error
}

func (t *inputText) set(s string) {
	t.text, t.starts = []rune(s), []int{0}
	for i, r := range t.text {
		if r == '\n' {
			t.starts = append(t.starts, i+1)
		}
	}
}

// line is the line, from 1, that the character at is on.
func (t *inputText) line(at int) int {
	return sort.Search(len(t.starts), func(i int) bool { return t.starts[i] > at })
}

// lines is where lines from to to are, counted from 1, as far as there are
// any; the last one's end is not theirs.
func (t *inputText) lines(from, to int) (int, int) {
	from, to = max(1, from), min(len(t.starts), to)
	if from > to {
		return 0, 0
	}
	end := len(t.text)
	if to < len(t.starts) {
		end = t.starts[to] - 1
	}
	return t.starts[from-1], end
}

// span is the part of the text that in reads.
func (t *inputText) span(in Input) (int, int) {
	switch {
	case in.Chars != nil:
		to := min(len(t.text), in.Chars[1])
		return min(max(0, in.Chars[0]-1), to), to
	case in.Window != nil:
		return t.lines(in.Window[0], in.Window[1])
	}
	return 0, len(t.text)
}

// bytes is what the model reads of the text for in.
func (t *inputText) bytes(in Input) int {
	if in.Window == nil && in.Chars == nil {
		return t.size
	}
	from, to := t.span(in)
	return len(string(t.text[from:to]))
}

// cut is the text from from to to as items that read it in pieces, of up to
// size characters and most bytes, each beginning up to over characters
// before the last one's end. Pieces are whole lines ("window"), but of a
// line too long for one, which is cut inside ("chars" too).
func (t *inputText) cut(name string, from, to, size, over, most int) []any {
	out := []any{}
	lineStart := func(i int) bool { return i == 0 || t.text[i-1] == '\n' }
	for last := from; from < to; {
		end, bytes := from, 0
		for end < to && end-from < size {
			n := utf8.RuneLen(t.text[end])
			if end > from && bytes+n > most {
				break
			}
			bytes += n
			end++
		}
		if end < to { // back to a line's end, unless that is far
			for i := end; i > max(last, from+(end-from)/4); i-- {
				if lineStart(i) {
					end = i
					break
				}
			}
		}
		if strings.TrimSpace(string(t.text[from:end])) != "" {
			m := map[string]any{"file": name, "window": []any{float64(t.line(from)), float64(t.line(end - 1))}}
			if !lineStart(from) || !lineStart(end) && end < len(t.text) && t.text[end] != '\n' {
				m["chars"] = []any{float64(from + 1), float64(end)}
			}
			out = append(out, m)
		}
		if end >= to {
			break
		}
		last = end
		// The next begins with a line of the overlap when it has one, and
		// inside the line when that is what was cut.
		next := end
		back := max(from+1, end-over)
		for i := back; i < end; i++ {
			if lineStart(i) {
				next = i
				break
			}
		}
		if next == end && !lineStart(end) {
			next = back
		}
		from = next
	}
	return out
}

// around is where lines from to to are, with as many of the lines about them
// in lo to hi as make up to size characters and most bytes.
func (t *inputText) around(from, to, lo, hi, size, most int) (int, int) {
	start, end := t.lines(from, to)
	start, end = min(max(start, lo), hi), min(end, hi)
	fits := func(a, b int) bool { return b-a <= size && len(string(t.text[a:b])) <= most }
	if end <= start || !fits(start, end) { // not in the text, or a long line: its beginning
		end = start
		for end < hi && fits(start, end+1) {
			end++
		}
		return start, end
	}
	for up, down := true, true; up || down; {
		if up = up && start > lo; up {
			s := max(lo, t.starts[t.line(start-1)-1])
			if up = fits(s, end); up {
				start = s
			}
		}
		if down = down && end < hi; down {
			_, e := t.lines(t.line(end+1), t.line(end+1))
			e = min(max(e, end+1), hi)
			if down = fits(start, e); down {
				end = e
			}
		}
	}
	return start, end
}

// windows is the expression function: files cut into pieces.
func (e *evaluator) windows(a []any) (any, error) {
	if e.pieces == nil {
		return nil, errors.New("windows: there are no files to read here")
	}
	files, err := list(a[0])
	if err != nil {
		return nil, fmt.Errorf("windows: %w", err)
	}
	size := float64(windowSize)
	if len(a) > 1 {
		size, _ = number(a[1])
	}
	if size < windowLeast { // lines, as sizes once were
		e.lineSized, size, a = size, windowSize, a[:1]
	}
	if len(a) > 1 {
		e.sized = max(e.sized, int(size))
	}
	over := float64(int(size) / 10)
	if len(a) > 2 {
		if over, _ = number(a[2]); over < 0 || over >= size {
			return nil, errors.New("windows takes an overlap of 0 characters or more, and less than the size")
		}
	}
	out := []any{}
	for _, x := range files {
		m, ok := x.(map[string]any)
		name, _ := m["file"].(string)
		if !ok || name == "" {
			return nil, fmt.Errorf("windows: %s is not a file: give it inputs, or some of them", clipText(show(x), 40))
		}
		pieces, err := e.pieces(m, int(size), int(over))
		if err != nil || len(pieces) == 0 {
			out = append(out, m) // whole: short, or a picture, or an error to come
			continue
		}
		out = append(out, pieces...)
	}
	return out, nil
}

// warn adds a warning to the run, once.
func (w *walker) warn(s string) {
	if !slices.Contains(w.warnings, s) {
		w.warnings = append(w.warnings, s)
	}
}

// room is the bytes of an item's text that surely fit the model beside the
// questions of f, or of a flow it runs, and the texts that go with every
// file. Those are counted as a token a byte too, which is several times what
// they are, so they never take more than three quarters: a piece that is
// refused after all is cut again. whole is the same for a text that the flow
// gives no size.
func (w *walker) room(fr *frame, f *Flow, path string) (room, whole int) {
	limit := w.r.Tokens
	if limit <= 0 {
		limit = unknownTokens
	}
	used := w.questionBytes(f, path, 0)
	for _, in := range fr.inputs {
		if !in.isFile() {
			if t, err := w.inputText(in); err == nil {
				used += t.size
			}
		}
	}
	left := func(limit int) int { return max(limit-used, limit/4) }
	return left(limit), left(min(limit, wholeTokens))
}

// questionBytes is about what the longest ask of f, or of a flow it runs,
// adds to a text.
func (w *walker) questionBytes(f *Flow, path string, depth int) int {
	const around, question, option = 256, 100, 16 // what prompts put around them
	most := 0
	for i := range f.Nodes {
		n := &f.Nodes[i]
		switch {
		case n.Kind == KindAsk:
			size := around + len(n.Questions)
			if qs, _, err := n.ParsedQuestions(); err == nil {
				for _, q := range qs {
					size += question + option*len(q.Question.Options)
				}
			}
			most = max(most, size)
		case RunsFlow(n.Kind) && depth < maxDepth:
			if sf, p, err := w.load(&frame{path: path, depth: depth}, n); err == nil {
				most = max(most, w.questionBytes(sf, p, depth+1))
			}
		}
	}
	return most
}

// part is the text that item reads and which part of it: of a file, or of
// a text when that is what the item is. It is nil for a picture, for one
// that cannot be read, and for an item that is no input.
func (w *walker) part(fr *frame, item any) (t *inputText, in Input, name string) {
	m, _ := item.(map[string]any)
	name, _ = m["file"].(string)
	if name == "" {
		return nil, Input{}, ""
	}
	ins, err := w.itemInputs(fr, item)
	if err != nil {
		return nil, Input{}, ""
	}
	t, err = w.inputText(ins[0])
	if err != nil {
		return nil, Input{}, ""
	}
	return t, ins[0], name
}

// pieces cuts what item reads into items of up to size characters and most
// bytes. There are none when it is within both, or has no text. An item
// about some "lines" of its file, a finding, stays one, and reads the text
// about them.
func (w *walker) pieces(fr *frame, item any, size, over, most int) []any {
	t, in, name := w.part(fr, item)
	if t == nil {
		return nil
	}
	from, to := t.span(in)
	if to-from <= size && t.bytes(in) <= most {
		return nil
	}
	m, _ := item.(map[string]any)
	var out []any
	if a, b, ok := linesOf(m["lines"]); ok {
		from, to = t.around(int(a), int(b), from, to, size, most)
		out = t.cut(name, from, to, size+1, 0, most+1)
	} else {
		out = t.cut(name, from, to, size, over, most)
	}
	// What else the item says goes with each piece.
	for _, x := range out {
		p, _ := x.(map[string]any)
		for k, v := range m {
			if _, has := p[k]; !has && k != "chars" {
				p[k] = v
			}
		}
	}
	return out
}

// fit cuts the items too long for the model to read whole, going by their
// size alone. One that may fit is left whole, to be cut when it is refused.
// One with a window was given that size: only the model's limit cuts it.
func (w *walker) fit(fr *frame, items []any, room, whole int) []any {
	out := make([]any, 0, len(items))
	for _, item := range items {
		t, in, _ := w.part(fr, item)
		most := whole
		if in.Window != nil {
			most = room
		}
		// Most texts are three or four bytes to a token.
		if t != nil && t.bytes(in) > 3*most {
			if ps := w.pieces(fr, item, most, most/10, most); len(ps) > 0 {
				out = append(out, ps...)
				continue
			}
		}
		out = append(out, item)
	}
	return out
}

// over is item cut to pieces of most bytes, when it reads more.
func (w *walker) over(fr *frame, item any, most int) []any {
	if t, in, _ := w.part(fr, item); t == nil || t.bytes(in) <= most {
		return nil
	}
	return w.pieces(fr, item, most, most/10, most)
}

// tooBig reports an ask refused, or failed, for the length of what it read.
func tooBig(err error) bool {
	return errors.Is(err, d1.ErrTooLong) || errors.Is(err, d1.ErrOutOfMemory)
}

// smaller is item cut to go on after an ask of it was too big: into pieces
// that surely fit, or, when it was one, into halves. There are none when its
// length is not what is wrong.
func (w *walker) smaller(fr *frame, item any, room int) (pieces []any, most int) {
	t, in, _ := w.part(fr, item)
	if t == nil {
		return nil, 0
	}
	most = room
	if size := t.bytes(in); size <= room {
		most = size/2 + 1
	}
	if most < windowFloor {
		return nil, 0
	}
	ps := w.pieces(fr, item, most, most/10, most)
	if len(ps) == 0 || len(ps) == 1 && itemKey(ps[0]) == itemKey(item) {
		return nil, 0
	}
	return ps, most
}

// longHint says what reads a text that was too long for the model.
func longHint(err error, inEach bool) error {
	if inEach || !errors.Is(err, d1.ErrTooLong) {
		return err
	}
	return fmt.Errorf("%w. An each node over inputs, or windows(inputs), reads a long file in pieces that fit", err)
}
