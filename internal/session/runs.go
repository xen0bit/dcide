package session

import (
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
	if len(s.Set) > 0 {
		var parts []string
		for _, k := range slices.Sorted(maps.Keys(s.Set)) {
			parts = append(parts, fmt.Sprintf("%s=%v", k, s.Set[k]))
		}
		return strings.Join(parts, ", ")
	}
	m := s.AnswerMap()
	var parts []string
	for _, n := range s.AnswerNames() {
		v, err := Scalar(m[n])
		if s, ok := m[n].(string); ok {
			v = s // a sub-flow's ending
		} else if err != nil {
			v = "?"
		}
		parts = append(parts, n+": "+v)
	}
	line := strings.Join(parts, ", ")
	if s.Edited {
		line = "✎ " + line
	} else if s.Replayed {
		line = "↺ " + line
	}
	return line
}

// RunLines are a run as lines to compare: a step a line, and its answers.
func RunLines(r *flow.Run) []string {
	var out []string
	for i, s := range r.Steps {
		out = append(out, fmt.Sprintf("%d %s %s", i+1, s.Node, StepThen(s)))
		if l := AnswersLine(s); l != "" {
			out = append(out, "    "+strings.TrimLeft(l, "✎↺ "))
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
