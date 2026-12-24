package daemon

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/fakemodel"
)

const testFlow = `{"name": "t", "start": "s", "nodes": [
 {"id": "s", "kind": "start", "next": "a"},
 {"id": "a", "kind": "ask", "questions": {"ok": {"type": "noul", "instructions": "Is it ok?"}},
  "branches": [{"when": [{"ref": "ok", "is": "yes"}], "to": "sub"}], "next": "no"},
 {"id": "sub", "kind": "flow", "flow": "child.flow.json", "next": "yes"},
 {"id": "yes", "kind": "end"}, {"id": "no", "kind": "end"}]}`

const childFlow = `{"name": "c", "start": "s", "nodes": [{"id": "s", "kind": "start", "next": "e"}, {"id": "e", "kind": "end", "ending": "inner"}]}`

func TestFlowRun(t *testing.T) {
	_, base := startHTTP(t, HTTPConfig{})
	body := fmt.Sprintf(`{"flow": %s, "subflows": {"child.flow.json": %s}, "inputs": [{"text": "yes, fine"}]}`, testFlow, childFlow)
	r := call(t, "POST", base+"/v1/flows/run", []byte(body), nil)
	if r.code != 200 {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	if r.body["ending"] != "yes" || r.body["error"] != nil {
		t.Fatalf("%s", r.raw)
	}
	steps, _ := r.body["steps"].([]any)
	if len(steps) != 4 {
		t.Fatalf("steps %s", r.raw)
	}
	a, _ := steps[1].(map[string]any)
	ans, _ := json.Marshal(a["answers"])
	if !strings.Contains(string(ans), `"noul":0.9`) {
		t.Fatalf("answers %s", ans)
	}

	embedded := strings.TrimSuffix(testFlow, "}") + `, "subflows": {"child.flow.json": ` + childFlow + `}}`
	r = call(t, "POST", base+"/v1/flows/run", []byte(`{"flow": `+embedded+`, "inputs": [{"text": "yes"}]}`), nil)
	if r.code != 200 || r.body["ending"] != "yes" {
		t.Fatalf("a flow with its sub-flow in it: %d %s", r.code, r.raw)
	}
	r = call(t, "POST", base+"/v1/flows/run", []byte(`{"flow": `+embedded+`, "inputs": [{"text": "no"}]}`), nil)
	if r.code != 200 || r.body["ending"] != "no" {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	r = call(t, "POST", base+"/v1/flows/run", []byte(`{"flow": `+testFlow+`, "inputs": [{"text": "yes"}]}`), nil)
	if r.code != 200 || !strings.Contains(fmt.Sprint(r.body["error"]), "missing sub-flow") || r.body["steps"] != nil {
		t.Fatalf("missing subflow: %d %s", r.code, r.raw)
	}
	for _, bad := range []string{
		`{"inputs": [{"text": "x"}]}`,
		`{"flow": ` + testFlow + `}`,
		`{"flow": ` + testFlow + `, "inputs": [{"path": "/etc/passwd"}]}`,
		`{"flow": {"name": "x", "nodes": []}, "inputs": [{"text": "x"}]}`,
	} {
		if r := call(t, "POST", base+"/v1/flows/run", []byte(bad), nil); r.code != 400 {
			t.Errorf("%s: %d %s", bad, r.code, r.raw)
		}
	}
}

const eachFlow = `{"name": "e", "start": "s", "params": ["who"], "outputs": {"r.md": {"template": "{{len(vars.got)}} of {{answers.scan.count}}: {{vars.got[0].file}}:{{vars.got[0].line}} {{vars.who}}"}}, "nodes": [
 {"id": "s", "kind": "start", "next": "scan"},
 {"id": "scan", "kind": "each", "over": "windows(inputs, 1000, 0)", "flow": "one.flow.json", "collect": "got", "next": "end"},
 {"id": "end", "kind": "end"}]}`

const oneFlow = `{"name": "one", "start": "s", "params": ["item"], "result": "ending == \"hit\" ? {\"file\": vars.item.file, \"line\": vars.item.window[0]} : nil", "nodes": [
 {"id": "s", "kind": "start", "next": "a"},
 {"id": "a", "kind": "ask", "questions": {"ok": {"type": "noul", "instructions": "Is {{vars.item.file}} ok?"}}, "branches": [{"when": [{"ref": "ok", "is": "yes"}], "to": "hit"}], "next": "miss"},
 {"id": "hit", "kind": "end"}, {"id": "miss", "kind": "end"}]}`

func TestFlowRunEachNode(t *testing.T) {
	_, base := startHTTP(t, HTTPConfig{})
	pad := strings.Repeat(" ", 480) + "\n" // two lines to a piece
	data := base64.StdEncoding.EncodeToString([]byte("no" + pad + "no" + pad + "yes" + pad + "no"))
	body := fmt.Sprintf(`{"flow": %s, "subflows": {"one.flow.json": %s}, "vars": {"who": "me"}, "inputs": [{"name": "a.txt", "data": %q, "kind": "text"}]}`, eachFlow, oneFlow, data)
	r := call(t, "POST", base+"/v1/flows/run", []byte(body), nil)
	outs, _ := r.body["outputs"].(map[string]any)
	if r.code != 200 || outs["r.md"] != "1 of 2: a.txt:3 me" {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	if strings.Contains(r.raw, data[:40]) {
		t.Errorf("the input's bytes came back: %s", r.raw)
	}
	// Its steps, sent back, are not asked again.
	steps, _ := json.Marshal(r.body["steps"])
	body = strings.TrimSuffix(body, "}") + `, "script": ` + string(steps) + "}"
	r = call(t, "POST", base+"/v1/flows/run", []byte(body), nil)
	if r.code != 200 || !strings.Contains(r.raw, `"replayed":true`) || r.body["ending"] != "end" {
		t.Errorf("resumed: %d %s", r.code, r.raw)
	}
}

// TestFlowRunFailures: a file too long is an item that failed; a model that
// fails stops the run. A jq node works over HTTP.
func TestFlowRunFailures(t *testing.T) {
	const flow = `{"name": "e", "start": "s", "nodes": [{"id": "s", "kind": "start", "next": "scan"},
 {"id": "scan", "kind": "each", "over": "inputs", "flow": "one.flow.json", "on_error": "skip", "next": "sum"},
 {"id": "sum", "kind": "jq", "jq": "{failed: .answers.scan.failed, files: [.inputs[].file]}", "into": "sum", "next": "end"},
 {"id": "end", "kind": "end"}]}`
	_, base := startHTTPWith(t, func(m *fakemodel.Model) {
		m.Fail = func(state any) error {
			switch s := fmt.Sprint(state); {
			case strings.Contains(s, "long"):
				return fmt.Errorf("the text: %w", d1.ErrTooLong)
			case len(s) > 2000, strings.Contains(s, "nothing fits"):
				return fmt.Errorf("%w on the gpu", d1.ErrOutOfMemory)
			case strings.Contains(s, "crash"):
				return errors.New("CUDA failure 2")
			}
			return nil
		}
	})
	run := func(texts ...string) reply {
		var ins []string
		for i, s := range texts {
			ins = append(ins, fmt.Sprintf(`{"name": "%d.txt", "data": %q, "kind": "text"}`, i, base64.StdEncoding.EncodeToString([]byte(s))))
		}
		return call(t, "POST", base+"/v1/flows/run", []byte(fmt.Sprintf(`{"flow": %s, "subflows": {"one.flow.json": %s}, "inputs": [%s]}`, flow, strings.Replace(oneFlow, "vars.item.window[0]", "1", 1), strings.Join(ins, ", "))), nil)
	}
	r := run("yes", "long")
	vars, _ := json.Marshal(r.body["vars"])
	if r.code != 200 || r.body["ending"] != "end" || !strings.Contains(fmt.Sprint(r.body["warnings"]), "scan: 1 of 2 items failed") || !strings.Contains(string(vars), `"sum":{"failed":1,"files":["0.txt","1.txt"]}`) {
		t.Errorf("one too long: %d %s", r.code, r.raw)
	}
	// The GPU has no memory for a long text: it is read in pieces, and that
	// is not the request's failure. A text it has none for at all is.
	r = run("yes " + strings.Repeat("some more to read\n", 200))
	if steps, _ := json.Marshal(r.body["steps"]); r.code != 200 || r.body["ending"] != "end" || r.body["warnings"] != nil || strings.Count(string(steps), `"window"`) < 2 {
		t.Errorf("no memory for it whole: %d %s", r.code, r.raw)
	}
	if r = run("nothing fits"); r.code != 500 || !strings.Contains(r.raw, "out of memory") {
		t.Errorf("no memory at all: %d %s", r.code, r.raw)
	}
	if r = run("long", "long"); !strings.Contains(fmt.Sprint(r.body["error"]), "every item failed, 2 of 2") {
		t.Errorf("all too long: %d %s", r.code, r.raw)
	}
	if r = run("yes", "crash", "yes"); !strings.Contains(r.raw, "CUDA failure 2") || r.body["ending"] == "end" {
		t.Errorf("a broken model: %d %s", r.code, r.raw)
	}
}
