package harness

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// RecordedRequest is one request and its result as a requests file keeps
// them: pictures by their labels.
type RecordedRequest struct {
	Request struct {
		State     json.RawMessage `json:"decisionState"`
		Images    []string        `json:"decisionImages,omitempty"`
		Questions Questions       `json:"decisionQuestions"`
	} `json:"request"`
	Result Result `json:"result"`
}

type recording struct {
	Decider
	record func(RecordedRequest)
}

// Recording is d, passing every request and its result to record in the
// order the results come back.
func Recording(d Decider, record func(RecordedRequest)) Decider { return recording{d, record} }

func (r recording) Decide(ctx context.Context, req Request) (Result, error) {
	res, err := r.Decider.Decide(ctx, req)
	if err != nil {
		return res, err
	}
	var rec RecordedRequest
	rec.Request.State = RawOf(req.State)
	for _, im := range req.Images {
		rec.Request.Images = append(rec.Request.Images, im.Label)
	}
	rec.Request.Questions = req.Questions
	if rec.Request.Questions == nil {
		rec.Request.Questions = Questions{}
	}
	rec.Result = res
	if rec.Result.Answers == nil {
		rec.Result.Answers = Answers{}
	}
	r.record(rec)
	return res, nil
}

// ParseRequests reads a requests file's JSON Lines.
func ParseRequests(r io.Reader) ([]RecordedRequest, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<30)
	var out []RecordedRequest
	line := 0
	for sc.Scan() {
		line++
		text := strings.TrimSpace(sc.Text())
		if text == "" {
			continue
		}
		var rr RecordedRequest
		if err := json.Unmarshal([]byte(text), &rr); err != nil {
			return nil, fmt.Errorf("line %d of the requests: %w", line, err)
		}
		out = append(out, rr)
	}
	return out, sc.Err()
}
