package docs

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
)

// Office XML namespaces.
const (
	nsW   = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	nsS   = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
	nsA   = "http://schemas.openxmlformats.org/drawingml/2006/main"
	nsMC  = "http://schemas.openxmlformats.org/markup-compatibility/2006"
	nsR   = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
	nsREL = "http://schemas.openxmlformats.org/package/2006/relationships"
)

// xnode is an XML element, or a text node when Name.Local is "".
type xnode struct {
	Name     xml.Name
	Attr     []xml.Attr
	Children []*xnode
	Text     string
}

func (n *xnode) is(ns, local string) bool {
	return n != nil && n.Name.Space == ns && n.Name.Local == local
}

func (n *xnode) element() bool { return n.Name.Local != "" }

// attr is the attribute local of namespace ns ("" for any).
func (n *xnode) attr(ns, local string) (string, bool) {
	if n == nil {
		return "", false
	}
	for _, a := range n.Attr {
		if a.Name.Local == local && (ns == "" || a.Name.Space == ns) {
			return a.Value, true
		}
	}
	return "", false
}

func (n *xnode) elems() []*xnode {
	var out []*xnode
	for _, c := range n.Children {
		if c.element() {
			out = append(out, c)
		}
	}
	return out
}

// kids are the direct element children of ns and local ("" for any name).
func (n *xnode) kids(ns, local string) []*xnode {
	if n == nil {
		return nil
	}
	var out []*xnode
	for _, c := range n.Children {
		if c.element() && c.Name.Space == ns && (local == "" || c.Name.Local == local) {
			out = append(out, c)
		}
	}
	return out
}

func (n *xnode) kid(ns, local string) *xnode {
	if k := n.kids(ns, local); len(k) > 0 {
		return k[0]
	}
	return nil
}

// all are the descendants of ns and local, in document order.
func (n *xnode) all(ns, local string) []*xnode {
	var out []*xnode
	var walk func(*xnode)
	walk = func(x *xnode) {
		for _, c := range x.Children {
			if !c.element() {
				continue
			}
			if c.Name.Space == ns && c.Name.Local == local {
				out = append(out, c)
			}
			walk(c)
		}
	}
	if n != nil {
		walk(n)
	}
	return out
}

// content is all the text below n.
func (n *xnode) content() string {
	if n == nil {
		return ""
	}
	if !n.element() {
		return n.Text
	}
	var b strings.Builder
	for _, c := range n.Children {
		b.WriteString(c.content())
	}
	return b.String()
}

// textOf joins the content of every ns:local descendant.
func textOf(n *xnode, ns, local string) string {
	var b strings.Builder
	for _, e := range n.all(ns, local) {
		b.WriteString(e.content())
	}
	return b.String()
}

// textWithoutFallback joins ns:local text, skipping mc:Fallback copies.
func textWithoutFallback(n *xnode, ns, local string) string {
	var b strings.Builder
	var visit func(*xnode)
	visit = func(x *xnode) {
		if x.is(nsMC, "Fallback") {
			return
		}
		if x.is(ns, local) {
			b.WriteString(x.content())
			return
		}
		for _, c := range x.elems() {
			visit(c)
		}
	}
	visit(n)
	return b.String()
}

func parseXML(b []byte) (*xnode, error) {
	d := xml.NewDecoder(bytes.NewReader(b))
	d.Strict = false
	root := &xnode{Name: xml.Name{Local: "#document"}}
	stack := []*xnode{root}
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		top := stack[len(stack)-1]
		switch t := tok.(type) {
		case xml.StartElement:
			n := &xnode{Name: t.Name, Attr: append([]xml.Attr(nil), t.Attr...)}
			top.Children = append(top.Children, n)
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			top.Children = append(top.Children, &xnode{Text: string(t)})
		}
	}
	for _, c := range root.Children {
		if c.element() {
			return c, nil
		}
	}
	return nil, fmt.Errorf("no root element")
}

// pkg is an Office file's parts, by name.
type pkg struct{ parts map[string][]byte }

// maxPart and maxUnpacked bound what an Office file unpacks to, against a
// zip bomb: one part, and all of them.
const (
	maxPart     = 64 << 20
	maxUnpacked = 256 << 20
)

func openPkg(b []byte) (*pkg, error) {
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, err
	}
	p := &pkg{parts: map[string][]byte{}}
	total := 0
	for _, f := range z.File {
		if f.FileInfo().IsDir() {
			continue
		}
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(r, int64(min(maxPart, maxUnpacked-total))+1))
		_ = r.Close()
		if err != nil {
			return nil, err
		}
		total += len(data)
		if len(data) > maxPart || total > maxUnpacked {
			return nil, fmt.Errorf("the file unpacks to more than %d MiB", maxUnpacked>>20)
		}
		p.parts[f.Name] = data
	}
	return p, nil
}

func (p *pkg) has(name string) bool { _, ok := p.parts[name]; return ok }

func (p *pkg) names() []string {
	out := make([]string, 0, len(p.parts))
	for n := range p.parts {
		out = append(out, n)
	}
	return out
}

func (p *pkg) xml(name string) (*xnode, error) {
	b, ok := p.parts[name]
	if !ok {
		return nil, fmt.Errorf("the file has no part %s", name)
	}
	return parseXML(b)
}

func squash(s string) string { return strings.Join(strings.Fields(s), " ") }
