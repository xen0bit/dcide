package judge

import (
	"regexp"
	"sort"
	"strings"
)

// Term is a search term, the items it comes from, and whether the task's
// documents mention it.
type Term struct {
	Term        string
	Items       []string
	InDocuments bool
}

const months = "January|February|March|April|May|June|July|August|September|October|November|December"

// termPatterns find quoted text, amounts, durations, dates, references to
// sections and capitalized names; group 1 is the term. Go's regexps have no
// lookaround, so the single-quote pattern takes its neighbours into the
// match instead.
var termPatterns = []*regexp.Regexp{
	regexp.MustCompile(`[“"]([^”"\n]{3,60})[”"]`),
	regexp.MustCompile(`[\s(]'([^'\n]{3,60})'(?:[\s.,;:)])`),
	regexp.MustCompile(`(?i)((?:[$€£₹]|\b(?:USD|EUR|GBP|INR|AED|OMR|CHF)\s?)\d[\d,.]*(?:\s?(?:million|billion|crore|lakh|m|bn|k)\b)?)`),
	regexp.MustCompile(`(?i)\b(\d[\d,.]*\s?(?:%|percent|per cent|days?|business days|months?|years?|hours?|weeks?|acres?|hectares?|sq\.?\s?ft|square feet|words))\b`),
	regexp.MustCompile(`\b(\d{1,2}\s(?:` + months + `)\s\d{4}|(?:` + months + `)\s\d{1,2},?\s\d{4})\b`),
	regexp.MustCompile(`\b((?:Section|Clause|Article|Schedule|Annex|Exhibit|Paragraph|Rule|Regulation|§)\s?\d+[A-Za-z]?(?:\.\d+)*(?:\([a-z0-9]+\))*)`),
	regexp.MustCompile(`\b((?:[A-Z][a-z]+|[A-Z]{2,})(?:\s(?:of|and|the|for|de|du|&)\s|\s)(?:[A-Z][a-z]+|[A-Z]{2,})(?:\s(?:[A-Z][a-z]+|[A-Z]{2,})){0,3})\b`),
}

var (
	genericRE = regexp.MustCompile(`^(PASS|FAIL|The|This|If|It|A|An|Output|Answer|For|In|On|At|By|Do|Does|N/A)\b`)
	twoDigit  = regexp.MustCompile(`^\d{1,2}$`)
	trailPunc = regexp.MustCompile(`[.,;:]$`)
	digitRE   = regexp.MustCompile(`\d`)
)

// TermsIn are the terms worth searching in text.
func TermsIn(text string) []string {
	var out []string
	for _, re := range termPatterns {
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			t := trailPunc.ReplaceAllString(strings.TrimSpace(m[1]), "")
			if textLen(t) >= 3 && !genericRE.MatchString(t) && !twoDigit.MatchString(t) {
				out = append(out, t)
			}
		}
	}
	return out
}

// SearchTerms are the rubric's terms, then the figures the answer cites,
// kept only when some file mentions them, those the documents mention first.
func SearchTerms(c *Case) []Term {
	answerText := roleText(c, RoleAnswer)
	answer := strings.ToLower(answerText)
	docs := strings.ToLower(roleText(c, RoleDocument))
	type entry struct {
		term  string
		items []string
	}
	var order []string
	seen := map[string]*entry{}
	collect := func(terms []string, item string) {
		for _, t := range terms {
			k := strings.ToLower(t)
			e, ok := seen[k]
			if !ok {
				e = &entry{term: t}
				if item != "" {
					e.items = []string{item}
				}
				seen[k] = e
				order = append(order, k)
			} else if item != "" && !contains(e.items, item) {
				e.items = append(e.items, item)
			}
		}
	}
	for _, it := range c.Items {
		collect(TermsIn(it.Text), it.ID)
	}
	var figures []string
	for _, t := range TermsIn(answerText) {
		if digitRE.MatchString(t) {
			figures = append(figures, t)
		}
	}
	collect(figures, "")
	var out []Term
	for _, k := range order {
		e := seen[k]
		inDocs := strings.Contains(docs, k)
		if !inDocs && !strings.Contains(answer, k) {
			continue
		}
		out = append(out, Term{Term: e.term, Items: append([]string{}, e.items...), InDocuments: inDocs})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].InDocuments && !out[j].InDocuments })
	return out
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func roleText(c *Case, role string) string {
	var lines []string
	for _, f := range c.Files {
		if f.Role != role {
			continue
		}
		for _, u := range f.Units {
			lines = append(lines, u.Text)
		}
	}
	return strings.Join(lines, "\n")
}
