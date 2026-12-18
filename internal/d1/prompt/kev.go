package prompt

import (
	"strings"
	"unicode"
)

// KevText renders a state, instructions or a criterion as kev's
// kev.api.render flattens them: text as given; an object as "key: value"
// lines, a nested object or list indented under its key; a list as "- "
// items. Booleans are Python's True and False, numbers as Python prints them.
func KevText(v any) (string, error) { return kevRender(v, 0) }

func kevRender(v any, indent int) (string, error) {
	pad := strings.Repeat("  ", indent)
	switch x := v.(type) {
	case nil:
		return "", nil
	case string:
		return x, nil
	case bool:
		if x {
			return "True", nil
		}
		return "False", nil
	case []any:
		lines := make([]string, len(x))
		for i, e := range x {
			s, ok := e.(string)
			if !ok {
				r, err := kevRender(e, indent+1)
				if err != nil {
					return "", err
				}
				s = strings.TrimLeftFunc(r, unicode.IsSpace)
			}
			lines[i] = pad + "- " + s
		}
		return strings.Join(lines, "\n"), nil
	}
	if o, ok := members(v); ok {
		lines := make([]string, len(o))
		for i, m := range o {
			_, isList := m.Value.([]any)
			_, isObject := members(m.Value)
			if isList || isObject {
				r, err := kevRender(m.Value, indent+1)
				if err != nil {
					return "", err
				}
				lines[i] = pad + m.Key + ":\n" + r
			} else {
				r, err := kevRender(m.Value, 0)
				if err != nil {
					return "", err
				}
				lines[i] = pad + m.Key + ": " + r
			}
		}
		return strings.Join(lines, "\n"), nil
	}
	return PythonJSON(v, -1) // a number, as Python's str writes it
}

// kevOption is kev.api.option_text: "name", or "name: description".
func kevOption(name string, desc any) (string, error) {
	if desc == nil || desc == "" {
		return name, nil
	}
	d, err := KevText(desc)
	if err != nil {
		return "", err
	}
	return name + ": " + d, nil
}

// KevQuestion is a question as kev.api.to_record writes it: its
// instructions and its options' texts, a noul's as [no, yes].
func KevQuestion(q Question) (string, []string, error) {
	instr := any(q.Instructions)
	crit, hasCrit := any(nil), false
	if q.Raw != nil {
		instr, _ = lookup(q.Raw, "instructions")
		crit, hasCrit = lookup(q.Raw, "criteria")
	}
	text, err := KevText(instr)
	if err != nil {
		return "", nil, err
	}
	var opts []string
	add := func(name string, desc any) error {
		o, err := kevOption(name, desc)
		opts = append(opts, o)
		return err
	}
	switch q.Type {
	case Noul:
		var no, yes any
		if hasCrit {
			no, _ = lookup(crit, "false")
			yes, _ = lookup(crit, "true")
		} else {
			if q.NoulNo != nil {
				no = *q.NoulNo
			}
			if q.NoulYes != nil {
				yes = *q.NoulYes
			}
		}
		if err := add("no", no); err != nil {
			return "", nil, err
		}
		if err := add("yes", yes); err != nil {
			return "", nil, err
		}
	case Choice:
		if o, ok := members(crit); ok && hasCrit {
			for _, m := range o {
				if err := add(m.Key, m.Value); err != nil {
					return "", nil, err
				}
			}
			break
		}
		for _, o := range q.Options {
			var d any
			if o.Desc != nil {
				d = *o.Desc
			}
			if err := add(o.Name, d); err != nil {
				return "", nil, err
			}
		}
	default:
		levels, ok := crit.([]any)
		if !ok || !hasCrit {
			levels = make([]any, len(q.Levels))
			for i, l := range q.Levels {
				levels[i] = l
			}
		}
		for _, l := range levels {
			s, err := KevText(l)
			if err != nil {
				return "", nil, err
			}
			opts = append(opts, s)
		}
	}
	return text, opts, nil
}
