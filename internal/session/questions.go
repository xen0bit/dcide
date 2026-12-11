package session

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/xen0bit/dcide/internal/d1/prompt"
)

// QuestionSpec is one question as a form or the flags built it, before
// prompt checks it. Its fields are the keys of the d1 question schema, in
// the order the schema lists them, so a question built here and the same
// question written as JSON reach prompt.ParseQuestion as the same object.
type QuestionSpec struct {
	Name     string // "" is named by its place: q1, q2, ...
	From     string // what made it, for errors: a flag, or "question 2"
	Type     string
	Text     string
	Options  prompt.Object // choice: name -> description (nil: the name)
	Levels   []string      // score, lowest first
	IfYes    *string       // noul criteria
	IfNo     *string
	Multiple bool
	Unit     *string
	Range    []any // estimate: [low, high]
	Step     any
	Max      any
}

// Object is the spec as a d1 question.
func (s *QuestionSpec) Object() prompt.Object {
	o := prompt.Object{{Key: "type", Value: s.Type}, {Key: "instructions", Value: s.Text}}
	switch {
	case s.Options != nil:
		o = append(o, prompt.Member{Key: "criteria", Value: s.Options})
	case s.Levels != nil:
		levels := make([]any, len(s.Levels))
		for i, l := range s.Levels {
			levels[i] = l
		}
		o = append(o, prompt.Member{Key: "criteria", Value: levels})
	case s.IfYes != nil || s.IfNo != nil:
		var c prompt.Object
		if s.IfYes != nil {
			c = append(c, prompt.Member{Key: "true", Value: *s.IfYes})
		}
		if s.IfNo != nil {
			c = append(c, prompt.Member{Key: "false", Value: *s.IfNo})
		}
		o = append(o, prompt.Member{Key: "criteria", Value: c})
	}
	if s.Multiple {
		o = append(o, prompt.Member{Key: "multiple", Value: true})
	}
	if s.Unit != nil {
		o = append(o, prompt.Member{Key: "unit", Value: *s.Unit})
	}
	if s.Range != nil {
		o = append(o, prompt.Member{Key: "range", Value: s.Range})
	}
	if s.Step != nil {
		o = append(o, prompt.Member{Key: "step", Value: s.Step})
	}
	if s.Max != nil {
		o = append(o, prompt.Member{Key: "max", Value: s.Max})
	}
	return o
}

// Check is the spec checked on its own, as a form shows it beside the
// question: prompt's error, or nil.
func (s *QuestionSpec) Check() error {
	_, err := prompt.ParseQuestion(s.Object())
	return err
}

// BuildQuestions checks every question - the specs', then the schema's -
// and names the unnamed ones q1, q2, ... by their place. It also returns
// them as one d1 question object, name to question in order, which is what
// a daemon is sent: each question exactly as it was written, checked again
// there.
func BuildQuestions(specs []*QuestionSpec, sc *Schema) ([]prompt.Named, prompt.Object, error) {
	if sc == nil {
		sc = &Schema{}
	}
	out := make([]prompt.Named, 0, len(specs)+len(sc.Named))
	obj := make(prompt.Object, 0, len(specs)+len(sc.Named))
	seen := map[string]bool{}
	for _, n := range sc.Named {
		seen[n.Name] = true
	}
	for i, s := range specs {
		o := s.Object()
		q, err := prompt.ParseQuestion(o)
		if err != nil {
			return nil, nil, fmt.Errorf("%s %q: %w", s.From, s.Text, err)
		}
		name := s.Name
		if name == "" {
			name = "q" + strconv.Itoa(i+1)
		}
		if seen[name] {
			return nil, nil, fmt.Errorf("two questions are named %q", name)
		}
		seen[name] = true
		out = append(out, prompt.Named{Name: name, Question: q})
		obj = append(obj, prompt.Member{Key: name, Value: o})
	}
	return append(out, sc.Named...), append(obj, sc.Object...), nil
}

// Schema is questions written as d1 / TypeSafe JSON, checked and as
// written.
type Schema struct {
	Named  []prompt.Named
	Object prompt.Object
}

// errNotJSON wraps a schema that does not decode.
type errNotJSON struct{ error }

func (e errNotJSON) Unwrap() error { return e.error }

// ParseSchema reads the d1 / TypeSafe question object, name to question:
//
//	{"refund": {"type": "noul", "instructions": "Is it a refund request?"}}
//
// A request object with a "questions" member is accepted too, so a saved
// API request works as is.
func ParseSchema(raw []byte) (*Schema, error) {
	v, err := prompt.DecodeOrdered(raw)
	if err != nil {
		return nil, errNotJSON{err}
	}
	if o, ok := v.(prompt.Object); ok {
		for _, m := range o {
			// A question named "questions" has a "type"; a request's
			// questions member is a map of them and does not.
			if inner, isObj := m.Value.(prompt.Object); m.Key == "questions" && isObj && !hasKey(inner, "type") {
				v = inner
				break
			}
		}
	}
	qs, err := prompt.ParseQuestions(v)
	if err != nil {
		return nil, err
	}
	o, _ := v.(prompt.Object) // ParseQuestions accepted it, so it is one
	return &Schema{Named: qs, Object: o}, nil
}

// IsNotJSON reports whether ParseSchema's err is the schema not decoding,
// rather than a question in it being refused.
func IsNotJSON(err error) bool {
	var e errNotJSON
	return errors.As(err, &e)
}

// ReadSchema is --schema's value as questions: inline JSON, a file, or "-"
// for stdin.
func ReadSchema(value string, stdin func() ([]byte, error)) (*Schema, error) {
	var raw []byte
	var err error
	switch t := strings.TrimSpace(value); {
	case t == "-":
		raw, err = stdin()
	case strings.HasPrefix(t, "{"):
		raw = []byte(t)
	default:
		raw, err = os.ReadFile(value)
	}
	if err != nil {
		return nil, fmt.Errorf("--schema: %w", err)
	}
	sc, err := ParseSchema(raw)
	if err != nil {
		var nj errNotJSON
		if errors.As(err, &nj) {
			return nil, fmt.Errorf("--schema is not JSON: %w", nj.error)
		}
		return nil, fmt.Errorf("--schema: %w", err)
	}
	return sc, nil
}

func hasKey(o prompt.Object, key string) bool {
	for _, m := range o {
		if m.Key == key {
			return true
		}
	}
	return false
}

// SpecFromObject is a written question as a spec, the reverse of Object:
// how a form shows a question read from JSON.
func SpecFromObject(name string, raw any) (*QuestionSpec, error) {
	if _, err := prompt.ParseQuestion(raw); err != nil {
		return nil, err
	}
	o, _ := raw.(prompt.Object)
	s := &QuestionSpec{Name: name, From: name}
	for _, m := range o {
		switch m.Key {
		case "type":
			s.Type, _ = m.Value.(string)
		case "instructions":
			s.Text, _ = m.Value.(string)
		case "multiple":
			s.Multiple, _ = m.Value.(bool)
		case "unit":
			if u, ok := m.Value.(string); ok {
				s.Unit = &u
			}
		case "range":
			s.Range, _ = m.Value.([]any)
		case "step":
			s.Step = m.Value
		case "max":
			s.Max = m.Value
		}
	}
	for _, m := range o {
		if m.Key != "criteria" || m.Value == nil {
			continue
		}
		switch s.Type {
		case prompt.Choice:
			s.Options, _ = m.Value.(prompt.Object)
		case prompt.Score:
			for _, l := range m.Value.([]any) {
				s.Levels = append(s.Levels, l.(string))
			}
		case prompt.Noul:
			c, _ := m.Value.(prompt.Object)
			for _, cm := range c {
				v, ok := cm.Value.(string)
				if !ok {
					continue
				}
				if cm.Key == "true" {
					s.IfYes = &v
				} else {
					s.IfNo = &v
				}
			}
		}
	}
	return s, nil
}
