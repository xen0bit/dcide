// Package deciders are the decision models a harness run can ask: dcide's
// own model (loaded here or in the daemon), a System One API over HTTP
// (TypeSafe, llama-server, another dcide), a person, and fakes for tests
// and dry runs.
package deciders

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"

	"github.com/xen0bit/dcide/internal/harness"
)

// SchemaOf is the questions as the System One API and dcide's --schema take
// them: a bool is a "noul".
func SchemaOf(qs harness.Questions) (json.RawMessage, error) {
	o := harness.Object{}
	for _, n := range qs {
		q := n.Question
		var v any
		switch q.Type {
		case harness.TypeBool:
			v = harness.Object{}.With("type", "noul").With("instructions", q.Instructions).
				With("criteria", harness.Object{}.With("true", q.True).With("false", q.False))
		case harness.TypeChoice:
			c := harness.Object{}
			for _, l := range q.Labels {
				c = c.With(l.Label, l.Text)
			}
			v = harness.Object{}.With("type", "choice").With("instructions", q.Instructions).With("criteria", c)
		case harness.TypeScore:
			v = harness.Object{}.With("type", "score").With("instructions", q.Instructions).With("criteria", q.Levels)
		default:
			return nil, fmt.Errorf("question %s: a %s question", n.ID, q.Type)
		}
		o = o.With(n.ID, v)
	}
	return json.Marshal(o)
}

// ParseAnswers reads a System One API's answers object (or dcide's) as the
// harness's answers to qs: a "noul" is a bool, and a score's level is the
// probability-weighted mean of the levels' indices.
func ParseAnswers(qs harness.Questions, raw json.RawMessage) (harness.Answers, error) {
	var all map[string]map[string]any
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, fmt.Errorf("the answers: %w", err)
	}
	out := harness.Answers{}
	for _, n := range qs {
		a, ok := all[n.ID]
		if !ok {
			continue
		}
		ans, err := parseAnswer(n.Question, a)
		if err != nil {
			return nil, fmt.Errorf("the answer to %s: %w", n.ID, err)
		}
		out[n.ID] = ans
	}
	return out, nil
}

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case int:
		return float64(x), true
	case string:
		f, err := strconv.ParseFloat(x, 64)
		return f, err == nil
	}
	return 0, false
}

func probsOf(v any) map[string]float64 {
	m, _ := v.(map[string]any)
	out := map[string]float64{}
	for k, x := range m {
		if f, ok := num(x); ok {
			out[k] = f
		}
	}
	return out
}

func parseAnswer(q harness.Question, a map[string]any) (harness.Answer, error) {
	switch q.Type {
	case harness.TypeBool:
		for _, k := range []string{"noul", "probability", "bool", "p"} {
			if p, ok := num(a[k]); ok {
				return harness.BoolAnswer(p), nil
			}
		}
		return harness.Answer{}, fmt.Errorf("a yes-or-no answer without its probability: %v", a)
	case harness.TypeChoice:
		c, _ := a["choice"].(string)
		probs := probsOf(a["probabilities"])
		if c == "" {
			best := -1.0
			for k, p := range probs {
				if p > best || p == best && k < c {
					best, c = p, k
				}
			}
		}
		if c == "" {
			return harness.Answer{}, fmt.Errorf("a choice answer without its choice: %v", a)
		}
		conf, ok := num(a["confidence"])
		if !ok {
			conf = probs[c]
		}
		return harness.Answer{Type: harness.TypeChoice, Choice: c, Probabilities: probs, Confidence: conf}, nil
	case harness.TypeScore:
		probs := probsOf(a["probabilities"])
		score, ok := num(a["score"])
		if len(probs) > 0 {
			// The mean level, from the distribution, whatever the readout.
			mean, sum := 0.0, 0.0
			for k, p := range probs {
				i, err := strconv.Atoi(k)
				if err != nil {
					continue
				}
				mean += float64(i) * p
				sum += p
			}
			if sum > 0 {
				score, ok = mean/sum, true
			}
		}
		if !ok {
			return harness.Answer{}, fmt.Errorf("a score answer without its score: %v", a)
		}
		conf, ok := num(a["confidence"])
		if !ok {
			conf = 0
			for _, p := range probs {
				conf = math.Max(conf, p)
			}
		}
		return harness.ScoreAnswer(score, conf), nil
	}
	return harness.Answer{}, fmt.Errorf("a %s question", q.Type)
}
