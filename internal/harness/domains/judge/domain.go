package judge

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"

	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/harness/domains"
)

// Name is the domain's name.
const Name = "rubric-judge"

// DefaultJudge is the judge used when none is named.
const DefaultJudge = "general"

// OpenJudge is a judge by file path, or by the name of a built-in judge.
func OpenJudge(nameOrPath string) (Judge, error) {
	if nameOrPath == "" {
		nameOrPath = DefaultJudge
	}
	for _, b := range BuiltinJudges() {
		if b == nameOrPath {
			return BuiltinJudge(b)
		}
	}
	return LoadJudge(nameOrPath)
}

func caseID(folder string) (string, error) {
	f, err := LoadCase(folder)
	if err != nil {
		return "", err
	}
	return f.Case.ID, nil
}

// SharedOf is what every case shares under judge j. The judge's own step
// limit ends a run, so the run has no step limit of the harness's.
func SharedOf(j Judge) harness.Shared {
	return harness.Shared{
		Name:       Name,
		Version:    Version,
		Limits:     harness.Limits{WindowShare: j.Definition.Limits.WindowShare},
		Definition: &harness.Definition{Name: j.Definition.Name, Hash: j.Hash, Content: j.Raw},
	}
}

// Runner is the domain under judge j: a case whose items have sub-checks, or
// a judge of item scope or with chunking, runs its items in parallel child
// sessions; otherwise one machine judges the whole rubric.
func Runner(j Judge) harness.Runner {
	shared := SharedOf(j)
	d := j.Definition
	single := harness.RunnerOf(harness.Domain[State]{
		Shared: shared,
		CaseID: caseID,
		Load: func(_ context.Context, folder string) (harness.Machine[State], error) {
			f, err := LoadCase(folder)
			if err != nil {
				return nil, err
			}
			return NewMachine(d, f)
		},
		Outcome: func(r harness.RunResult[State]) any { return OutcomeOf(d, r.State) },
	})
	parallel := harness.SessionRunner(harness.SessionDomain{
		Shared: shared,
		CaseID: caseID,
		Run: func(ctx context.Context, folder string, s *harness.Session) (any, error) {
			f, err := LoadCase(folder)
			if err != nil {
				return nil, err
			}
			return RunRubricCase(ctx, d, f, s)
		},
	})
	return chooser{single: single, parallel: parallel, always: d.Scope == "item" || d.Chunking != nil}
}

type chooser struct {
	single, parallel harness.Runner
	always           bool
}

func (c chooser) Name() string                         { return c.single.Name() }
func (c chooser) Version() string                      { return c.single.Version() }
func (c chooser) Definition() harness.Definition       { return c.single.Definition() }
func (c chooser) Limits() harness.Limits               { return c.single.Limits() }
func (c chooser) CaseID(folder string) (string, error) { return c.single.CaseID(folder) }

func (c chooser) Run(ctx context.Context, folder string, d harness.Decider, o harness.CaseOptions) (harness.CaseRun, error) {
	if c.always {
		return c.parallel.Run(ctx, folder, d, o)
	}
	f, err := LoadCase(folder)
	if err != nil {
		return harness.CaseRun{}, err
	}
	for _, it := range f.Case.Items {
		if it.Checks != nil {
			return c.parallel.Run(ctx, folder, d, o)
		}
	}
	return c.single.Run(ctx, folder, d, o)
}

//go:embed examples
var examples embed.FS

// NewCase is a case skeleton with one answer file and one rubric item.
func NewCase(id string) Case {
	text := "Write your answer here."
	return Case{
		Domain:  Name,
		Schema:  CaseSchema,
		ID:      id,
		Request: "The task the answer was written for.",
		Items:   []Item{{ID: "1", Text: "The answer does what the task asks."}},
		Files: []File{{
			ID: "a1", Path: "output/answer.md", Role: RoleAnswer, Format: FormatText,
			Units: []Unit{{Label: "all", Text: text, Pages: []int{}}}, Words: 4, Pages: []Page{}, Warnings: []string{},
		}},
		Rendering: Rendering{PageSide: 1568, Programs: map[string]string{}},
	}
}

func init() {
	sub, _ := fs.Sub(examples, "examples")
	domains.Register(domains.Setup{
		Name:    Name,
		Summary: "Grade a saved answer against its task's rubric, gathering evidence from the answer and the task's documents",
		Flags:   []domains.Flag{{Name: "judge", Value: "file", Usage: "the judge file, or a built-in judge: general, general-by-item, answer-only-by-item", Default: DefaultJudge, File: true}},
		New: func(flags map[string]string) (harness.Runner, error) {
			j, err := OpenJudge(flags["judge"])
			if err != nil {
				return nil, err
			}
			return Runner(j), nil
		},
		NewCase: func(id string) json.RawMessage {
			b, _ := json.MarshalIndent(NewCase(id), "", " ")
			return b
		},
		CheckCase: func(raw json.RawMessage) error {
			var c Case
			if err := json.Unmarshal(raw, &c); err != nil {
				return err
			}
			return c.CheckCase()
		},
		Examples: sub,
	})
}
