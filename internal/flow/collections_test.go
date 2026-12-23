package flow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/engine"
)

func evalIn(t *testing.T, src string, k facts) any {
	t.Helper()
	v, err := newEvaluator(context.Background()).eval(src, k, nil)
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	return v
}

func findingFacts() facts {
	var fs any
	_ = json.Unmarshal([]byte(`[
		{"file": "a.c", "lines": [3, 5], "severity": "high", "conf": 0.9},
		{"file": "a.c", "lines": [5, 7], "severity": "low", "conf": 0.4},
		{"file": "b.c", "lines": [3, 5], "severity": "high", "conf": 0.7},
		{"file": "b.c", "severity": "low"}]`), &fs)
	return facts{
		answers: map[string]map[string]any{"hunt-mem": {
			"q":    map[string]any{"type": "noul", "noul": 0.42},
			"kind": map[string]any{"type": "choice", "choice": "a", "confidence": 0.5, "probabilities": map[string]any{"a": 0.5, "b": 0.3}},
			"sev":  map[string]any{"type": "score", "score": 1.0, "legend": map[string]any{"0": "low", "1": "high"}, "probabilities": map[string]any{"0": 0.2, "1": 0.8}},
		}},
		vars: map[string]any{"fs": fs, "n": 2.0}, path: []string{"start", "hunt-mem", "end"},
	}
}

func TestExpressions(t *testing.T) {
	k := findingFacts()
	for src, want := range map[string]any{
		`answers["hunt-mem"].q.noul`:                                         0.42,
		`answers.never.q.noul`:                                               nil,
		`(answers.never.q.noul ?? 0) > 0.5`:                                  false,
		`yes(answers["hunt-mem"].q)`:                                         false,
		`yes(answers.never.q)`:                                               false,
		`value(answers["hunt-mem"].kind) + value(answers["hunt-mem"].sev)`:   "ahigh",
		`prob(answers["hunt-mem"].kind, "b") + prob(answers.never.kind)`:     0.3,
		`prob(answers["hunt-mem"].sev, "high")`:                              0.8,
		`visited("hunt-mem") and not visited("other")`:                       true,
		`passes("start", "end")`:                                             true,
		`passes("end", "start")`:                                             false,
		`len(dedupe(vars.fs, "file", "lines"))`:                              3.0,
		`dedupe(vars.fs, "file", "lines")[0].duplicates[0].lines[1]`:         7.0,
		`countBy(vars.fs, "severity")`:                                       map[string]any{"high": 2.0, "low": 2.0},
		`map(filter(vars.fs, (.conf ?? 0) > 0.5), .file)`:                    []any{"a.c", "b.c"},
		`map(vars.fs, { {"f": .file} })[3].f`:                                "b.c",
		`keys(groupBy(vars.fs, .file))`:                                      []any{"a.c", "b.c"},
		`toPairs({"z": 1, "a": 2})[0]`:                                       []any{"a", 2.0},
		`merge({"a": 1}, nil, {"a": 2, "b": 3})`:                             map[string]any{"a": 2.0, "b": 3.0},
		`overlaps(vars.fs[0], vars.fs[2])`:                                   false,
		`overlaps(vars.fs[0], [5, 9]) and not overlaps(vars.fs[3], [1, 99])`: true,
		`fixed(sum(vars.fs, .conf ?? 0), 2)`:                                 "2.00",
		`vars.n == 2 and len(vars.fs) == 4`:                                  true,
	} {
		if got := evalIn(t, src, k); !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", src, got, want)
		}
	}
	// What expressions make shares nothing with what they read.
	if evalIn(t, `dedupe(vars.fs, "file")`, k); k.vars["fs"].([]any)[0].(map[string]any)["duplicates"] != nil {
		t.Error("dedupe changed the variable it read")
	}
	e := newEvaluator(context.Background())
	for src, want := range map[string]string{
		`answers.never.q.noul > 0.5`: "??",
		`bogus + 1`:                  "unknown name bogus",
		`now()`:                      "now",
		`1 / 0`:                      "divided by 0",
		`vars.fs.duplicates ?? []`:   "map(list, .duplicates)",
		`map(vars.fs, .lines.x)`:     "a list has no field x",
		`[][0]`:                      "len(list) > 0",
		`map(vars.fs, {"f": .file})`: "braces of its own",
		`count(1..900, count(1..900, count(1..900, true) > 0) > 0)`: "",
	} {
		if _, err := e.eval(src, k, nil); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "\n") {
			t.Errorf("%s: error %v, want %q", src, err, want)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := newEvaluator(ctx).eval(`count(1..5000, true)`, k, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("a stopped run's expression: %v", err)
	}
}

func TestTemplates(t *testing.T) {
	k := findingFacts()
	got, err := newEvaluator(context.Background()).render(`# {{len(vars.fs)}} findings
{{for f in vars.fs}}
- {{f.file}}{{if f.lines != nil}}:{{f.lines[0]}}{{end}} {{ {"a": "}}"}.a }}
{{for s in [f.severity]}}
  {{if s == "high"}}
  !! {{f.conf}}
  {{else}}
  ok
  {{end}}
{{end}}
{{end}}
done`, k)
	want := "# 4 findings\n- a.c:3 }}\n  !! 0.9\n- a.c:5 }}\n  ok\n- b.c:3 }}\n  !! 0.7\n- b.c }}\n  ok\ndone"
	if err != nil || got != want {
		t.Errorf("%v\n%q\nwant\n%q", err, got, want)
	}
	for tmpl, want := range map[string]string{
		"{{for x in vars.fs}}": "no {{end}}", "{{end}}": "without", "{{else}}": "without", "{{vars.n": "never closed",
		"{{for x of y}}{{end}}": "write {{for", "{{}}": "empty", "{{if true}}a": "no {{end}}",
	} {
		if _, err := newEvaluator(context.Background()).render(tmpl, k); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", tmpl, err, want)
		}
	}
}

// review is a flow over files, and the flow it runs on each window of one.
func review(t *testing.T) (dir string, f *Flow, path string) {
	t.Helper()
	dir = t.TempDir()
	scan := &Flow{Name: "scan", Start: "s", Params: []string{"item", "strict"},
		Result: `ending == "found" ? {"file": vars.item.file, "lines": answers.look.line.lines, "bad": answers.look.bad.noul, "text": answers.look.line.text} : nil`,
		Nodes: []Node{
			{ID: "s", Kind: KindStart, Next: "look"},
			{ID: "look", Kind: KindAsk, Questions: json.RawMessage(`{"bad": {"type": "noul", "instructions": "Is {{vars.item.file}} bad?"}, "line": {"type": "text", "instructions": "The bad line"}}`),
				Branches: []Branch{{When: []Cond{{Ref: "bad", Is: "yes"}}, To: "found"}}, Next: "clean"},
			{ID: "found", Kind: KindEnd}, {ID: "clean", Kind: KindEnd},
		}}
	f = &Flow{Name: "review", Start: "s",
		Outputs: map[string]Output{
			"report.md":     {Template: "# {{len(vars.findings)}}\n{{for f in vars.findings}}\n- {{f.file}}:{{f.lines[0]}}\n{{snippet(f.file, f.lines)}}\n{{end}}\n"},
			"findings.json": {Value: "vars.findings"},
		},
		Nodes: []Node{
			{ID: "s", Kind: KindStart, Next: "scan"},
			{ID: "scan", Kind: KindEach, Over: "windows(inputs, 1000, 250)", Flow: "scan.flow.json", With: map[string]string{"strict": "true"}, Collect: "raw", OnError: OnErrorSkip, Next: "sum"},
			{ID: "sum", Kind: KindSet, Let: map[string]string{"findings": `dedupe(vars.raw, "file", "lines")`, "n": "answers.scan.count", "failed": "answers.scan.failed"}, Next: "route"},
			{ID: "route", Kind: KindRule, Branches: []Branch{{When: []Cond{{Expr: "len(vars.findings) > 0"}}, To: "issues"}}, Next: "none"},
			{ID: "issues", Kind: KindEnd}, {ID: "none", Kind: KindEnd},
		}}
	path = filepath.Join(dir, "review.flow.json")
	for p, s := range map[string]string{
		"src/a/util.c": wide("one", "two", "three", "four", "five BAD", "six", "seven"),
		"src/b/util.c": "BAD\nfine",
		"src/ok.c":     "\n\nfine",
	} {
		p = filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(scan.Save(filepath.Join(dir, "scan.flow.json")), f.Save(path)); err != nil {
		t.Fatal(err)
	}
	// As a file holds it.
	f, err := LoadChecked(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range f.CheckFiles(path, nil) {
		t.Errorf("check: %s", i)
	}
	return dir, f, path
}

// wide is lines of 239 characters each, four to a piece of 1000.
func wide(lines ...string) string {
	for i, l := range lines {
		lines[i] = l + strings.Repeat(".", 239-len(l))
	}
	return strings.Join(lines, "\n")
}

// badAsk answers yes to texts with BAD in them, and points at that line.
func badAsk(t *testing.T, asked *[]string) AskFunc {
	return func(_ context.Context, r Request) (*engine.Result, error) {
		if len(r.Sources) != 1 {
			t.Errorf("%s reads %d sources", r.At, len(r.Sources))
		}
		data := r.Sources[0].Data
		if data == nil {
			data, _ = os.ReadFile(r.Sources[0].Path)
		}
		*asked = append(*asked, r.Questions[0].Question.Instructions+"|"+string(data))
		p, line := 0.1, map[string]any{"type": prompt.Text, "text": nil, "found": 0.1}
		for i, l := range strings.Split(string(data), "\n") {
			if strings.Contains(l, "BAD") {
				p, line = 0.9, map[string]any{"type": prompt.Text, "text": l, "found": 0.9, "lines": []any{i + 1, i + 1}}
			}
		}
		return &engine.Result{Names: []string{"bad", "line"}, Answers: map[string]any{"bad": map[string]any{"type": prompt.Noul, "noul": p}, "line": line}, InputTokens: 7}, nil
	}
}

func srcFiles(dir string) []Input {
	return []Input{{Path: filepath.Join(dir, "src/a/util.c")}, {Path: filepath.Join(dir, "src/b/util.c")}, {Path: filepath.Join(dir, "src/ok.c")}}
}

func TestEachReviewsFiles(t *testing.T) {
	dir, f, path := review(t)
	var asked []string
	r := Runner{Ask: badAsk(t, &asked), Base: dir}
	run := r.Run(context.Background(), f, path, srcFiles(dir))
	if run.Error != "" || run.Ending != "issues" {
		t.Fatalf("%s %s", run.Ending, run.Error)
	}
	// a/util.c in two windows, the line they share in both; the others whole.
	if len(asked) != 4 || asked[0] != "Is src/a/util.c bad?|"+wide("one", "two", "three", "four") || asked[1] != "Is src/a/util.c bad?|"+wide("four", "five BAD", "six", "seven") {
		t.Fatalf("asked %q", asked)
	}
	want := "# 2\n- src/a/util.c:5\n" + wide("five BAD") + "\n- src/b/util.c:1\nBAD\n"
	if run.Outputs["report.md"] != want {
		t.Errorf("report %q\nwant %q", run.Outputs["report.md"], want)
	}
	if !strings.Contains(run.Outputs["findings.json"], `"file": "src/a/util.c"`) {
		t.Errorf("findings %s", run.Outputs["findings.json"])
	}
	if run.Vars["n"] != 4.0 || run.Tokens() != 28 {
		t.Errorf("n %v, tokens %d", run.Vars["n"], run.Tokens())
	}
	step := run.Steps[1]
	if len(step.Runs) != 4 || step.Runs[1].ItemName() != "src/a/util.c:4-7" || step.Runs[1].Steps[1].Questions == nil {
		t.Errorf("runs %+v", step.Runs[1])
	}

	// Its record, read back, replays without asking.
	b, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	var back Run
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	asked = nil
	r.Script = back.Steps
	again := r.Run(context.Background(), f, path, srcFiles(dir))
	if len(asked) != 0 || again.Ending != "issues" || !reflect.DeepEqual(again.Outputs, run.Outputs) {
		t.Errorf("replay asked %q and ended %s %s", asked, again.Ending, again.Error)
	}
}

func TestEachGoesOnWhereItStopped(t *testing.T) {
	dir, f, path := review(t)
	var asked []string
	ask := badAsk(t, &asked)
	ctx, cancel := context.WithCancel(context.Background())
	r := Runner{Base: dir, Ask: func(c context.Context, q Request) (*engine.Result, error) {
		if len(asked) == 2 {
			cancel()
			return nil, c.Err()
		}
		return ask(c, q)
	}}
	run := r.Run(ctx, f, path, srcFiles(dir))
	if !run.Stopped || run.Steps[1].Error == "" || len(run.Steps[1].Runs) != 3 {
		t.Fatalf("stopped %v, steps %+v", run.Stopped, run.Steps)
	}
	asked = nil
	r.Ask, r.Script = ask, run.Steps
	// The files in another order: what was answered goes with its item.
	in := srcFiles(dir)
	in[0], in[2] = in[2], in[0]
	run = r.Run(context.Background(), f, path, in)
	if run.Ending != "issues" || len(asked) != 2 || len(run.Steps[1].Runs) != 4 {
		t.Errorf("ended %s %s after asking %q", run.Ending, run.Error, asked)
	}
}

func TestEachOnError(t *testing.T) {
	dir, f, path := review(t)
	var asked []string
	ask := badAsk(t, &asked)
	r := Runner{Base: dir, Ask: func(c context.Context, q Request) (*engine.Result, error) {
		if strings.Contains(q.Questions[0].Question.Instructions, "/b/") {
			return nil, &engine.InputError{Err: errors.New("too long")}
		}
		return ask(c, q)
	}}
	run := r.Run(context.Background(), f, path, srcFiles(dir))
	if a := run.Steps[1].AnswerMap(); run.Error != "" || a["failed"] != 1.0 || a["collected"] != 1.0 || a["count"] != 4.0 {
		t.Errorf("skip: %v %s", a, run.Error)
	}
	if want := "scan: 1 of 4 items failed (src/b/util.c: look: too long)"; run.Ending != "issues" || len(run.Warnings) != 1 || run.Warnings[0] != want {
		t.Errorf("ended %s, warning %q, want %q", run.Ending, run.Warnings, want)
	}
	if s := SummaryOf(run); s.Ended() != "issues ⚠" {
		t.Errorf("listed as %s", s.Ended())
	}
	// Nothing was read: not clean, whatever on_error says.
	for _, on := range []string{OnErrorSkip, OnErrorCollect} {
		f.Node("scan").OnError = on
		if run = r.Run(context.Background(), f, path, srcFiles(dir)[1:2]); run.Ending != "" || !strings.Contains(run.Error, "every item failed, 1 of 1") {
			t.Errorf("%s, all failed: ended %q: %s", on, run.Ending, run.Error)
		}
	}
	// The model's own trouble stops the run, to go on from there.
	broken := r
	broken.Ask = func(c context.Context, q Request) (*engine.Result, error) {
		if strings.Contains(q.Questions[0].Question.Instructions, "/b/") {
			return nil, errors.New("CUDA failure")
		}
		return ask(c, q)
	}
	run = broken.Run(context.Background(), f, path, srcFiles(dir))
	if !strings.Contains(run.Error, "item 3 of 4") || len(run.Steps[1].Runs) != 3 {
		t.Errorf("a broken model: %s", run.Error)
	}
	asked = nil
	broken.Ask, broken.Script = ask, run.Steps
	if run = broken.Run(context.Background(), f, path, srcFiles(dir)); run.Ending != "issues" || len(asked) != 2 {
		t.Errorf("resumed: %s %s after asking %q", run.Ending, run.Error, asked)
	}
	// A model that does not answer a sub-flow's question asks nothing.
	asked = nil
	choosy := r
	choosy.Model, choosy.Answers = "clef", func(typ string) bool { return typ != prompt.Text }
	run = choosy.Run(context.Background(), f, path, srcFiles(dir))
	if len(asked) != 0 || len(run.Steps) != 0 || !strings.Contains(run.Error, "clef does not answer text questions, and scan/look asks one (line)") {
		t.Errorf("a model without text questions: %s, asked %q", run.Error, asked)
	}
	choosy.Fixed = map[string]any{"scan/look": map[string]any{"bad": false, "line": nil}}
	if run = choosy.Run(context.Background(), f, path, srcFiles(dir)); run.Error != "" {
		t.Errorf("its answers fixed: %s", run.Error)
	}
	f.Node("scan").OnError = OnErrorFail
	run = r.Run(context.Background(), f, path, srcFiles(dir))
	if !strings.Contains(run.Error, "scan: item 3 of 4, src/b/util.c: look: too long") {
		t.Errorf("fail: %s", run.Error)
	}
	f.Node("scan").OnError = OnErrorCollect
	f.Node("sum").Let["findings"] = "filter(vars.raw, .error == nil)"
	run = r.Run(context.Background(), f, path, srcFiles(dir))
	if len(run.Vars["raw"].([]any)) != 2 || len(run.Vars["findings"].([]any)) != 1 {
		t.Errorf("collect: %v %s", run.Vars["raw"], run.Error)
	}
	r.MaxItems = 2
	if run = r.Run(context.Background(), f, path, srcFiles(dir)); !strings.Contains(run.Error, "at most 2") {
		t.Errorf("limit: %s", run.Error)
	}
}

func TestEachOverFindingsAndTexts(t *testing.T) {
	sub := &Flow{Name: "sub", Start: "s", Params: []string{"f"}, Nodes: []Node{
		{ID: "s", Kind: KindStart, Next: "a"},
		{ID: "a", Kind: KindAsk, Questions: json.RawMessage(`{"q": {"type": "noul", "instructions": "{{vars.f.name}}?"}}`), Next: "e"},
		{ID: "e", Kind: KindEnd}}}
	f := &Flow{Name: "f", Start: "s", Nodes: []Node{
		{ID: "s", Kind: KindStart, Next: "make"},
		{ID: "make", Kind: KindSet, Let: map[string]string{"fs": `[{"name": "x", "file": "b"}, {"name": "y"}]`}, Next: "v"},
		{ID: "v", Kind: KindEach, Over: "vars.fs", As: "f", Flow: "sub", Collect: "out", Next: "e"},
		{ID: "e", Kind: KindEnd}}}
	var read []string
	r := Runner{Load: func(string) (*Flow, error) { return sub, nil }, Ask: func(_ context.Context, q Request) (*engine.Result, error) {
		s := q.At + " " + q.Questions[0].Question.Instructions
		for _, src := range q.Sources {
			s += " " + src.Name
		}
		read = append(read, s)
		return &engine.Result{Names: []string{"q"}, Answers: map[string]any{"q": map[string]any{"type": "noul", "noul": 1.0}}}, nil
	}}
	run := r.Run(context.Background(), f, "", []Input{{Name: "a", Data: []byte("1")}, {Name: "b", Data: []byte("2")}, {Name: "note", Text: "t"}})
	// A finding's file alone, with the text; one without a file, everything.
	if want := []string{"v/a x? b note", "v/a y? a b note"}; run.Error != "" || !reflect.DeepEqual(read, want) {
		t.Fatalf("%q, want %q: %s", read, want, run.Error)
	}
	// With no result to collect, how each ended.
	if out := run.Vars["out"].([]any); len(out) != 2 || out[0].(map[string]any)["ending"] != "e" {
		t.Errorf("collected %v", out)
	}
}

func TestWhyNot(t *testing.T) {
	yes := true
	f := triage()
	f.Node("ask").Branches = []Branch{{When: []Cond{{Ref: "topic", Is: "bug", Above: f64(0.6)}}, To: "bump"}, {When: []Cond{{Ref: "bump", Answered: &yes}}, To: "bump"}}
	f.Node("ask").Let = map[string]string{"p": "answers.ask.urgent.noul"}
	ask, _ := fakeAsk(t)
	run := (&Runner{Ask: ask}).Run(context.Background(), f, "", text("yes"))
	s := run.Steps[1]
	if len(s.Missed) != 2 || s.Missed[0].Got != "billing at 0.9, bug at 0.1" || s.Missed[1].Got != "never answered" || s.Set["p"] != 0.9 {
		t.Errorf("%s: missed %+v, set %v", run.Error, s.Missed, s.Set)
	}
}

func TestCheckExpressions(t *testing.T) {
	no := false
	f := triage()
	f.Node("bump").Let = map[string]string{"a": "vars.typo", "b": "answers.ask.urgent.confidence", "c": "answers.nope.q", "d": "1 +", "e": "answers.ask.topics", "f": "answers.route.x"}
	f.Node("ask").Questions = json.RawMessage(`{"urgent": {"type": "noul", "instructions": "Is {{vars.what}} urgent?"}, "topic": {"type": "choice", "instructions": "x", "criteria": {"billing": "{{for}}", "bug": null}}}`)
	f.Outputs = map[string]Output{"../x": {Value: "1"}, "y": {}, "z.md": {Template: "{{for f in vars.priority}}{{f.x}}{{g}}{{end}}"}}
	f.Result = "ending +"
	f.Node("route").Branches[0].When = []Cond{{Expr: "vars.priority == 1", Ref: "x"}, {Ref: "ask.urgent", Answered: &no, Is: "yes"}}
	err := f.Err()
	for _, want := range []string{"nothing gives the variable typo a value", "a noul answer has noul", `no node "nope"`, "let d: 1 +", `asks no question "topics"`,
		"route is a rule node", "variable what", "write {{for", `output "../x"`, "output y: give it", "unknown name g", "result: ending +", "nothing else but not", "no value to test"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("no %q in %v", want, err)
		}
	}
	f = triage()
	f.Node("route").Branches = append(f.Node("route").Branches,
		Branch{When: []Cond{{Ref: "vars.oops", Is: "x"}, {Ref: "ask.urgent", Above: f64(1)}}, To: "queue"},
		Branch{When: []Cond{{Ref: "ask.urgent", Not: true}}, To: "queue"})
	f.Node("start").Next = "route"
	f.Node("bump").Next = "ask"
	got := ""
	for _, i := range f.Check() {
		if !i.Warning {
			t.Errorf("an error: %s", i)
		}
		got += i.String() + "\n"
	}
	for _, want := range []string{"variable oops", "never above 1", "also holds when ask never ran"} {
		if !strings.Contains(got, want) {
			t.Errorf("no warning %q in %s", want, got)
		}
	}
}

func TestRenameFollowsExpressions(t *testing.T) {
	f := triage()
	yes := true
	f.Node("route").Branches[0].When = []Cond{{Expr: `answers.ask.urgent.noul > 0.5 and visited("ask")`}, {Ref: "ask", Answered: &yes}}
	f.Node("bump").Let = map[string]string{"x": `answers["ask"].urgent.noul + answers.ask.urgent.noul + (vars.ask ?? 0)`}
	f.Params = []string{"ask"}
	f.Outputs = map[string]Output{"r.md": {Template: "ask {{if visited('ask')}}{{answers.ask.topic.choice}}{{end}}"}}
	f.Node("ask").Questions = json.RawMessage(strings.Replace(string(f.Node("ask").Questions), "Is it", "Is it {{visited('ask')}}", 1))
	if err := f.Rename("ask", "in-take"); err != nil {
		t.Fatal(err)
	}
	if err := f.Err(); err != nil {
		t.Fatal(err)
	}
	if got := f.Node("route").Branches[0].When[0].Expr; got != `answers["in-take"].urgent.noul > 0.5 and visited("in-take")` {
		t.Error(got)
	}
	if got := f.Node("bump").Let["x"]; got != `answers["in-take"].urgent.noul + answers["in-take"].urgent.noul + (vars.ask ?? 0)` {
		t.Error(got)
	}
	if got := f.Outputs["r.md"].Template; got != `ask {{if visited("in-take")}}{{answers["in-take"].topic.choice}}{{end}}` {
		t.Error(got)
	}
	if !strings.Contains(string(f.Node("in-take").Questions), "in-take") || f.Node("route").Branches[0].When[1].Ref != "in-take" {
		t.Error(string(f.Node("in-take").Questions))
	}
}

func TestSuiteAssertions(t *testing.T) {
	dir, f, path := review(t)
	raw := `{"flow": "review.flow.json", "cases": [
		{"name": "fixed", "tags": ["logic"], "inputs": [{"path": "src/a/util.c"}, {"path": "src/ok.c"}], "expect": "issues",
		 "answers": {"scan/look": [{"bad": 0.9, "line": {"text": "x", "lines": [2, 3]}}, {"bad": 0.8, "line": {"text": "y", "lines": [3, 4]}}, {"bad": false, "line": null}]},
		 "assert": ["len(vars.findings) == 1", "passes(\"scan\", \"route\")", "overlaps(vars.findings[0], [3, 3])", "runs(\"scan\")[2].ending == \"clean\"", "runs(\"scan\")[0].answers.look.bad.noul > 0.8", "outputs[\"report.md\"] contains \"util.c:2\""]},
		{"name": "wrong", "inputs": [{"path": "src/ok.c"}], "answers": {"scan/look": {"bad": 0.1, "line": null}}, "expect": "issues", "assert": ["len(vars.findings) == 1"]},
		{"name": "short", "inputs": [{"path": "src/ok.c"}], "answers": {"scan/look": {"bad": 0.1}}, "assert": ["answers.scan.failed == 1"]},
		{"name": "error", "inputs": [{"path": "src/ok.c"}], "expect_error": "no model"}
	]}`
	f.Node("scan").OnError = OnErrorFail
	sp := filepath.Join(dir, "review.tests.json")
	if err := os.WriteFile(sp, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := LoadSuite(sp)
	if err != nil {
		t.Fatal(err)
	}
	rep := RunSuite(context.Background(), s, sp, f, path, Runner{}, 2, nil)
	if !rep.Results[0].Pass || !rep.Results[3].Pass {
		t.Errorf("fixed %q, error %q", rep.Results[0].Failures, rep.Results[3].Failures)
	}
	if fs := rep.Results[1].Failures; len(fs) != 2 || fs[0] != "expected issues, got none" || !strings.Contains(fs[1], "vars.findings: []") {
		t.Errorf("wrong: %q", fs)
	}
	if fs := rep.Results[2].Failures; len(fs) != 1 || !strings.Contains(fs[0], "no fixed answer to line") {
		t.Errorf("short: %q", fs)
	}
	if got := s.Pick([]string{"Logic"}, ""); len(got.Cases) != 1 || len(s.Pick(nil, "R").Cases) != 3 {
		t.Errorf("picked %v", got.Cases)
	}
	if err := os.WriteFile(sp, []byte(strings.Replace(raw, `len(vars.findings) == 1`, `len(`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSuite(sp); err == nil || !strings.Contains(err.Error(), "case fixed: assert") {
		t.Errorf("a broken assertion: %v", err)
	}
}

func TestFixedAnswers(t *testing.T) {
	v, _ := prompt.DecodeOrdered([]byte(`{"c": {"type": "choice", "instructions": "x", "criteria": {"a": null, "b": null, "c": null}},
		"s": {"type": "score", "instructions": "x", "criteria": ["low", "mid", "high"]}, "n": {"type": "number", "instructions": "x"}, "d": {"type": "date", "instructions": "x"}}`))
	qs, err := prompt.ParseQuestions(v)
	if err != nil {
		t.Fatal(err)
	}
	b, err := fixedAnswers(qs, map[string]any{"c": map[string]any{"b": 0.6}, "s": "high", "n": 3.0, "d": nil}, 0)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{`"choice":"b"`, `"confidence":0.6`, `"a":0.2`, `"score":2`, `"number":3`, `"date":null`} {
		if !strings.Contains(s, want) {
			t.Errorf("no %s in %s", want, s)
		}
	}
	for _, bad := range []map[string]any{
		{"c": "z", "s": "low", "n": 1.0, "d": nil}, {"c": "a", "s": 3.0, "n": 1.0, "d": nil}, {"c": "a", "s": 1.0, "n": "x", "d": nil},
		{"c": "a", "s": 1.0, "n": 1.0, "d": nil, "e": 1.0}, {"c": map[string]any{"a": 0.9, "b": 0.9}, "s": 1.0, "n": 1.0, "d": nil},
	} {
		if _, err := fixedAnswers(qs, bad, 0); err == nil {
			t.Errorf("%v was taken", bad)
		}
	}
}

func TestSubFlowParamsAndResult(t *testing.T) {
	dir := t.TempDir()
	sub := &Flow{Name: "sub", Start: "s", Params: []string{"n"}, Result: "vars.n * 2", Nodes: []Node{
		{ID: "s", Kind: KindStart, Next: "set"}, {ID: "set", Kind: KindSet, Set: map[string]any{"sev": "high"}, Next: "e"}, {ID: "e", Kind: KindEnd}}}
	f := &Flow{Name: "f", Start: "s", Nodes: []Node{
		{ID: "s", Kind: KindStart, Next: "x"},
		{ID: "x", Kind: KindFlow, Flow: "sub.flow.json", With: map[string]string{"n": "4"}, Next: "r"},
		{ID: "r", Kind: KindRule, Branches: []Branch{{When: []Cond{{Ref: "x.sev", Is: "high"}, {Ref: "x.result", Above: f64(7)}}, To: "ok"}}, Next: "no"},
		{ID: "ok", Kind: KindEnd}, {ID: "no", Kind: KindEnd}}}
	path := filepath.Join(dir, "f.flow.json")
	if err := errors.Join(sub.Save(filepath.Join(dir, "sub.flow.json")), f.Save(path)); err != nil {
		t.Fatal(err)
	}
	if is := f.CheckFiles(path, nil); len(is) != 0 {
		t.Errorf("issues %v", is)
	}
	if run := (&Runner{}).Run(context.Background(), f, path, nil); run.Ending != "ok" {
		t.Errorf("ended %s %s", run.Ending, run.Error)
	}
	f.Node("x").With = map[string]string{"m": "4"}
	f.Node("r").Branches[0].When[0].Ref = "x.sevv"
	got := ""
	for _, i := range f.CheckFiles(path, nil) {
		got += i.String() + "\n"
	}
	for _, want := range []string{`no param "m"`, "param n is not given", `gives no "sevv"`} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in %s", want, got)
		}
	}
}
