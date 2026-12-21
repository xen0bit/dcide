package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path"

	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/flow"
)

// FlowRunRequest is POST /v1/flows/run: a flow, the flows its sub-flow
// nodes run (by the file name they give), and the inputs, given whole:
// text, or bytes (base64) with what they are. Files are not read by path:
// the server reads nothing of its disk for a caller.
type FlowRunRequest struct {
	Flow     *flow.Flow            `json:"flow"`
	Subflows map[string]*flow.Flow `json:"subflows,omitempty"`
	Inputs   []flow.Input          `json:"inputs"`
	Options  engine.Options        `json:"options,omitzero"`
}

// handleFlowRun runs a flow with the loaded model and answers with the
// run: every step, its answers, the branch taken, and the ending.
func (s *server) handleFlowRun(w http.ResponseWriter, r *http.Request, maxBody int64) {
	body, _, code, err := readBody(w, r, maxBody)
	if err != nil {
		fail(w, code, "%v", err)
		return
	}
	var req FlowRunRequest
	if err := json.Unmarshal(body, &req); err != nil {
		fail(w, http.StatusBadRequest, "reading the request: %v", err)
		return
	}
	if req.Flow == nil {
		fail(w, http.StatusBadRequest, `the request has no "flow"`)
		return
	}
	if err := req.Flow.Err(); err != nil {
		fail(w, http.StatusBadRequest, "the flow: %v", err)
		return
	}
	if len(req.Inputs) == 0 {
		fail(w, http.StatusBadRequest, `the request has no "inputs": give {"text": ...} or {"data": BASE64, "kind": "image"}`)
		return
	}
	for i, in := range req.Inputs {
		if in.Path != "" {
			fail(w, http.StatusBadRequest, "input %d: inputs are given whole, as text or data, not by path", i+1)
			return
		}
	}
	var failure struct {
		code int
		e    *Error
	}
	runner := flow.Runner{
		Model: s.modelID(),
		Load: func(p string) (*flow.Flow, error) {
			if f, ok := req.Subflows[path.Base(p)]; ok {
				return f, nil
			}
			return nil, fmt.Errorf("the request's subflows have no %q", path.Base(p))
		},
		Ask: func(ctx context.Context, q flow.Request) (*engine.Result, error) {
			res, code, e := s.run(ctx, engine.Job{Questions: q.Questions, Sources: q.Sources, Options: req.Options})
			if e != nil {
				failure.code, failure.e = code, e
				return nil, e
			}
			return res, nil
		},
	}
	run := runner.Run(r.Context(), req.Flow, "", req.Inputs)
	if failure.e != nil && failure.code == 0 {
		return // the client went away
	}
	if failure.e != nil && failure.code != http.StatusUnprocessableEntity {
		writeError(w, failure.code, failure.e)
		return
	}
	// The inputs' bytes went in; they need not come back.
	for i := range run.Inputs {
		run.Inputs[i].Data = nil
	}
	writeJSON(w, http.StatusOK, run)
}
