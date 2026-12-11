package cli

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/session"
)

// spec is one question as the flags built it: each shortcut flag adds one,
// and the modifier flags after it (--option, --unit, ...) fill in the rest.
type spec = session.QuestionSpec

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
	qs.flagged = append(qs.flagged, &spec{Name: name, From: flag, Type: typ, Text: text})
}

func (qs *questions) addPositional(value string) {
	name, text := splitName(value)
	qs.positional = append(qs.positional, &spec{Name: name, From: "QUESTION", Type: prompt.Noul, Text: text})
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
func (qs *questions) build(sc *session.Schema) ([]prompt.Named, prompt.Object, error) {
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
	return session.BuildQuestions(all, sc)
}

// needType refuses a modifier on a question of another type.
func needType(flag string, s *spec, types ...string) error {
	for _, t := range types {
		if s.Type == t {
			return nil
		}
	}
	return fmt.Errorf("%s belongs to a %s question, not to %s %q (a %s)", flag, strings.Join(types, " or "), s.From, s.Text, s.Type)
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
	if s.Options == nil {
		s.Options = prompt.Object{}
	}
	var d any
	if hasDesc {
		d = desc
	}
	s.Options = append(s.Options, prompt.Member{Key: name, Value: d})
	return nil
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
	s.Range = []any{l, h}
	return nil
}
