package session

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/xen0bit/dcide/internal/flow"
)

// StepThen is where a step went, in a few words.
func StepThen(s flow.Step) string {
	switch {
	case s.Kind == flow.KindEnd:
		return "ends: " + s.Ending
	case s.Next == "":
		return ""
	case s.Took == "next" || s.Took == "otherwise":
		return "→ " + s.Next
	}
	t := "→ " + s.Next + "  (" + s.Took
	if s.Prob != nil {
		t += fmt.Sprintf(", p=%.2f", *s.Prob)
	}
	return t + ")"
}

// AnswersLine is a step's answers in a few words.
func AnswersLine(s flow.Step) string {
	var set []string
	for _, k := range slices.Sorted(maps.Keys(s.Set)) {
		set = append(set, k+"="+VarText(s.Set[k]))
	}
	m := s.AnswerMap()
	var parts []string
	for _, n := range s.AnswerNames() {
		v := VarText(m[n])
		if a, ok := m[n].(map[string]any); ok && a["type"] != nil {
			var err error
			if v, err = Scalar(a); err != nil {
				v = "?"
			}
		}
		parts = append(parts, n+": "+v)
	}
	line := strings.Join(append(parts, set...), ", ")
	if s.Edited {
		line = "✎ " + line
	} else if s.Replayed {
		line = "↺ " + line
	}
	return line
}

// VarText is a variable's value in a few words: a list by how long it is.
func VarText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		if len(x) == 1 {
			return "[1 item]"
		}
		return fmt.Sprintf("[%d items]", len(x))
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	if r := []rune(string(b)); len(r) > 120 {
		return string(r[:119]) + "…"
	}
	return string(b)
}

// RunLines are a run as lines to compare: a step a line, and its answers.
func RunLines(r *flow.Run) []string {
	var out []string
	for i, s := range r.Steps {
		out = append(out, fmt.Sprintf("%d %s %s", i+1, s.Node, StepThen(s)))
		if l := AnswersLine(s); l != "" {
			out = append(out, "    "+strings.TrimLeft(l, "✎↺ "))
		}
		for _, sub := range s.Runs {
			out = append(out, "    "+sub.ItemName()+": "+sub.Outcome())
		}
	}
	return append(out, "outcome: "+r.Outcome())
}

// DiffLines is b against a, line by line: "  " kept, "- " only in a, "+ "
// only in b.
func DiffLines(a, b []string) []string {
	n, m := len(a), len(b)
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out []string
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			out = append(out, "  "+a[i])
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			out = append(out, "- "+a[i])
			i++
		default:
			out = append(out, "+ "+b[j])
			j++
		}
	}
	for ; i < n; i++ {
		out = append(out, "- "+a[i])
	}
	for ; j < m; j++ {
		out = append(out, "+ "+b[j])
	}
	return out
}
