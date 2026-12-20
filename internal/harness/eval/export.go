package eval

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"math"

	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/harness/deciders"
	"github.com/xen0bit/dcide/internal/harness/runs"
)

// Example is one request of a run as training data: what the model read,
// what it was asked and what it answered.
type Example struct {
	Run       string            `json:"run"`
	Case      string            `json:"case"`
	Domain    string            `json:"domain"`
	Model     string            `json:"model"`
	State     json.RawMessage   `json:"state"`
	Images    []string          `json:"images,omitempty"`
	Questions harness.Questions `json:"questions"`
	Answers   harness.Answers   `json:"answers"`
	// Match says the case's outcome was what its set expected; nil when the
	// set expects nothing of it.
	Match *bool `json:"match,omitempty"`
}

// ExportOptions shape Export.
type ExportOptions struct {
	// Set scores the cases; with OnlyMatched, only the requests of cases
	// whose outcome was expected are written.
	Set         *runs.Set
	OnlyMatched bool
}

// Export writes the answered requests of run folders as JSON lines, and
// says how many it wrote.
func Export(w io.Writer, folders []string, o ExportOptions) (int, error) {
	bw := bufio.NewWriter(w)
	n := 0
	for _, f := range folders {
		r, err := Evaluate(f, o.Set)
		if err != nil {
			return n, err
		}
		for _, cs := range r.Cases {
			if o.OnlyMatched && (cs.Match == nil || !*cs.Match) {
				continue
			}
			reqs, err := runs.ReadRequests(runs.CaseFiles(f, cs.Case).Folder)
			if err != nil {
				return n, err
			}
			for _, q := range reqs {
				if q.Result.StopReason != harness.StopOK || len(q.Result.Answers) == 0 {
					continue
				}
				ex := Example{Run: f, Case: cs.Case, Domain: r.Record.Domain, Model: r.Record.Model, State: q.Request.State, Images: q.Request.Images, Questions: q.Request.Questions, Answers: q.Result.Answers, Match: cs.Match}
				b, err := harness.MarshalJSON(ex)
				if err != nil {
					return n, err
				}
				// A write error sticks in bw, and Flush returns it.
				_, _ = bw.Write(b)
				_ = bw.WriteByte('\n')
				n++
			}
		}
	}
	return n, bw.Flush()
}

// Estimate is what a run would ask for.
type Estimate struct {
	Cases       int     `json:"cases"`
	Failed      int     `json:"failed"`
	Requests    int     `json:"requests"`
	InputTokens int     `json:"inputTokens"`
	USD         float64 `json:"usd"`
}

// EstimateRun runs the cases with a fake model that answers at random, in
// the window and characters per token of the real one, and counts the
// requests and their tokens; pricePerMTok prices them. A domain that reads
// the network reads it here too.
func EstimateRun(ctx context.Context, r harness.Runner, folders []string, window int, cpt, pricePerMTok float64) (Estimate, error) {
	var e Estimate
	for _, folder := range folders {
		f := &deciders.Fake{Name: "estimate", Tokens: window, Policy: deciders.Random(1)}
		res, err := r.Run(ctx, folder, f, harness.CaseOptions{})
		if err != nil {
			e.Failed++
			continue
		}
		if res.Result.Ended == harness.Failed {
			e.Failed++
		}
		e.Cases++
		for _, q := range f.Requests() {
			e.Requests++
			e.InputTokens += harness.EstimateTokens(struct {
				S any               `json:"decisionState"`
				Q harness.Questions `json:"decisionQuestions"`
			}{q.State, q.Questions}, cpt)
			for _, im := range q.Images {
				// Images are priced as a fixed tile of tokens.
				_ = im
				e.InputTokens += 1600
			}
		}
	}
	e.USD = math.Round(float64(e.InputTokens)*pricePerMTok/1e6*1e6) / 1e6
	return e, nil
}
