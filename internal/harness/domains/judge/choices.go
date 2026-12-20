package judge

import (
	"context"
	"encoding/json"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/xen0bit/dcide/internal/harness"
)

type typed[A any] = harness.TypedChoice[A]

func describeFile(f *File) string {
	parts := ""
	if len(f.Units) > 1 {
		parts = ", " + strconv.Itoa(len(f.Units)) + " parts"
	}
	return f.Path + " (" + f.Format + parts + ", ~" + strconv.Itoa(f.Words) + " words)"
}

func fileReadChoices(f *File, read map[int]bool, room int) []typed[Part] {
	var parts []Part
	for _, p := range unreadParts(f, read) {
		if p.Tokens <= room {
			parts = append(parts, p)
		}
	}
	if len(parts) == 1 && len(read) == 0 && parts[0].From == 0 && parts[0].To == len(f.Units)-1 {
		return []typed[Part]{{Key: parts[0].key(), Text: "Read all of " + describeFile(f), Arg: parts[0]}}
	}
	var out []typed[Part]
	for i, p := range parts[:min(len(parts), PartChoices)] {
		prio := 2
		if i == 0 {
			prio = 0
		}
		out = append(out, typed[Part]{Key: p.key(), Text: "Read " + p.source() + " (" + strconv.Itoa(p.words()) + " words)", Arg: p, Priority: prio})
	}
	return out
}

func readType(c *Case) harness.ChoiceType[State, Part] {
	return harness.ChoiceType[State, Part]{
		Type: TypeRead,
		Choices: func(s State) ([]typed[Part], error) {
			room := EvidenceTokens - evidenceTokens(s)
			done := readParts(s)
			var out []typed[Part]
			for i := range c.Files {
				f := &c.Files[i]
				if readable(f) {
					out = append(out, fileReadChoices(f, done[f.ID], room)...)
				}
			}
			return out, nil
		},
		Transition: func(_ context.Context, s State, p Part, key string) (State, error) {
			return s.with(p.evidence(key)), nil
		},
	}
}

// Why a page is offered to look at.
const (
	reasonImage = "image"
	reasonScan  = "scan"
	reasonRead  = "read"
)

type sight struct {
	file   *File
	page   int
	image  Render
	reason string
}

func converted(f *File) bool { return f.Format != FormatPDF && f.Format != FormatImage }

func (s sight) text() string {
	switch s.reason {
	case reasonImage:
		return "Look at " + s.file.Path
	case reasonScan:
		return "Look at " + s.file.Path + " page " + strconv.Itoa(s.page) + " (the page has no text layer)"
	}
	layout := ""
	if converted(s.file) {
		layout = ", as LibreOffice lays the file out"
	}
	return "Look at " + s.file.Path + " page " + strconv.Itoa(s.page) + " as an image (its text is in the evidence" + layout + ")"
}

func sightOf(f *File, page int, reason string) []sight {
	for _, p := range f.Pages {
		if p.Number == page {
			if p.Image == nil {
				return nil
			}
			return []sight{{f, page, *p.Image, reason}}
		}
	}
	return nil
}

func lookType(c *Case) harness.ChoiceType[State, sight] {
	files := map[string]*File{}
	for i := range c.Files {
		files[c.Files[i].ID] = &c.Files[i]
	}
	readSights := func(s State) []sight {
		var all []sight
		for i := len(s.Evidence) - 1; i >= 0; i-- {
			for _, p := range s.Evidence[i].Pages {
				if f := files[p.File]; f != nil {
					all = append(all, sightOf(f, p.Page, reasonRead)...)
				}
			}
		}
		var answer, other []sight
		for _, x := range all {
			if x.file.Role == RoleAnswer {
				answer = append(answer, x)
			} else {
				other = append(other, x)
			}
		}
		return append(answer, other...)
	}
	imageSights := func() []sight {
		var out []sight
		for i := range c.Files {
			f := &c.Files[i]
			if f.Format == FormatImage {
				out = append(out, sightOf(f, 1, reasonImage)...)
				continue
			}
			for _, p := range f.Pages {
				if !p.HasText {
					out = append(out, sightOf(f, p.Number, reasonScan)...)
				}
			}
		}
		return out
	}
	return harness.ChoiceType[State, sight]{
		Type: TypeLook,
		Choices: func(s State) ([]typed[sight], error) {
			if s.imagesSeen() >= MaxImages {
				return nil, nil
			}
			offered := map[string]bool{}
			var out []typed[sight]
			for _, x := range append(readSights(s), imageSights()...) {
				k := lookKey(x.file, x.page)
				if offered[k] || s.found(harness.TypedKey(TypeLook, k)) {
					continue
				}
				offered[k] = true
				if len(out) < PageChoices {
					prio := 0
					if x.reason == reasonRead {
						prio = 1
					}
					out = append(out, typed[sight]{Key: k, Text: x.text(), Arg: x, Priority: prio})
				}
			}
			return out, nil
		},
		Transition: func(_ context.Context, s State, x sight, _ string) (State, error) {
			return s.with(lookedAt(x.file, x.page, x.image)), nil
		},
	}
}

func termKey(t Term) string { return strings.ToLower(t.Term) }

func (t Term) choiceText() string {
	from := "the answer"
	if len(t.Items) > 0 {
		from = strings.Join(t.Items, ", ")
	}
	only := ""
	if !t.InDocuments {
		only = "; only in the answer"
	}
	return "Find the passages in the answer and the documents that mention “" + t.Term + "” (from " + from + only + ")"
}

var spaceRun = regexp.MustCompile(`\s+`)

// runeSlice is s[from:to] counted in runes, clamped.
func runeSlice(s string, from, to int) string {
	r := []rune(s)
	from = max(0, min(from, len(r)))
	to = max(from, min(to, len(r)))
	return string(r[from:to])
}

// indexRunes is the rune index of needle in hay at or after rune from, or -1.
func indexRunes(hay, needle []rune, from int) int {
	for i := max(0, from); i+len(needle) <= len(hay); i++ {
		match := true
		for j := range needle {
			if hay[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

// SearchFiles are the passages of files that mention term, and their pages.
func SearchFiles(files []File, term string) (string, []PageOf) {
	needle := []rune(strings.ToLower(term))
	var lines []string
	var pages []PageOf
	for i := range files {
		f := &files[i]
		var hitUnits []Unit
		for _, u := range f.Units {
			hay := []rune(strings.ToLower(u.Text))
			orig := []rune(u.Text)
			at := indexRunes(hay, needle, 0)
			for at >= 0 && len(lines) < MaxHits {
				lo, hi := max(0, at-HitContext), min(len(orig), at+len(needle)+HitContext)
				where := f.Path
				if len(f.Units) > 1 {
					where += ", " + u.Label
				}
				lines = append(lines, where+": …"+spaceRun.ReplaceAllString(string(orig[lo:hi]), " ")+"…")
				hitUnits = append(hitUnits, u)
				at = indexRunes(hay, needle, at+len(needle)+HitContext)
			}
		}
		pages = append(pages, pagesOfUnits(f, hitUnits)...)
	}
	if len(lines) == 0 {
		return "Not found in any file.", pages
	}
	return strings.Join(lines, "\n"), pages
}

func searchType(c *Case, terms []Term) harness.ChoiceType[State, Term] {
	return harness.ChoiceType[State, Term]{
		Type: TypeSearch,
		Choices: func(s State) ([]typed[Term], error) {
			var out []typed[Term]
			for _, t := range terms {
				if s.found(harness.TypedKey(TypeSearch, termKey(t))) {
					continue
				}
				if len(out) == SearchChoices {
					break
				}
				items := t.Items
				if items == nil {
					items = []string{}
				}
				data, _ := json.Marshal(map[string]any{"informs": items})
				out = append(out, typed[Term]{Key: termKey(t), Text: t.choiceText(), Arg: t, Priority: 1, Data: data})
			}
			return out, nil
		},
		Transition: func(_ context.Context, s State, t Term, key string) (State, error) {
			text, pages := SearchFiles(c.Files, t.Term)
			return s.with(Evidence{Key: key, Source: "search for “" + t.Term + "”", Text: text, Pages: nilIfEmpty(pages)}), nil
		},
	}
}

var (
	lengthRE  = regexp.MustCompile(`(?i)\bwords?\b|word count|length|\bpages?\b|sentences?|concise`)
	headingRE = regexp.MustCompile(`^(#{1,6}\s+.+|\*\*[^*]{2,80}\*\*\s*$|P\d+ \[Heading[^\]]*\]: .+)$`)
	hashesRE  = regexp.MustCompile(`^#+\s*|\*\*`)
)

// CountWords is a file's words in total and under each heading.
func CountWords(f *File) string {
	var lines []string
	for _, u := range f.Units {
		lines = append(lines, strings.Split(u.Text, "\n")...)
	}
	out := []string{f.Path + ": " + strconv.Itoa(f.Words) + " words in total."}
	heading, words := "(before the first heading)", 0
	flush := func() {
		if words > 0 {
			out = append(out, "  "+heading+": "+strconv.Itoa(words)+" words")
		}
	}
	for _, l := range lines {
		if headingRE.MatchString(l) {
			flush()
			heading = runeSlice(hashesRE.ReplaceAllString(l, ""), 0, 80)
			words = 0
		} else {
			words += len(strings.Fields(l))
		}
	}
	flush()
	return strings.Join(out, "\n")
}

func countType(c *Case) harness.ChoiceType[State, struct{}] {
	const words = "words"
	about := false
	for _, it := range c.Items {
		if lengthRE.MatchString(it.Text) {
			about = true
		}
	}
	return harness.ChoiceType[State, struct{}]{
		Type: TypeCount,
		Choices: func(s State) ([]typed[struct{}], error) {
			if !about || s.found(harness.TypedKey(TypeCount, words)) {
				return nil, nil
			}
			return []typed[struct{}]{{Key: words, Text: "Count the words of the answer, in total and for each section"}}, nil
		},
		Transition: func(_ context.Context, s State, _ struct{}, key string) (State, error) {
			var parts []string
			for i := range c.Files {
				f := &c.Files[i]
				if f.Role == RoleAnswer && f.Format != FormatImage {
					parts = append(parts, CountWords(f))
				}
			}
			return s.with(Evidence{Key: key, Source: "word counts of the answer", Text: strings.Join(parts, "\n")}), nil
		},
	}
}

// TrackedChanges are a Word file's tracked changes and comments, without its
// list of formatted runs.
func TrackedChanges(f *File) string {
	if f.Formatting == nil {
		return ""
	}
	return strings.SplitN(*f.Formatting, "\nRuns with direct formatting", 2)[0]
}

func changesType(c *Case) harness.ChoiceType[State, *File] {
	return harness.ChoiceType[State, *File]{
		Type: TypeChanges,
		Choices: func(s State) ([]typed[*File], error) {
			var out []typed[*File]
			for i := range c.Files {
				f := &c.Files[i]
				if f.Role == RoleDocument && f.Format == FormatDocx && f.Marks > 0 && !s.found(harness.TypedKey(TypeChanges, f.ID)) {
					out = append(out, typed[*File]{Key: f.ID, Text: "List the tracked changes and comments in " + f.Path, Arg: f})
				}
			}
			return out, nil
		},
		Transition: func(_ context.Context, s State, f *File, key string) (State, error) {
			return s.with(Evidence{Key: key, Source: f.Path + ": tracked changes and comments", Text: TrackedChanges(f)}), nil
		},
	}
}

var paraPrefix = regexp.MustCompile(`^P\d+(?: \[[^\]]*\])?: `)

func paragraphs(f *File) []string {
	var out []string
	for _, u := range f.Units {
		for _, l := range strings.Split(u.Text, "\n") {
			if l = strings.TrimSpace(paraPrefix.ReplaceAllString(l, "")); l != "" {
				out = append(out, l)
			}
		}
	}
	return out
}

// CompareFiles lists the paragraphs of an edited Word file that are not in
// the original, and the original's that are gone.
func CompareFiles(edited, original *File) string {
	const shown = 60
	after, before := paragraphs(edited), paragraphs(original)
	kept, remaining := map[string]bool{}, map[string]bool{}
	for _, l := range before {
		kept[l] = true
	}
	for _, l := range after {
		remaining[l] = true
	}
	var added, removed []string
	for _, l := range after {
		if !kept[l] {
			added = append(added, l)
		}
	}
	for _, l := range before {
		if !remaining[l] {
			removed = append(removed, l)
		}
	}
	out := []string{strconv.Itoa(len(added)) + " paragraphs in the answer are not in the original; " + strconv.Itoa(len(removed)) + " paragraphs of the original are not in the answer."}
	for _, l := range added[:min(len(added), shown)] {
		out = append(out, "+ "+l)
	}
	for _, l := range removed[:min(len(removed), shown)] {
		out = append(out, "- "+l)
	}
	return strings.Join(out, "\n")
}

type pair struct{ edited, original *File }

func compareType(c *Case) harness.ChoiceType[State, pair] {
	base := func(p string) string { return strings.ToLower(path.Base(p)) }
	return harness.ChoiceType[State, pair]{
		Type: TypeCompare,
		Choices: func(s State) ([]typed[pair], error) {
			var out []typed[pair]
			for i := range c.Files {
				e := &c.Files[i]
				if e.Role != RoleAnswer || e.Format != FormatDocx || s.found(harness.TypedKey(TypeCompare, e.ID)) {
					continue
				}
				for j := range c.Files {
					o := &c.Files[j]
					if o.Role == RoleDocument && o.Format == FormatDocx && base(o.Path) == base(e.Path) {
						out = append(out, typed[pair]{Key: e.ID, Text: "Compare " + e.Path + " with the original " + o.Path + ", paragraph by paragraph", Arg: pair{e, o}})
						break
					}
				}
			}
			return out, nil
		},
		Transition: func(_ context.Context, s State, p pair, key string) (State, error) {
			return s.with(Evidence{Key: key, Source: p.edited.Path + " compared with " + p.original.Path, Text: CompareFiles(p.edited, p.original)}), nil
		},
	}
}

func stopType(text string) harness.ChoiceType[State, struct{}] {
	return harness.ChoiceType[State, struct{}]{
		Type: TypeStop,
		Choices: func(State) ([]typed[struct{}], error) {
			return []typed[struct{}]{{Key: "stop", Text: text, Priority: -1}}, nil
		},
		Transition: func(_ context.Context, s State, _ struct{}, _ string) (State, error) {
			s.Gathered = true
			return s, nil
		},
	}
}
