package webui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/session"
)

// asker is the daemon's model as session.Asker, for what session runs: a
// batch, a flow.
type asker struct {
	ask func(ctx context.Context, job engine.Job) (*engine.Result, error)
}

func (a asker) Ask(ctx context.Context, w session.Work) (*engine.Result, error) {
	return a.ask(ctx, w.Job)
}
func (asker) Close()                 {}
func (asker) Daemon() *daemon.Status { return nil }

// batchRequest is POST /ui/api/batch: the Ask tab's questions over many
// items.
type batchRequest struct {
	Questions json.RawMessage `json:"questions"`
	// Source is files (Files, each one item), lines or jsonl (List, a
	// line an item).
	Source      string  `json:"source"`
	Files       []Input `json:"files,omitempty"`
	List        string  `json:"list,omitempty"`
	LinesAsJSON bool    `json:"lines_as_json,omitempty"`
	// Shared go with every item, after it.
	Shared    []Input `json:"shared,omitempty"`
	Jobs      int     `json:"jobs,omitempty"`
	Unordered bool    `json:"unordered,omitempty"`
	FailFast  bool    `json:"fail_fast,omitempty"`
	// Mark is "yes" or "no": mark the items so answered (one yes/no
	// question only); "" marks none.
	Mark      string   `json:"mark,omitempty"`
	Threshold *float64 `json:"threshold,omitempty"`
	InputOptions
	Options engine.Options `json:"options,omitzero"`
}

// batchRow is one item's outcome, as the page lists it.
type batchRow struct {
	Index   int      `json:"index"`
	Shown   string   `json:"shown"`
	Line    int      `json:"line,omitempty"`
	Error   string   `json:"error,omitempty"`
	Scalars []string `json:"scalars,omitempty"`
	Seconds float64  `json:"seconds,omitempty"`
	Marked  bool     `json:"marked,omitempty"`
	// Record is the item as `dcide --each` prints it.
	Record json.RawMessage `json:"record"`
}

// batch is POST /ui/api/batch, answered as newline-delimited JSON: a
// {"row"} an item as it is answered, then {"done"} or {"error"}.
func (h *Handler) batch(w http.ResponseWriter, r *http.Request) {
	var req batchRequest
	if !h.readJSON(w, r, &req) {
		return
	}
	job, _, err := h.job(req.Questions, nil, req.InputOptions, req.Options)
	if err != nil {
		failInputs(w, err)
		return
	}
	if req.Mark != "" && req.Mark != "yes" && req.Mark != "no" {
		fail(w, http.StatusBadRequest, `mark is "yes", "no" or "", not %q`, req.Mark)
		return
	}
	if req.Mark != "" && (len(job.Questions) != 1 || job.Questions[0].Question.Type != "noul") {
		fail(w, http.StatusBadRequest, "marking the items answered yes or no needs exactly one yes-or-no question")
		return
	}
	threshold := 0.5
	if req.Threshold != nil {
		threshold = *req.Threshold
	}
	spec := session.BatchSpec{Jobs: max(1, min(req.Jobs, 16)), Unordered: req.Unordered, FailFast: req.FailFast}
	if spec.Shared, err = h.sources(req.Shared); err != nil {
		failInputs(w, err)
		return
	}
	// A file's item names it as the page does, not by the folder it was
	// uploaded to.
	names := map[string]string{}
	switch req.Source {
	case "files":
		spec.Mode = session.EachFiles
		for i, f := range req.Files {
			src, err := h.source(f, i)
			if err != nil {
				failInputs(w, err)
				return
			}
			if src.Path == "" {
				fail(w, http.StatusBadRequest, "item %d is not a file", i+1)
				return
			}
			spec.Files = append(spec.Files, src.Path)
			names[src.Path] = src.Name
		}
		if len(spec.Files) == 0 {
			fail(w, http.StatusBadRequest, "add the files to ask about")
			return
		}
	case "lines", "jsonl":
		spec.Mode, spec.List = session.EachLines, strings.NewReader(req.List)
		if req.Source == "jsonl" {
			spec.Mode = session.EachJSONL
		} else if req.LinesAsJSON {
			spec.Kind = input.JSON
		}
		if strings.TrimSpace(req.List) == "" {
			fail(w, http.StatusBadRequest, "add the lines to ask about")
			return
		}
	default:
		fail(w, http.StatusBadRequest, `the source is files, lines or jsonl, not %q`, req.Source)
		return
	}
	work := func(sources []input.Source) session.Work {
		j := job
		j.Sources = sources
		return session.Work{Job: j}
	}
	if spec.Mode != session.EachFiles {
		spec.Total = countItems(req.List)
	}
	if n := max(spec.Total, len(spec.Files)); n > h.o.MaxItems {
		fail(w, http.StatusRequestEntityTooLarge, "%d items: this server takes at most %d in one batch", n, h.o.MaxItems)
		return
	}
	s := newStream(w)
	ctx, stop := s.meter(r.Context())
	defer stop()
	done, failed, marked := 0, 0, 0
	err = session.RunBatch(ctx, asker{h.o.Model.Ask}, spec, work, func(oc session.Outcome) {
		if n, ok := names[oc.Shown]; ok {
			oc.Shown = n
			oc.Name = n
		}
		row := batchRow{Index: oc.Index, Shown: oc.Shown, Line: oc.Line}
		if oc.Err == nil && req.Mark != "" {
			yes, verr := session.Verdict(oc.Result.Answers[oc.Result.Names[0]], threshold)
			if verr != nil {
				oc.Err = verr
			} else {
				row.Marked = yes == (req.Mark == "yes")
			}
		}
		rec := session.BatchRecord{Input: oc.Shown, Line: oc.Line}
		if oc.Err != nil {
			row.Error = strings.TrimPrefix(oc.Err.Error(), oc.Name+": ")
			for p, n := range names {
				row.Error = strings.ReplaceAll(row.Error, p, n)
			}
			rec.Error = row.Error
			failed++
		} else {
			answers, err := oc.Result.MarshalAnswers()
			if err == nil {
				rec.Answers = answers
			}
			rec.InputTokens, rec.Seconds = &oc.Result.InputTokens, &oc.Result.Seconds
			row.Seconds = oc.Result.Seconds
			for _, n := range oc.Result.Names {
				v, err := session.Scalar(oc.Result.Answers[n])
				if err != nil {
					v = "?"
				}
				row.Scalars = append(row.Scalars, v)
			}
		}
		row.Record, _ = json.Marshal(rec)
		done++
		if row.Marked {
			marked++
		}
		s.send(map[string]any{"row": row})
	})
	stop()
	if err != nil && !errors.Is(err, context.Canceled) {
		s.send(map[string]any{"error": err.Error()})
		return
	}
	s.send(map[string]any{"done": map[string]int{"done": done, "failed": failed, "marked": marked}})
}

// countItems is how many items a list of lines holds: its lines that are
// not blank, for progress.
func countItems(list string) int {
	n := 0
	for l := range strings.Lines(list) {
		if strings.TrimSpace(l) != "" {
			n++
		}
	}
	return n
}

// readSmall reads a file of at most a megabyte.
func readSmall(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil {
		return nil, err
	}
	if len(b) > 1<<20 {
		return nil, errors.New("too large")
	}
	return b, nil
}
