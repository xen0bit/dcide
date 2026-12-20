package deciders

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/xen0bit/dcide/internal/harness"
)

func questions() harness.Questions {
	return harness.Questions{
		{ID: "ok", Question: harness.BoolQuestion("Is it ok?", "yes", "no")},
		{ID: "pick", Question: harness.ChoiceQuestion("Which?", []harness.Label{{Label: "o1", Text: "one"}, {Label: "o2", Text: "two"}}...)},
		{ID: "grade", Question: harness.ScoreQuestion("How good?", []string{"bad", "fine", "great"}...)},
	}
}

func TestParseSpec(t *testing.T) {
	for in, want := range map[string]string{
		"fake/yes":                 "fake/yes",
		"typesafe/jev-latest":      "typesafe/jev-latest",
		"http://localhost:8080/#m": "http://localhost:8080#m",
		"human":                    "human/you",
	} {
		s, err := ParseSpec(in)
		if err != nil || s.String() != want {
			t.Errorf("%s: %v %v", in, s, err)
		}
	}
	for _, bad := range []string{"fake/maybe", "nope/x", "typesafe/"} {
		if _, err := ParseSpec(bad); err == nil {
			t.Errorf("%s passed", bad)
		}
	}
}

func TestSchemaAndAnswers(t *testing.T) {
	b, err := SchemaOf(questions())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(b), `{"ok":{"type":"noul"`) {
		t.Fatalf("schema %s", b)
	}
	as, err := ParseAnswers(questions(), json.RawMessage(`{"ok":{"noul":0.8},"pick":{"probabilities":{"o1":0.3,"o2":0.7}},"grade":{"probabilities":{"0":0,"1":0.5,"2":0.5}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if as["ok"].Probability != 0.8 || as["pick"].Choice != "o2" || as["grade"].Score != 1.5 {
		t.Fatalf("answers %+v", as)
	}
}

func TestSystemOne(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path != "/v1/systemone" || r.Header.Get("Authorization") != "Bearer k" {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		b, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(b), `"assets"`) || !strings.Contains(string(b), `"image_1"`) {
			http.Error(w, string(b), http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"answers":{"ok":{"noul":0.25},"pick":{"choice":"o1","probabilities":{"o1":0.9,"o2":0.1}},"grade":{"probabilities":{"2":1}}},"usage":{"input_tokens":100,"output_tokens":3}}`)
	}))
	defer srv.Close()
	d, closeFn, err := Open(Spec{Kind: KindHTTP, URL: srv.URL}, Env{Getenv: func(string) string { return "k,other" }, PricePerMTok: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()
	r, err := d.Decide(context.Background(), harness.Request{State: map[string]any{"x": 1}, Images: []harness.Image{{Label: "a", MimeType: "image/png", Data: []byte{1}}}, Questions: questions()})
	if err != nil {
		t.Fatal(err)
	}
	if r.StopReason != harness.StopOK || r.Answers["ok"].Probability != 0.25 || r.Answers["grade"].Score != 2 || r.Usage.Cost.Total != 0.0002 {
		t.Fatalf("result %+v", r)
	}
	if calls.Load() != 2 {
		t.Fatalf("%d calls", calls.Load())
	}
}

func TestHumanAnswers(t *testing.T) {
	qs := questions()
	in := strings.NewReader("y\n2\n1.5\n")
	var out strings.Builder
	h := &Human{Ask: Terminal(in, &out)}
	r, err := h.Decide(context.Background(), harness.Request{State: map[string]any{}, Questions: qs})
	if err != nil {
		t.Fatal(err)
	}
	if r.Answers["ok"].Probability != 1 || r.Answers["pick"].Choice != "o2" || r.Answers["grade"].Score != 1.5 {
		t.Fatalf("answers %+v", r.Answers)
	}
	if _, err := ParseHumanAnswer(qs[0].Question, "maybe"); err == nil {
		t.Fatal("maybe passed")
	}
}

func TestBudget(t *testing.T) {
	f, _ := FakeNamed("yes")
	b := &Budget{Decider: f, USD: 0.0015}
	req := harness.Request{State: map[string]any{}, Questions: questions()[:1]}
	for i := 0; i < 2; i++ {
		if _, err := b.Decide(context.Background(), req); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	if _, err := b.Decide(context.Background(), req); err == nil {
		t.Fatal("the third request passed the cap")
	}
}
