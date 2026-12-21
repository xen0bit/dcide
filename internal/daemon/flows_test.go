package daemon

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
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

	r = call(t, "POST", base+"/v1/flows/run", []byte(`{"flow": `+testFlow+`, "inputs": [{"text": "no"}]}`), nil)
	if r.code != 200 || r.body["ending"] != "no" {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	r = call(t, "POST", base+"/v1/flows/run", []byte(`{"flow": `+testFlow+`, "inputs": [{"text": "yes"}]}`), nil)
	if r.code != 200 || !strings.Contains(fmt.Sprint(r.body["error"]), "subflows have no") {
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
