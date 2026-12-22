package gui

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/flow"
	"github.com/xen0bit/dcide/internal/input"
)

func TestGroupRuns(t *testing.T) {
	run := func(ending string, p float64, answers string) *flow.Run {
		s := flow.Step{Node: "read", Kind: flow.KindAsk, Answers: json.RawMessage(answers)}
		if p >= 0 {
			s.Prob = &p
		}
		return &flow.Run{Ending: ending, Steps: []flow.Step{s, {Node: ending, Kind: flow.KindEnd}}}
	}
	items := []eachItem{
		{"a", run("queue", 0.9, `{"spam": {"type": "noul", "noul": 0.1}, "n": {"type": "score", "score": 10}}`)},
		{"b", run("refund", 0.7, `{"spam": {"type": "noul", "noul": 0.8}, "n": {"type": "score", "score": 2}}`)},
		{"c", &flow.Run{Error: errors.New("bad file").Error()}},
		{"d", run("refund", -1, `{}`)},
		{"e", &flow.Run{Stopped: true, Error: "canceled"}},
	}
	show := func(gs []eachGroup) string {
		var out []string
		for _, g := range gs {
			s := g.name + ":"
			for _, b := range g.bars {
				s += items[b.index].path
			}
			out = append(out, s)
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		order []string
		q     *question
		want  string
	}{
		{[]string{"refund", "queue"}, nil, "refund:bd queue:a stopped:e failed:c"},
		{[]string{"yes", "no"}, &question{node: "read", name: "spam"}, "yes:b no:a not asked:cde"},
		{nil, &question{node: "read", name: "n"}, "2:b 10:a not asked:cde"},
	} {
		if got := show(groupRuns(items, c.order, c.q)); got != c.want {
			t.Errorf("groups %q, not %q", got, c.want)
		}
	}
	g := groupRuns(items, []string{"refund"}, nil)[0]
	if g.bars[0].v != 0.7 || !g.bars[0].strong || g.bars[1].v != 1 || g.bars[1].strong {
		t.Errorf("bars: %+v", g.bars)
	}
}

func TestPreviewText(t *testing.T) {
	memos := filepath.Join("..", "flow", "examples", "grade-memo", "memos")
	for _, name := range []string{"move-to-annual.txt", "move-to-annual.docx"} {
		p := filepath.Join(memos, name)
		if f := sniffFile(p); f.err != nil || f.kind != input.Text {
			t.Errorf("%s reads as %q: %v", name, f.kind, f.err)
		}
		if text, err := previewText(p); err != nil || !strings.Contains(text, "annual") {
			t.Errorf("%s: %.80q %v", name, text, err)
		}
	}
	long := filepath.Join(t.TempDir(), "long.txt")
	if err := os.WriteFile(long, []byte(strings.Repeat("é", 100<<10)+"\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	if text, err := previewText(long); err != nil || len(text) > 65<<10 || !strings.HasSuffix(text, "…") {
		t.Errorf("long: %d bytes, %v", len(text), err)
	}
}
