package judge

import (
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/xen0bit/dcide/internal/harness"
)

// Choice types. A choice's evidence keeps the choice's key, so a done choice
// is left out.
const (
	TypeRead    = "read"
	TypeLook    = "look"
	TypeSearch  = "search"
	TypeCount   = "count"
	TypeChanges = "changes"
	TypeCompare = "compare"
	TypeStop    = "stop"
)

// Sizes in estimated tokens, at three characters a token.
const (
	CharsPerToken  = 3
	AnswerTokens   = 22_000
	EvidenceTokens = 40_000
	ChunkTokens    = 6_000
	MaxImages      = 6
	PageChoices    = 6
	SearchChoices  = 10
	PartChoices    = 4
	MaxHits        = 8
	HitContext     = 280
)

// PageOf is one page of one of the case's files.
type PageOf struct {
	File string `json:"file"`
	Page int    `json:"page"`
}

// Evidence is one thing the run found.
type Evidence struct {
	Key    string   `json:"key"`
	Source string   `json:"source"`
	Text   string   `json:"text"`
	Pages  []PageOf `json:"pages,omitempty"`
	Image  *Render  `json:"image,omitempty"`
}

// State is where a case is.
type State struct {
	Evidence []Evidence `json:"evidence"`
	Steps    int        `json:"steps"`
	Gathered bool       `json:"gathered"`
	// Checks is P(yes) of each check by "<item>/<question>"; nil until the
	// model answered them.
	Checks map[string]float64 `json:"checks"`
	// Pass is the item index under a judge of item scope.
	Pass *int `json:"pass,omitempty"`
}

func (s State) with(e Evidence) State {
	s.Evidence = append(slices.Clip(s.Evidence), e)
	return s
}

func (s State) found(key string) bool {
	for _, e := range s.Evidence {
		if e.Key == key {
			return true
		}
	}
	return false
}

func (s State) imagesSeen() int {
	n := 0
	for _, e := range s.Evidence {
		if e.Image != nil {
			n++
		}
	}
	return n
}

func textLen(s string) int { return utf8.RuneCountInString(s) }

func tokensOf(s string) int { return int(math.Ceil(float64(textLen(s)) / CharsPerToken)) }

func pagesOfUnits(f *File, units []Unit) []PageOf {
	set := map[int]bool{}
	for _, u := range units {
		for _, p := range u.Pages {
			set[p] = true
		}
	}
	nums := make([]int, 0, len(set))
	for p := range set {
		nums = append(nums, p)
	}
	sort.Ints(nums)
	out := make([]PageOf, len(nums))
	for i, p := range nums {
		out[i] = PageOf{File: f.ID, Page: p}
	}
	return out
}

// Part is a run of consecutive units of a file.
type Part struct {
	File     *File
	From, To int
	Tokens   int
}

func (p Part) key() string { return p.File.ID + ":" + strconv.Itoa(p.From) + "-" + strconv.Itoa(p.To) }

func (p Part) units() []Unit { return p.File.Units[p.From : p.To+1] }

func (p Part) words() int {
	n := 0
	for _, u := range p.units() {
		n += len(strings.Fields(u.Text))
	}
	return n
}

func (p Part) text() string {
	many := len(p.File.Units) > 1
	var parts []string
	for _, u := range p.units() {
		if many {
			parts = append(parts, "["+u.Label+"]\n"+u.Text)
		} else {
			parts = append(parts, u.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

func (p Part) source() string {
	if p.From == 0 && p.To == len(p.File.Units)-1 {
		return p.File.Path
	}
	first, last := p.File.Units[p.From].Label, p.File.Units[p.To].Label
	if p.From == p.To {
		return p.File.Path + ", " + first
	}
	return p.File.Path + ", " + first + " to " + last
}

func (p Part) evidence(key string) Evidence {
	return Evidence{Key: key, Source: p.source(), Text: p.text(), Pages: nilIfEmpty(pagesOfUnits(p.File, p.units()))}
}

func nilIfEmpty(p []PageOf) []PageOf {
	if len(p) == 0 {
		return nil
	}
	return p
}

// unreadParts are the parts of f not yet read, in runs of at most a chunk.
func unreadParts(f *File, read map[int]bool) []Part {
	var parts []Part
	open := false
	for i, u := range f.Units {
		if read[i] || strings.TrimSpace(u.Text) == "" {
			open = false
			continue
		}
		t := tokensOf(u.Text)
		if !open || parts[len(parts)-1].Tokens+t > ChunkTokens {
			parts = append(parts, Part{File: f, From: i, To: i, Tokens: t})
			open = true
		} else {
			last := &parts[len(parts)-1]
			last.To = i
			last.Tokens += t
		}
	}
	return parts
}

var readKeyRE = regexp.MustCompile(`^(.+):(\d+)-(\d+)$`)

// readParts are the units of each file read so far.
func readParts(s State) map[string]map[int]bool {
	out := map[string]map[int]bool{}
	prefix := harness.TypedKey(TypeRead, "")
	for _, e := range s.Evidence {
		if !strings.HasPrefix(e.Key, prefix) {
			continue
		}
		m := readKeyRE.FindStringSubmatch(e.Key[len(prefix):])
		if m == nil {
			continue
		}
		from, _ := strconv.Atoi(m[2])
		to, _ := strconv.Atoi(m[3])
		set := out[m[1]]
		if set == nil {
			set = map[int]bool{}
			out[m[1]] = set
		}
		for i := from; i <= to; i++ {
			set[i] = true
		}
	}
	return out
}

func evidenceTokens(s State) int {
	n := 0
	for _, e := range s.Evidence {
		n += tokensOf(e.Text) + tokensOf(e.Source)
	}
	return n
}

func readable(f *File) bool { return f.Error == nil && f.Format != FormatImage && len(f.Units) > 0 }

func lookedAt(f *File, page int, im Render) Evidence {
	r := im
	return Evidence{Key: harness.TypedKey(TypeLook, lookKey(f, page)), Source: im.Label, Text: "[image: " + im.Label + "]", Image: &r}
}

func lookKey(f *File, page int) string { return f.ID + ":" + strconv.Itoa(page) }

// OpenAnswer is the initial state: the answer's files read before the first
// pick, up to a budget, with their images and Word formatting.
func OpenAnswer(c *Case) State {
	ev := []Evidence{}
	room := AnswerTokens
	for i := range c.Files {
		f := &c.Files[i]
		if f.Role != RoleAnswer {
			continue
		}
		switch {
		case f.Error != nil:
			ev = append(ev, Evidence{Key: "unreadable:" + f.ID, Source: f.Path, Text: "[the file could not be read: " + *f.Error + "]"})
		case f.Format == FormatImage:
			seen := 0
			for _, e := range ev {
				if e.Image != nil {
					seen++
				}
			}
			var ims []Evidence
			for _, p := range f.Pages {
				if p.Image != nil {
					ims = append(ims, lookedAt(f, p.Number, *p.Image))
				}
			}
			ev = append(ev, ims[:min(len(ims), max(0, MaxImages-seen))]...)
		default:
			used := 0
			for _, p := range unreadParts(f, nil) {
				if used+p.Tokens > room {
					break
				}
				ev = append(ev, p.evidence(harness.TypedKey(TypeRead, p.key())))
				used += p.Tokens
			}
			room -= used
			if f.Formatting != nil {
				ev = append(ev, Evidence{Key: harness.TypedKey(TypeChanges, f.ID), Source: f.Path + ": formatting", Text: *f.Formatting})
			}
		}
	}
	return State{Evidence: ev}
}
