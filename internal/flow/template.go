package flow

import (
	"errors"
	"fmt"
	"strings"
)

// Templates are text with expressions in it: a question that names the
// finding it is about, a report. {{expression}} writes a value;
// {{for x in list}} ... {{end}} and {{if test}} ... {{else}} ... {{end}}
// repeat and choose. A for, if, else or end alone on its line leaves no
// line behind.

// tmplNode is a piece of a template.
type tmplNode struct {
	kind string // "text", "expr", "for", "if"
	text string // the text, or the expression
	name string // a for's variable
	body []tmplNode
	alt  []tmplNode // an if's else
}

type tmplToken struct {
	tag  bool
	text string
}

// tokens splits a template at its tags. A tag ends at the }} that is not
// inside a string or an object of its expression.
func tmplTokens(s string) ([]tmplToken, error) {
	var out []tmplToken
	for {
		i := strings.Index(s, "{{")
		if i < 0 {
			if s != "" {
				out = append(out, tmplToken{text: s})
			}
			return out, nil
		}
		if i > 0 {
			out = append(out, tmplToken{text: s[:i]})
		}
		s = s[i+2:]
		end, depth, quote := -1, 0, byte(0)
		for j := 0; j < len(s); j++ {
			c := s[j]
			switch {
			case quote != 0:
				if c == '\\' && quote != '`' {
					j++
				} else if c == quote {
					quote = 0
				}
			case c == '"' || c == '\'' || c == '`':
				quote = c
			case c == '{':
				depth++
			case c == '}' && depth > 0:
				depth--
			case c == '}' && j+1 < len(s) && s[j+1] == '}':
				end = j
			}
			if end >= 0 {
				break
			}
		}
		if end < 0 {
			return nil, fmt.Errorf(`"{{%s" is never closed with }}`, clipText(s, 30))
		}
		out = append(out, tmplToken{tag: true, text: strings.TrimSpace(s[:end])})
		s = s[end+2:]
	}
}

func isTemplate(s string) bool { return strings.Contains(s, "{{") }

// tagWord is a block tag's word, and what follows it.
func tagWord(tag string) (word, rest string) {
	w, r, _ := strings.Cut(tag, " ")
	switch {
	case w == "for" || w == "if":
		return w, strings.TrimSpace(r)
	case tag == "else" || tag == "end":
		return tag, ""
	}
	return "", tag
}

func parseTemplate(s string) ([]tmplNode, error) {
	toks, err := tmplTokens(s)
	if err != nil {
		return nil, err
	}
	// A block tag alone on its line takes the line with it. Which are is
	// told from the template as written, before any is cut.
	alone := make([]bool, len(toks))
	for i, t := range toks {
		if w, _ := tagWord(t.text); !t.tag || w == "" {
			continue
		}
		starts, ends := i == 0, i+1 == len(toks)
		if i > 0 && !toks[i-1].tag {
			before := toks[i-1].text
			nl := strings.LastIndexByte(before, '\n')
			starts = (nl >= 0 || i == 1) && strings.TrimSpace(before[nl+1:]) == ""
		}
		if i+1 < len(toks) && !toks[i+1].tag {
			line, _, more := strings.Cut(toks[i+1].text, "\n")
			ends = (more || i+2 == len(toks)) && strings.TrimSpace(line) == ""
		}
		alone[i] = starts && ends
	}
	for i := range toks {
		if toks[i].tag {
			continue
		}
		if i > 0 && alone[i-1] {
			_, toks[i].text, _ = strings.Cut(toks[i].text, "\n")
		}
		if i+1 < len(toks) && alone[i+1] {
			toks[i].text = toks[i].text[:strings.LastIndexByte(toks[i].text, '\n')+1]
		}
	}
	pos := 0
	var block func(open string) ([]tmplNode, string, error)
	block = func(open string) ([]tmplNode, string, error) {
		var out []tmplNode
		for pos < len(toks) {
			t := toks[pos]
			pos++
			if !t.tag {
				if t.text != "" {
					out = append(out, tmplNode{kind: "text", text: t.text})
				}
				continue
			}
			word, rest := tagWord(t.text)
			switch word {
			case "":
				if rest == "" {
					return nil, "", errors.New("{{}} is empty")
				}
				out = append(out, tmplNode{kind: "expr", text: rest})
			case "end", "else":
				if open == "" || word == "else" && open != "if" {
					return nil, "", fmt.Errorf("{{%s}} without a {{%s}} before it", word, map[string]string{"end": "for or {{if", "else": "if"}[word])
				}
				return out, word, nil
			case "if":
				n := tmplNode{kind: "if", text: rest}
				body, by, err := block("if")
				if err != nil {
					return nil, "", err
				}
				n.body = body
				if by == "else" {
					if n.alt, _, err = block("else"); err != nil {
						return nil, "", err
					}
				}
				out = append(out, n)
			case "for":
				name, over, ok := strings.Cut(rest, " in ")
				name = strings.TrimSpace(name)
				if !ok || !validVar(name) {
					return nil, "", fmt.Errorf("{{%s}}: write {{for finding in vars.findings}}", t.text)
				}
				body, _, err := block("for")
				if err != nil {
					return nil, "", err
				}
				out = append(out, tmplNode{kind: "for", name: name, text: strings.TrimSpace(over), body: body})
			}
		}
		if open != "" {
			return nil, "", fmt.Errorf("a {{%s}} has no {{end}}", open)
		}
		return out, "", nil
	}
	nodes, _, err := block("")
	return nodes, err
}

// render is the template filled in from what a run knows.
func (e *evaluator) render(tmpl string, k facts) (string, error) {
	nodes, err := parseTemplate(tmpl)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	err = e.renderNodes(&b, nodes, k, map[string]any{})
	return b.String(), err
}

func (e *evaluator) renderNodes(b *strings.Builder, nodes []tmplNode, k facts, scope map[string]any) error {
	for _, n := range nodes {
		if b.Len() > maxText {
			return errors.New("the text it makes is too long")
		}
		if n.kind == "text" {
			b.WriteString(n.text)
			continue
		}
		v, err := e.eval(n.text, k, scope)
		if err != nil {
			return err
		}
		switch n.kind {
		case "expr":
			b.WriteString(show(v))
		case "if":
			body := n.alt
			if truthy(v) {
				body = n.body
			}
			if err := e.renderNodes(b, body, k, scope); err != nil {
				return err
			}
		case "for":
			items, err := list(v)
			if err != nil {
				return fmt.Errorf("{{for %s in %s}}: %w", n.name, clipText(n.text, 40), err)
			}
			for _, it := range items {
				if err := e.ctx.Err(); err != nil {
					return err
				}
				inner := map[string]any{n.name: it}
				for name, v := range scope {
					if name != n.name {
						inner[name] = v
					}
				}
				if err := e.renderNodes(b, n.body, k, inner); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// tmplExprs calls fn with each expression of a template, and the names its
// loops give it.
func tmplExprs(tmpl string, fn func(src string, names []string)) error {
	nodes, err := parseTemplate(tmpl)
	if err != nil {
		return err
	}
	var walk func(nodes []tmplNode, names []string)
	walk = func(nodes []tmplNode, names []string) {
		for _, n := range nodes {
			if n.kind == "text" {
				continue
			}
			fn(n.text, names)
			inner := names
			if n.kind == "for" {
				inner = append(append([]string(nil), names...), n.name)
			}
			walk(n.body, inner)
			walk(n.alt, names)
		}
	}
	walk(nodes, nil)
	return nil
}

// renameInTemplate is a template with the node from called to.
func renameInTemplate(tmpl, from, to string) string {
	toks, err := tmplTokens(tmpl)
	if err != nil {
		return tmpl
	}
	var b strings.Builder
	for _, t := range toks {
		if !t.tag {
			b.WriteString(t.text)
			continue
		}
		word, rest := tagWord(t.text)
		b.WriteString("{{")
		switch word {
		case "":
			b.WriteString(renameNode(rest, from, to))
		case "if":
			b.WriteString("if " + renameNode(rest, from, to))
		case "for":
			name, over, _ := strings.Cut(rest, " in ")
			b.WriteString("for " + name + " in " + renameNode(strings.TrimSpace(over), from, to))
		default:
			b.WriteString(word)
		}
		b.WriteString("}}")
	}
	return b.String()
}
