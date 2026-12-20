// Package wikirace races through Wikipedia: from a start article to a
// target by following only the links on the pages visited. A page can have
// thousands of links; a decision model picks one that is there, so it never
// follows a link that does not exist.
package wikirace

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/harness/domains"
)

// Links is the most links one step shows.
const Links = 200

// Visit is one article of the race and the link text that led to it.
type Visit struct {
	Title string `json:"title"`
	Via   string `json:"via"`
}

// State is where a race is.
type State struct {
	Target   string    `json:"target"`
	Path     []Visit   `json:"path"`
	Sections []Section `json:"sections"`
	// Open is the section whose links show, in an article with more links
	// than one step shows; nil for the lead.
	Open   *int   `json:"open"`
	Opened []int  `json:"opened"`
	GaveUp bool   `json:"gaveUp"`
	Last   string `json:"last"`
}

// Case is a race.
type Case struct {
	Domain string `json:"domain,omitempty"`
	ID     string `json:"id"`
	Start  string `json:"start"`
	Target string `json:"target"`
}

// Check reports what is wrong with a race.
func (c Case) Check() error {
	if c.ID == "" || strings.TrimSpace(c.Start) == "" || strings.TrimSpace(c.Target) == "" {
		return errors.New("a race has an id, a start and a target")
	}
	return nil
}

// Texts are the pick's texts.
type Texts struct {
	Instructions string `json:"instructions"`
	GiveUp       string `json:"giveUp"`
	Choices      int    `json:"choices"`
}

// DefaultTexts are switch's.
var DefaultTexts = Texts{
	Instructions: "You race through Wikipedia from article to article by following links, until you reach the target article. Pick the link that brings you closer to the target's subject. A race often takes four to six hops, so a link need not lead to the target at once: broad articles, such as a country, a science or a field of study, link to many others and make good stepping stones. When an article has more links than one step shows, you can also open one of its sections to see the links in it. Giving up loses the race, so pick a link or a section even when none seems close: a broad article is a better bet.",
	GiveUp:       "Give up and lose the race",
	Choices:      255,
}

// Limits: the race ends at the target or when the model gives up.
var Limits = harness.Limits{Steps: 40, WindowShare: 0.9}

// Shared is the domain as the loop needs it.
func Shared(t Texts) harness.Shared {
	def, _ := harness.DefinitionOf("wikirace", harness.Object{}.With("instructions", t.Instructions).With("giveUp", t.GiveUp).With("choices", t.Choices).With("limits", Limits))
	return harness.Shared{Name: "wikirace", Version: "0.2.0", Limits: Limits, Definition: &def}
}

func upperFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

// SameTitle: Wikipedia titles match whatever the case of the first letter.
func SameTitle(a, b string) bool { return upperFirst(a) == upperFirst(b) }

// Current is the race's current article.
func (s State) Current() Visit {
	if len(s.Path) == 0 {
		return Visit{}
	}
	return s.Path[len(s.Path)-1]
}

// Reached reports the target reached.
func (s State) Reached() bool { return SameTitle(s.Current().Title, s.Target) }

func (s State) over() bool { return s.Reached() || s.GaveUp }

type indexed struct {
	Section
	index int
}

func (s State) unvisited() []indexed {
	var seen []string
	for _, v := range s.Path {
		seen = append(seen, v.Title, v.Via)
	}
	out := make([]indexed, len(s.Sections))
	for i, sec := range s.Sections {
		links := []string{}
		for _, l := range sec.Links {
			if !slices.ContainsFunc(seen, func(t string) bool { return SameTitle(t, l) }) {
				links = append(links, l)
			}
		}
		out[i] = indexed{Section{sec.Name, links}, i}
	}
	return out
}

func uniq(xs []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

func (s State) allLinks() []string {
	var all []string
	for _, sec := range s.unvisited() {
		all = append(all, sec.Links...)
	}
	return uniq(all)
}

func (s State) openIndex() int {
	if s.Open == nil {
		return 0
	}
	return *s.Open
}

// ShownLinks are the links the state shows.
func (s State) ShownLinks() []string {
	if s.over() {
		return nil
	}
	all := s.allLinks()
	if len(all) <= Links {
		return all
	}
	secs := s.unvisited()
	if i := s.openIndex(); i < len(secs) {
		return uniq(secs[i].Links)
	}
	return nil
}

func (s State) shownSections() []indexed {
	if s.over() || len(s.allLinks()) <= Links {
		return nil
	}
	showing := s.openIndex()
	var out []indexed
	for _, sec := range s.unvisited() {
		if sec.index != showing && !slices.Contains(s.Opened, sec.index) && len(sec.Links) > 0 {
			out = append(out, sec)
		}
	}
	return out
}

// DeadEnd: the race is on, but nothing is left to pick.
func (s State) DeadEnd() bool {
	return !s.over() && len(s.ShownLinks()) == 0 && len(s.shownSections()) == 0
}

func sampleOf(links []string) string {
	if len(links) <= 3 {
		return strings.Join(links, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(links[:3], ", "), len(links)-3)
}

// Machine is one race.
type Machine struct {
	Case  Case
	Wiki  Wiki
	Texts Texts

	once  sync.Once
	about string
	err   error
}

func (m *Machine) aboutTarget(ctx context.Context) (string, error) {
	m.once.Do(func() { _, m.about, m.err = m.Wiki.Summary(ctx, m.Case.Target) })
	return m.about, m.err
}

// Initial reads the start article and the target's title after redirects.
func (m *Machine) Initial(ctx context.Context) (State, error) {
	start, err := m.Wiki.Article(ctx, m.Case.Start)
	if err != nil {
		return State{}, err
	}
	target, about, err := m.Wiki.Summary(ctx, m.Case.Target)
	if err != nil {
		return State{}, err
	}
	m.once.Do(func() { m.about = about })
	return State{Target: target, Path: []Visit{{start.Title, m.Case.Start}}, Sections: start.Sections, Opened: []int{}, Last: "The race starts at " + start.Title + "."}, nil
}

func (m *Machine) followed(ctx context.Context, s State, title string) (State, error) {
	a := Article{Title: s.Target}
	if !SameTitle(title, s.Target) {
		var err error
		if a, err = m.Wiki.Article(ctx, title); err != nil {
			return s, err
		}
	}
	return State{Target: s.Target, Path: append(append([]Visit{}, s.Path...), Visit{a.Title, title}), Sections: a.Sections, Opened: []int{}, Last: fmt.Sprintf("Followed the link %q to %s.", title, a.Title)}, nil
}

func (m *Machine) picking() harness.Picking[State] {
	link := harness.Bind(harness.ChoiceType[State, string]{
		Type: "link",
		Choices: func(s State) ([]harness.TypedChoice[string], error) {
			var out []harness.TypedChoice[string]
			for i, t := range s.ShownLinks() {
				out = append(out, harness.TypedChoice[string]{Key: t, Text: t, Arg: t, Priority: i + 1})
			}
			return out, nil
		},
		Transition: func(ctx context.Context, s State, title, _ string) (State, error) { return m.followed(ctx, s, title) },
	})
	section := harness.Bind(harness.ChoiceType[State, int]{
		Type: "section",
		Choices: func(s State) ([]harness.TypedChoice[int], error) {
			var out []harness.TypedChoice[int]
			for _, sec := range s.shownSections() {
				out = append(out, harness.TypedChoice[int]{
					Key: fmt.Sprintf("%d:%d", len(s.Path), sec.index), Arg: sec.index,
					Text: fmt.Sprintf("Open section %d, %q: %s", sec.index, sec.Name, sampleOf(sec.Links)),
					Data: harness.RawOf(harness.Object{}.With("section", sec.Name).With("links", len(sec.Links))),
				})
			}
			return out, nil
		},
		Transition: func(_ context.Context, s State, i int, _ string) (State, error) {
			s.Open = &i
			s.Opened = append(append([]int{}, s.Opened...), i)
			name := ""
			if i < len(s.Sections) {
				name = s.Sections[i].Name
			}
			s.Last = fmt.Sprintf("Opened the section %q of %s.", name, s.Current().Title)
			return s, nil
		},
	})
	giveUp := harness.Bind(harness.ChoiceType[State, struct{}]{
		Type: "give-up",
		Choices: func(s State) ([]harness.TypedChoice[struct{}], error) {
			if s.over() || s.DeadEnd() {
				return nil, nil
			}
			return []harness.TypedChoice[struct{}]{{Key: "give-up", Text: m.Texts.GiveUp, Priority: -1}}, nil
		},
		Transition: func(_ context.Context, s State, _ struct{}, _ string) (State, error) {
			s.GaveUp = true
			s.Last = "Gave up the race at " + s.Current().Title + "."
			return s, nil
		},
	})
	choices, transition := harness.JoinTypes(link, section, giveUp)
	return harness.Picking[State]{Spec: harness.PickSpec[State]{Instructions: m.Texts.Instructions, Limit: m.Texts.Choices, Choices: choices, Transition: transition}}
}

// Questions are one pick: a link, a section or giving up.
func (m *Machine) Questions(s State) (harness.Questions, error) { return m.picking().Questions(s) }

// Transition follows the pick.
func (m *Machine) Transition(ctx context.Context, s State, a harness.Answers, _ *harness.Session) (State, error) {
	return m.picking().Transition(ctx, s, a)
}

func (s State) showing() string {
	t := s.Current().Title
	if s.Reached() {
		return t + " is the target."
	}
	if len(s.shownSections()) == 0 && s.Open == nil {
		return "Every link of " + t + "."
	}
	name := ""
	if i := s.openIndex(); i < len(s.Sections) {
		name = s.Sections[i].Name
	}
	return fmt.Sprintf("The links of the section %q of %s, and its other sections.", name, t)
}

// View is the target and what it is about, where the race is, the way here
// and what the step shows.
func (m *Machine) View(ctx context.Context, s State, _ int, _ float64) (harness.View, error) {
	about, err := m.aboutTarget(ctx)
	if err != nil {
		return harness.View{}, err
	}
	titles := make([]string, len(s.Path))
	for i, v := range s.Path {
		titles[i] = v.Title
	}
	return harness.View{State: harness.Object{}.With("target", s.Target).With("about_the_target", about).
		With("current_article", s.Current().Title).With("path", strings.Join(titles, " > ")).
		With("showing", s.showing()).With("last_step", s.Last)}, nil
}

// Outcome is how a race ended.
type Outcome struct {
	Result string   `json:"result"`
	Reason string   `json:"reason,omitempty"`
	Hops   int      `json:"hops"`
	Path   []string `json:"path"`
}

// OutcomeOf is a race's outcome.
func OutcomeOf(s State, ended harness.Ending) Outcome {
	o := Outcome{Hops: max(0, len(s.Path)-1), Path: []string{}}
	for _, v := range s.Path {
		o.Path = append(o.Path, v.Title)
	}
	switch {
	case s.Reached():
		o.Result = "reached"
	case s.GaveUp:
		o.Result = "gave up"
	default:
		o.Result, o.Reason = "unfinished", string(ended)
		if s.DeadEnd() {
			o.Reason = "dead end"
		}
	}
	return o
}

// LoadCase reads a case folder's race.
func LoadCase(folder string) (Case, error) {
	b, err := os.ReadFile(filepath.Join(folder, "case.json"))
	if err != nil {
		return Case{}, err
	}
	var c Case
	if err := domains.StrictJSON(b, &c); err != nil {
		return Case{}, fmt.Errorf("%s: %w", filepath.Join(folder, "case.json"), err)
	}
	return c, c.Check()
}

// Domain is the wikirace domain reading wiki.
func Domain(t Texts, wiki Wiki) harness.Domain[State] {
	return harness.Domain[State]{
		Shared: Shared(t),
		CaseID: func(folder string) (string, error) {
			c, err := LoadCase(folder)
			return c.ID, err
		},
		Load: func(_ context.Context, folder string) (harness.Machine[State], error) {
			c, err := LoadCase(folder)
			if err != nil {
				return nil, err
			}
			return &Machine{Case: c, Wiki: wiki, Texts: t}, nil
		},
		Outcome: func(r harness.RunResult[State]) any { return OutcomeOf(r.State, r.Ended) },
	}
}

//go:embed examples
var examples embed.FS

func init() {
	sub, _ := fs.Sub(examples, "examples")
	domains.Register(domains.Setup{
		Name:    "wikirace",
		Summary: "Race through Wikipedia from one article to another by following links",
		Flags:   []domains.Flag{{Name: "wiki-api", Value: "url", Usage: "the MediaWiki API to read; English Wikipedia's when not given"}},
		New: func(flags map[string]string) (harness.Runner, error) {
			return harness.RunnerOf(Domain(DefaultTexts, &Wikipedia{Base: flags["wiki-api"]})), nil
		},
		NewCase: func(id string) json.RawMessage {
			b, _ := json.MarshalIndent(Case{Domain: "wikirace", ID: id, Start: "Rubber duck", Target: "Moon"}, "", "  ")
			return b
		},
		CheckCase: func(raw json.RawMessage) error {
			var c Case
			if err := domains.StrictJSON(raw, &c); err != nil {
				return err
			}
			return c.Check()
		},
		Examples: sub,
		Network:  true,
	})
}
