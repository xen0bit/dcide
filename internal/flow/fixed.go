package flow

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/engine"
)

// Answers written by hand, for testing what a flow does with them without a
// model. Each is a full answer object, or in short: true, false or P(yes);
// an option, or {"option": probability}; a level; a number; text, a date;
// null for a read that finds nothing.

// fixedAnswers are the answers to qs that fixed gives the turn'th time
// (from 0) the node is asked.
func fixedAnswers(qs []prompt.Named, fixed any, turn int) (json.RawMessage, error) {
	if l, ok := fixed.([]any); ok {
		if len(l) == 0 {
			return nil, errors.New("the fixed answers are an empty list")
		}
		if turn >= len(l) {
			return nil, fmt.Errorf("it is asked a time more than the %d there are fixed answers for", len(l))
		}
		fixed = l[turn]
	}
	m, ok := fixed.(map[string]any)
	if !ok {
		return nil, errors.New("fixed answers are an object of question to answer, or a list of them")
	}
	res := &engine.Result{Answers: map[string]any{}}
	for _, q := range qs {
		v, ok := m[q.Name]
		if !ok {
			return nil, fmt.Errorf("there is no fixed answer to %s (every question of a node is answered, or none)", q.Name)
		}
		a, err := fixedAnswer(q.Question, v)
		if err != nil {
			return nil, fmt.Errorf("the fixed answer to %s: %w", q.Name, err)
		}
		res.Names = append(res.Names, q.Name)
		res.Answers[q.Name] = a
	}
	for name := range m {
		if !slices.Contains(res.Names, name) {
			return nil, fmt.Errorf("there is a fixed answer to %q, which it does not ask", name)
		}
	}
	return normalize(res)
}

func fixedAnswer(q prompt.Question, v any) (map[string]any, error) {
	if m, ok := v.(map[string]any); ok && m["type"] != nil {
		if m["type"] != q.Type {
			return nil, fmt.Errorf("it is a %v answer to a %s question", m["type"], q.Type)
		}
		return m, nil
	}
	switch q.Type {
	case prompt.Noul:
		p, ok := toNum(v)
		if b, isBool := v.(bool); isBool {
			ok, p = true, 0
			if b {
				p = 1
			}
		}
		if s, isText := v.(string); isText && (s == "yes" || s == "no") {
			ok, p = true, 0
			if s == "yes" {
				p = 1
			}
		}
		if !ok || p < 0 || p > 1 {
			return nil, errors.New("a yes or no is true, false, or the probability of yes")
		}
		return map[string]any{"type": prompt.Noul, "noul": p}, nil
	case prompt.Choice:
		var names []string
		for _, o := range q.Options {
			names = append(names, o.Name)
		}
		if q.Multiple {
			l, ok := v.([]any)
			if !ok {
				return nil, errors.New("a choice of several is a list of options")
			}
			ps := map[string]any{}
			for _, n := range names {
				ps[n] = 0.0
			}
			for _, x := range l {
				s, _ := x.(string)
				if !slices.Contains(names, s) {
					return nil, fmt.Errorf("%q is none of %s", show(x), strings.Join(names, ", "))
				}
				ps[s] = 1.0
			}
			return map[string]any{"type": prompt.Choice, "choices": l, "probabilities": ps}, nil
		}
		best, ps, err := shares(v, names)
		if err != nil {
			return nil, err
		}
		return map[string]any{"type": prompt.Choice, "choice": names[best], "confidence": ps[best], "probabilities": named(names, ps)}, nil
	case prompt.Score:
		if n, ok := toNum(v); ok {
			if n != float64(int(n)) || n < 0 || int(n) >= len(q.Levels) {
				return nil, fmt.Errorf("the levels are 0 to %d", len(q.Levels)-1)
			}
			v = q.Levels[int(n)]
		}
		best, ps, err := shares(v, q.Levels)
		if err != nil {
			return nil, err
		}
		idx, legend := make([]string, len(q.Levels)), map[string]any{}
		for i, l := range q.Levels {
			idx[i] = strconv.Itoa(i)
			legend[idx[i]] = l
		}
		return map[string]any{"type": prompt.Score, "score": float64(best), "confidence": ps[best], "probabilities": named(idx, ps), "legend": legend}, nil
	case prompt.Number:
		if n, ok := toNum(v); ok || v == nil {
			var unit any
			if q.Unit != nil {
				unit = *q.Unit
			}
			if q.Estimate != nil {
				if v == nil {
					return nil, errors.New("an estimate is a number")
				}
				return map[string]any{"type": prompt.Number, "number": n, "interval": []any{n, n}, "unit": unit}, nil
			}
			a := read(prompt.Number, v)
			a["unit"] = unit
			if v != nil {
				a["text"] = show(v)
			}
			return a, nil
		}
		return nil, errors.New("a number is a number, or null when it is not there")
	case prompt.Text, prompt.Date:
		if m, ok := v.(map[string]any); ok && m[q.Type] != nil { // {"text", "lines"}
			a := read(q.Type, m[q.Type])
			for k, x := range m {
				a[k] = x
			}
			return a, nil
		}
		if _, ok := v.(string); !ok && v != nil {
			return nil, fmt.Errorf(`a %s is text, {%q: ..., "lines": [from, to]}, or null when it is not there`, q.Type, q.Type)
		}
		return read(q.Type, v), nil
	}
	return nil, fmt.Errorf(`write a %s answer whole, with its "type"`, q.Type)
}

func read(typ string, v any) map[string]any {
	found := 1.0
	if v == nil {
		found = 0
	}
	a := map[string]any{"type": typ, typ: v, "span": nil, "found": found}
	if typ != prompt.Text {
		a["text"] = v
	}
	return a
}

// shares are the probabilities of names that v gives: all to the one it
// names, or as an object says, what is left split among the rest.
func shares(v any, names []string) (best int, ps []float64, err error) {
	ps = make([]float64, len(names))
	if s, ok := v.(string); ok {
		i := slices.Index(names, s)
		if i < 0 {
			return 0, nil, fmt.Errorf("%q is none of %s", s, strings.Join(names, ", "))
		}
		ps[i] = 1
		return i, ps, nil
	}
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return 0, nil, fmt.Errorf("name one of %s, or give their probabilities", strings.Join(names, ", "))
	}
	sum := 0.0
	for k, x := range m {
		i := slices.Index(names, k)
		p, ok := toNum(x)
		if i < 0 || !ok || p < 0 {
			return 0, nil, fmt.Errorf("%q: %s is no probability of one of %s", k, show(x), strings.Join(names, ", "))
		}
		ps[i] = p
		sum += p
	}
	if sum > 1.0001 {
		return 0, nil, fmt.Errorf("the probabilities add up to %s", num(sum))
	}
	if rest := len(names) - len(m); rest > 0 {
		for i, n := range names {
			if _, given := m[n]; !given {
				ps[i] = max(0, 1-sum) / float64(rest)
			}
		}
	}
	for i := range ps {
		if ps[i] > ps[best] {
			best = i
		}
	}
	return best, ps, nil
}

func named(names []string, ps []float64) map[string]any {
	out := map[string]any{}
	for i, n := range names {
		out[n] = ps[i]
	}
	return out
}
