package activity

import (
	"encoding/json"
	"testing"

	"github.com/xen0bit/dcide/internal/flow"
)

func TestWords(t *testing.T) {
	q := json.RawMessage(`{"b":{"type":"noul"},"a":{"type":"noul"}}`)
	fl := &flow.Flow{Name: "f"}
	bad := []flow.Issue{{Message: "no"}}
	for _, c := range []struct {
		call Call
		want string
	}{
		{Call{Tool: "ask", State: Running, Stage: "loading the model", Questions: q, Inputs: []Input{{Name: "a.png"}}, Items: []Item{{Inputs: []int{0}}}}, "Asking 2 questions of a.png · loading the model"},
		{Call{Tool: "ask", State: Done, Questions: q, Inputs: []Input{{Name: "text"}}, Items: []Item{{State: Done, Inputs: []int{0}}}}, "Asked 2 questions of a text"},
		{Call{Tool: "ask", State: Failed, Error: "no such type"}, "Asked · failed: no such type"},
		{Call{Tool: "ask_each", State: Running, Questions: q, Inputs: []Input{{Path: "/a"}, {Path: "/b"}}, Items: []Item{{State: Done, Inputs: []int{0}}, {State: Failed, Inputs: []int{1}}}}, "Asking 2 questions of 2 files · 2 done · 1 failed"},
		{Call{Tool: "flow_run", State: Running, Flows: []Flow{{Name: "f"}}, Inputs: []Input{{Name: "l.png"}}, Items: []Item{{State: Running, Inputs: []int{0}, Steps: []flow.Step{{Next: "read"}}}}}, "Running f on l.png · at read"},
		{Call{Tool: "flow_run", State: Done, Flows: []Flow{{Name: "f"}}, Inputs: []Input{{Name: "l.png"}}, Items: []Item{{State: Done, Inputs: []int{0}, Ending: "approved"}}}, "Ran f on l.png · approved"},
		{Call{Tool: "flow_test", State: Done, Flows: []Flow{{Name: "f"}}, Items: []Item{{State: Done, Pass: true}, {State: Done}}}, "Tested f · 1 of 2 passed"},
		{Call{Tool: "flow_check", State: Done, Flows: []Flow{{Name: "f", Flow: fl}}}, "Checked f · runs"},
		{Call{Tool: "flow_check", State: Done, Flows: []Flow{{Name: "f", Flow: fl, Issues: bad}, {Name: "g", Flow: fl}}}, "Checked 2 flows · 1 would not run"},
	} {
		if got := c.call.Line(); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
}

func TestFlowsAreTheLatest(t *testing.T) {
	s := Snapshot{Calls: []*Call{
		{ID: "1", Tool: "flow_run", State: Done, Flows: []Flow{{Name: "f"}}, Items: []Item{{State: Done, Ending: "ok"}}},
		{ID: "2", Tool: "flow_test", State: Done, Inputs: []Input{{Text: "a"}, {Path: "/b"}}, Flows: []Flow{{Name: "x", Path: "/x"}, {Name: "g", Path: "/g"}}, Items: []Item{{Name: "n", State: Done, Flow: 1, Expect: "e", Inputs: []int{0, 1}}}},
		{ID: "3", Tool: "flow_check", State: Done, Flows: []Flow{{Name: "f"}}},
	}}
	us := s.Flows()
	if len(us) != 3 || us[0].Call.ID != "3" || us[0].Ran.ID != "1" || us[0].Tested != nil || us[1].Doc().Name != "x" || us[1].Ran != nil || us[2].Tested.ID != "2" {
		t.Fatalf("%+v", us)
	}
	if st := us[2].Tested.Suite(us[2].Place); len(st.Cases) != 1 || st.Cases[0].Expect != "e" || len(st.Cases[0].Inputs) != 2 || st.Cases[0].Inputs[1].Path != "/b" {
		t.Errorf("%+v", st)
	}
}
