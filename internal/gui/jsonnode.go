package gui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// jnode is a JSON value that keeps its object's keys in order, so an edit
// in the form changes only what it changes and files diff cleanly.
type jnode struct {
	kind  string // object, array, string, number, bool, null
	key   string // in an object
	value string // a scalar's JSON text
	kids  []*jnode
}

func parseJSON(b []byte) (*jnode, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	n, err := readNode(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err == nil {
		return nil, fmt.Errorf("more after the JSON value")
	}
	return n, nil
}

func readNode(dec *json.Decoder) (*jnode, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			n := &jnode{kind: "object"}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k, _ := kt.(string)
				v, err := readNode(dec)
				if err != nil {
					return nil, err
				}
				v.key = k
				n.kids = append(n.kids, v)
			}
			_, err := dec.Token()
			return n, err
		case '[':
			n := &jnode{kind: "array"}
			for dec.More() {
				v, err := readNode(dec)
				if err != nil {
					return nil, err
				}
				n.kids = append(n.kids, v)
			}
			_, err := dec.Token()
			return n, err
		}
	case string:
		b, _ := json.Marshal(t)
		return &jnode{kind: "string", value: string(b)}, nil
	case json.Number:
		return &jnode{kind: "number", value: t.String()}, nil
	case bool:
		return &jnode{kind: "bool", value: strconv.FormatBool(t)}, nil
	case nil:
		return &jnode{kind: "null", value: "null"}, nil
	}
	return nil, fmt.Errorf("unexpected %v", tok)
}

// encode writes the value indented by two spaces, as the editors save.
func (n *jnode) encode() []byte {
	var b bytes.Buffer
	n.write(&b, 0)
	b.WriteByte('\n')
	return b.Bytes()
}

func (n *jnode) write(b *bytes.Buffer, depth int) {
	pad := strings.Repeat("  ", depth+1)
	switch n.kind {
	case "object", "array":
		open, end := "{", "}"
		if n.kind == "array" {
			open, end = "[", "]"
		}
		if len(n.kids) == 0 {
			b.WriteString(open + end)
			return
		}
		b.WriteString(open + "\n")
		for i, k := range n.kids {
			b.WriteString(pad)
			if n.kind == "object" {
				kb, _ := json.Marshal(k.key)
				b.Write(kb)
				b.WriteString(": ")
			}
			k.write(b, depth+1)
			if i+1 < len(n.kids) {
				b.WriteByte(',')
			}
			b.WriteByte('\n')
		}
		b.WriteString(strings.Repeat("  ", depth) + end)
	default:
		b.WriteString(n.value)
	}
}

// text is a scalar as a person edits it: a string without its quotes.
func (n *jnode) text() string {
	if n.kind == "string" {
		var s string
		_ = json.Unmarshal([]byte(n.value), &s)
		return s
	}
	if n.kind == "object" || n.kind == "array" {
		return string(bytes.TrimSpace(n.encode()))
	}
	return n.value
}

// setText sets a scalar from what a person typed, as the kind given:
// string, number, bool, null or json (any JSON value, which may change the
// node into an object or array).
func (n *jnode) setText(kind, s string) error {
	switch kind {
	case "string":
		b, _ := json.Marshal(s)
		n.kind, n.value, n.kids = "string", string(b), nil
	case "number":
		s = strings.TrimSpace(s)
		if _, err := strconv.ParseFloat(s, 64); err != nil || !json.Valid([]byte(s)) {
			return fmt.Errorf("%q is not a number", s)
		}
		n.kind, n.value, n.kids = "number", s, nil
	case "bool":
		v, err := strconv.ParseBool(strings.TrimSpace(s))
		if err != nil {
			return fmt.Errorf("%q is not true or false", s)
		}
		n.kind, n.value, n.kids = "bool", strconv.FormatBool(v), nil
	case "null":
		n.kind, n.value, n.kids = "null", "null", nil
	default:
		v, err := parseJSON([]byte(s))
		if err != nil {
			return err
		}
		key := n.key
		*n = *v
		n.key = key
	}
	return nil
}

// at is the node at a path of child indexes.
func (n *jnode) at(path []int) *jnode {
	for _, i := range path {
		if i < 0 || i >= len(n.kids) {
			return nil
		}
		n = n.kids[i]
	}
	return n
}

// get is an object's member by key, nil when it has none.
func (n *jnode) get(key string) *jnode {
	if n == nil || n.kind != "object" {
		return nil
	}
	for _, k := range n.kids {
		if k.key == key {
			return k
		}
	}
	return nil
}

// summary is a value shown in one line.
func (n *jnode) summary() string {
	switch n.kind {
	case "object":
		return fmt.Sprintf("{%d}", len(n.kids))
	case "array":
		return fmt.Sprintf("[%d]", len(n.kids))
	}
	return clip(n.value, 120)
}

// pathKey writes a path of indexes as a tree item id.
func pathKey(path []int) string {
	if len(path) == 0 {
		return "root"
	}
	parts := make([]string, len(path))
	for i, p := range path {
		parts[i] = strconv.Itoa(p)
	}
	return "n" + strings.Join(parts, ".")
}

func keyPath(id string) []int {
	if id == "root" || !strings.HasPrefix(id, "n") {
		return nil
	}
	var out []int
	for _, p := range strings.Split(id[1:], ".") {
		out = append(out, atoi(p))
	}
	return out
}
