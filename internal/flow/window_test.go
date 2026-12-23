package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/engine"
)

// TestCut: whatever the text, pieces fit, leave nothing out, and say where
// they are.
func TestCut(t *testing.T) {
	code := strings.Repeat("int area(int w, int h) {\n    return w * h;\n}\n\n", 300)
	for name, s := range map[string]string{
		"code": code, "one line": strings.Repeat("var a=1;", 2000), "emoji": strings.Repeat("🦊", 5000), "cjk lines": strings.Repeat("漢字かな交じり文\n", 900),
		"long line amid short": code[:4000] + strings.Repeat("x", 9000) + "\n" + code[:4000], "crlf": strings.ReplaceAll(code, "\n", "\r\n"),
		"blank": strings.Repeat("\n", 9000) + "end", "short": "a\nb",
	} {
		for _, o := range [][3]int{{3000, 300, 65536}, {3000, 300, 1024}, {1000, 0, 4096}, {5000, 4999, 200}, {200, 20, 200}} {
			size, over, most := o[0], o[1], o[2]
			if over >= most/4 && over > 300 {
				over = 100
			}
			txt := &inputText{}
			txt.set(s)
			read, last := make([]bool, len(txt.text)), 0
			for _, x := range txt.cut("f", 0, len(txt.text), size, over, most) {
				m := x.(map[string]any)
				a, b, _ := linesOf(m["window"])
				in := Input{Window: &[2]int{int(a), int(b)}}
				if a, b, ok := linesOf(m["chars"]); ok {
					in.Chars = &[2]int{int(a), int(b)}
				}
				from, to := txt.span(in)
				part := string(txt.text[from:to])
				if to <= last || to-from > size || len(part) > most || txt.line(from) != int(a) {
					t.Fatalf("%s %v: %s is %d to %d, %d bytes, after %d", name, o, show(m), from, to, len(part), last)
				}
				last = to
				for i := from; i < to; i++ {
					read[i] = true
				}
			}
			for i, r := range txt.text {
				if !read[i] && !strings.ContainsRune(" \r\n", r) {
					t.Fatalf("%s %v: character %d is in no piece", name, o, i)
				}
			}
		}
	}
}

// limitedAsk is a model of so many tokens, each a byte: the most a text can
// be. It has memory for fewer when memory is set.
func limitedAsk(t *testing.T, tokens, memory int, read *[]string) AskFunc {
	var none []string
	ask := badAsk(t, &none)
	return func(ctx context.Context, r Request) (*engine.Result, error) {
		data := r.Sources[0].Data
		if data == nil {
			data, _ = os.ReadFile(r.Sources[0].Path)
		}
		switch n := len(data) + len(r.Schema); {
		case n > tokens:
			return nil, &engine.InputError{Err: fmt.Errorf("the state is %d tokens: %w", n, d1.ErrTooLong)}
		case memory > 0 && n > memory:
			if *read = append(*read, "no memory"); strings.Count(strings.Join(*read, "\x00"), "no memory") > 5 {
				t.Error("it runs out of memory again and again")
			}
			return nil, fmt.Errorf("%w for %d", d1.ErrOutOfMemory, n)
		}
		*read = append(*read, string(data))
		return ask(ctx, r)
	}
}

// TestWindowsFitTheModel: long files are read in full by every model's
// limit, with nothing said of it, and what is found is on its line.
func TestWindowsFitTheModel(t *testing.T) {
	dir, f, path := review(t)
	lines := strings.Split(strings.Repeat("int area(int w, int h) { return w * h; } /* ünï */\n", 3000), "\n")
	lines[1500], lines[2999] = "strcpy(BAD);", "BAD at the end"
	min := strings.Repeat("a=b;", 10000) + "BAD;" + strings.Repeat("c=d;", 10000)
	js, _ := json.Marshal(map[string]any{"rows": strings.Split(strings.Repeat("q,", 4000)+"BAD", ",")})
	files := map[string]string{"long.c": strings.Join(lines, "\n"), "min.js": min, "emoji.txt": strings.Repeat("🦊", 9000) + "BAD", "data.json": string(js)}
	var in []Input
	for _, name := range []string{"long.c", "min.js", "emoji.txt", "data.json"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(files[name]), 0o644); err != nil {
			t.Fatal(err)
		}
		in = append(in, Input{Path: p})
	}
	for _, tc := range []struct {
		over                     string
		says, tokens, mem, least int
	}{
		{"windows(inputs)", 4096, 4096, 0, 60},
		{"windows(inputs)", 65536, 65536, 0, 60},
		{"windows(inputs)", 0, 4096, 0, 60},     // a model not known
		{"windows(inputs)", 65536, 2000, 0, 60}, // --max-tokens elsewhere
		{"windows(inputs, 100000, 10)", 8192, 8192, 0, 30},
		{"windows(inputs, 60000, 10)", 65536, 65536, 0, 6},
		{"inputs", 4096, 4096, 0, 60},
		{"inputs", 65536, 65536, 0, 5},
		{"inputs", 65536, 65536, 9000, 30}, // a small GPU
	} {
		f.Node("scan").Over = tc.over
		var read []string
		r := Runner{Base: dir, Tokens: tc.says, Ask: limitedAsk(t, tc.tokens, tc.mem, &read)}
		run := r.Run(context.Background(), f, path, in)
		if run.Error != "" || run.Ending != "issues" || len(run.Warnings) > 0 || len(read) < tc.least {
			t.Fatalf("%+v: ended %s %s %v after %d", tc, run.Ending, run.Error, run.Warnings, len(read))
		}
		got := show(run.Vars["findings"])
		for _, want := range []string{`"file":"long.c","lines":[1501,1501]`, `"file":"long.c","lines":[3000,3000]`, `"file":"min.js","lines":[1,1]`, `"file":"emoji.txt"`, `"file":"data.json"`} {
			if !strings.Contains(strings.ReplaceAll(got, " ", ""), want) {
				t.Errorf("%+v: no %s in %s", tc, want, clipText(got, 600))
			}
		}
		if n := run.Steps[1].AnswerMap()["count"]; n != float64(len(run.Steps[1].Runs)) {
			t.Errorf("%+v: count %v of %d runs", tc, n, len(run.Steps[1].Runs))
		}
	}

	// So is one of the size a flow gives, up to the model's limit.
	mid := filepath.Join(dir, "mid.c")
	if err := os.WriteFile(mid, []byte(strings.Join(lines[:1000], "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	for over, want := range map[string]bool{"windows(inputs, 60000)": true, "inputs": false} {
		f.Node("scan").Over = over
		var read []string
		r := Runner{Base: dir, Tokens: 65536, Ask: limitedAsk(t, 65536, 0, &read)}
		if r.Run(context.Background(), f, path, []Input{{Path: mid}}); (len(read) == 1) != want {
			t.Errorf("%s: a file of 52,000 bytes was read in %d", over, len(read))
		}
	}

	// A file that fits is read whole.
	f.Node("scan").Over = "inputs"
	var read []string
	r := Runner{Base: dir, Tokens: 4096, Ask: limitedAsk(t, 4096, 0, &read)}
	if run := r.Run(context.Background(), f, path, srcFiles(dir)); len(read) != 3 || run.Steps[1].Runs[0].ItemName() != "src/a/util.c" {
		t.Errorf("read %d", len(read))
	}
	// So is what a run left in a script, cut the same way.
	r.Tokens, r.Ask = 65536, limitedAsk(t, 65536, 9000, &read)
	run := r.Run(context.Background(), f, path, in)
	read, r.Script = nil, run.Steps
	if again := r.Run(context.Background(), f, path, in); again.Ending != "issues" || len(read) != 0 {
		t.Errorf("replayed: %s %s, asked %d", again.Ending, again.Error, len(read))
	}
}

// TestFindingReadsAroundItsLines: a finding in a file too long is one run,
// over the lines about it.
func TestFindingReadsAroundItsLines(t *testing.T) {
	dir, f, path := review(t)
	lines := strings.Split(strings.Repeat("some code here\n", 5000), "\n")
	lines[2500] = "BAD"
	p := filepath.Join(dir, "long.c")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	f.Node("scan").Over = `[{"file": "long.c", "lines": [2501, 2501], "kind": "x"}]`
	var read []string
	r := Runner{Base: dir, Tokens: 4096, Ask: limitedAsk(t, 4096, 0, &read)}
	run := r.Run(context.Background(), f, path, []Input{{Path: p}})
	if run.Error != "" || len(read) != 1 || !strings.Contains(read[0], "\nBAD\n") || len(read[0]) < 1000 {
		t.Fatalf("%s: read %d", run.Error, len(read))
	}
	if got := show(run.Vars["findings"]); !strings.Contains(strings.ReplaceAll(got, " ", ""), `"lines":[2501,2501]`) {
		t.Errorf("found %s", got)
	}
	if item := show(run.Steps[1].Runs[0].Item); !strings.Contains(item, `"kind"`) {
		t.Errorf("the item is now %s", item)
	}
}

// TestLineSizedWindows: sizes were lines once. A flow that still says one
// runs, fitted to the model, and is told.
func TestLineSizedWindows(t *testing.T) {
	dir, f, path := review(t)
	p := filepath.Join(dir, "long.c")
	if err := os.WriteFile(p, []byte(strings.Repeat("some code here\n", 5000)+"BAD"), 0o644); err != nil {
		t.Fatal(err)
	}
	count := map[string]any{}
	for over, warns := range map[string]bool{"windows(inputs, 200, 20)": true, "windows(inputs, 80)": true, "windows(inputs)": false, "windows(inputs, 3000, 300)": false} {
		f.Node("scan").Over = over
		if issues := f.Check(); len(issues) > 0 {
			t.Errorf("%s: %v", over, issues)
		}
		var read []string
		run := (&Runner{Base: dir, Ask: limitedAsk(t, 4096, 0, &read)}).Run(context.Background(), f, path, []Input{{Path: p}})
		if run.Ending != "issues" || strings.Contains(fmt.Sprint(run.Warnings), "in characters, not lines") != warns {
			t.Errorf("%s: %s %s %q", over, run.Ending, run.Error, run.Warnings)
		}
		count[over] = run.Steps[1].AnswerMap()["count"]
	}
	for over, n := range count {
		if n != count["windows(inputs)"] {
			t.Errorf("%s: %v pieces, not %v", over, n, count["windows(inputs)"])
		}
	}
}

// TestLongTextHint: outside an each node nothing cuts a text; the error says
// what would.
func TestLongTextHint(t *testing.T) {
	f := &Flow{Name: "x", Start: "s", Nodes: []Node{{ID: "s", Kind: KindStart, Next: "a"}, {ID: "a", Kind: KindAsk, Questions: json.RawMessage(`{"bad": {"type": "noul", "instructions": "Bad?"}}`), Next: "e"}, {ID: "e", Kind: KindEnd}}}
	var read []string
	run := (&Runner{Ask: limitedAsk(t, 4096, 0, &read)}).Run(context.Background(), f, "", []Input{{Text: strings.Repeat("x", 5000)}})
	if !strings.Contains(run.Error, "windows(inputs)") {
		t.Error(run.Error)
	}
}
