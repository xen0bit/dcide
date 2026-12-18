package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/prompt"
)

// fake answers every question from a table, by type, and records what it
// was asked.
type fake struct {
	req     d1.Request
	noul    float64
	opened  d1.Options
	closed  bool
	failAsk error
}

func (f *fake) Ask(_ context.Context, req d1.Request) (*d1.Response, error) {
	f.req = req
	if f.failAsk != nil {
		return nil, f.failAsk
	}
	out := map[string]any{}
	for _, q := range req.Questions {
		switch q.Question.Type {
		case prompt.Noul:
			out[q.Name] = map[string]any{"type": "noul", "noul": f.noul}
		case prompt.Choice:
			if q.Question.Multiple {
				out[q.Name] = map[string]any{"type": "choice", "choices": []any{q.Question.Options[0].Name, q.Question.Options[1].Name}, "probabilities": map[string]any{}}
			} else {
				out[q.Name] = map[string]any{"type": "choice", "choice": q.Question.Options[0].Name, "confidence": 0.9}
			}
		case prompt.Score:
			out[q.Name] = map[string]any{"type": "score", "score": 2}
		case prompt.Number:
			out[q.Name] = map[string]any{"type": "number", "number": 482.5}
		case prompt.Text:
			out[q.Name] = map[string]any{"type": "text", "text": nil, "found": 0.1}
		case prompt.Box:
			out[q.Name] = map[string]any{"type": "box", "box": map[string]any{"top": 0.1}, "found": 0.9}
		default:
			out[q.Name] = map[string]any{"type": q.Question.Type}
		}
	}
	return &d1.Response{Answers: out, InputTokens: 42, Seconds: 0.5}, nil
}

func (f *fake) Info() d1.Info { return d1.Info{Device: "cpu"} }
func (f *fake) Close()        { f.closed = true }

type result struct {
	code           int
	stdout, stderr string
	model          *fake
}

func runWith(t *testing.T, stdin string, tty bool, args ...string) result {
	t.Helper()
	isolate(t)
	m := &fake{noul: 0.8}
	var out, errb bytes.Buffer
	env := Env{
		Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errb, StdinTTY: tty,
		Open: func(_ context.Context, o d1.Options) (Model, error) {
			m.opened = o
			return m, nil
		},
		Version: "test",
	}
	code := Main(args, env)
	return result{code, out.String(), errb.String(), m}
}

func runT(t *testing.T, stdin string, args ...string) result {
	t.Helper()
	return runWith(t, stdin, false, args...)
}

func TestDefaultOutputIsOrderedEnvelope(t *testing.T) {
	r := runT(t, "I was charged twice\n", "zeta=Is it billing?", "alpha=Is it urgent?")
	if r.code != ExitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if r.model.req.State != "I was charged twice" {
		t.Errorf("state = %#v", r.model.req.State)
	}
	if !strings.HasPrefix(r.stdout, `{"answers":{"zeta":`) || !strings.Contains(r.stdout, `"input_tokens":42`) || !strings.Contains(r.stdout, `"device":"cpu"`) {
		t.Errorf("stdout = %s", r.stdout)
	}
	if !r.model.closed {
		t.Error("the model was not closed")
	}
}

func TestUnnamedQuestionsAreNumbered(t *testing.T) {
	r := runT(t, "x", "--raw", "One?", "Two?", "-c", "Pick", "--options", "a,b")
	var got map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil {
		t.Fatalf("%v: %s", err, r.stdout)
	}
	for _, n := range []string{"q1", "q2", "q3"} {
		if _, ok := got[n]; !ok {
			t.Errorf("no %s in %s", n, r.stdout)
		}
	}
}

func TestAnswerScalars(t *testing.T) {
	r := runT(t, "x", "-a", "Yes?",
		"-c", "Pick", "-o", "cat", "-o", "dog",
		"-c", "Many", "--options", "a,b,c", "--multiple",
		"--score", "Rate", "--levels", "lo,mid,hi",
		"-n", "Total", "--unit", "EUR",
		"--text", "Who",
	)
	if r.code != ExitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	want := "0.8\ncat\na,b\n2\n482.5\n\n"
	if r.stdout != want {
		t.Errorf("stdout = %q, want %q", r.stdout, want)
	}
}

func TestExitCode(t *testing.T) {
	for _, c := range []struct {
		threshold string
		want      int
	}{{"0.5", ExitOK}, {"0.9", ExitNo}} {
		r := runT(t, "x", "-e", "--threshold", c.threshold, "Spam?")
		if r.code != c.want || r.stdout != "" {
			t.Errorf("threshold %s: exit %d, stdout %q; want %d and nothing", c.threshold, r.code, r.stdout, c.want)
		}
	}
	if r := runT(t, "x", "-e", "-a", "Spam?"); r.code != ExitOK || r.stdout != "0.8\n" {
		t.Errorf("-e -a: exit %d, stdout %q", r.code, r.stdout)
	}
	for _, args := range [][]string{{"-e", "One?", "Two?"}, {"-e", "-c", "Pick", "-o", "a", "-o", "b"}} {
		if r := runT(t, "x", args...); r.code != ExitError {
			t.Errorf("%v: exit %d, want %d", args, r.code, ExitError)
		}
	}
}

// A shortcut and the same question in --schema are one question.
func TestShortcutsMatchSchema(t *testing.T) {
	cases := []struct {
		args   []string
		schema string
	}{
		{[]string{"spam=Is it spam?", "--if-yes", "unsolicited ads"},
			`{"spam": {"type": "noul", "instructions": "Is it spam?", "criteria": {"true": "unsolicited ads"}}}`},
		{[]string{"-c", "dept=Which department?", "-o", "billing=Charges", "-o", "shipping"},
			`{"dept": {"type": "choice", "instructions": "Which department?", "criteria": {"billing": "Charges", "shipping": null}}}`},
		{[]string{"-c", "tags=Which apply?", "--options", "a,b", "--multiple"},
			`{"tags": {"type": "choice", "instructions": "Which apply?", "criteria": {"a": null, "b": null}, "multiple": true}}`},
		{[]string{"--score", "u=How urgent?", "--level", "low", "--level", "high"},
			`{"u": {"type": "score", "instructions": "How urgent?", "criteria": ["low", "high"]}}`},
		{[]string{"-n", "t=Total?", "--unit", "EUR"},
			`{"t": {"type": "number", "instructions": "Total?", "unit": "EUR"}}`},
		{[]string{"-n", "age=How old?", "--range", "0,100", "--step", "5"},
			`{"age": {"type": "number", "instructions": "How old?", "range": [0, 100], "step": 5}}`},
		{[]string{"--boxes", "cups=Every cup", "--max", "4"},
			`{"cups": {"type": "boxes", "instructions": "Every cup", "max": 4}}`},
		{[]string{"--date", "d=When?"}, `{"d": {"type": "date", "instructions": "When?"}}`},
	}
	for _, c := range cases {
		a := runT(t, "x", c.args...)
		b := runT(t, "x", "-s", c.schema)
		if a.code != ExitOK || b.code != ExitOK {
			t.Errorf("%v: exits %d (%s) and %d (%s)", c.args, a.code, a.stderr, b.code, b.stderr)
			continue
		}
		// Raw is the JSON each was parsed from, numbers as the flags and
		// the decoder type them; the questions are what must agree.
		for _, qs := range [][]prompt.Named{a.model.req.Questions, b.model.req.Questions} {
			for i := range qs {
				qs[i].Question.Raw = nil
			}
		}
		if !reflect.DeepEqual(a.model.req.Questions, b.model.req.Questions) {
			t.Errorf("%v:\n flags  %+v\n schema %+v", c.args, a.model.req.Questions, b.model.req.Questions)
		}
	}
}

func TestSchemaForms(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "q.json")
	writeFile(t, file, `{"a": {"type": "noul", "instructions": "A?"}}`)
	if r := runT(t, "x", "-s", file); r.code != ExitOK || r.model.req.Questions[0].Name != "a" {
		t.Errorf("schema file: exit %d %s", r.code, r.stderr)
	}
	// A whole request: its questions are used.
	if r := runT(t, "x", "-s", `{"state": "ignored", "questions": {"b": {"type": "noul", "instructions": "B?"}}}`); r.code != ExitOK || r.model.req.Questions[0].Name != "b" {
		t.Errorf("request object: exit %d %s", r.code, r.stderr)
	}
	// A question named "questions" is a question, not a request.
	if r := runT(t, "x", "-s", `{"questions": {"type": "noul", "instructions": "Q?"}}`); r.code != ExitOK || r.model.req.Questions[0].Name != "questions" {
		t.Errorf("question named questions: exit %d %s", r.code, r.stderr)
	}
	// Schema on stdin, input from --state.
	r := runT(t, `{"c": {"type": "noul", "instructions": "C?"}}`, "-s", "-", "--state", "hello")
	if r.code != ExitOK || r.model.req.State != "hello" {
		t.Errorf("schema on stdin: exit %d %s, state %#v", r.code, r.stderr, r.model.req.State)
	}
	// Shortcuts come first, then the schema's questions.
	r = runT(t, "x", "First?", "-s", `{"z": {"type": "noul", "instructions": "Z?"}}`)
	if names := questionNames(r.model.req.Questions); !reflect.DeepEqual(names, []string{"q1", "z"}) {
		t.Errorf("names %v", names)
	}
	// stdin cannot be both.
	if r := runT(t, "x", "-s", "-", "-f", "-"); r.code != ExitError {
		t.Errorf("stdin as schema and input: exit %d", r.code)
	}
}

func TestUsageErrors(t *testing.T) {
	cases := map[string][]string{
		"no question":               {},
		"option without choice":     {"-o", "a"},
		"option on a noul":          {"-q", "Spam?", "-o", "a"},
		"unit on a choice":          {"-c", "Pick", "-o", "a", "-o", "b", "--unit", "kg"},
		"choice without options":    {"-c", "Pick"},
		"duplicate names":           {"a=One?", "a=Two?"},
		"raw and answer":            {"--raw", "-a", "Q?"},
		"bad range":                 {"-n", "N?", "--range", "5"},
		"unknown flag":              {"--nope", "Q?"},
		"bad schema":                {"-s", `{"a": {"type": "noul"}}`},
		"unknown key in the schema": {"-s", `{"a": {"type": "noul", "instructions": "A?", "criterion": {}}}`},
		"bad type":                  {"-t", "sound", "Q?"},
	}
	for name, args := range cases {
		r := runT(t, "x", args...)
		if r.code != ExitError || !strings.HasPrefix(r.stderr, "dcide: ") {
			t.Errorf("%s: exit %d, stderr %q", name, r.code, r.stderr)
		}
	}
}

func TestModifiersBeforeQuestionFlagsGoToThePositional(t *testing.T) {
	r := runT(t, "x", "--if-yes", "ads", "Spam?")
	if r.code != ExitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if q := r.model.req.Questions[0].Question; q.NoulYes == nil || *q.NoulYes != "ads" {
		t.Errorf("criteria not applied: %+v", q)
	}
}

func TestQuestionTextWithEquals(t *testing.T) {
	r := runT(t, "x", "Is x = 1?", "--raw")
	if r.code != ExitOK || r.model.req.Questions[0].Name != "q1" || r.model.req.Questions[0].Question.Instructions != "Is x = 1?" {
		t.Errorf("exit %d, questions %+v", r.code, r.model.req.Questions)
	}
}

func TestInputs(t *testing.T) {
	// A terminal on stdin and nothing else: nothing to ask about.
	if r := runWith(t, "", true, "Q?"); r.code != ExitError || !strings.Contains(r.stderr, "nothing to ask about") {
		t.Errorf("tty stdin: exit %d %q", r.code, r.stderr)
	}
	// Piped but empty.
	if r := runT(t, "  \n", "Q?"); r.code != ExitError {
		t.Errorf("empty stdin: exit %d", r.code)
	}
	// --state instead of stdin, which is then not read.
	if r := runT(t, "ignored", "--state", "inline", "Q?"); r.code != ExitOK || r.model.req.State != "inline" {
		t.Errorf("--state: exit %d %s, state %#v", r.code, r.stderr, r.model.req.State)
	}
	// JSON on stdin is a JSON state; --type text keeps it text.
	if r := runT(t, `{"a": 1}`, "Q?"); r.code != ExitOK {
		t.Errorf("json: exit %d", r.code)
	} else if _, ok := r.model.req.State.(prompt.Object); !ok {
		t.Errorf("json state is %T", r.model.req.State)
	}
	if r := runT(t, `{"a": 1}`, "-t", "text", "Q?"); r.model.req.State != `{"a": 1}` {
		t.Errorf("--type text: state %#v", r.model.req.State)
	}
	// A picture file, and text piped alongside with -f -.
	png := filepath.Join("..", "d1", "testdata", "shapes.png")
	r := runT(t, "a caption", "-f", "-", "-f", png, "--box", "Where?")
	if r.code != ExitOK || r.model.req.State != "a caption" || len(r.model.req.Media) != 1 || r.model.req.Media[0].Picture == nil {
		t.Errorf("-f - -f png: exit %d %s", r.code, r.stderr)
	}
}

func TestModelFlagsOverrideEnvironment(t *testing.T) {
	t.Setenv("DCIDE_DEVICE", "gpu")
	t.Setenv("DCIDE_THREADS", "3")
	r := runT(t, "x", "--device", "cpu", "--max-tokens", "100", "Q?")
	if o := r.model.opened; o.Device != "cpu" || o.Threads != 3 || o.MaxTokens != 100 || !o.Offline {
		t.Errorf("options %+v", o)
	}
}

func TestPwrqEnvironmentStillWorks(t *testing.T) {
	t.Setenv("PWRQ_D1_DEVICE", "coreml")
	if r := runT(t, "x", "Q?"); r.model.opened.Device != "coreml" {
		t.Errorf("device %q", r.model.opened.Device)
	}
}

func TestAskErrorIsExit2(t *testing.T) {
	m := &fake{failAsk: errors.New("boom")}
	var out, errb bytes.Buffer
	isolate(t)
	code := Main([]string{"Q?"}, Env{Stdin: strings.NewReader("x"), Stdout: &out, Stderr: &errb,
		Open: func(context.Context, d1.Options) (Model, error) { return m, nil }})
	if code != ExitError || !strings.Contains(errb.String(), "boom") {
		t.Errorf("exit %d, stderr %q", code, errb.String())
	}
}

func TestHelpAndVersion(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}} {
		if r := runWith(t, "", true, args...); r.code != ExitOK || !strings.Contains(r.stdout, "Usage:") {
			t.Errorf("%v: exit %d", args, r.code)
		}
	}
	for _, args := range [][]string{{"--version"}, {"version"}} {
		if r := runWith(t, "", true, args...); r.code != ExitOK || r.stdout != "dcide test\n" {
			t.Errorf("%v: exit %d, %q", args, r.code, r.stdout)
		}
	}
	// "-- status" asks a question named status rather than running the
	// subcommand.
	if r := runT(t, "x", "--", "status"); r.code != ExitOK || r.model.req.Questions[0].Question.Instructions != "status" {
		t.Errorf("-- status: exit %d %s", r.code, r.stderr)
	}
}

func questionNames(qs []prompt.Named) []string {
	out := make([]string, len(qs))
	for i, q := range qs {
		out[i] = q.Name
	}
	return out
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
