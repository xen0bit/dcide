package flow

import (
	"context"
	"testing"

	"github.com/xen0bit/dcide/internal/engine"
)

func TestEach(t *testing.T) {
	got := Each([]Input{{Path: "a.txt"}, {Name: "text", Text: "note"}, {Path: "b.txt"}})
	if len(got) != 2 {
		t.Fatalf("%d runs, not 2", len(got))
	}
	for i, want := range []string{"a.txt", "b.txt"} {
		if len(got[i]) != 2 || got[i][0].Label() != want || !got[i][0].Item || got[i][1].Text != "note" || got[i][1].Item {
			t.Errorf("run %d reads %+v", i, got[i])
		}
	}
	if Each([]Input{{Text: "only text"}}) != nil {
		t.Error("text alone is no file to run over")
	}
}

func TestNamesFilesAndTextClash(t *testing.T) {
	ask := func(id string, reads ...string) Node { return Node{ID: id, Kind: KindAsk, Inputs: reads} }
	for _, c := range []struct {
		name  string
		nodes []Node
		names bool
		clash string
	}{
		{"reads everything", []Node{ask("x")}, false, "x"},
		{"item and text", []Node{ask("x", "item"), ask("y", "text")}, false, ""},
		{"by name", []Node{ask("x", "a.txt")}, true, ""},
	} {
		f := &Flow{Nodes: c.nodes}
		if got := f.NamesFiles(); got != c.names {
			t.Errorf("%s: NamesFiles %v", c.name, got)
		}
		if got := f.TextClash([]Input{{Path: "a.txt", Item: true}, {Name: "text", Text: "t"}}); got != c.clash {
			t.Errorf("%s: TextClash %q, not %q", c.name, got, c.clash)
		}
	}
}

// TestItemIsRead runs a node that reads "item": the run's file, whatever
// it is called.
func TestItemIsRead(t *testing.T) {
	f := New("each")
	n := f.Node("ask")
	n.Inputs = []string{ItemName}
	var read []string
	r := Runner{Ask: func(_ context.Context, q Request) (*engine.Result, error) {
		for _, s := range q.Sources {
			read = append(read, s.Name)
		}
		return nil, context.Canceled
	}}
	for _, ins := range Each([]Input{{Path: "a.txt"}, {Path: "b.txt"}, {Name: "text", Text: "t"}}) {
		r.Run(context.Background(), f, "", ins)
	}
	if len(read) != 2 || read[0] != "a.txt" || read[1] != "b.txt" {
		t.Errorf("read %v", read)
	}
	for _, i := range f.Check() {
		if i.Node == "ask" {
			t.Errorf("check: %s", i.Message)
		}
	}
}
