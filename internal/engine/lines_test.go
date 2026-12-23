package engine

import (
	"reflect"
	"testing"
)

func TestAddLines(t *testing.T) {
	text := "\nécole\nfour\nend"
	for _, c := range []struct {
		span []any
		want any
	}{
		{[]any{1, 6}, []any{2, 2}}, // école, counted in characters
		{[]any{1, 7}, []any{2, 2}}, // and the end of its line
		{[]any{7, 11}, []any{3, 3}},
		{[]any{1, 13}, []any{2, 4}},
		{[]any{0, 0}, []any{1, 1}},
		{nil, nil},
	} {
		a := map[string]any{"type": "text", "span": any(c.span)}
		if c.span == nil {
			a["span"] = nil
		}
		addLines(map[string]any{"q": a, "other": 1}, text)
		if !reflect.DeepEqual(a["lines"], c.want) {
			t.Errorf("%v: lines %v, want %v", c.span, a["lines"], c.want)
		}
	}
}
