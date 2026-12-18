package d1

import (
	"encoding/json"
	"fmt"

	"github.com/xen0bit/dcide/internal/d1/ort"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/d1/tokenizer"
)

// vlx is VLX-Decide's text path: one question a pass, its options listed
// under single-token codes. The graph (export_vlx_decide.py) reads the ids
// and each option's last token, and returns the code readout plus the
// pointer readout for each option.
type vlx struct {
	tok   *tokenizer.Tokenizer
	codes []string
}

func newVLX(tok *tokenizer.Tokenizer, decision []byte) (*vlx, error) {
	var d struct {
		Codes []string `json:"codes"`
	}
	if err := json.Unmarshal(decision, &d); err != nil {
		return nil, fmt.Errorf("decision_config.json: %w", err)
	}
	if len(d.Codes) < prompt.VLXMaxOptions {
		return nil, fmt.Errorf("decision_config.json lists %d answer codes, not %d", len(d.Codes), prompt.VLXMaxOptions)
	}
	return &vlx{tok: tok, codes: d.Codes}, nil
}

func (v *vlx) noulTrue() int { return 1 }

func (v *vlx) labels(q prompt.Question) []string {
	switch q.Type {
	case prompt.Choice:
		out := make([]string, len(q.Options))
		for i, o := range q.Options {
			out[i] = o.Name
		}
		return out
	case prompt.Score:
		return q.Levels
	}
	return []string{"false", "true"}
}

func (v *vlx) rows(state any, qs []prompt.Named) ([]markerRow, error) {
	rows := make([]markerRow, 0, len(qs))
	for qi, nq := range qs {
		text, spans, err := prompt.VLXPrompt(state, nq.Question, v.codes)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", nq.Name, err)
		}
		ids32, offsets := v.tok.EncodeOffsets(text)
		ids := make([]int64, len(ids32))
		for i, id := range ids32 {
			ids[i] = int64(id)
		}
		// An option's last token is the last one overlapping its text
		// (vlx_decide.data.Collator._option_index, pointer pool "last").
		last := make([]int64, len(spans))
		for j, s := range spans {
			last[j] = -1
			for t, o := range offsets {
				if o.End > o.Start && o.Start < s[1] && o.End > s[0] {
					last[j] = int64(t)
				}
			}
			if last[j] < 0 {
				return nil, fmt.Errorf("%s: option %d has no tokens", nq.Name, j+1)
			}
		}
		rows = append(rows, markerRow{
			ids: ids, markers: last,
			spans: []markerSpan{{question: qi, n: len(spans)}},
			extra: map[string]ort.Tensor{
				"input_ids":        ort.I64Tensor(ids, 1, int64(len(ids))),
				"option_positions": ort.I64Tensor(last, int64(len(last))),
			},
		})
	}
	return rows, nil
}

func (v *vlx) feeds(r markerRow) map[string]ort.Tensor { return r.extra }
