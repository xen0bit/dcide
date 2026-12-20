package judge

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// WordFile is a Word file as the judge reads it.
type WordFile struct {
	Units      []Unit
	Formatting string
	Comments   []string
	Marks      int
}

type revFlags struct{ inserted, deleted, movedFrom, movedTo, visualStrike bool }

func (f *revFlags) merge(o revFlags) {
	f.inserted = f.inserted || o.inserted
	f.deleted = f.deleted || o.deleted
	f.movedFrom = f.movedFrom || o.movedFrom
	f.movedTo = f.movedTo || o.movedTo
	f.visualStrike = f.visualStrike || o.visualStrike
}

type evaluated struct {
	before, after string
	flags         revFlags
}

var (
	skipW         = set("pPr", "rPr", "instrText", "rPrChange", "pPrChange", "sectPrChange", "tblPrChange")
	insTags       = set("ins", "moveTo")
	delTags       = set("del", "moveFrom")
	noteSeps      = set("separator", "continuationseparator", "continuationnotice")
	transparent   = set("customXml", "sdtContent", "ins", "smartTag")
	headerFooter  = regexp.MustCompile(`^word/(header|footer)(\d*)\.xml$`)
	inlineSpaces  = regexp.MustCompile(`[ \t]{2,}`)
	runControls   = map[string]string{"tab": "\t", "br": "\n", "cr": "\n"}
	formatMarks   = []string{"b", "i", "u", "strike", "highlight"}
	errNoWordBody = errors.New("the Word file has no body")
)

const (
	anchorMaxChars = 80
	twipsPerCM     = 567
	autoLineUnit   = 240
)

func set(xs ...string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}

func wAttr(n *xnode, name string) (string, bool) { return n.attr(nsW, name) }

func isW(n *xnode, name string) bool { return n.is(nsW, name) }

func isWIn(n *xnode, names map[string]bool) bool { return n.Name.Space == nsW && names[n.Name.Local] }

func onOff(n *xnode) bool {
	if n == nil {
		return false
	}
	v, ok := wAttr(n, "val")
	if !ok {
		v = "true"
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "0", "false", "off", "none":
		return false
	}
	return true
}

func strikeOn(rPr *xnode) bool {
	return rPr != nil && (onOff(rPr.kid(nsW, "strike")) || onOff(rPr.kid(nsW, "dstrike")))
}

func paragraphMarkDeleted(p *xnode) bool {
	rPr := p.kid(nsW, "pPr").kid(nsW, "rPr")
	return rPr != nil && (len(rPr.kids(nsW, "del")) > 0 || len(rPr.kids(nsW, "moveFrom")) > 0)
}

func paragraphStyle(p *xnode) (string, bool) {
	ps := p.kid(nsW, "pPr").kid(nsW, "pStyle")
	if ps == nil {
		return "", false
	}
	return wAttr(ps, "val")
}

func normalizeInline(s string) string {
	return strings.TrimSpace(inlineSpaces.ReplaceAllString(s, " "))
}

type walkBuf struct {
	before, after []string
	flags         revFlags
}

func walkRun(run *xnode, bv, av bool, out *walkBuf) {
	var before, after strings.Builder
	for _, sub := range run.elems() {
		if sub.Name.Space != nsW {
			continue
		}
		var text string
		deletedOnly := false
		switch sub.Name.Local {
		case "t", "delText":
			text, deletedOnly = sub.content(), sub.Name.Local == "delText"
		default:
			c, ok := runControls[sub.Name.Local]
			if !ok {
				continue
			}
			text = c
		}
		if bv {
			before.WriteString(text)
		}
		if av && !deletedOnly {
			after.WriteString(text)
		}
	}
	b, a := before.String(), after.String()
	if strikeOn(run.kid(nsW, "rPr")) && bv && av && (b != "" || a != "") {
		out.flags.visualStrike = true
		out.before = append(out.before, b)
		out.after = append(out.after, "[VISUAL STRIKETHROUGH ONLY: "+a+"]")
		return
	}
	if b != "" {
		out.before = append(out.before, b)
	}
	if a != "" {
		out.after = append(out.after, a)
	}
}

func walkRevisions(n *xnode, bv, av bool, out *walkBuf) {
	for _, c := range n.elems() {
		switch {
		case c.is(nsMC, "Fallback"), isWIn(c, skipW):
		case c.is(nsMC, "AlternateContent"):
			if ch := c.kid(nsMC, "Choice"); ch != nil {
				walkRevisions(ch, bv, av, out)
			}
		case isW(c, "r"):
			walkRun(c, bv, av, out)
		case isWIn(c, insTags):
			out.flags.inserted = true
			out.flags.movedTo = out.flags.movedTo || c.Name.Local == "moveTo"
			walkRevisions(c, false, av, out)
		case isWIn(c, delTags):
			out.flags.deleted = true
			out.flags.movedFrom = out.flags.movedFrom || c.Name.Local == "moveFrom"
			walkRevisions(c, bv, false, out)
		default:
			walkRevisions(c, bv, av, out)
		}
	}
}

func evaluateParagraph(p *xnode) evaluated {
	out := &walkBuf{}
	walkRevisions(p, true, true, out)
	return evaluated{normalizeInline(strings.Join(out.before, "")), normalizeInline(strings.Join(out.after, "")), out.flags}
}

func prefixedLines(marker, text string) []string {
	if text == "" {
		return nil
	}
	var out []string
	for _, l := range strings.Split(text, "\n") {
		out = append(out, marker+" "+l)
	}
	return out
}

func diffBlock(before, after string, f revFlags, prefix string) string {
	if f.visualStrike && !f.inserted && !f.deleted {
		if after != "" {
			return prefix + after
		}
		return prefix + before
	}
	var lines []string
	if strings.TrimSpace(prefix) != "" {
		lines = append(lines, strings.TrimRight(prefix, " \t"))
	}
	lines = append(lines, "```diff")
	lines = append(lines, prefixedLines("-", before)...)
	lines = append(lines, prefixedLines("+", after)...)
	lines = append(lines, "```")
	return strings.Join(lines, "\n")
}

type blockOpts struct{ numbered, acceptedOnly bool }

type blockCounters struct{ paragraphs, tables int }

func evaluateGroup(group []*xnode) evaluated {
	merged := len(group) > 1
	var f revFlags
	var bs, as []string
	for _, p := range group {
		e := evaluateParagraph(p)
		f.merge(e.flags)
		if e.before != "" {
			bs = append(bs, e.before)
		}
		if e.after != "" {
			as = append(as, e.after)
		}
	}
	if merged && !f.inserted {
		f.deleted = true
	}
	bj, aj := "", ""
	if merged {
		bj, aj = " ¶ ", " "
	}
	return evaluated{strings.Join(bs, bj), strings.Join(as, aj), f}
}

func paragraphPrefix(first *xnode, o blockOpts, c *blockCounters) string {
	if !o.numbered {
		return ""
	}
	style := ""
	if s, ok := paragraphStyle(first); ok {
		style = " [" + s + "]"
	}
	return "P" + strconv.Itoa(c.paragraphs) + style + ": "
}

func revisionChange(e evaluated) bool {
	return e.before != e.after && (e.flags.inserted || e.flags.deleted || e.flags.visualStrike)
}

func formatGroup(group []*xnode, o blockOpts, c *blockCounters) (string, bool) {
	e := evaluateGroup(group)
	if e.before == "" && e.after == "" {
		return "", false
	}
	prefix := paragraphPrefix(group[0], o, c)
	if o.acceptedOnly {
		if e.after == "" {
			return "", false
		}
		return prefix + e.after, true
	}
	if !revisionChange(e) {
		if e.after != "" {
			return prefix + e.after, true
		}
		return prefix + e.before, true
	}
	return diffBlock(e.before, e.after, e.flags, prefix), true
}

func tableCell(cell *xnode, rowIns, rowDel bool) evaluated {
	tcPr := cell.kid(nsW, "tcPr")
	cellDel := tcPr != nil && len(tcPr.kids(nsW, "cellDel")) > 0
	cellIns := tcPr != nil && len(tcPr.kids(nsW, "cellIns")) > 0
	f := revFlags{deleted: cellDel, inserted: cellIns}
	var bs, as []string
	for _, p := range cell.kids(nsW, "p") {
		e := evaluateParagraph(p)
		if e.before != "" {
			bs = append(bs, e.before)
		}
		if e.after != "" {
			as = append(as, e.after)
		}
		f.merge(e.flags)
	}
	out := evaluated{flags: f}
	if !rowIns && !cellIns {
		out.before = strings.Join(bs, " / ")
	}
	if !rowDel && !cellDel {
		out.after = strings.Join(as, " / ")
	}
	return out
}

func anyText(xs []string) bool {
	for _, x := range xs {
		if strings.TrimSpace(x) != "" {
			return true
		}
	}
	return false
}

func formatRow(row *xnode, n int, acceptedOnly bool) (string, bool) {
	trPr := row.kid(nsW, "trPr")
	rowDel := trPr != nil && len(trPr.kids(nsW, "del")) > 0
	rowIns := trPr != nil && len(trPr.kids(nsW, "ins")) > 0
	f := revFlags{deleted: rowDel, inserted: rowIns}
	var before, after []string
	for _, cell := range row.kids(nsW, "tc") {
		e := tableCell(cell, rowIns, rowDel)
		before = append(before, e.before)
		after = append(after, e.after)
		f.merge(e.flags)
	}
	hasB, hasA := anyText(before), anyText(after)
	if !hasB && !hasA {
		return "", false
	}
	prefix := "  row " + strconv.Itoa(n) + ": "
	if acceptedOnly {
		if !hasA {
			return "", false
		}
		return prefix + strings.Join(after, " | "), true
	}
	pipe := func(cells []string, present bool) string {
		if !present {
			return ""
		}
		return "| " + strings.Join(cells, " | ") + " |"
	}
	e := evaluated{pipe(before, hasB), pipe(after, hasA), f}
	if !revisionChange(e) {
		if hasA {
			return prefix + strings.Join(after, " | "), true
		}
		return prefix + strings.Join(before, " | "), true
	}
	return diffBlock(e.before, e.after, f, prefix), true
}

func tableBlocks(t *xnode, idx int, o blockOpts) []string {
	var rows []string
	for i, r := range t.kids(nsW, "tr") {
		if s, ok := formatRow(r, i+1, o.acceptedOnly); ok {
			rows = append(rows, s)
		}
	}
	if len(rows) == 0 {
		return nil
	}
	return append([]string{"TABLE " + strconv.Itoa(idx) + ":"}, rows...)
}

func containerBlocks(container *xnode, o blockOpts, c *blockCounters) []string {
	var blocks []string
	items := container.elems()
	for i := 0; i < len(items); {
		child := items[i]
		switch {
		case isWIn(child, skipW):
			i++
		case isW(child, "p"):
			group := []*xnode{child}
			j := i
			for paragraphMarkDeleted(items[j]) && j+1 < len(items) && isW(items[j+1], "p") {
				j++
				group = append(group, items[j])
			}
			c.paragraphs++
			if b, ok := formatGroup(group, o, c); ok {
				blocks = append(blocks, b)
			}
			i = j + 1
		default:
			switch {
			case isW(child, "tbl"):
				c.tables++
				blocks = append(blocks, tableBlocks(child, c.tables, o)...)
			case isW(child, "sdt"):
				if content := child.kid(nsW, "sdtContent"); content != nil {
					blocks = append(blocks, containerBlocks(content, o, c)...)
				}
			case isWIn(child, transparent):
				blocks = append(blocks, containerBlocks(child, o, c)...)
			case isW(child, "del") && !o.acceptedOnly:
				deleted := strings.Join(containerBlocks(child, blockOpts{}, c), " ")
				if deleted != "" {
					blocks = append(blocks, diffBlock(deleted, "", revFlags{deleted: true}, ""))
				}
			}
			i++
		}
	}
	return blocks
}

func commentAnchors(root *xnode) map[string]string {
	active := map[string]bool{}
	var order []string
	buffers := map[string]*strings.Builder{}
	lengths := map[string]int{}
	var visit func(*xnode)
	visit = func(n *xnode) {
		if n.is(nsMC, "Fallback") {
			return
		}
		if isW(n, "commentRangeStart") {
			if id, ok := wAttr(n, "id"); ok {
				active[id] = true
				if buffers[id] == nil {
					buffers[id] = &strings.Builder{}
					order = append(order, id)
				}
			}
			return
		}
		if isW(n, "commentRangeEnd") {
			if id, ok := wAttr(n, "id"); ok {
				delete(active, id)
			}
			return
		}
		if isW(n, "t") {
			text := n.content()
			for id := range active {
				if lengths[id] < anchorMaxChars+20 {
					buffers[id].WriteString(text)
					lengths[id] += textLen(text)
				}
			}
			return
		}
		for _, c := range n.elems() {
			visit(c)
		}
	}
	visit(root)
	out := map[string]string{}
	for _, id := range order {
		s := squash(buffers[id].String())
		if s == "" {
			continue
		}
		if textLen(s) > anchorMaxChars {
			s = runeSlice(s, 0, anchorMaxChars-3) + "..."
		}
		out[id] = s
	}
	return out
}

func commentEntry(c *xnode, anchors map[string]string) (string, bool) {
	body := strings.TrimSpace(strings.Join(containerBlocks(c, blockOpts{acceptedOnly: true}, &blockCounters{}), " "))
	if body == "" {
		return "", false
	}
	id, hasID := wAttr(c, "id")
	author, _ := wAttr(c, "author")
	author = strings.TrimSpace(author)
	label := []string{"Comment"}
	if hasID {
		label = []string{"Comment #" + id}
	}
	if author != "" {
		label = append(label, "by "+author)
	}
	if a, ok := anchors[id]; hasID && ok {
		label = append(label, `on "`+a+`"`)
	}
	return "[" + strings.Join(label, " ") + "]: " + body, true
}

func wordComments(p *pkg, doc *xnode) []string {
	if !p.has("word/comments.xml") {
		return nil
	}
	root, err := p.xml("word/comments.xml")
	if err != nil {
		return nil
	}
	anchors := commentAnchors(doc)
	var out []string
	for _, c := range root.all(nsW, "comment") {
		if e, ok := commentEntry(c, anchors); ok {
			out = append(out, e)
		}
	}
	return out
}

func wordNotes(p *pkg, part, elem, label string) []string {
	if !p.has(part) {
		return nil
	}
	root, err := p.xml(part)
	if err != nil {
		return nil
	}
	var out []string
	for _, n := range root.all(nsW, elem) {
		t, _ := wAttr(n, "type")
		if noteSeps[strings.ToLower(strings.TrimSpace(t))] {
			continue
		}
		id, ok := wAttr(n, "id")
		if !ok {
			id = "?"
		}
		if blocks := containerBlocks(n, blockOpts{}, &blockCounters{}); len(blocks) > 0 {
			out = append(out, "["+label+" #"+id+"]: "+strings.Join(blocks, "\n"))
		}
	}
	return out
}

func headersAndFooters(p *pkg) []string {
	type part struct {
		name, kind string
		n          int
	}
	var parts []part
	for _, name := range p.names() {
		if m := headerFooter.FindStringSubmatch(name); m != nil {
			n, _ := strconv.Atoi(m[2])
			parts = append(parts, part{name, m[1], n})
		}
	}
	sort.Slice(parts, func(i, j int) bool {
		if parts[i].kind != parts[j].kind {
			return parts[i].kind < parts[j].kind
		}
		return parts[i].n < parts[j].n
	})
	var out []string
	for _, pt := range parts {
		root, err := p.xml(pt.name)
		if err != nil {
			continue
		}
		content := containerBlocks(root, blockOpts{}, &blockCounters{})
		if len(content) > 0 {
			tag := strings.ToUpper(pt.kind)
			if pt.n > 0 {
				tag += " " + strconv.Itoa(pt.n)
			}
			out = append(out, "=== "+tag+" ===")
			out = append(out, content...)
		}
	}
	return out
}

func round2(v float64) string { return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64) }

func marginsSummary(root *xnode) string {
	pgMar := root.all(nsW, "pgMar")
	if len(pgMar) == 0 {
		return "default(2.54cm)"
	}
	var sides []string
	for _, s := range []string{"left", "right", "top", "bottom"} {
		if raw, ok := wAttr(pgMar[0], s); ok {
			if v, err := strconv.ParseFloat(raw, 64); err == nil {
				sides = append(sides, s+"="+round2(v/twipsPerCM)+"cm")
			}
		}
	}
	if len(sides) == 0 {
		return "default(2.54cm)"
	}
	return strings.Join(sides, ",")
}

func spacingSummary(root *xnode) string {
	var vals []float64
	for _, s := range root.all(nsW, "spacing") {
		rule, ok := wAttr(s, "lineRule")
		if !ok {
			rule = "auto"
		}
		if line, ok := wAttr(s, "line"); ok && rule == "auto" {
			if v, err := strconv.ParseFloat(line, 64); err == nil {
				vals = append(vals, math.Round(v/autoLineUnit*100)/100)
			}
		}
	}
	if len(vals) == 0 {
		return "default"
	}
	lo, hi := vals[0], vals[0]
	for _, v := range vals {
		lo, hi = min(lo, v), max(hi, v)
	}
	return "min=" + strconv.FormatFloat(lo, 'f', -1, 64) + ",max=" + strconv.FormatFloat(hi, 'f', -1, 64)
}

func wordFormatting(root *xnode, comments []string, footnotes, endnotes int) (string, int) {
	var inserted, deleted []string
	for _, tag := range []string{"ins", "moveTo"} {
		for _, e := range root.all(nsW, tag) {
			if t := squash(textOf(e, nsW, "t")); t != "" {
				inserted = append(inserted, t)
			}
		}
	}
	for _, tag := range []string{"del", "moveFrom"} {
		for _, e := range root.all(nsW, tag) {
			t := squash(textOf(e, nsW, "delText"))
			if t == "" {
				t = squash(textOf(e, nsW, "t"))
			}
			if t != "" {
				deleted = append(deleted, t)
			}
		}
	}
	var runs []string
	bold, strikes := 0, 0
	for pi, p := range root.all(nsW, "p") {
		for _, r := range p.all(nsW, "r") {
			rPr := r.kid(nsW, "rPr")
			var marks []string
			if rPr != nil {
				for _, m := range formatMarks {
					if onOff(rPr.kid(nsW, m)) {
						marks = append(marks, m)
					}
				}
			}
			text := strings.TrimSpace(textOf(r, nsW, "t"))
			if text == "" {
				continue
			}
			if contains(marks, "b") {
				bold++
			}
			if contains(marks, "strike") {
				strikes++
			}
			if len(marks) > 0 {
				runs = append(runs, "  P"+strconv.Itoa(pi+1)+" "+strings.Join(marks, "+")+": "+runeSlice(text, 0, 120))
			}
		}
	}
	headings, lists := 0, 0
	for _, p := range root.all(nsW, "p") {
		pPr := p.kid(nsW, "pPr")
		if pPr == nil {
			continue
		}
		style := ""
		if ps := pPr.kid(nsW, "pStyle"); ps != nil {
			style, _ = wAttr(ps, "val")
		}
		if strings.Contains(strings.ToLower(style), "head") || len(pPr.kids(nsW, "outlineLvl")) > 0 {
			headings++
		}
		if len(pPr.kids(nsW, "numPr")) > 0 {
			lists++
		}
	}
	tables := len(root.all(nsW, "tbl"))
	highlights := len(root.all(nsW, "highlight")) + len(root.all(nsW, "shd"))
	summary := fmt.Sprintf("Layout: margins=(%s), line_spacing=(%s), tables=%d, headings=%d, lists=%d, bold_runs=%d, highlights=%d, visual_strikethroughs=%d, footnotes=%d, endnotes=%d.",
		marginsSummary(root), spacingSummary(root), tables, headings, lists, bold, highlights, strikes, footnotes, endnotes)
	lines := []string{summary, fmt.Sprintf("Tracked insertions: %d; tracked deletions: %d.", len(inserted), len(deleted))}
	for _, t := range inserted[:min(len(inserted), 60)] {
		lines = append(lines, "  inserted: "+t)
	}
	for _, t := range deleted[:min(len(deleted), 60)] {
		lines = append(lines, "  deleted: "+t)
	}
	lines = append(lines, fmt.Sprintf("Comments: %d.", len(comments)))
	for _, t := range comments[:min(len(comments), 40)] {
		lines = append(lines, "  comment: "+t)
	}
	lines = append(lines, fmt.Sprintf("Runs with direct formatting: %d.", len(runs)))
	lines = append(lines, runs[:min(len(runs), 120)]...)
	return strings.Join(lines, "\n"), len(inserted) + len(deleted) + strikes + len(comments)
}

// ReadDocx reads a Word file: its text with tracked changes as diffs, its
// notes, headers, footers and comments, and a formatting audit.
func ReadDocx(b []byte) (WordFile, error) {
	p, err := openPkg(b)
	if err != nil {
		return WordFile{}, err
	}
	root, err := p.xml("word/document.xml")
	if err != nil {
		return WordFile{}, err
	}
	body := root.kid(nsW, "body")
	if body == nil {
		return WordFile{}, errNoWordBody
	}
	blocks := containerBlocks(body, blockOpts{numbered: true}, &blockCounters{})
	blocks = append(blocks, headersAndFooters(p)...)
	foot := wordNotes(p, "word/footnotes.xml", "footnote", "Footnote")
	end := wordNotes(p, "word/endnotes.xml", "endnote", "Endnote")
	comments := wordComments(p, root)
	if len(foot) > 0 {
		blocks = append(append(blocks, "=== FOOTNOTES ==="), foot...)
	}
	if len(end) > 0 {
		blocks = append(append(blocks, "=== ENDNOTES ==="), end...)
	}
	if len(comments) > 0 {
		blocks = append(append(blocks, "=== COMMENTS ==="), comments...)
	}
	formatting, marks := wordFormatting(root, comments, len(foot), len(end))
	return WordFile{Units: BlockUnits(blocks, "paragraph lines", 80), Formatting: formatting, Comments: comments, Marks: marks}, nil
}
