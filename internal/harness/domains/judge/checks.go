package judge

import (
	"context"
	"fmt"
	"math"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/xen0bit/dcide/internal/harness"
)

// ChunkUnit is one piece of text a sub-check reads.
type ChunkUnit struct {
	Source string
	Text   string
}

func stripPrefix(p string) string {
	for _, pre := range []string{"output/", "documents/"} {
		if strings.HasPrefix(p, pre) {
			return p[len(pre):]
		}
	}
	return p
}

func stemOf(name string) string {
	if i := strings.LastIndex(name, "."); i > 0 {
		name = name[:i]
	}
	return strings.ToLower(name)
}

// VisibleFiles are the files a judge sees.
func VisibleFiles(d Definition, files []File) []File {
	if d.Documents != nil && !*d.Documents {
		return answerFiles(files)
	}
	return append([]File(nil), files...)
}

func fileMatches(f File, wanted string) bool {
	target := strings.ToLower(wanted)
	rel := strings.ToLower(stripPrefix(f.Path))
	base := strings.ToLower(path.Base(f.Path))
	if strings.ToLower(f.Path) == target || rel == target || base == target {
		return true
	}
	return stemOf(base) == stemOf(path.Base(wanted))
}

// SelectFiles are the files that wanted names; all of them for nil.
func SelectFiles(files []File, wanted []string) []File {
	if wanted == nil {
		return append([]File(nil), files...)
	}
	var out []File
	for _, f := range files {
		for _, w := range wanted {
			if fileMatches(f, w) {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

// PartUnits are the units of a part of files: text, comments or formatting.
func PartUnits(files []File, part string) []ChunkUnit {
	var out []ChunkUnit
	for _, f := range files {
		switch part {
		case PartComments:
			for i, c := range f.Comments {
				if strings.TrimSpace(c) != "" {
					out = append(out, ChunkUnit{f.Path + " comment " + strconv.Itoa(i+1), c})
				}
			}
		case PartFormatting:
			if f.Formatting != nil && strings.TrimSpace(*f.Formatting) != "" {
				out = append(out, ChunkUnit{f.Path + " formatting", *f.Formatting})
			}
		default:
			for _, u := range f.Units {
				out = append(out, ChunkUnit{f.Path + " (" + u.Label + ")", u.Text})
			}
		}
	}
	return out
}

func chunkEnd(units []ChunkUnit, start, maxChars int) int {
	end, size := start, 0
	for end < len(units) {
		n := textLen(units[end].Text)
		if end > start && size+n > maxChars {
			break
		}
		size += n
		end++
	}
	return end
}

// ChunkUnits groups units into chunks of at most maxChars characters,
// carrying overlap trailing units onto the next chunk.
func ChunkUnits(units []ChunkUnit, maxChars, overlap int) [][]ChunkUnit {
	var chunks [][]ChunkUnit
	for start := 0; start < len(units); {
		end := chunkEnd(units, start, maxChars)
		chunks = append(chunks, units[start:end])
		if end >= len(units) {
			break
		}
		ov := min(overlap, end-start-1)
		cand := end - ov
		if ov > 0 && chunkEnd(units, cand, maxChars) > end {
			start = cand
		} else {
			start = end
		}
	}
	return chunks
}

// directState is a one-step sub-check's state.
type directState struct {
	Probability *float64 `json:"probability"`
}

type directMachine struct {
	def      Definition
	request  string
	check    Check
	evidence []ChunkUnit
}

func (m directMachine) Initial(context.Context) (directState, error) { return directState{}, nil }

func (m directMachine) Questions(s directState) (harness.Questions, error) {
	if s.Probability != nil {
		return nil, nil
	}
	return harness.Questions{{ID: m.check.ID, Question: harness.BoolQuestion(m.check.Instructions, m.check.Yes, m.check.No)}}, nil
}

func (m directMachine) Transition(_ context.Context, _ directState, a harness.Answers, _ *harness.Session) (directState, error) {
	p := 0.0
	if ans, ok := a[m.check.ID]; ok && ans.Type == harness.TypeBool {
		p = ans.Probability
	}
	return directState{Probability: &p}, nil
}

func (m directMachine) View(_ context.Context, _ directState, tokens int, cpt float64) (harness.View, error) {
	head := harness.Object{}.With("request", m.request)
	tail := harness.Object{}.With("process", m.def.Texts.Process).With("stage", m.def.Texts.Check).With("rules", m.def.Texts.Rules)
	room := tokens - harness.EstimateTokens(concat(head, tail), cpt)
	ev := make([]evidenceText, len(m.evidence))
	for i, u := range m.evidence {
		ev[i] = evidenceText{u.Source, u.Text}
	}
	return harness.View{State: concat(head.With("evidence", FitEvidence(ev, room, cpt)), tail)}, nil
}

type runCtx struct {
	def     Definition
	folder  Folder
	session *harness.Session
}

func (r runCtx) chunked(ctx context.Context, it Item, c Check, units []ChunkUnit) (float64, error) {
	if len(units) == 0 {
		return 0, nil
	}
	maxChars, overlap := math.MaxInt, 1
	if r.def.Chunking != nil {
		maxChars = r.def.Chunking.MaxChars
		if r.def.Chunking.OverlapUnits != nil {
			overlap = *r.def.Chunking.OverlapUnits
		}
	}
	chunks := ChunkUnits(units, maxChars, overlap)
	probs := make([]float64, len(chunks))
	works := make([]func() error, len(chunks))
	for i, ch := range chunks {
		name := it.ID + "__" + c.ID
		if len(chunks) > 1 {
			name += "__c" + strconv.Itoa(i+1)
		}
		works[i] = func() error {
			res, err := harness.RunChild(ctx, r.session, name, harness.Machine[directState](directMachine{r.def, r.folder.Case.Request, c, ch}), nil)
			if err != nil {
				return err
			}
			if res.State.Probability != nil {
				probs[i] = *res.State.Probability
			}
			return nil
		}
	}
	if err := harness.Parallel(works...); err != nil {
		return 0, err
	}
	best := probs[0]
	for _, p := range probs[1:] {
		best = max(best, p)
	}
	return best, nil
}

func (r runCtx) exploring(ctx context.Context, it Item, c Check, files []File) (float64, error) {
	d := r.def
	d.Scope = "rubric"
	d.Questions = []Question{{ID: "check", Counts: "for", Instructions: c.Instructions + " ({item})", Yes: c.Yes, No: c.No}}
	f := r.folder
	f.Case.Items = []Item{{ID: it.ID, Category: it.Category, Text: c.Instructions}}
	f.Case.Files = files
	m, err := NewMachine(d, f)
	if err != nil {
		return 0, err
	}
	res, err := harness.RunChild[State](ctx, r.session, it.ID+"__"+c.ID, m, nil)
	if err != nil {
		return 0, err
	}
	return res.State.Checks[it.ID+"/check"], nil
}

func (r runCtx) itemCheck(ctx context.Context, it Item, c Check, available []File) (float64, error) {
	scoped := SelectFiles(available, c.Files)
	if c.Files != nil && len(scoped) == 0 {
		return 0, nil
	}
	part := c.Part
	if part == "" {
		part = PartText
	}
	if part != PartText || r.def.Chunking != nil {
		return r.chunked(ctx, it, c, PartUnits(scoped, part))
	}
	return r.exploring(ctx, it, c, scoped)
}

type itemResult struct {
	verdict *float64
	checks  map[string]float64
}

func (r runCtx) checkedItem(ctx context.Context, it Item, available []File) (itemResult, error) {
	threshold := 0.5
	if r.def.Threshold != nil {
		threshold = *r.def.Threshold
	}
	byID := map[string]Check{}
	var ids []string
	for _, c := range it.Checks {
		byID[c.ID] = c
		ids = append(ids, c.ID)
	}
	rule := harness.Rule{Kind: harness.RuleAll}
	if it.Rule != nil {
		rule = *it.Rule
	} else {
		for _, id := range ids {
			rule.Of = append(rule.Of, harness.Rule{Kind: harness.RuleLeaf, Leaf: id})
		}
	}
	var mu sync.Mutex
	scores := map[string]float64{}
	passed, err := harness.EvaluateRule(ctx, rule, func(ctx context.Context, id string) (bool, error) {
		c, ok := byID[id]
		if !ok {
			return false, fmt.Errorf("item %s rule references unknown check %q", it.ID, id)
		}
		p, err := r.itemCheck(ctx, it, c, available)
		if err != nil {
			return false, err
		}
		mu.Lock()
		scores[id] = p
		mu.Unlock()
		return p >= threshold, nil
	})
	if err != nil {
		return itemResult{}, err
	}
	v := 0.0
	if passed {
		v = 1
	}
	return itemResult{verdict: &v, checks: scores}, nil
}

func (r runCtx) proseItem(ctx context.Context, it Item, available []File) (itemResult, error) {
	d := r.def
	d.Scope = "rubric"
	f := r.folder
	f.Case.Items = []Item{it}
	f.Case.Files = available
	m, err := NewMachine(d, f)
	if err != nil {
		return itemResult{}, err
	}
	res, err := harness.RunChild[State](ctx, r.session, it.ID, m, nil)
	if err != nil {
		return itemResult{}, err
	}
	if res.State.Checks == nil {
		return itemResult{}, nil
	}
	v := Combine(r.def, it.ID, res.State.Checks)
	return itemResult{verdict: &v}, nil
}

// RunRubricCase runs every item of folder at once through session: items
// with checks through their rule, one child session a check; plain items
// in one exploring child session each.
func RunRubricCase(ctx context.Context, d Definition, folder Folder, session *harness.Session) (Outcome, error) {
	r := runCtx{d, folder, session}
	available := VisibleFiles(d, folder.Case.Files)
	items := folder.Case.Items
	results := make([]itemResult, len(items))
	works := make([]func() error, len(items))
	for i, it := range items {
		works[i] = func() error {
			var err error
			if it.Checks == nil {
				results[i], err = r.proseItem(ctx, it, available)
			} else {
				results[i], err = r.checkedItem(ctx, it, available)
			}
			return err
		}
	}
	if err := harness.Parallel(works...); err != nil {
		return Outcome{}, err
	}
	out := Outcome{}
	verdicts := map[string]float64{}
	failed := false
	for i, it := range items {
		if results[i].verdict == nil {
			failed = true
		} else {
			verdicts[it.ID] = *results[i].verdict
		}
		if results[i].checks != nil {
			if out.Checks == nil {
				out.Checks = map[string]map[string]float64{}
			}
			out.Checks[it.ID] = results[i].checks
		}
	}
	if !failed {
		out.Verdicts = verdicts
	}
	return out, nil
}
