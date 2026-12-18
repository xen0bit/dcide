package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/fakemodel"
	"github.com/xen0bit/dcide/internal/input"
)

func fakeOpen(ctx context.Context, o d1.Options) (engine.Model, error) { return fakemodel.Open(ctx, o) }

func noul(text string) *QuestionSpec {
	return &QuestionSpec{From: "test", Type: prompt.Noul, Text: text}
}

func work(t *testing.T, specs ...*QuestionSpec) func([]input.Source) Work {
	t.Helper()
	qs, obj, err := BuildQuestions(specs, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := SchemaJSON(obj)
	if err != nil {
		t.Fatal(err)
	}
	return func(srcs []input.Source) Work {
		return Work{Job: engine.Job{Questions: qs, Sources: srcs}, Schema: raw}
	}
}

func TestLocalAskerLoadsOnceAndLogs(t *testing.T) {
	opens := 0
	var logged []string
	op := Openers{Open: func(ctx context.Context, o d1.Options) (engine.Model, error) {
		opens++
		return fakeOpen(ctx, o)
	}}
	h := Hooks{Log: func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }}
	a, err := NewAsker(context.Background(), Settings{Daemon: DaemonNever, Verbose: true}, op, h)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if a.Daemon() != nil {
		t.Error("a local asker reports a daemon")
	}
	w := work(t, noul("Yes?"))
	for _, text := range []string{"yes", "no"} {
		res, err := a.Ask(context.Background(), w([]input.Source{{Name: "s", Data: []byte(text)}}))
		if err != nil {
			t.Fatal(err)
		}
		want := 0.1
		if text == "yes" {
			want = 0.9
		}
		if got := res.Answers["q1"].(map[string]any)["noul"]; got != want {
			t.Errorf("%s: noul %v, want %v", text, got, want)
		}
	}
	if opens != 1 {
		t.Errorf("opened %d times", opens)
	}
	if len(logged) == 0 || !strings.HasPrefix(logged[0], "d1-2B") {
		t.Errorf("logged %q", logged)
	}
}

func TestLocalAskerRefusesBadInputBeforeLoading(t *testing.T) {
	op := Openers{Open: func(context.Context, d1.Options) (engine.Model, error) {
		t.Fatal("loaded the model for an empty input")
		return nil, nil
	}}
	a, _ := NewAsker(context.Background(), Settings{Daemon: DaemonNever}, op, Hooks{})
	defer a.Close()
	_, err := a.Ask(context.Background(), work(t, noul("Q?"))([]input.Source{{Name: "s", Data: []byte("  ")}}))
	var ie *engine.InputError
	if !errors.As(err, &ie) {
		t.Errorf("err %v", err)
	}
}

func TestNewAskerUsageErrors(t *testing.T) {
	op := Openers{Open: fakeOpen}
	var ue UsageError
	if _, err := NewAsker(context.Background(), Settings{Daemon: "sometimes"}, op, Hooks{}); !errors.As(err, &ue) {
		t.Errorf("bad daemon mode: %v", err)
	}
	s := Settings{Daemon: DaemonNever}
	s.ASR.Language = "xx"
	if _, err := NewAsker(context.Background(), s, op, Hooks{}); !errors.As(err, &ue) {
		t.Errorf("bad language: %v", err)
	}
}

func TestCompatibleOnlyChecksExplicitSettings(t *testing.T) {
	st := &daemon.Status{Protocol: daemon.ProtocolVersion, State: daemon.StateReady, Options: daemon.ModelOptions{Device: "cpu"}}
	want := d1.Options{Device: "gpu"}
	if err := Compatible(st, want, nil); err != nil {
		t.Errorf("an environment device refused: %v", err)
	}
	if err := Compatible(st, want, map[string]bool{"device": true}); err == nil || !strings.Contains(err.Error(), "--device cpu, not gpu") {
		t.Errorf("an explicit device: %v", err)
	}
	if err := Compatible(st, d1.Options{Device: "CPU"}, map[string]bool{"device": true}); err != nil {
		t.Errorf("same device, other case: %v", err)
	}
}

func TestCompatibleModel(t *testing.T) {
	explicit := map[string]bool{"model": true}
	omni := &daemon.Status{Protocol: daemon.ProtocolVersion, State: daemon.StateReady, Options: daemon.ModelOptions{Model: "d1-omni-2B"}}
	old := &daemon.Status{Protocol: daemon.ProtocolVersion, State: daemon.StateReady} // held d1-2B, unnamed
	if err := Compatible(omni, d1.Options{Model: "d1-2B"}, nil); err != nil {
		t.Errorf("a model not asked for by name refused: %v", err)
	}
	if err := Compatible(omni, d1.Options{Model: "D1-Omni-2B"}, explicit); err != nil {
		t.Errorf("the same model: %v", err)
	}
	if err := Compatible(omni, d1.Options{}, explicit); err == nil || !strings.Contains(err.Error(), "is d1-omni-2B, not d1-2B") {
		t.Errorf("another model: %v", err)
	}
	if err := Compatible(old, d1.Options{Model: "d1-2B"}, explicit); err != nil {
		t.Errorf("an older daemon holding d1-2B: %v", err)
	}
	if err := Compatible(old, d1.Options{Model: "gpt"}, explicit); err == nil {
		t.Error("an unknown model accepted")
	}
}

func TestReadAs(t *testing.T) {
	var o input.Options
	ReadAs(&o, "d1-omni-2B")
	if !o.Hear || o.Blind || o.Model != "d1-omni-2B" {
		t.Errorf("omni: %+v", o)
	}
	o = input.Options{}
	ReadAs(&o, "")
	if o.Hear || o.Blind || o.Model != "d1-2B" {
		t.Errorf("default: %+v", o)
	}
}

func TestRunBatchOrderAndFailFast(t *testing.T) {
	a, _ := NewAsker(context.Background(), Settings{Daemon: DaemonNever}, Openers{Open: fakeOpen}, Hooks{})
	defer a.Close()
	w := work(t, noul("Yes?"))

	var got []string
	err := RunBatch(context.Background(), a, BatchSpec{Mode: EachLines, List: strings.NewReader("yes\n\nno\nYES\r\n"), Jobs: 3}, w, func(oc Outcome) {
		if oc.Err != nil {
			t.Errorf("%s: %v", oc.Name, oc.Err)
			return
		}
		got = append(got, oc.Shown)
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "yes,no,YES" {
		t.Errorf("order %q", got)
	}

	// Paths that do not exist fail; with fail-fast, nothing after the first
	// failure is reported as failing on its own.
	var failures int
	_ = RunBatch(context.Background(), a, BatchSpec{Mode: EachPaths, List: strings.NewReader("/nope/1\n/nope/2\n/nope/3\n/nope/4\n"), Jobs: 1, FailFast: true}, w, func(oc Outcome) {
		if oc.Err != nil {
			failures++
		}
	})
	if failures < 1 || failures > 2 {
		t.Errorf("fail-fast reported %d failures", failures)
	}
}

func TestRunBatchLineNumbersAndShared(t *testing.T) {
	a, _ := NewAsker(context.Background(), Settings{Daemon: DaemonNever}, Openers{Open: fakeOpen}, Hooks{})
	defer a.Close()
	var lines []int
	shared := []input.Source{{Name: "--state", Data: []byte("shared")}}
	err := RunBatch(context.Background(), a, BatchSpec{Mode: EachJSONL, List: strings.NewReader("{\"a\":1}\n\n{\"a\":2}\n"), Shared: shared, Jobs: 2}, work(t, noul("Q?")), func(oc Outcome) {
		lines = append(lines, oc.Line)
		if len(oc.Sources) != 2 || oc.Sources[1].Name != "--state" {
			t.Errorf("sources %+v", oc.Sources)
		}
	})
	if err != nil || len(lines) != 2 || lines[0] != 1 || lines[1] != 3 {
		t.Errorf("lines %v, err %v", lines, err)
	}
}

func TestBuildQuestionsNamesAndChecks(t *testing.T) {
	desc := "Charges"
	specs := []*QuestionSpec{
		noul("Urgent?"),
		{Name: "team", From: "question 2", Type: prompt.Choice, Text: "Team?", Options: prompt.Object{{Key: "billing", Value: desc}, {Key: "shipping"}}},
	}
	sc, err := ParseSchema([]byte(`{"questions": {"amount": {"type": "number", "instructions": "How much?", "unit": "USD"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	qs, obj, err := BuildQuestions(specs, sc)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, q := range qs {
		names = append(names, q.Name)
	}
	if strings.Join(names, ",") != "q1,team,amount" || len(obj) != 3 {
		t.Errorf("names %v", names)
	}
	raw, _ := SchemaJSON(obj)
	if !json.Valid(raw) || !strings.Contains(string(raw), `"billing": "Charges"`) {
		t.Errorf("schema %s", raw)
	}

	bad := &QuestionSpec{From: "question 1", Type: prompt.Score, Text: "How bad?", Levels: []string{"only one"}}
	if bad.Check() == nil {
		t.Error("a one-level score passed Check")
	}
	if _, _, err := BuildQuestions([]*QuestionSpec{bad}, nil); err == nil || !strings.HasPrefix(err.Error(), `question 1 "How bad?":`) {
		t.Errorf("err %v", err)
	}
	if _, _, err := BuildQuestions([]*QuestionSpec{{Name: "amount", From: "f", Type: prompt.Noul, Text: "X?"}}, sc); err == nil {
		t.Error("a duplicate name passed")
	}
}

func TestParseSchemaErrors(t *testing.T) {
	if _, err := ParseSchema([]byte(`{"a": `)); !IsNotJSON(err) {
		t.Errorf("truncated JSON: %v", err)
	}
	if _, err := ParseSchema([]byte(`{"a": {"type": "maybe", "instructions": "?"}}`)); err == nil || IsNotJSON(err) {
		t.Errorf("bad type: %v", err)
	}
	if _, err := ReadSchema(`{"a": `, nil); err == nil || !strings.HasPrefix(err.Error(), "--schema is not JSON: ") {
		t.Errorf("ReadSchema: %v", err)
	}
}

func TestScalarAndVerdict(t *testing.T) {
	cases := []struct {
		a    map[string]any
		want string
	}{
		{map[string]any{"type": "noul", "noul": 0.25}, "0.25"},
		{map[string]any{"type": "choice", "choice": "a"}, "a"},
		{map[string]any{"type": "choice", "choices": []any{"a", "b"}}, "a,b"},
		{map[string]any{"type": "text", "text": nil}, ""},
		{map[string]any{"type": "box", "box": map[string]any{"top": 0.5}}, `{"top":0.5}`},
	}
	for _, c := range cases {
		if got, err := Scalar(c.a); err != nil || got != c.want {
			t.Errorf("%v: %q %v", c.a, got, err)
		}
	}
	if yes, err := Verdict(map[string]any{"type": "noul", "noul": 0.5}, 0.5); !yes || err != nil {
		t.Error("0.5 at threshold 0.5 is yes")
	}
	if _, err := Verdict(map[string]any{"type": "choice"}, 0.5); !errors.Is(err, ErrExitCode) {
		t.Errorf("verdict of a choice: %v", err)
	}
	if TSVEscape("a\tb\nc\\") != `a\tb\nc\\` {
		t.Error("TSVEscape")
	}
}

func TestStatusReportJSONKeys(t *testing.T) {
	r := &StatusReport{Version: "v", Local: LocalReport{Skipped: "loaded"}}
	m := r.JSON()
	for _, k := range []string{"version", "model", "asr", "onnxruntime", "platform", "cache", "cached", "gpu", "daemon", "local"} {
		if _, ok := m[k]; !ok {
			t.Errorf("no %q", k)
		}
	}
	if _, ok := m["pwrq_cache"]; ok {
		t.Error("pwrq_cache without one")
	}
	if _, ok := (&StatusReport{}).JSON()["local"]; ok {
		t.Error("local without a probe")
	}
}

func TestSpecFromObjectRoundTrip(t *testing.T) {
	raw := `{"a": {"type": "noul", "instructions": "Yes?", "criteria": {"true": "it is", "false": "it is not"}},
	"b": {"type": "choice", "instructions": "Which?", "criteria": {"x": "the x", "y": null}, "multiple": true},
	"c": {"type": "score", "instructions": "How much?", "criteria": ["low", "high"]},
	"d": {"type": "number", "instructions": "How many?", "unit": "kg", "range": [1, 5], "step": 1},
	"e": {"type": "boxes", "instructions": "Each one", "max": 4}}`
	sc, err := ParseSchema([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range sc.Object {
		s, err := SpecFromObject(m.Key, m.Value)
		if err != nil {
			t.Fatalf("%s: %v", m.Key, err)
		}
		want, _ := prompt.PythonJSON(m.Value, -1)
		got, _ := prompt.PythonJSON(s.Object(), -1)
		if got != want {
			t.Errorf("%s: round trip\n got %s\nwant %s", m.Key, got, want)
		}
	}
	if _, err := SpecFromObject("bad", prompt.Object{{Key: "type", Value: "nope"}}); err == nil {
		t.Error("a bad question: want an error")
	}
}
