package judge

import (
	"context"
	"fmt"
	"maps"
	"sort"
	"strconv"

	"github.com/xen0bit/dcide/internal/harness"
)

// Version is the version of this domain's code; a run records the judge
// apart, as its definition and hash.
const Version = "0.8.0"

type evidenceText struct {
	Source string `json:"source"`
	Text   string `json:"text"`
}

// FitEvidence cuts the longest evidence first until it fits room tokens at
// cpt; a cut text says how much it lost.
func FitEvidence(ev []evidenceText, room int, cpt float64) []evidenceText {
	over := harness.EstimateTokens(ev, cpt) - room
	if over <= 0 {
		return ev
	}
	excess := int(float64(over) * cpt)
	idx := make([]int, len(ev))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return textLen(ev[idx[a]].Text) > textLen(ev[idx[b]].Text) })
	cuts := map[int]int{}
	for _, i := range idx {
		if excess <= 0 {
			break
		}
		cut := min(textLen(ev[i].Text), excess+80)
		cuts[i] = cut
		excess -= cut
	}
	out := make([]evidenceText, len(ev))
	for i, e := range ev {
		cut, ok := cuts[i]
		if !ok {
			out[i] = e
			continue
		}
		kept := runeSlice(e.Text, 0, max(0, textLen(e.Text)-cut))
		out[i] = evidenceText{Source: e.Source, Text: kept + "\n[cut: " + strconv.Itoa(cut) + " characters left out to fit the window]"}
	}
	return out
}

func texts(s State) []evidenceText {
	out := make([]evidenceText, len(s.Evidence))
	for i, e := range s.Evidence {
		out[i] = evidenceText{e.Source, e.Text}
	}
	return out
}

func readStatus(f *File, read map[int]bool) string {
	switch {
	case len(read) == 0:
		return "no"
	case len(read) >= len(f.Units):
		return "all"
	}
	return strconv.Itoa(len(read)) + " of " + strconv.Itoa(len(f.Units)) + " parts"
}

type pass struct {
	focus    *Case
	pick     harness.Picking[State]
	checks   harness.Questions
	checking func(State) bool
}

func passOver(d Definition, focus *Case) pass {
	choices, transition := harness.JoinTypes(
		harness.Bind(readType(focus)),
		harness.Bind(lookType(focus)),
		harness.Bind(searchType(focus, SearchTerms(focus))),
		harness.Bind(countType(focus)),
		harness.Bind(changesType(focus)),
		harness.Bind(compareType(focus)),
		harness.Bind(stopType(d.Texts.Stop)),
	)
	pk := harness.Picking[State]{Spec: harness.PickSpec[State]{
		Instructions: d.Texts.Gather + " " + d.Texts.Choose,
		Limit:        d.Limits.Choices,
		Choices:      choices,
		Transition: func(ctx context.Context, s State, c harness.Choice) (State, error) {
			next, err := transition(ctx, s, c)
			if err != nil {
				return s, err
			}
			next.Steps = s.Steps + 1
			next.Gathered = next.Gathered || next.Steps >= d.Limits.Steps
			return next, nil
		},
	}}
	var checks harness.Questions
	for _, it := range focus.Items {
		checks = append(checks, ItemQuestions(d, it)...)
	}
	onlyStop := func(s State) bool {
		cs, err := choices(s)
		if err != nil {
			return false
		}
		for _, c := range cs {
			if c.Type != TypeStop {
				return false
			}
		}
		return true
	}
	return pass{focus: focus, pick: pk, checks: checks, checking: func(s State) bool {
		return s.Gathered || s.Steps >= d.Limits.Steps || onlyStop(s)
	}}
}

// Machine is the state machine of one case under a judge. A pass gathers
// evidence, one pick a state, until the model stops, the judge's step limit
// or nothing is left but stop; one step then asks the judge's questions about
// the pass's items. Item scope makes one pass for each item, each from the
// answer opened afresh.
type Machine struct {
	def    Definition
	folder Folder
	c      *Case
	passes []pass
}

// NewMachine is the machine of folder under d.
func NewMachine(d Definition, folder Folder) (*Machine, error) {
	c := folder.Case
	if d.Documents != nil && !*d.Documents {
		c.Files = answerFiles(c.Files)
	}
	m := &Machine{def: d, folder: folder, c: &c}
	if d.Scope == "item" {
		for _, it := range c.Items {
			fc := c
			fc.Items = []Item{it}
			m.passes = append(m.passes, passOver(d, &fc))
		}
	} else {
		m.passes = []pass{passOver(d, &c)}
	}
	if len(m.passes) == 0 {
		return nil, fmt.Errorf("case %s has no rubric items", c.ID)
	}
	return m, nil
}

func answerFiles(fs []File) []File {
	var out []File
	for _, f := range fs {
		if f.Role == RoleAnswer {
			out = append(out, f)
		}
	}
	return out
}

func (m *Machine) opened(n int) State {
	s := OpenAnswer(m.c)
	if m.def.Scope == "item" {
		s.Pass = &n
	}
	return s
}

func (m *Machine) passOf(s State) pass {
	if s.Pass != nil && *s.Pass < len(m.passes) {
		return m.passes[*s.Pass]
	}
	return m.passes[0]
}

func (m *Machine) finished(s State) bool {
	return s.Checks != nil && (s.Pass == nil || *s.Pass >= len(m.passes))
}

// Initial opens the answer.
func (m *Machine) Initial(context.Context) (State, error) { return m.opened(0), nil }

// Questions are a pick while gathering, then the checks.
func (m *Machine) Questions(s State) (harness.Questions, error) {
	if m.finished(s) {
		return nil, nil
	}
	p := m.passOf(s)
	if p.checking(s) {
		return p.checks, nil
	}
	return p.pick.Questions(s)
}

// Transition gathers, or keeps the checks' answers and moves to the next pass.
func (m *Machine) Transition(ctx context.Context, s State, a harness.Answers, _ *harness.Session) (State, error) {
	p := m.passOf(s)
	if !p.checking(s) {
		return p.pick.Transition(ctx, s, a)
	}
	checks := maps.Clone(s.Checks)
	if checks == nil {
		checks = map[string]float64{}
	}
	for id, ans := range a {
		if ans.Type == harness.TypeBool {
			checks[id] = ans.Probability
		}
	}
	if s.Pass == nil {
		s.Checks = checks
		return s, nil
	}
	next := *s.Pass + 1
	if next < len(m.passes) {
		ns := m.opened(next)
		ns.Checks = checks
		return ns, nil
	}
	s.Checks = checks
	s.Pass = &next
	return s, nil
}

// View is the pass's items and files while gathering, and the evidence with
// the checking stage and rules for the checks.
func (m *Machine) View(_ context.Context, s State, tokens int, cpt float64) (harness.View, error) {
	p := m.passOf(s)
	t := m.def.Texts
	var obj harness.Object
	ev := texts(s)
	if p.checking(s) {
		head := harness.Object{}.With("request", p.focus.Request)
		tail := harness.Object{}.With("process", t.Process).With("stage", t.Check).With("rules", t.Rules)
		room := tokens - harness.EstimateTokens(concat(head, tail), cpt)
		obj = concat(head.With("evidence", FitEvidence(ev, room, cpt)), tail)
	} else {
		read := readParts(s)
		type fileView struct {
			Path   string `json:"path"`
			Role   string `json:"role"`
			Format string `json:"format"`
			Words  int    `json:"words"`
			Pages  int    `json:"pages"`
			Read   string `json:"read"`
		}
		files := []fileView{}
		for i := range p.focus.Files {
			f := &p.focus.Files[i]
			files = append(files, fileView{f.Path, f.Role, f.Format, f.Words, len(f.Pages), readStatus(f, read[f.ID])})
		}
		steps := []string{}
		for _, e := range s.Evidence {
			steps = append(steps, e.Source)
		}
		type rubricView struct {
			ID        string `json:"id"`
			Criterion string `json:"criterion"`
		}
		rubric := []rubricView{}
		for _, it := range p.focus.Items {
			rubric = append(rubric, rubricView{it.ID, it.Text})
		}
		head := harness.Object{}.With("process", t.Process).With("stage", t.Gather).With("request", p.focus.Request).With("files", files).With("steps_taken", steps)
		tail := harness.Object{}.With("rubric", rubric)
		room := tokens - harness.EstimateTokens(concat(head, tail), cpt)
		obj = concat(head.With("evidence", FitEvidence(ev, room, cpt)), tail)
	}
	v := harness.View{State: obj}
	for _, e := range s.Evidence {
		if e.Image == nil {
			continue
		}
		im, err := m.folder.Image(*e.Image)
		if err != nil {
			return v, err
		}
		v.Images = append(v.Images, im)
	}
	return v, nil
}

func concat(a, b harness.Object) harness.Object {
	out := append(harness.Object{}, a...)
	return append(out, b...)
}

// Outcome is each item's probability of passing; nil verdicts when the run
// ended before the checks.
type Outcome struct {
	Verdicts map[string]float64            `json:"verdicts"`
	Checks   map[string]map[string]float64 `json:"checks,omitempty"`
}

// OutcomeOf is a single-machine run's outcome.
func OutcomeOf(d Definition, s State) Outcome {
	if s.Checks == nil {
		return Outcome{}
	}
	return Outcome{Verdicts: VerdictsFrom(d, s.Checks)}
}
