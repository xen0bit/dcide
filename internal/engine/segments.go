package engine

import (
	"context"
	"fmt"
	"math"
	"sort"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/input"
)

// A video read in segments (input.Segments) is asked about once a segment,
// and the answers combined, per type (after pwrq's):
//
//   - noul: .noul is the largest of the segments' - "does the video show
//     X" is "does some segment" - and the most a calibrated P(somewhere)
//     can honestly be put at without knowing how segments' errors
//     correlate: at least the largest, at most their sum. Multiplying
//     their no's as if independent turns many small false alarms into a
//     confident yes. .all is the smallest ("always"), .mean the share of
//     the video it holds for.
//   - choice: the options' probabilities averaged over segments, weighted
//     by length - what the video mostly is - and the choice read from
//     them; with multiple, each option's largest, as noul.
//   - score: the levels' probabilities averaged, read out as one answer is.
//   - text, number, date, estimates and boxes read the state, not the
//     picture: the answer of the segment most sure of one.
//
// Every combined answer carries .segments: [{start, end, ...}], each
// segment's own answer, which is when in the video something happens.

// askSegments asks req once a segment and combines the answers.
func askSegments(ctx context.Context, m Model, req d1.Request, segs *input.Segments) (*d1.Response, error) {
	var answers []map[string]any
	out := &d1.Response{}
	for k := range segs.Len() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		media, err := segs.Media(k, req.Media)
		if err != nil {
			return nil, &InputError{err}
		}
		r := req
		r.Media = media
		resp, err := m.Ask(ctx, r)
		if err != nil {
			return nil, fmt.Errorf("%s, the segment from %.1fs to %.1fs: %w", segs.Name, segs.Starts[k], segs.Ends[k], err)
		}
		answers = append(answers, resp.Answers)
		out.InputTokens += resp.InputTokens
		out.Seconds += resp.Seconds
	}
	out.Answers = combineSegments(answers, segs.Starts, segs.Ends, req.Answer.ScoreReadout)
	return out, nil
}

// combineSegments combines each question's answers over the segments.
func combineSegments(answers []map[string]any, starts, ends []float64, readout string) map[string]any {
	out := map[string]any{}
	if len(answers) == 0 {
		return out
	}
	weight := make([]float64, len(starts))
	total := 0.0
	for k := range starts {
		weight[k] = ends[k] - starts[k]
		total += weight[k]
	}
	for k := range weight {
		weight[k] /= total
	}
	for id := range answers[0] {
		per := make([]map[string]any, len(answers))
		for k, a := range answers {
			per[k], _ = a[id].(map[string]any)
		}
		out[id] = combineOne(per, starts, ends, weight, readout)
	}
	return out
}

func combineOne(per []map[string]any, starts, ends, weight []float64, readout string) map[string]any {
	segments := make([]any, len(per))
	timeline := func(k int, fields ...string) map[string]any {
		s := map[string]any{"start": starts[k], "end": ends[k]}
		for _, f := range fields {
			s[f] = per[k][f]
		}
		return s
	}
	kind, _ := per[0]["type"].(string)
	switch {
	case kind == prompt.Noul:
		hi, lo, mean := 0.0, 1.0, 0.0
		for k, a := range per {
			p := num(a["noul"])
			hi, lo = math.Max(hi, p), math.Min(lo, p)
			mean += weight[k] * p
			segments[k] = timeline(k, "noul")
		}
		return map[string]any{"type": kind, "noul": hi, "all": lo, "mean": mean, "segments": segments}

	case kind == prompt.Choice && per[0]["choices"] != nil:
		probs := map[string]any{}
		var chosen []any
		for _, name := range probNames(per[0]["probabilities"]) {
			hi := 0.0
			for _, a := range per {
				ps, _ := a["probabilities"].(map[string]any)
				hi = math.Max(hi, num(ps[name]))
			}
			probs[name] = hi
			if hi >= 0.5 {
				chosen = append(chosen, name)
			}
		}
		for k := range per {
			segments[k] = timeline(k, "choices")
		}
		return map[string]any{"type": kind, "choices": nonNil(chosen), "probabilities": probs, "segments": segments}

	case kind == prompt.Choice:
		probs := map[string]any{}
		best, bestP := "", -1.0
		for _, name := range probNames(per[0]["probabilities"]) {
			mean := 0.0
			for k, a := range per {
				ps, _ := a["probabilities"].(map[string]any)
				mean += weight[k] * num(ps[name])
			}
			probs[name] = mean
			if mean > bestP {
				best, bestP = name, mean
			}
		}
		for k := range per {
			segments[k] = timeline(k, "choice", "confidence")
		}
		return map[string]any{"type": kind, "choice": best, "confidence": bestP, "probabilities": probs, "segments": segments}

	case kind == prompt.Score:
		levels := probNames(per[0]["probabilities"])
		sort.Slice(levels, func(i, j int) bool { return atoi(levels[i]) < atoi(levels[j]) })
		dist := make([]float64, len(levels))
		probs := map[string]any{}
		for i, l := range levels {
			for k, a := range per {
				ps, _ := a["probabilities"].(map[string]any)
				dist[i] += weight[k] * num(ps[l])
			}
			probs[l] = dist[i]
		}
		conf := 0.0
		for _, p := range dist {
			conf = math.Max(conf, p)
		}
		for k := range per {
			segments[k] = timeline(k, "score")
		}
		return map[string]any{"type": kind, "score": prompt.ScoreOf(dist, readout), "confidence": conf,
			"probabilities": probs, "legend": per[0]["legend"], "segments": segments}
	}

	// A read: the surest segment's answer.
	best, bestP := 0, -1.0
	for k, a := range per {
		p := num(a["found"])
		if _, ok := a["found"]; !ok {
			p = num(a["confidence"])
		}
		if p > bestP {
			best, bestP = k, p
		}
		s := map[string]any{"start": starts[k], "end": ends[k]}
		for f, v := range a {
			if f != "type" {
				s[f] = v
			}
		}
		segments[k] = s
	}
	out := map[string]any{}
	for f, v := range per[best] {
		out[f] = v
	}
	out["segments"] = segments
	return out
}

func num(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	}
	return 0
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

func probNames(v any) []string {
	m, _ := v.(map[string]any)
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func nonNil(v []any) []any {
	if v == nil {
		return []any{}
	}
	return v
}
