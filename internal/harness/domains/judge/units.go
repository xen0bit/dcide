package judge

import (
	"html"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// TextUnits are text as one unit, or as groups of size lines when longer.
func TextUnits(text, label string, size int) []Unit {
	lines := strings.Split(text, "\n")
	if len(lines) <= size {
		return []Unit{{Label: "all", Text: text, Pages: []int{}}}
	}
	var out []Unit
	for start := 0; start < len(lines); start += size {
		end := min(start+size, len(lines))
		out = append(out, Unit{Label: label + " " + strconv.Itoa(start+1) + "-" + strconv.Itoa(end), Text: strings.Join(lines[start:end], "\n"), Pages: []int{}})
	}
	return out
}

// BlockUnits group whole blocks into units of up to maxLines lines, never
// splitting a block.
func BlockUnits(blocks []string, label string, maxLines int) []Unit {
	var kept []string
	total := 0
	for _, b := range blocks {
		if strings.TrimSpace(b) != "" {
			kept = append(kept, b)
			total += strings.Count(b, "\n") + 1
		}
	}
	if total <= maxLines {
		return []Unit{{Label: "all", Text: strings.Join(kept, "\n"), Pages: []int{}}}
	}
	var out []Unit
	start := 1
	var cur []string
	lines := 0
	flush := func() {
		end := start + lines - 1
		out = append(out, Unit{Label: label + " " + strconv.Itoa(start) + "-" + strconv.Itoa(end), Text: strings.Join(cur, "\n"), Pages: []int{}})
		start, cur, lines = end+1, nil, 0
	}
	for _, b := range kept {
		n := strings.Count(b, "\n") + 1
		if len(cur) > 0 && lines+n > maxLines {
			flush()
		}
		cur = append(cur, b)
		lines += n
	}
	if len(cur) > 0 {
		flush()
	}
	return out
}

// unitWords are the words of units.
func unitWords(units []Unit) int {
	n := 0
	for _, u := range units {
		n += len(strings.Fields(u.Text))
	}
	return n
}

var (
	scriptStyle = regexp.MustCompile(`(?is)<script[\s\S]*?</script>|<style[\s\S]*?</style>`)
	blockEnds   = regexp.MustCompile(`(?i)<br\s*/?>|</(p|div|tr|li|h[1-6])>`)
	anyTag      = regexp.MustCompile(`<[^>]+>`)
)

// HTMLText is the visible text of an HTML page.
func HTMLText(s string) string {
	s = scriptStyle.ReplaceAllString(s, "")
	s = blockEnds.ReplaceAllString(s, "\n")
	s = anyTag.ReplaceAllString(s, " ")
	return html.UnescapeString(s)
}

// Matching the units a reader took from a file with the pages of the file
// laid out, by shared runs of words.
const (
	runWords       = 4
	minSharedRuns  = 3
	minSharedRatio = 0.1
)

func wordsOf(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

func runsOf(s string) map[string]bool {
	w := wordsOf(s)
	out := map[string]bool{}
	for i := 0; i+runWords <= len(w); i++ {
		out[strings.Join(w[i:i+runWords], " ")] = true
	}
	return out
}

func shared(a, b map[string]bool) int {
	if len(a) > len(b) {
		a, b = b, a
	}
	n := 0
	for r := range a {
		if b[r] {
			n++
		}
	}
	return n
}

// UnitPages are the pages that hold each unit's text, given each page's
// text; a unit no page matches gets the pages between its neighbours'.
func UnitPages(units []Unit, pageTexts []string) [][]int {
	pages := make([]map[string]bool, len(pageTexts))
	for i, t := range pageTexts {
		pages[i] = runsOf(t)
	}
	matched := make([][]int, len(units))
	for i, u := range units {
		runs := runsOf(u.Text)
		for j, p := range pages {
			n := shared(runs, p)
			need := max(float64(min(minSharedRuns, len(runs))), minSharedRatio*float64(min(len(runs), len(p))))
			if n > 0 && float64(n) >= need {
				matched[i] = append(matched[i], j+1)
			}
		}
	}
	out := make([][]int, len(units))
	for i, m := range matched {
		if len(m) > 0 || len(pageTexts) == 0 {
			out[i] = append([]int{}, m...)
			continue
		}
		from := 1
		for k := i - 1; k >= 0; k-- {
			if len(matched[k]) > 0 {
				from = matched[k][len(matched[k])-1]
				break
			}
		}
		to := len(pageTexts)
		for k := i + 1; k < len(matched); k++ {
			if len(matched[k]) > 0 {
				to = matched[k][0]
				break
			}
		}
		for p := from; p <= max(from, to); p++ {
			out[i] = append(out[i], p)
		}
	}
	return out
}
