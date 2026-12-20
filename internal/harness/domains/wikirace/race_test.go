package wikirace

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/harness/deciders"
)

// tinyWiki is three articles: Rubber duck links to Bath, Bath to Moon.
type tinyWiki struct{}

func (tinyWiki) Article(_ context.Context, title string) (Article, error) {
	links := map[string][]string{"Rubber duck": {"Bath", "Toy"}, "Bath": {"Moon"}, "Toy": {"Rubber duck"}}
	l, ok := links[title]
	if !ok {
		return Article{}, &WikiError{"no article " + title}
	}
	return Article{Title: title, Sections: []Section{{Name: "", Links: l}}}, nil
}

func (tinyWiki) Summary(_ context.Context, title string) (string, string, error) {
	return title, "Earth's only natural satellite.", nil
}

func TestRace(t *testing.T) {
	f := &deciders.Fake{Policy: deciders.Answering(0.5, func(ls []string) string { return ls[0] })}
	r, err := harness.RunnerOf(Domain(DefaultTexts, tinyWiki{})).Run(context.Background(), filepath.Join("examples", "cases", "rubber-duck-to-moon"), f, harness.CaseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var o Outcome
	if err := json.Unmarshal(r.Outcome, &o); err != nil {
		t.Fatal(err)
	}
	if o.Result != "reached" || o.Hops != 2 {
		t.Fatalf("outcome %s (%s)", r.Outcome, r.Result.Error)
	}
}

func TestLinksIn(t *testing.T) {
	got := LinksIn(`<a href="/wiki/Moon" title="Moon">Moon</a> <a href="/wiki/Help:X">x</a> <a href="/wiki/Bath#History">b</a> <a href="/wiki/Moon">again</a>`, "Rubber duck")
	if len(got) != 2 || got[0] != "Moon" || got[1] != "Bath" {
		t.Fatalf("links %v", got)
	}
}
