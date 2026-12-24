package gui

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/flow"
)

// runs is a flow whose one node runs the flow called sub ("" for none).
func runs(name, sub string) *flow.Flow {
	f := flow.New(name)
	if sub != "" {
		f.Nodes[1].Kind, f.Nodes[1].Questions, f.Nodes[1].Flow, f.Nodes[1].Branches = flow.KindFlow, nil, sub, nil
	}
	return f
}

// TestHeldFlows: a flow inside another is checked and run with the flows
// around it, changing it changes the one that holds it, and what is in
// neither is looked for beside the file.
func TestHeldFlows(t *testing.T) {
	root := runs("root", "mid.flow.json")
	mid := runs("mid", "leaf.flow.json")
	root.Subflows = map[string]*flow.Flow{"mid.flow.json": mid, "leaf.flow.json": runs("leaf", "")}
	path := filepath.Join(t.TempDir(), "root.flow.json")
	v := &flowsView{path: path, graph: newGraph()}
	v.f, v.chain = root, []*flow.Flow{root}
	if err := v.problem(); err != nil {
		t.Fatal(err)
	}
	got, at := findHeld(v.chain, "mid.flow.json")
	if got != mid || at != 0 {
		t.Fatalf("found %v at %d", got, at)
	}
	v.trail = []level{{f: root, chain: v.chain, owner: root, name: "mid.flow.json"}}
	v.f, v.chain = mid, []*flow.Flow{mid, root}
	if err := v.problem(); err != nil {
		t.Errorf("inside the other: %v", err)
	}
	if f, p := v.toRun(); p != "" || f.Subflows["leaf.flow.json"] == nil || mid.Subflows != nil {
		t.Errorf("runs with %v, at %q; itself holds %v", f.Subflows, p, mid.Subflows)
	}
	v.put(runs("mid", "gone.flow.json"))
	if root.Subflows["mid.flow.json"] != v.f || v.whole() != root {
		t.Error("the one that holds it was not changed")
	}
	if err := v.problem(); err == nil || !strings.Contains(err.Error(), "gone.flow.json") {
		t.Errorf("a missing flow: %v", err)
	}
	if err := runs("gone", "").Save(filepath.Join(filepath.Dir(path), "gone.flow.json")); err != nil {
		t.Fatal(err)
	}
	v.checked.key = ""
	if err := v.problem(); err != nil {
		t.Errorf("one beside the file: %v", err)
	}
}
