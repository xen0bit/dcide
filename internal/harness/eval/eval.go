// Package eval scores, compares, reports on and exports the runs of the
// harness: a run against its eval set's expected outcomes (or a judge's
// labels), the calibration of the probabilities it gave, several runs side
// by side, a run as Markdown or HTML, its requests as training data, and
// what a run would cost before it starts.
package eval

import (
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/xen0bit/dcide/internal/harness/domains/judge"
	"github.com/xen0bit/dcide/internal/harness/runs"
)

// CaseScore is one case of a run, scored.
type CaseScore struct {
	Case        string          `json:"case"`
	Ended       string          `json:"ended"`
	Failure     string          `json:"failure,omitempty"`
	Steps       int             `json:"steps"`
	Requests    int             `json:"requests"`
	InputTokens int             `json:"inputTokens"`
	Cost        float64         `json:"cost"`
	Seconds     float64         `json:"seconds"`
	Outcome     json.RawMessage `json:"outcome,omitempty"`
	Expected    json.RawMessage `json:"expected,omitempty"`
	// Match says the outcome holds what is expected; nil when nothing is.
	Match *bool `json:"match,omitempty"`
	// Mismatches are the expected paths the outcome got wrong.
	Mismatches []string `json:"mismatches,omitempty"`
}

// FieldScore is how often one expected path was right, and what the run
// gave for each expected value.
type FieldScore struct {
	Right int `json:"right"`
	All   int `json:"all"`
	// Confusion counts actual values by expected value.
	Confusion map[string]map[string]int `json:"confusion"`
}

// Report is a run, scored.
type Report struct {
	Run        string                 `json:"run"`
	Record     *runs.Record           `json:"record"`
	Cases      []CaseScore            `json:"cases"`
	Totals     runs.Totals            `json:"totals"`
	Scored     int                    `json:"scored"`
	Matched    int                    `json:"matched"`
	Accuracy   *float64               `json:"accuracy,omitempty"`
	Fields     map[string]*FieldScore `json:"fields,omitempty"`
	Judge      *judge.Report          `json:"judge,omitempty"`
	Calibrated *Calibration           `json:"calibration,omitempty"`
}

// Evaluate scores a run folder; set may be nil, and then only totals and
// each case's ending are reported.
func Evaluate(out string, set *runs.Set) (Report, error) {
	rec, err := runs.ReadRecord(out)
	if err != nil {
		return Report{}, err
	}
	results, err := runs.ReadResults(out)
	if err != nil {
		return Report{}, err
	}
	r := Report{Run: out, Record: rec, Fields: map[string]*FieldScore{}}
	var points []Point
	for _, res := range results {
		cs := CaseScore{Case: res.Case, Steps: res.Steps, Outcome: res.Outcome}
		switch {
		case res.Thrown != nil:
			cs.Ended, cs.Failure = "thrown", *res.Thrown
		case res.Ended != nil:
			cs.Ended = string(*res.Ended)
		}
		if res.Failed() {
			cs.Failure = res.Failure()
			r.Totals.Failed++
		}
		reqs, err := runs.ReadRequests(runs.CaseFiles(out, res.Case).Folder)
		if err != nil {
			return Report{}, err
		}
		cs.Requests = len(reqs)
		for _, q := range reqs {
			if u := q.Result.Usage; u != nil {
				cs.InputTokens += u.Input
				cs.Cost += u.Cost.Total
				r.Totals.Usage = r.Totals.Usage.Add(*u)
			}
			cs.Seconds += q.Result.Milliseconds / 1000
		}
		r.Totals.Cases++
		r.Totals.Requests += cs.Requests
		r.Totals.Seconds += cs.Seconds
		if set != nil {
			if exp, ok := set.Expected[res.Case]; ok {
				cs.Expected = exp
				var e, a any
				_ = json.Unmarshal(exp, &e)
				if len(res.Outcome) > 0 {
					_ = json.Unmarshal(res.Outcome, &a)
				}
				var miss []string
				compare(e, a, "", r.Fields, &miss, &points)
				ok := len(miss) == 0
				cs.Match, cs.Mismatches = &ok, miss
				r.Scored++
				if ok {
					r.Matched++
				}
			}
		}
		r.Cases = append(r.Cases, cs)
	}
	if r.Scored > 0 {
		a := float64(r.Matched) / float64(r.Scored)
		r.Accuracy = &a
	}
	if set != nil && set.LabelsPath() != "" && rec.Domain == judge.Name {
		jr, err := judge.ScoreRun(out, set)
		if err != nil {
			return Report{}, err
		}
		r.Judge = &jr
		points = append(points, judgePoints(results, set)...)
	}
	if len(points) > 0 {
		c := Calibrate(points, 10)
		r.Calibrated = &c
	}
	if len(r.Fields) == 0 {
		r.Fields = nil
	}
	return r, nil
}

func judgePoints(results []runs.CaseResult, set *runs.Set) []Point {
	labels, err := judge.ReadLabels(set.LabelsPath())
	if err != nil {
		return nil
	}
	byCase := map[string]map[string]float64{}
	for _, r := range results {
		byCase[r.Case] = judge.VerdictsOf(r)
	}
	var out []Point
	for _, l := range labels {
		v := byCase[l.ID]
		if v == nil {
			continue
		}
		for _, it := range l.Items {
			if p, ok := v[it.ID]; ok {
				out = append(out, Point{P: p, Y: it.Pass})
			}
		}
	}
	return out
}

func valueText(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'g', 6, 64)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// compare checks that actual holds expected, recording each leaf path.
func compare(e, a any, path string, fields map[string]*FieldScore, miss *[]string, points *[]Point) {
	if eo, ok := e.(map[string]any); ok {
		ao, _ := a.(map[string]any)
		keys := make([]string, 0, len(eo))
		for k := range eo {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			p := k
			if path != "" {
				p = path + "." + k
			}
			var av any
			if ao != nil {
				av = ao[k]
			}
			compare(eo[k], av, p, fields, miss, points)
		}
		return
	}
	fs := fields[path]
	if fs == nil {
		fs = &FieldScore{Confusion: map[string]map[string]int{}}
		fields[path] = fs
	}
	right := false
	actual := a
	if eb, ok := e.(bool); ok {
		if p, ok := a.(float64); ok && p >= 0 && p <= 1 {
			*points = append(*points, Point{P: p, Y: eb})
			actual = p >= 0.5
		}
	}
	switch ev := e.(type) {
	case float64:
		av, ok := actual.(float64)
		right = ok && math.Abs(av-ev) <= 1e-9*math.Max(1, math.Abs(ev))
	default:
		eb, _ := json.Marshal(e)
		ab, _ := json.Marshal(actual)
		right = string(eb) == string(ab)
	}
	fs.All++
	if right {
		fs.Right++
	} else {
		*miss = append(*miss, path)
	}
	et := valueText(e)
	if fs.Confusion[et] == nil {
		fs.Confusion[et] = map[string]int{}
	}
	fs.Confusion[et][valueText(actual)]++
}

// Point is one probability and what was true.
type Point struct {
	P float64
	Y bool
}

// Bin is one bin of a reliability table.
type Bin struct {
	From, To  float64
	N         int
	MeanP     float64
	Frequency float64
}

// Threshold is the accuracy of calling yes at or over At.
type Threshold struct {
	At       float64 `json:"at"`
	Accuracy float64 `json:"accuracy"`
}

// Calibration says how well probabilities match what was true.
type Calibration struct {
	N          int         `json:"n"`
	Brier      float64     `json:"brier"`
	ECE        float64     `json:"ece"`
	LogLoss    float64     `json:"logLoss"`
	Bins       []Bin       `json:"bins"`
	Thresholds []Threshold `json:"thresholds"`
	Best       Threshold   `json:"best"`
}

// Calibrate measures points in bins equal bins.
func Calibrate(points []Point, bins int) Calibration {
	c := Calibration{N: len(points)}
	if len(points) == 0 || bins <= 0 {
		return c
	}
	sums := make([]struct {
		n    int
		p, y float64
	}, bins)
	for _, pt := range points {
		y := 0.0
		if pt.Y {
			y = 1
		}
		c.Brier += (pt.P - y) * (pt.P - y)
		p := math.Min(math.Max(pt.P, 1e-6), 1-1e-6)
		c.LogLoss -= y*math.Log(p) + (1-y)*math.Log(1-p)
		i := min(bins-1, int(pt.P*float64(bins)))
		i = max(0, i)
		sums[i].n++
		sums[i].p += pt.P
		sums[i].y += y
	}
	n := float64(len(points))
	c.Brier /= n
	c.LogLoss /= n
	for i, s := range sums {
		b := Bin{From: float64(i) / float64(bins), To: float64(i+1) / float64(bins), N: s.n}
		if s.n > 0 {
			b.MeanP, b.Frequency = s.p/float64(s.n), s.y/float64(s.n)
			c.ECE += float64(s.n) / n * math.Abs(b.MeanP-b.Frequency)
		}
		c.Bins = append(c.Bins, b)
	}
	for t := 1; t <= 9; t++ {
		at := float64(t) / 10
		right := 0
		for _, pt := range points {
			if (pt.P >= at) == pt.Y {
				right++
			}
		}
		th := Threshold{At: at, Accuracy: float64(right) / n}
		c.Thresholds = append(c.Thresholds, th)
		if th.Accuracy > c.Best.Accuracy {
			c.Best = th
		}
	}
	return c
}

func pct(v float64) string { return strconv.FormatFloat(v*100, 'f', 1, 64) + "%" }

// Text is the report for a terminal.
func (r Report) Text() string {
	var b strings.Builder
	if r.Record != nil {
		fmt.Fprintf(&b, "%s: %s %s, %s, model %s\n", r.Run, r.Record.Domain, r.Record.Version, r.Record.Definition.Name, r.Record.Model)
	}
	t := r.Totals
	fmt.Fprintf(&b, "%d cases, %d failed, %d requests, %d input tokens, $%.4f, %.1f s of model time\n", t.Cases, t.Failed, t.Requests, t.Usage.Input, t.Usage.Cost.Total, t.Seconds)
	if r.Accuracy != nil {
		fmt.Fprintf(&b, "Expected outcomes: %d of %d right (%s)\n", r.Matched, r.Scored, pct(*r.Accuracy))
		for _, p := range sortedFields(r.Fields) {
			f := r.Fields[p]
			fmt.Fprintf(&b, "  %s: %d of %d right\n", p, f.Right, f.All)
		}
	}
	if r.Judge != nil {
		b.WriteString(r.Judge.Text() + "\n")
	}
	if c := r.Calibrated; c != nil {
		fmt.Fprintf(&b, "Calibration over %d probabilities: Brier %.3f, ECE %.3f, log loss %.3f; best threshold %.1f (%s right)\n", c.N, c.Brier, c.ECE, c.LogLoss, c.Best.At, pct(c.Best.Accuracy))
	}
	for _, cs := range r.Cases {
		mark := ""
		if cs.Match != nil {
			if *cs.Match {
				mark = " ✓"
			} else {
				mark = " ✗ " + strings.Join(cs.Mismatches, ", ")
			}
		}
		line := fmt.Sprintf("  %s: %s after %d steps, %d requests%s", cs.Case, cs.Ended, cs.Steps, cs.Requests, mark)
		if cs.Failure != "" {
			line += " (" + cs.Failure + ")"
		}
		b.WriteString(line + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func sortedFields(m map[string]*FieldScore) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Comparison is several runs side by side.
type Comparison struct {
	Reports []Report `json:"reports"`
	// Differ are the cases whose outcomes differ between runs.
	Differ []string `json:"differ"`
}

// Compare evaluates each run against set (nil for none) and finds the
// cases whose outcomes differ.
func Compare(folders []string, set *runs.Set) (Comparison, error) {
	var c Comparison
	outcomes := map[string]map[string]string{}
	for _, f := range folders {
		r, err := Evaluate(f, set)
		if err != nil {
			return c, err
		}
		c.Reports = append(c.Reports, r)
		for _, cs := range r.Cases {
			if outcomes[cs.Case] == nil {
				outcomes[cs.Case] = map[string]string{}
			}
			outcomes[cs.Case][f] = string(cs.Outcome)
		}
	}
	for id, by := range outcomes {
		seen := map[string]bool{}
		for _, o := range by {
			seen[o] = true
		}
		if len(seen) > 1 || len(by) < len(folders) {
			c.Differ = append(c.Differ, id)
		}
	}
	sort.Strings(c.Differ)
	return c, nil
}

// Text is the comparison as a table for a terminal.
func (c Comparison) Text() string {
	var b strings.Builder
	b.WriteString("run\tmodel\tcases\tfailed\trequests\tinput tokens\tcost\tright\n")
	for _, r := range c.Reports {
		model, right := "-", "-"
		if r.Record != nil {
			model = r.Record.Model
		}
		if r.Accuracy != nil {
			right = pct(*r.Accuracy)
		} else if r.Judge != nil && r.Judge.ItemMetrics != nil {
			right = pct(r.Judge.ItemMetrics.Accuracy) + " of items"
		}
		t := r.Totals
		fmt.Fprintf(&b, "%s\t%s\t%d\t%d\t%d\t%d\t$%.4f\t%s\n", filepath.Base(r.Run), model, t.Cases, t.Failed, t.Requests, t.Usage.Input, t.Usage.Cost.Total, right)
	}
	if len(c.Differ) > 0 {
		b.WriteString("Outcomes differ on: " + strings.Join(c.Differ, ", ") + "\n")
	} else if len(c.Reports) > 1 {
		b.WriteString("Every case has the same outcome in every run.\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

