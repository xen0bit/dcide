package judge

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/xen0bit/dcide/internal/harness/runs"
)

// Label is the expected verdict of every item of one case.
type Label struct {
	ID    string `json:"id"`
	Items []struct {
		ID   string `json:"id"`
		Pass bool   `json:"pass"`
	} `json:"items"`
}

// ReadLabels reads a labels file of JSON lines.
func ReadLabels(path string) ([]Label, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []Label
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var l Label
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, n, err)
		}
		if l.ID == "" {
			return nil, fmt.Errorf("%s:%d: a label has an id", path, n)
		}
		out = append(out, l)
	}
	return out, sc.Err()
}

// Metrics compare a judge's verdicts with labels.
type Metrics struct {
	N                int      `json:"n"`
	Accuracy         float64  `json:"accuracy"`
	BalancedAccuracy float64  `json:"balancedAccuracy"`
	Kappa            *float64 `json:"kappa"`
	JudgePass        float64  `json:"judgePass"`
	LabelPass        float64  `json:"labelPass"`
	FalsePasses      int      `json:"falsePasses"`
	FalseFails       int      `json:"falseFails"`
}

// Report is a run scored against labels.
type Report struct {
	Answers                    int                `json:"answers"`
	ValidAnswers               int                `json:"validAnswers"`
	Invalid                    []string           `json:"invalid"`
	Items                      int                `json:"items"`
	ItemAgreementOverScheduled float64            `json:"itemAgreementOverScheduled"`
	ItemMetrics                *Metrics           `json:"itemMetrics"`
	AnswerMetrics              *Metrics           `json:"answerMetrics"`
	ByCategory                 map[string]float64 `json:"byCategory"`
}

type judgedPair struct{ judge, label bool }

// MetricsOf are the metrics of (judge, label) pairs; nil for none.
func MetricsOf(pairs []judgedPair) *Metrics {
	n := len(pairs)
	if n == 0 {
		return nil
	}
	var tp, fp, fn, tn int
	for _, p := range pairs {
		switch {
		case p.judge && p.label:
			tp++
		case p.judge:
			fp++
		case p.label:
			fn++
		default:
			tn++
		}
	}
	fN := float64(n)
	acc := float64(tp+tn) / fN
	expected := (float64((tp+fp)*(tp+fn)) + float64((fn+tn)*(fp+tn))) / (fN * fN)
	recall, spec := 0.0, 0.0
	if tp+fn > 0 {
		recall = float64(tp) / float64(tp+fn)
	}
	if tn+fp > 0 {
		spec = float64(tn) / float64(tn+fp)
	}
	m := &Metrics{N: n, Accuracy: acc, BalancedAccuracy: (recall + spec) / 2, JudgePass: float64(tp+fp) / fN, LabelPass: float64(tp+fn) / fN, FalsePasses: fp, FalseFails: fn}
	if expected != 1 {
		k := (acc - expected) / (1 - expected)
		m.Kappa = &k
	}
	return m
}

func passes(v map[string]float64, id string) bool {
	p, ok := v[id]
	return ok && p >= 0.5
}

// Score scores verdicts (nil for a case without any) against labels;
// categories map "case/item" to the item's category.
func Score(labels []Label, verdicts map[string]map[string]float64, categories map[string]string) Report {
	r := Report{Answers: len(labels), Invalid: []string{}, ByCategory: map[string]float64{}}
	var itemPairs, answerPairs []judgedPair
	type tally struct{ right, all int }
	tallies := map[string]*tally{}
	for _, l := range labels {
		r.Items += len(l.Items)
		v := verdicts[l.ID]
		if v == nil {
			r.Invalid = append(r.Invalid, l.ID)
			continue
		}
		r.ValidAnswers++
		allJudge, allLabel := true, true
		for _, it := range l.Items {
			j := passes(v, it.ID)
			itemPairs = append(itemPairs, judgedPair{j, it.Pass})
			allJudge = allJudge && j
			allLabel = allLabel && it.Pass
			cat := categories[l.ID+"/"+it.ID]
			if cat == "" {
				cat = "unknown"
			}
			t := tallies[cat]
			if t == nil {
				t = &tally{}
				tallies[cat] = t
			}
			t.all++
			if j == it.Pass {
				t.right++
			}
		}
		answerPairs = append(answerPairs, judgedPair{allJudge, allLabel})
	}
	right := 0
	for _, p := range itemPairs {
		if p.judge == p.label {
			right++
		}
	}
	if r.Items > 0 {
		r.ItemAgreementOverScheduled = float64(right) / float64(r.Items)
	}
	r.ItemMetrics = MetricsOf(itemPairs)
	r.AnswerMetrics = MetricsOf(answerPairs)
	for c, t := range tallies {
		r.ByCategory[c] = float64(t.right) / float64(t.all)
	}
	return r
}

func percent(v float64) string { return strconv.FormatFloat(v*100, 'f', 1, 64) + "%" }

func kappaText(k *float64) string {
	if k == nil {
		return "n/a"
	}
	return strconv.FormatFloat(*k, 'f', 2, 64)
}

// Text is the report as lines for a person.
func (r Report) Text() string {
	lines := []string{
		fmt.Sprintf("Answers: %d valid of %d; items: %d", r.ValidAnswers, r.Answers, r.Items),
		"Items right over all scheduled items: " + percent(r.ItemAgreementOverScheduled),
	}
	if m := r.ItemMetrics; m != nil {
		lines = append(lines,
			fmt.Sprintf("Item accuracy %s, kappa %s, judge pass %s, label pass %s", percent(m.Accuracy), kappaText(m.Kappa), percent(m.JudgePass), percent(m.LabelPass)),
			fmt.Sprintf("False passes %d, false fails %d", m.FalsePasses, m.FalseFails))
	}
	if m := r.AnswerMetrics; m != nil {
		lines = append(lines, "Whole answers right: "+percent(m.Accuracy))
	}
	if len(r.ByCategory) > 0 {
		var cats []string
		for c := range r.ByCategory {
			cats = append(cats, c)
		}
		sort.Strings(cats)
		for i, c := range cats {
			cats[i] = c + " " + percent(r.ByCategory[c])
		}
		lines = append(lines, "By category: "+strings.Join(cats, ", "))
	}
	if len(r.Invalid) > 0 {
		lines = append(lines, "Invalid: "+strings.Join(r.Invalid, ", "))
	}
	return strings.Join(lines, "\n")
}

// VerdictsOf is a result's verdicts, nil when it got none.
func VerdictsOf(res runs.CaseResult) map[string]float64 {
	var o Outcome
	if len(res.Outcome) == 0 || json.Unmarshal(res.Outcome, &o) != nil {
		return nil
	}
	return o.Verdicts
}

func categoriesOf(set *runs.Set) map[string]string {
	out := map[string]string{}
	for _, folder := range set.Folders {
		f, err := LoadCase(folder)
		if err != nil {
			continue
		}
		for _, it := range f.Case.Items {
			c := "unknown"
			if it.Category != nil {
				c = *it.Category
			}
			out[f.Case.ID+"/"+it.ID] = c
		}
	}
	return out
}

func labelsOf(set *runs.Set) ([]Label, error) {
	p := set.LabelsPath()
	if p == "" {
		return nil, fmt.Errorf("%s names no labels file", set.File)
	}
	return ReadLabels(p)
}

func scheduled(labels []Label, ids map[string]bool) []Label {
	var out []Label
	for _, l := range labels {
		if ids[l.ID] {
			out = append(out, l)
		}
	}
	return out
}

// ScoreRun scores a run folder against its set's labels, on every case the
// set schedules.
func ScoreRun(out string, set *runs.Set) (Report, error) {
	labels, err := labelsOf(set)
	if err != nil {
		return Report{}, err
	}
	results, err := runs.ReadResults(out)
	if err != nil {
		return Report{}, err
	}
	v := map[string]map[string]float64{}
	for _, r := range results {
		v[r.Case] = VerdictsOf(r)
	}
	ids := map[string]bool{}
	for _, id := range set.IDs {
		ids[id] = true
	}
	return Score(scheduled(labels, ids), v, categoriesOf(set)), nil
}

// ComparedRun is one run in a comparison.
type ComparedRun struct {
	Run         string   `json:"run"`
	Definition  string   `json:"definition"`
	Model       string   `json:"model"`
	Report      Report   `json:"report"`
	Requests    *int     `json:"requests"`
	InputTokens *int     `json:"inputTokens"`
	Cost        *float64 `json:"cost"`
}

// CompareRuns scores several runs on the cases of the set that every run
// answered.
func CompareRuns(folders []string, set *runs.Set) ([]ComparedRun, string, error) {
	labels, err := labelsOf(set)
	if err != nil {
		return nil, "", err
	}
	categories := categoriesOf(set)
	common := map[string]bool{}
	for _, id := range set.IDs {
		common[id] = true
	}
	type loaded struct {
		folder string
		rec    *runs.Record
		v      map[string]map[string]float64
	}
	var all []loaded
	for _, f := range folders {
		rec, err := runs.ReadRecord(f)
		if err != nil {
			return nil, "", err
		}
		results, err := runs.ReadResults(f)
		if err != nil {
			return nil, "", err
		}
		v := map[string]map[string]float64{}
		for _, r := range results {
			if vs := VerdictsOf(r); vs != nil {
				v[r.Case] = vs
			}
		}
		for id := range common {
			if v[id] == nil {
				delete(common, id)
			}
		}
		all = append(all, loaded{f, rec, v})
	}
	var out []ComparedRun
	lines := []string{fmt.Sprintf("%d cases that every run answered", len(common))}
	for _, l := range all {
		hash := l.rec.Definition.Hash
		if len(hash) > 12 {
			hash = hash[:12]
		}
		c := ComparedRun{Run: filepath.ToSlash(l.folder), Definition: l.rec.Definition.Name + "@" + hash, Model: l.rec.Model, Report: Score(scheduled(labels, common), l.v, categories)}
		cost := "-"
		if t := l.rec.Totals; t != nil {
			req, in, usd := t.Requests, t.Usage.Input, t.Usage.Cost.Total
			c.Requests, c.InputTokens, c.Cost = &req, &in, &usd
			cost = "$" + strconv.FormatFloat(usd, 'f', 4, 64)
		}
		out = append(out, c)
		lines = append(lines, c.Run+": "+c.Definition+", "+c.Model)
		usage := fmt.Sprintf("%s requests, %s input tokens, %s", intOr(c.Requests), intOr(c.InputTokens), cost)
		if m := c.Report.ItemMetrics; m == nil {
			lines = append(lines, "  no answered items; "+usage)
		} else {
			k := "-"
			if m.Kappa != nil {
				k = kappaText(m.Kappa)
			}
			lines = append(lines, fmt.Sprintf("  items right %s, kappa %s, false passes %d, false fails %d; %s", percent(m.Accuracy), k, m.FalsePasses, m.FalseFails, usage))
		}
	}
	return out, strings.Join(lines, "\n"), nil
}

func intOr(p *int) string {
	if p == nil {
		return "-"
	}
	return strconv.Itoa(*p)
}
