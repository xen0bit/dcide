package activity

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/xen0bit/dcide/internal/flow"
)

// The words the window says a call in; the web page's
// (internal/web/src/js/agent/feed.js) are the same.

// Outcome is how a call stands to who watches: its state, but failed when
// it ended with a flow that would not run, a test that did not pass, or
// all of its work failed.
func (c *Call) Outcome() string {
	bad := false
	switch {
	case c.State != Done:
		return c.State
	case c.Tool == "flow_check":
		bad = slices.ContainsFunc(c.Flows, func(f Flow) bool { return !f.Runs() })
	case c.Tool == "flow_test":
		bad = slices.ContainsFunc(c.Items, func(it Item) bool { return !it.Pass })
	default:
		bad = len(c.Items) > 0 && !slices.ContainsFunc(c.Items, func(it Item) bool { return it.State != Failed })
	}
	if bad {
		return Failed
	}
	return Done
}

func plural(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// Title is what a call does, as the start of a sentence: "Asked 2
// questions of receipt.png".
func (c *Call) Title() string {
	verb := func(doing, did string) string {
		if c.Over() {
			return did
		}
		return doing
	}
	about := func(ins []int) string {
		if len(ins) == 1 && ins[0] < len(c.Inputs) {
			if in := c.Inputs[ins[0]]; in.Name != "" && in.Name != "text" {
				return in.Name
			}
			return "a text"
		}
		return plural(len(ins), "input")
	}
	flows := func() string {
		switch len(c.Flows) {
		case 0:
			return "a flow"
		case 1:
			return c.Flows[0].Name
		}
		return plural(len(c.Flows), "flow")
	}
	switch c.Tool {
	case "ask", "ask_each":
		if len(c.Items) == 0 {
			return verb("Asking", "Asked")
		}
		of := plural(len(c.Items), "input")
		if c.Tool == "ask" {
			of = about(c.Items[0].Inputs)
		} else if !slices.ContainsFunc(c.Items, func(it Item) bool {
			return len(it.Inputs) == 0 || c.Inputs[it.Inputs[0]].Path == ""
		}) {
			of = plural(len(c.Items), "file")
		}
		return fmt.Sprintf("%s %s of %s", verb("Asking", "Asked"), plural(len(Names(c.Questions)), "question"), of)
	case "flow_run":
		if len(c.Items) == 0 {
			return "Tried to run " + flows()
		}
		return fmt.Sprintf("%s %s on %s", verb("Running", "Ran"), flows(), about(c.Items[0].Inputs))
	case "flow_test":
		return verb("Testing ", "Tested ") + flows()
	case "flow_check":
		return "Checked " + flows()
	}
	return c.Tool
}

// Tail is how a call is going, or went: "31 of 48 done", "approved".
func (c *Call) Tail() string {
	over, failed, passed := 0, 0, 0
	for _, it := range c.Items {
		if it.Over() {
			over++
		}
		if it.State == Failed {
			failed++
		}
		if it.Pass {
			passed++
		}
	}
	switch c.State {
	case Failed:
		return "failed: " + c.Error
	case Cancelled:
		return "cancelled"
	}
	bits := []string{}
	switch c.Tool {
	case "ask":
		if len(c.Items) == 1 && c.Items[0].Error != "" {
			bits = append(bits, "failed: "+c.Items[0].Error)
		}
	case "ask_each":
		if c.Over() {
			bits = append(bits, "done")
		} else {
			bits = append(bits, fmt.Sprintf("%d done", over))
		}
		if failed > 0 {
			bits = append(bits, fmt.Sprintf("%d failed", failed))
		}
	case "flow_run":
		if len(c.Items) != 1 {
			break
		}
		it := c.Items[0]
		switch {
		case it.Error != "":
			bits = append(bits, "failed: "+it.Error)
		case it.Ending != "":
			bits = append(bits, it.Ending)
		case len(it.Steps) > 0 && it.Steps[len(it.Steps)-1].Next != "":
			bits = append(bits, "at "+it.Steps[len(it.Steps)-1].Next)
		}
	case "flow_test":
		if c.Over() {
			bits = append(bits, fmt.Sprintf("%d of %d passed", passed, len(c.Items)))
		} else {
			bits = append(bits, fmt.Sprintf("%d of %d run", over, len(c.Items)))
		}
	case "flow_check":
		n := 0
		for _, f := range c.Flows {
			if !f.Runs() {
				n++
			}
		}
		switch {
		case n == 0:
			bits = append(bits, "runs")
		case len(c.Flows) == 1:
			bits = append(bits, "would not run")
		default:
			bits = append(bits, fmt.Sprintf("%d would not run", n))
		}
	}
	if c.Stage != "" {
		bits = append(bits, c.Stage)
	}
	return strings.Join(bits, " · ")
}

// Line is the whole sentence.
func (c *Call) Line() string {
	if t := c.Tail(); t != "" {
		return c.Title() + " · " + t
	}
	return c.Title()
}

// FlowUse is a flow agents used, as the last call to use it had it.
type FlowUse struct {
	Call *Call
	Flow int // its place in Call.Flows
	// Ran is the last call that ran it, and Item the run's place there;
	// nil when none did.
	Ran  *Call
	Item int
	// Tested is the last call that tested it, nil when none did.
	Tested *Call
	Place  int // of the flow in Tested.Flows
}

// Doc is the flow.
func (u FlowUse) Doc() Flow { return u.Call.Flows[u.Flow] }

// Key tells one flow from another: by its file, or, for one given inline,
// by the session and its name.
func (c *Call) Key(i int) string {
	f := c.Flows[i]
	switch {
	case f.Path != "":
		return f.Path
	case f.Key != "":
		return f.Key
	}
	return c.Session.ID + "\x00" + f.Name
}

// Flows is every flow agents checked, ran or tested, the last used first,
// each in its latest version.
func (s Snapshot) Flows() []FlowUse {
	var out []FlowUse
	at := map[string]int{}
	for i := len(s.Calls) - 1; i >= 0; i-- {
		c := s.Calls[i]
		for j := range c.Flows {
			k := c.Key(j)
			n, ok := at[k]
			if !ok {
				n = len(out)
				at[k] = n
				out = append(out, FlowUse{Call: c, Flow: j})
			}
			u := &out[n]
			if c.Tool == "flow_test" && u.Tested == nil {
				u.Tested, u.Place = c, j
			}
			for x := range c.Items {
				if c.Items[x].Flow == j && u.Ran == nil && c.Items[x].State != Waiting {
					u.Ran, u.Item = c, x
				}
			}
		}
	}
	return out
}

// Suite is the test cases a flow_test ran the flow at place f over.
func (c *Call) Suite(f int) *flow.Suite {
	s := &flow.Suite{Flow: c.Flows[f].Name + ".flow.json"}
	for _, it := range c.Items {
		if it.Flow != f {
			continue
		}
		cs := flow.Case{Name: it.Name, Expect: it.Expect}
		for _, i := range it.Inputs {
			cs.Inputs = append(cs.Inputs, c.Inputs[i].FlowInput())
		}
		s.Cases = append(s.Cases, cs)
	}
	return s
}

// Names are a JSON object's keys, in order: a question object's names.
func Names(raw json.RawMessage) []string {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	var out []string
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return out
		}
		name, _ := k.(string)
		out = append(out, name)
		var v json.RawMessage
		if dec.Decode(&v) != nil {
			return out
		}
	}
	return out
}
