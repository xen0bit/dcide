package cli

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/xen0bit/dcide/internal/d1/prompt"
)

// spec is one question as the flags built it, before prompt checks it. Each
// shortcut flag adds one; the modifier flags after it (--option, --unit, ...)
// fill in the rest. Its fields are the keys of the d1 question schema, in
// the order the schema lists them, so a shortcut and the same question
// written with --schema reach prompt.ParseQuestion as the same object.
type spec struct {
	name     string
	from     string // the flag that made it, for errors
	typ      string
	text     string
	options  prompt.Object // choice: name -> description (nil: the name)
	levels   []string      // score, lowest first
	ifYes    *string       // noul criteria
	ifNo     *string
	multiple bool
	unit     *string
	rng      []any
	step     any
	max      any
}

// object is the spec as a d1 question.
func (s *spec) object() prompt.Object {
	o := prompt.Object{{Key: "type", Value: s.typ}, {Key: "instructions", Value: s.text}}
	switch {
	case s.options != nil:
		o = append(o, prompt.Member{Key: "criteria", Value: s.options})
	case s.levels != nil:
		levels := make([]any, len(s.levels))
		for i, l := range s.levels {
			levels[i] = l
		}
		o = append(o, prompt.Member{Key: "criteria", Value: levels})
	case s.ifYes != nil || s.ifNo != nil:
		var c prompt.Object
		if s.ifYes != nil {
			c = append(c, prompt.Member{Key: "true", Value: *s.ifYes})
		}
		if s.ifNo != nil {
			c = append(c, prompt.Member{Key: "false", Value: *s.ifNo})
		}
		o = append(o, prompt.Member{Key: "criteria", Value: c})
	}
	if s.multiple {
		o = append(o, prompt.Member{Key: "multiple", Value: true})
	}
	if s.unit != nil {
		o = append(o, prompt.Member{Key: "unit", Value: *s.unit})
	}
	if s.rng != nil {
		o = append(o, prompt.Member{Key: "range", Value: s.rng})
	}
	if s.step != nil {
		o = append(o, prompt.Member{Key: "step", Value: s.step})
	}
	if s.max != nil {
		o = append(o, prompt.Member{Key: "max", Value: s.max})
	}
	return o
}

// questions collects the shortcut flags in the order they were given.
type questions struct {
	positional []*spec // the bare QUESTION arguments: nouls, asked first
	flagged    []*spec
	// early are modifiers given before any question flag: they belong to the
	// last positional question (`dcide "Spam?" --if-yes "..."`).
	early []func(*spec) error
}

// nameRE is a NAME= prefix: a question "Is x=1?" has a space before its =,
// so it is not read as one.
var nameRE = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_.-]*)=(.*)$`)

func splitName(s string) (name, text string) {
	if m := nameRE.FindStringSubmatch(s); m != nil {
		return m[1], m[2]
	}
	return "", s
}

func (qs *questions) add(flag, typ, value string) {
	name, text := splitName(value)
	qs.flagged = append(qs.flagged, &spec{name: name, from: flag, typ: typ, text: text})
}

func (qs *questions) addPositional(value string) {
	name, text := splitName(value)
	qs.positional = append(qs.positional, &spec{name: name, from: "QUESTION", typ: prompt.Noul, text: text})
}

// modify applies a modifier flag to the question it follows.
func (qs *questions) modify(f func(*spec) error) error {
	if n := len(qs.flagged); n > 0 {
		return f(qs.flagged[n-1])
	}
	qs.early = append(qs.early, f)
	return nil
}

// build checks every question - the shortcuts', then the schema's - and
// names the unnamed ones q1, q2, ... by their place. It also returns them as
// one d1 question object, name to question in order, which is what a daemon
// is sent: each question exactly as it was written, checked again there.
func (qs *questions) build(sc *schema) ([]prompt.Named, prompt.Object, error) {
	if len(qs.early) > 0 {
		if len(qs.positional) == 0 {
			return nil, nil, errors.New("--option, --levels, --if-yes and the other modifiers follow the question flag they belong to, such as --choice")
		}
		last := qs.positional[len(qs.positional)-1]
		for _, f := range qs.early {
			if err := f(last); err != nil {
				return nil, nil, err
			}
		}
	}
	all := append(append([]*spec{}, qs.positional...), qs.flagged...)
	if sc == nil {
		sc = &schema{}
	}
	out := make([]prompt.Named, 0, len(all)+len(sc.named))
	obj := make(prompt.Object, 0, len(all)+len(sc.named))
	seen := map[string]bool{}
	for _, n := range sc.named {
		seen[n.Name] = true
	}
	for i, s := range all {
		o := s.object()
		q, err := prompt.ParseQuestion(o)
		if err != nil {
			return nil, nil, fmt.Errorf("%s %q: %w", s.from, s.text, err)
		}
		name := s.name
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
	return append(out, sc.named...), append(obj, sc.object...), nil
}

// schema is --schema's questions, checked and as written.
type schema struct {
	named  []prompt.Named
	object prompt.Object
}

// needType refuses a modifier on a question of another type.
func needType(flag string, s *spec, types ...string) error {
	for _, t := range types {
		if s.typ == t {
			return nil
		}
	}
	return fmt.Errorf("%s belongs to a %s question, not to %s %q (a %s)", flag, strings.Join(types, " or "), s.from, s.text, s.typ)
}

func addOption(s *spec, v string) error {
	if err := needType("--option", s, prompt.Choice); err != nil {
		return err
	}
	name, desc, hasDesc := strings.Cut(v, "=")
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("--option %q has no name", v)
	}
	if s.options == nil {
		s.options = prompt.Object{}
	}
	var d any
	if hasDesc {
		d = desc
	}
	s.options = append(s.options, prompt.Member{Key: name, Value: d})
	return nil
}

func hasKey(o prompt.Object, key string) bool {
	for _, m := range o {
		if m.Key == key {
			return true
		}
	}
	return false
}

func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseNumber(flag, v string) (float64, error) {
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil {
		return 0, fmt.Errorf("%s is a number, not %q", flag, v)
	}
	return f, nil
}

func setRange(s *spec, v string) error {
	if err := needType("--range", s, prompt.Number); err != nil {
		return err
	}
	lo, hi, ok := strings.Cut(v, ",")
	if !ok {
		lo, hi, ok = strings.Cut(v, "..")
	}
	if !ok {
		return fmt.Errorf("--range is LOW,HIGH, not %q", v)
	}
	l, err := parseNumber("--range", lo)
	if err != nil {
		return err
	}
	h, err := parseNumber("--range", hi)
	if err != nil {
		return err
	}
	s.rng = []any{l, h}
	return nil
}

// readSchema is --schema's value as d1 questions: inline JSON, a file, or
// "-" for stdin. It is the d1 / TypeSafe question object, name to question:
//
//	{"refund": {"type": "noul", "instructions": "Is it a refund request?"}}
//
// A request object with a "questions" member is accepted too, so a saved
// API request works as is.
func readSchema(value string, stdin func() ([]byte, error)) (*schema, error) {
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
	v, err := prompt.DecodeOrdered(raw)
	if err != nil {
		return nil, fmt.Errorf("--schema is not JSON: %w", err)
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
		return nil, fmt.Errorf("--schema: %w", err)
	}
	o, _ := v.(prompt.Object) // ParseQuestions accepted it, so it is one
	return &schema{named: qs, object: o}, nil
}
