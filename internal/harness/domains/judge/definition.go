package judge

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/xen0bit/dcide/internal/harness"
)

// Question is one question asked about every rubric item; {item} in its
// instructions becomes the item's label and text.
type Question struct {
	ID           string `json:"id"`
	Counts       string `json:"counts"`
	Instructions string `json:"instructions"`
	Yes          string `json:"yes"`
	No           string `json:"no"`
}

// Chunking groups a file's units for item sub-checks.
type Chunking struct {
	MaxChars     int  `json:"maxChars"`
	OverlapUnits *int `json:"overlapUnits,omitempty"`
}

// JudgeLimits bound gathering.
type JudgeLimits struct {
	Steps       int     `json:"steps"`
	Choices     int     `json:"choices"`
	WindowShare float64 `json:"windowShare"`
}

// Texts tell the model what the task is and how to judge it.
type Texts struct {
	Process string `json:"process"`
	Gather  string `json:"gather"`
	Choose  string `json:"choose"`
	Stop    string `json:"stop"`
	Check   string `json:"check"`
	Rules   string `json:"rules"`
}

// Definition is a judge file.
type Definition struct {
	Name      string      `json:"name"`
	Domain    string      `json:"domain"`
	Scope     string      `json:"scope,omitempty"`
	Documents *bool       `json:"documents,omitempty"`
	Chunking  *Chunking   `json:"chunking,omitempty"`
	Threshold *float64    `json:"threshold,omitempty"`
	Limits    JudgeLimits `json:"limits"`
	Texts     Texts       `json:"texts"`
	Questions []Question  `json:"questions"`
}

var questionIDRE = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// Check reports what is wrong with a judge file.
func (d Definition) Check() error {
	if d.Name == "" {
		return errors.New("a judge has a name")
	}
	if d.Domain != "rubric-judge" {
		return fmt.Errorf(`a judge's domain is "rubric-judge", not %q`, d.Domain)
	}
	switch d.Scope {
	case "", "rubric", "item":
	default:
		return fmt.Errorf("a judge's scope is rubric or item, not %q", d.Scope)
	}
	if d.Chunking != nil {
		if d.Chunking.MaxChars <= 0 {
			return errors.New("chunking's maxChars is a positive whole number")
		}
		if d.Chunking.OverlapUnits != nil && *d.Chunking.OverlapUnits < 0 {
			return errors.New("chunking's overlapUnits is at least 0")
		}
	}
	if d.Threshold != nil && (*d.Threshold < 0 || *d.Threshold > 1) {
		return errors.New("the threshold is from 0 to 1")
	}
	l := d.Limits
	if l.Steps <= 0 || l.Choices < 2 || l.WindowShare <= 0 || l.WindowShare > 1 {
		return errors.New("a judge's limits are steps (at least 1), choices (at least 2) and windowShare (above 0, at most 1)")
	}
	t := d.Texts
	for name, v := range map[string]string{"process": t.Process, "gather": t.Gather, "choose": t.Choose, "stop": t.Stop, "check": t.Check, "rules": t.Rules} {
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("the judge's text %s is empty", name)
		}
	}
	if len(d.Questions) == 0 {
		return errors.New("a judge asks at least one question")
	}
	seen := map[string]bool{}
	for _, q := range d.Questions {
		if !questionIDRE.MatchString(q.ID) {
			return fmt.Errorf("a question's id is lower case letters, digits and dashes, not %q", q.ID)
		}
		if seen[q.ID] {
			return errors.New("question ids must differ")
		}
		seen[q.ID] = true
		if q.Counts != "for" && q.Counts != "against" {
			return fmt.Errorf("question %s counts for or against, not %q", q.ID, q.Counts)
		}
		if !strings.Contains(q.Instructions, "{item}") {
			return fmt.Errorf("question %s's instructions hold {item}", q.ID)
		}
		if q.Yes == "" || q.No == "" {
			return fmt.Errorf("question %s has yes and no", q.ID)
		}
	}
	return nil
}

// Judge is a judge file with the hash that names it.
type Judge struct {
	Definition Definition
	Raw        json.RawMessage
	Hash       string
}

// ParseJudge reads a judge file's bytes strictly.
func ParseJudge(b []byte) (Judge, error) {
	var d Definition
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return Judge{}, err
	}
	if err := d.Check(); err != nil {
		return Judge{}, err
	}
	def, err := harness.DefinitionOf(d.Name, json.RawMessage(b))
	if err != nil {
		return Judge{}, err
	}
	return Judge{Definition: d, Raw: def.Content, Hash: def.Hash}, nil
}

// LoadJudge reads a judge file.
func LoadJudge(path string) (Judge, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Judge{}, err
	}
	j, err := ParseJudge(b)
	if err != nil {
		return Judge{}, fmt.Errorf("%s: %w", path, err)
	}
	return j, nil
}

//go:embed judges/*.json
var judgeFiles embed.FS

// BuiltinJudges are the judges that come with the domain, by name.
func BuiltinJudges() []string {
	ents, _ := judgeFiles.ReadDir("judges")
	var out []string
	for _, e := range ents {
		out = append(out, strings.TrimSuffix(e.Name(), ".json"))
	}
	return out
}

// BuiltinJudge is a judge that comes with the domain.
func BuiltinJudge(name string) (Judge, error) {
	b, err := judgeFiles.ReadFile("judges/" + name + ".json")
	if err != nil {
		return Judge{}, fmt.Errorf("no built-in judge %q; there are %s", name, strings.Join(BuiltinJudges(), ", "))
	}
	return ParseJudge(b)
}

// ItemLabel is an item as a question names it.
func ItemLabel(it Item) string {
	cat := ""
	if it.Category != nil {
		cat = " (" + *it.Category + ")"
	}
	return fmt.Sprintf("Rubric item %s%s:\n%s", it.ID, cat, it.Text)
}

// ItemQuestions are the judge's questions about one item.
func ItemQuestions(d Definition, it Item) harness.Questions {
	var qs harness.Questions
	for _, q := range d.Questions {
		qs = append(qs, harness.Named{ID: it.ID + "/" + q.ID, Question: harness.BoolQuestion(strings.Replace(q.Instructions, "{item}", ItemLabel(it), 1), q.Yes, q.No)})
	}
	return qs
}

// Combine is an item's probability of passing: the smallest of P(yes) for
// the questions that count for it and 1 - P(yes) for those against. A
// check without an answer counts as a no.
func Combine(d Definition, item string, checks map[string]float64) float64 {
	p := 1.0
	for _, q := range d.Questions {
		yes := checks[item+"/"+q.ID]
		part := yes
		if q.Counts == "against" {
			part = 1 - yes
		}
		p = min(p, part)
	}
	return p
}

// VerdictsFrom are each item's probability of passing.
func VerdictsFrom(d Definition, checks map[string]float64) map[string]float64 {
	items := map[string]bool{}
	for id := range checks {
		if i := strings.LastIndex(id, "/"); i >= 0 {
			items[id[:i]] = true
		}
	}
	out := map[string]float64{}
	for it := range items {
		out[it] = Combine(d, it, checks)
	}
	return out
}
