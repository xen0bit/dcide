package judge

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/text/encoding/htmlindex"
)

var (
	slidePart = regexp.MustCompile(`^ppt/slides/slide(\d+)\.xml$`)
	notesPart = regexp.MustCompile(`^ppt/notesSlides/notesSlide(\d+)\.xml$`)
)

func slideParagraphs(root *xnode) []string {
	var lines []string
	var visit func(*xnode)
	visit = func(n *xnode) {
		if n.is(nsMC, "Fallback") {
			return
		}
		if n.is(nsA, "p") {
			if t := textWithoutFallback(n, nsA, "t"); strings.TrimSpace(t) != "" {
				lines = append(lines, t)
			}
			return
		}
		for _, c := range n.elems() {
			visit(c)
		}
	}
	if root != nil {
		visit(root)
	}
	return lines
}

// ReadPptx is each slide's text and speaker notes, in slide order.
func ReadPptx(b []byte) ([]Unit, error) {
	p, err := openPkg(b)
	if err != nil {
		return nil, err
	}
	slides, notes := map[int]string{}, map[int]string{}
	nums := map[int]bool{}
	for _, name := range p.names() {
		if m := slidePart.FindStringSubmatch(name); m != nil {
			n, _ := strconv.Atoi(m[1])
			slides[n], nums[n] = name, true
		}
		if m := notesPart.FindStringSubmatch(name); m != nil {
			n, _ := strconv.Atoi(m[1])
			notes[n], nums[n] = name, true
		}
	}
	order := make([]int, 0, len(nums))
	for n := range nums {
		order = append(order, n)
	}
	sort.Ints(order)
	var out []Unit
	for _, n := range order {
		var parts []string
		if s, ok := slides[n]; ok {
			root, err := p.xml(s)
			if err != nil {
				return nil, err
			}
			parts = slideParagraphs(root)
		}
		if s, ok := notes[n]; ok {
			root, err := p.xml(s)
			if err != nil {
				return nil, err
			}
			if sp := slideParagraphs(root); len(sp) > 0 {
				parts = append(append(parts, "[Notes]"), sp...)
			}
		}
		out = append(out, Unit{Label: "slide " + strconv.Itoa(n), Text: strings.Join(parts, "\n"), Pages: []int{}})
	}
	return out, nil
}

// Spreadsheets.

const maxSheetRows = 2000

var (
	errorValues = set("#DIV/0!", "#REF!", "#NAME?", "#VALUE!", "#N/A", "#NUM!", "#NULL!")
	colLetters  = regexp.MustCompile(`^[A-Z]+`)
)

// Sheet is a workbook as the judge reads it.
type Sheet struct {
	Units      []Unit
	Formatting *string
	Marks      int
}

func columnIndex(ref string) int {
	l := colLetters.FindString(ref)
	if l == "" {
		l = "A"
	}
	n := 0
	for _, c := range l {
		n = n*26 + int(c-'A'+1)
	}
	return n - 1
}

func formulaOf(c *xnode) string { return strings.TrimSpace(c.kid(nsS, "f").content()) }

func cachedValue(c *xnode, sharedStr []string) string {
	t, _ := c.attr("", "t")
	if t == "inlineStr" {
		return textOf(c, nsS, "t")
	}
	v := c.kid(nsS, "v").content()
	if t == "s" {
		i, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || i < 0 || i >= len(sharedStr) {
			return ""
		}
		return sharedStr[i]
	}
	return v
}

type sheetPart struct{ name, part string }

func sheetParts(p *pkg) ([]sheetPart, error) {
	wb, err := p.xml("xl/workbook.xml")
	if err != nil {
		return nil, err
	}
	rels, err := p.xml("xl/_rels/workbook.xml.rels")
	if err != nil {
		return nil, err
	}
	targets := map[string]string{}
	for _, r := range rels.all(nsREL, "Relationship") {
		id, _ := r.attr("", "Id")
		t, _ := r.attr("", "Target")
		targets[id] = t
	}
	var out []sheetPart
	for _, s := range wb.all(nsS, "sheet") {
		id, _ := s.attr(nsR, "id")
		name, ok := s.attr("", "name")
		if !ok {
			name = "sheet"
		}
		t := targets[id]
		if strings.HasPrefix(t, "/") {
			t = t[1:]
		} else {
			t = "xl/" + t
		}
		out = append(out, sheetPart{name, t})
	}
	return out, nil
}

func sharedStrings(p *pkg) []string {
	if !p.has("xl/sharedStrings.xml") {
		return nil
	}
	root, err := p.xml("xl/sharedStrings.xml")
	if err != nil {
		return nil
	}
	var out []string
	for _, si := range root.all(nsS, "si") {
		out = append(out, textOf(si, nsS, "t"))
	}
	return out
}

// HasUncachedFormulas says a cell has a formula without a cached value.
func HasUncachedFormulas(b []byte) bool {
	p, err := openPkg(b)
	if err != nil {
		return false
	}
	parts, err := sheetParts(p)
	if err != nil {
		return false
	}
	for _, sp := range parts {
		root, err := p.xml(sp.part)
		if err != nil {
			continue
		}
		for _, c := range root.all(nsS, "c") {
			if formulaOf(c) != "" && strings.TrimSpace(c.kid(nsS, "v").content()) == "" {
				return true
			}
		}
	}
	return false
}

// ReadXlsx is each sheet's rows, with formula counts and errors.
func ReadXlsx(b []byte) (Sheet, error) {
	p, err := openPkg(b)
	if err != nil {
		return Sheet{}, err
	}
	shared := sharedStrings(p)
	parts, err := sheetParts(p)
	if err != nil {
		return Sheet{}, err
	}
	var units []Unit
	formulas := 0
	var errs []string
	for _, sp := range parts {
		root, err := p.xml(sp.part)
		if err != nil {
			return Sheet{}, err
		}
		rows := root.all(nsS, "row")
		var lines []string
		for _, r := range rows[:min(len(rows), maxSheetRows)] {
			var vals []string
			for _, c := range r.kids(nsS, "c") {
				v := cachedValue(c, shared)
				if v == "" {
					if f := formulaOf(c); f != "" {
						v = "=" + f
					}
				}
				if v == "" {
					continue
				}
				ref, _ := c.attr("", "r")
				i := columnIndex(ref)
				for len(vals) <= i {
					vals = append(vals, "")
				}
				vals[i] = v
			}
			if len(vals) > 0 {
				ref, ok := r.attr("", "r")
				if !ok {
					ref = "?"
				}
				lines = append(lines, "row "+ref+": "+strings.Join(vals, " | "))
			}
		}
		if len(rows) > maxSheetRows {
			lines = append(lines, "[more rows not shown]")
		}
		for _, u := range TextUnits(strings.Join(lines, "\n"), "sheet "+sp.name+" rows", 120) {
			if u.Label == "all" {
				u.Label = "sheet " + sp.name
			}
			units = append(units, u)
		}
		for _, c := range root.all(nsS, "c") {
			if formulaOf(c) != "" {
				formulas++
			}
			t, _ := c.attr("", "t")
			if t == "e" || errorValues[strings.TrimSpace(cachedValue(c, shared))] {
				ref, ok := c.attr("", "r")
				if !ok {
					ref = "?"
				}
				errs = append(errs, sp.name+"!"+ref+": "+cachedValue(c, shared))
			}
		}
	}
	if formulas == 0 && len(errs) == 0 {
		return Sheet{Units: units}, nil
	}
	var names []string
	for _, sp := range parts {
		names = append(names, sp.name)
	}
	lines := []string{"Sheets: " + strings.Join(names, ", ") + ".", fmt.Sprintf("Formulas: %d; formula errors: %d.", formulas, len(errs))}
	for _, e := range errs[:min(len(errs), 40)] {
		lines = append(lines, "  error: "+e)
	}
	f := strings.Join(lines, "\n")
	return Sheet{Units: units, Formatting: &f, Marks: len(errs)}, nil
}

// Email.

func decodeCharset(b []byte, params map[string]string) string {
	cs := strings.ToLower(params["charset"])
	if cs == "" || cs == "utf-8" || cs == "us-ascii" {
		return string(b)
	}
	enc, err := htmlindex.Get(cs)
	if err != nil {
		return string(b)
	}
	out, err := enc.NewDecoder().Bytes(b)
	if err != nil {
		return string(b)
	}
	return string(out)
}

func decodeBody(r io.Reader, encoding string) []byte {
	b, _ := io.ReadAll(io.LimitReader(transferDecoder(r, encoding), 64<<20))
	return b
}

type mailParts struct {
	text, html  string
	attachments []string
}

func walkMail(ctype, encoding string, disposition string, body io.Reader, out *mailParts) {
	mt, params, err := mime.ParseMediaType(ctype)
	if err != nil {
		mt = "text/plain"
	}
	if strings.HasPrefix(mt, "multipart/") {
		mr := multipart.NewReader(body, params["boundary"])
		for {
			part, err := mr.NextRawPart()
			if err != nil {
				return
			}
			walkMail(part.Header.Get("Content-Type"), part.Header.Get("Content-Transfer-Encoding"), part.Header.Get("Content-Disposition"), part, out)
		}
	}
	disp, dparams, _ := mime.ParseMediaType(disposition)
	if disp == "attachment" || (disp == "inline" && dparams["filename"] != "") {
		name := dparams["filename"]
		if name == "" {
			name = params["name"]
		}
		if name == "" {
			name = "unnamed"
		}
		out.attachments = append(out.attachments, name)
		return
	}
	switch mt {
	case "text/plain":
		if out.text == "" {
			out.text = decodeCharset(decodeBody(body, encoding), params)
		}
	case "text/html":
		if out.html == "" {
			out.html = decodeCharset(decodeBody(body, encoding), params)
		}
	default:
		name := params["name"]
		if name == "" {
			name = "unnamed"
		}
		out.attachments = append(out.attachments, name)
	}
}

// ReadEmail is an email's headers, text and attachment names.
func ReadEmail(b []byte) ([]Unit, error) {
	m, err := mail.ReadMessage(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	dec := new(mime.WordDecoder)
	header := func(name string) string {
		v := m.Header.Get(name)
		if d, err := dec.DecodeHeader(v); err == nil {
			return d
		}
		return v
	}
	var lines []string
	for _, h := range []string{"From", "To", "Cc", "Date", "Subject"} {
		if v := header(h); v != "" {
			lines = append(lines, h+": "+v)
		}
	}
	ctype := m.Header.Get("Content-Type")
	if ctype == "" {
		ctype = "text/plain"
	}
	var parts mailParts
	walkMail(ctype, m.Header.Get("Content-Transfer-Encoding"), m.Header.Get("Content-Disposition"), m.Body, &parts)
	body := parts.text
	if body == "" {
		body = HTMLText(parts.html)
	}
	lines = append(lines, "", body)
	for _, a := range parts.attachments {
		lines = append(lines, "[attachment: "+a+"]")
	}
	return TextUnits(strings.Join(lines, "\n"), "lines", 60), nil
}

func transferDecoder(r io.Reader, encoding string) io.Reader {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, &stripSpace{r: r})
	case "quoted-printable":
		return quotedprintable.NewReader(r)
	}
	return r
}

// stripSpace drops the line breaks of base64 text.
type stripSpace struct{ r io.Reader }

func (s *stripSpace) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	j := 0
	for _, c := range p[:n] {
		if c != '\r' && c != '\n' && c != ' ' && c != '\t' {
			p[j] = c
			j++
		}
	}
	if j == 0 && n > 0 && err == nil {
		return s.Read(p)
	}
	return j, err
}
