package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/fakemodel"
	"github.com/xen0bit/dcide/internal/input"
)

func questions(t *testing.T, names ...string) []prompt.Named {
	t.Helper()
	var out []prompt.Named
	for _, n := range names {
		q, err := prompt.ParseQuestion(map[string]any{"type": "noul", "instructions": n + "?"})
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, prompt.Named{Name: n, Question: q})
	}
	return out
}

func TestRunKeepsQuestionOrder(t *testing.T) {
	res, err := Run(context.Background(), &fakemodel.Model{}, Job{
		Questions: questions(t, "zeta", "alpha", "mid"),
		Sources:   []input.Source{{Name: "stdin", Data: []byte("yes")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := res.MarshalAnswers()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"zeta":{"noul":0.9,"type":"noul"},"alpha":{"noul":0.9,"type":"noul"},"mid":{"noul":0.9,"type":"noul"}}`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if res.Device != "fake" {
		t.Errorf("device %q", res.Device)
	}
}

func TestPrepareRefusesBadInputBeforeTheModel(t *testing.T) {
	for name, src := range map[string]input.Source{
		"empty":    {Name: "stdin", Data: []byte(" \n")},
		"bad json": {Name: "stdin", Data: []byte("{x"), Kind: input.JSON},
		"missing":  {Name: "gone.png", Path: "/nonexistent/gone.png"},
	} {
		_, err := Prepare(Job{Questions: questions(t, "a"), Sources: []input.Source{src}})
		var ie *InputError
		if !errors.As(err, &ie) {
			t.Errorf("%s: %v is not an InputError", name, err)
		}
	}
	if _, err := Prepare(Job{Sources: []input.Source{{Data: []byte("x")}}}); err == nil {
		t.Error("a job without questions was accepted")
	}
}

func TestOrderedAnswersEscapesNothingHTML(t *testing.T) {
	got, err := OrderedAnswers([]string{"a<b"}, map[string]any{"a<b": map[string]any{"text": "x & y"}})
	if err != nil || string(got) != `{"a<b":{"text":"x & y"}}` {
		t.Errorf("%s, %v", got, err)
	}
}
