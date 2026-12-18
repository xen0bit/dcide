package prompt

import (
	"sort"
	"strconv"
)

// ClefText is clef's render: text as given, anything else as compact JSON
// with sorted keys.
func ClefText(v any) (string, error) {
	if s, ok := v.(string); ok {
		return s, nil
	}
	return PythonJSONSorted(v)
}

// ClefOption is one of a question's options as clef lists them: its id and
// the JSON it is written as, {"description": ..., "option_id": ...}.
type ClefOption struct {
	ID, Text string
}

// clefNoul is joint_schema_model.py's default noul criteria.
var clefNoul = map[string]string{
	"true":  "The proposition is true or the answer is yes.",
	"false": "The proposition is false or the answer is no.",
}

// ClefQuestion is a question as Cloudflare's joint_schema_model.py writes
// it: its instructions (its name when it has none), and its options in the
// model's order - a noul's [true, false], a choice's sorted by name, a
// score's levels.
func ClefQuestion(q Question, name string) (string, []ClefOption, error) {
	instr := any(q.Instructions)
	crit, hasCrit := any(nil), false
	if q.Raw != nil {
		instr, _ = lookup(q.Raw, "instructions")
		crit, hasCrit = lookup(q.Raw, "criteria")
	}
	if instr == nil || instr == "" {
		instr = name
	}
	text, err := ClefText(instr)
	if err != nil {
		return "", nil, err
	}
	type pair struct {
		id   string
		desc any
	}
	var pairs []pair
	switch q.Type {
	case Noul:
		desc := map[string]any{"true": clefNoul["true"], "false": clefNoul["false"]}
		if hasCrit {
			if o, ok := members(crit); ok {
				for _, m := range o {
					desc[m.Key] = m.Value
				}
			}
		} else {
			if q.NoulYes != nil {
				desc["true"] = *q.NoulYes
			}
			if q.NoulNo != nil {
				desc["false"] = *q.NoulNo
			}
		}
		pairs = []pair{{"true", desc["true"]}, {"false", desc["false"]}}
	case Choice:
		if o, ok := members(crit); ok && hasCrit {
			for _, m := range o {
				pairs = append(pairs, pair{m.Key, m.Value})
			}
		} else {
			for _, o := range q.Options {
				var d any
				if o.Desc != nil {
					d = *o.Desc
				}
				pairs = append(pairs, pair{o.Name, d})
			}
		}
		sort.SliceStable(pairs, func(i, j int) bool { return pairs[i].id < pairs[j].id })
	default:
		levels, ok := crit.([]any)
		if !ok || !hasCrit {
			levels = make([]any, len(q.Levels))
			for i, l := range q.Levels {
				levels[i] = l
			}
		}
		for i, l := range levels {
			pairs = append(pairs, pair{strconv.Itoa(i), l})
		}
	}
	out := make([]ClefOption, len(pairs))
	for i, p := range pairs {
		sem := Object{{"option_id", p.id}}
		if p.desc != nil {
			sem = append(sem, Member{"description", p.desc})
		}
		s, err := PythonJSONSorted(sem)
		if err != nil {
			return "", nil, err
		}
		out[i] = ClefOption{ID: p.id, Text: s}
	}
	return text, out, nil
}
