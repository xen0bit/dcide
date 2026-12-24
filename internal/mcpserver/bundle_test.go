package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/fakemodel"
)

// TestFlowBundle makes one file of the review-repo example, and uses it
// every way a flow can be given; and says what one that is not whole lacks
// before it runs.
func TestFlowBundle(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	cs := connect(t, &fakemodel.Model{}, dir, true)
	call(t, cs, "flow_examples", map[string]any{"copy_to": "ex"}, false)
	src := "ex/review-repo/review-repo.flow.json"
	if out := call(t, cs, "flow_check", map[string]any{"paths": []string{src}}, false); !strings.Contains(out, `"needs_files":["ex/review-repo/scan.flow.json"`) || !strings.Contains(out, "flow_bundle") {
		t.Errorf("flow_check does not say which files it needs: %s", out)
	}
	args := map[string]any{"flow": src, "out": "one/all.flow.json", "tests": "ex/review-repo/review-repo.tests.json"}
	if out := call(t, cs, "flow_bundle", args, false); !strings.Contains(out, `"subflows":["recheck.flow.json","scan.flow.json"]`) || !strings.Contains(out, `"tests":3`) {
		t.Errorf("flow_bundle: %s", out)
	}
	call(t, cs, "flow_bundle", args, true) // it is there already
	call(t, cs, "flow_bundle", map[string]any{"flow": src, "out": src, "overwrite": true}, true)
	if err := os.RemoveAll(filepath.Join(dir, "ex")); err != nil {
		t.Fatal(err)
	}
	if out := call(t, cs, "flow_check", map[string]any{"paths": []string{"one/all.flow.json"}}, false); !strings.Contains(out, `"ok":true`) || strings.Contains(out, "needs_files") {
		t.Errorf("flow_check: %s", out)
	}
	if out := call(t, cs, "flow_test", map[string]any{"paths": []string{"one/all.flow.json"}, "tags": []string{"logic"}}, false); !strings.Contains(out, `"passed":1,"failed":0`) {
		t.Errorf("flow_test: %s", out)
	}
	if out := call(t, cs, "flow_run", map[string]any{"flow": "one/all.flow.json"}, false); !strings.Contains(out, "sample inputs") || !strings.Contains(out, "repo/src/net/greet.c") {
		t.Errorf("flow_run: %s", out)
	}
	b, err := os.ReadFile(filepath.Join(dir, "one", "all.flow.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Given whole, and gone on with from the history, by itself.
	out := callRawOnly(t, cs, "flow_run", `{"flow_json":`+string(b)+`,"text":"yes"}`, false)
	var run struct {
		Run string `json:"run"`
	}
	if json.Unmarshal([]byte(out), &run) != nil || run.Run == "" {
		t.Fatalf("flow_run whole: %s", out)
	}
	if out = call(t, cs, "flow_run", map[string]any{"resume": run.Run}, false); !strings.Contains(out, `"outcome"`) {
		t.Errorf("resume: %s", out)
	}

	// Without its sub-flows, checking says what running would.
	var f map[string]any
	_ = json.Unmarshal(b, &f)
	subs, _ := json.Marshal(f["subflows"])
	delete(f, "subflows")
	bare, _ := json.Marshal(f)
	for _, tool := range []string{"flow_check", "flow_run"} {
		extra := ""
		if tool == "flow_run" {
			extra = `,"text":"yes"`
		}
		out = callRawOnly(t, cs, tool, `{"flow_json":`+string(bare)+extra+`}`, tool == "flow_run")
		if !strings.Contains(out, "missing sub-flow scan.flow.json") || !strings.Contains(out, "missing sub-flow recheck.flow.json") {
			t.Errorf("%s without sub-flows: %s", tool, out)
		}
	}
	if out = callRawOnly(t, cs, "flow_check", `{"flow_json":`+string(bare)+`,"subflows":`+string(subs)+`}`, false); !strings.Contains(out, `"ok":true`) {
		t.Errorf("flow_check with subflows: %s", out)
	}
}
