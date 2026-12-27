package d1

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/xen0bit/dcide/internal/d1/ort"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/d1/tokenizer"
	"github.com/xen0bit/dcide/internal/d1/vision"
)

// clef serializes as Cloudflare's joint_schema_model.py encode_record does:
// a system prompt and the state, then every question as a schema field -
// its number, name, type and instructions, and its options as JSON - each
// piece tokenized on its own. The graph (clef-flash's is Ollaya's export of
// the backbone and the joint schema head, rewritten by export_clef_flash.py
// to read media; clef-2's is written by export_clef2.py) takes the ids, padded to a multiple of 64, their Qwen3.5 3D positions, the
// vision encoder's rows for the picture and video placeholders, and the
// spans of each question's instructions and of each option, and returns a
// logit per option.
type clef struct {
	tok          *tokenizer.Tokenizer
	pad          int64
	media        qwenRules
	maxTokens    int
	multiple     int
	types        map[string]int64
	prefix, suff []int64
	schema       []int64
}

// clefDecision is the keys of a release's decision.json this reads. One
// without a model or media, as clef-flash's, is clef-flash's.
type clefDecision struct {
	Model string `json:"model"`
	Media struct {
		Hidden int `json:"hidden"` // the vision encoder's row width
	} `json:"media"`
	MaxTokens int              `json:"max_tokens"`
	Pad       *int64           `json:"pad"`
	Types     map[string]int64 `json:"type_index"`
	Contract  struct {
		Multiple int `json:"seq_multiple"`
	} `json:"contract"`
}

const (
	clefPrefix = "<|im_start|>system\nRead the complete state and schema. Decide every field jointly. Each answer " +
		"must be exactly one of that field's allowed options.<|im_end|>\n<|im_start|>user\nSTATE:\n"
	clefSuffix = "\n<|im_end|>\n<|im_start|>assistant\n<think>\n\n</think>\n\nJOINT SCHEMA DECISIONS:"
)

func newClef(tok *tokenizer.Tokenizer, decision []byte) (*clef, error) {
	d := clefDecision{MaxTokens: clefMaxTokens, Types: map[string]int64{prompt.Noul: 0, prompt.Choice: 1, prompt.Score: 2}}
	d.Contract.Multiple = 64
	if len(decision) > 0 {
		if err := json.Unmarshal(decision, &d); err != nil {
			return nil, fmt.Errorf("decision.json: %w", err)
		}
	}
	c := &clef{tok: tok, media: clefRules, maxTokens: d.MaxTokens, multiple: max(1, d.Contract.Multiple), types: d.Types}
	if d.Model != "" {
		c.media.model = d.Model
	}
	if d.Media.Hidden > 0 {
		c.media.hidden = d.Media.Hidden
	}
	if d.Pad != nil {
		c.pad = *d.Pad
	} else {
		id, err := tokenID(tok, "<|endoftext|>")
		if err != nil {
			return nil, err
		}
		c.pad = id
	}
	c.prefix, c.suff = encode64(tok, clefPrefix), encode64(tok, clefSuffix)
	c.schema = encode64(tok, "\n\nSCHEMA FIELDS:\n")
	return c, nil
}

func (c *clef) noulTrue() int { return 0 }

// labels are the options in the question's own order; rows maps the
// model's order back to it.
func (c *clef) labels(q prompt.Question) []string {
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
	return []string{"true", "false"}
}

// clefRules are how dcide sizes a clef's media: a picture within 65,536 to
// 1,638,400 pixels, d1-2B's budget (at most 1600 tokens), where their
// processors allow up to 16,777,216 (16,384 tokens, more than either reads
// here); and a clip by vision.ClefVideo. The name and width are clef-flash's;
// clef-2's decision.json gives its own.
var clefRules = qwenRules{
	model:    "clef-flash",
	imageMin: 65536, imageMax: vision.DefaultMaxPixels,
	video:  vision.ClefVideo,
	hidden: 4096,
}

func (c *clef) rules() qwenRules { return c.media }

func (c *clef) rows(stateValue any, qs []prompt.Named) ([]markerRow, error) {
	return c.rowsWith(stateValue, qs, qwenMedia{}, ort.F32Tensor([]float32{}, 0, int64(c.media.hidden)))
}

// rowsWith serializes media as encode_record does: their placeholders and
// a line break after the prefix, ahead of the state.
func (c *clef) rowsWith(stateValue any, qs []prompt.Named, media qwenMedia, features ort.Tensor) ([]markerRow, error) {
	prefix := c.prefix
	if media.markup != "" {
		prefix = append(append([]int64(nil), c.prefix...), encode64(c.tok, media.markup+"\n")...)
	}
	schema := append([]int64(nil), c.schema...)
	var qspans, ospans, oq, types []int64
	var spans []markerSpan
	for qi, nq := range qs {
		q := nq.Question
		instr, opts, err := prompt.ClefQuestion(q, nq.Name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", nq.Name, err)
		}
		schema = append(schema, encode64(c.tok, fmt.Sprintf("\nFIELD %d\nID: %s\nTYPE: %s\nINSTRUCTION: ", qi+1, nq.Name, q.Type))...)
		start := len(schema)
		schema = append(schema, encode64(c.tok, instr)...)
		qspans = append(qspans, int64(start), int64(len(schema)))
		types = append(types, c.types[q.Type])
		schema = append(schema, encode64(c.tok, "\nALLOWED OPTIONS:\n")...)
		var order []int
		if q.Type == prompt.Choice {
			at := map[string]int{}
			for i, o := range q.Options {
				at[o.Name] = i
			}
			for _, o := range opts {
				order = append(order, at[o.ID])
			}
		}
		for oi, o := range opts {
			schema = append(schema, encode64(c.tok, "OPTION "+strconv.Itoa(oi+1)+": ")...)
			s := len(schema)
			schema = append(schema, encode64(c.tok, o.Text)...)
			ospans = append(ospans, int64(s), int64(len(schema)))
			oq = append(oq, int64(qi))
			schema = append(schema, encode64(c.tok, "\n")...)
		}
		schema = append(schema, encode64(c.tok, "END FIELD\n")...)
		spans = append(spans, markerSpan{question: qi, n: len(opts), order: order})
	}
	state, err := prompt.ClefText(stateValue)
	if err != nil {
		return nil, err
	}
	stateIDs := encode64(c.tok, state)
	fixed := len(prefix) + len(schema) + len(c.suff)
	if fixed > c.maxTokens {
		if media.markup != "" {
			return nil, tooLongf("the media and questions are %d tokens before the state; clef reads at most %d (send smaller pictures or shorter videos)", fixed, c.maxTokens)
		}
		return nil, tooLongf("the questions are %d tokens before the state; clef reads at most %d", fixed, c.maxTokens)
	}
	if len(stateIDs) > c.maxTokens-fixed {
		return nil, tooLongf("the state is %d tokens; with these questions clef reads at most %d", len(stateIDs), c.maxTokens-fixed)
	}
	offset := int64(len(prefix) + len(stateIDs))
	for i := range qspans {
		qspans[i] += offset
	}
	for i := range ospans {
		ospans[i] += offset
	}
	ids := append(append(append(append([]int64(nil), prefix...), stateIDs...), schema...), c.suff...)
	n := len(ids)
	padded := append(ids, make([]int64, (c.multiple-n%c.multiple)%c.multiple)...)
	for i := n; i < len(padded); i++ {
		padded[i] = c.pad
	}
	positions := make([]int64, n)
	for i := range positions {
		positions[i] = int64(i)
	}
	rope, err := qwenPositions(padded, n, media.inputs)
	if err != nil {
		return nil, err
	}
	nq, no := int64(len(qs)), int64(len(oq))
	return []markerRow{{
		ids: ids, markers: make([]int64, no), spans: spans,
		extra: map[string]ort.Tensor{
			"input_ids":       ort.I64Tensor(padded, 1, int64(len(padded))),
			"token_positions": ort.I64Tensor(positions, int64(n)),
			"position_ids":    ort.I64Tensor(rope, 3, int64(len(padded))),
			"vision_features": features,
			"question_spans":  ort.I64Tensor(qspans, nq, 2),
			"question_types":  ort.I64Tensor(types, nq),
			"option_spans":    ort.I64Tensor(ospans, no, 2),
			"option_question": ort.I64Tensor(oq, no),
		},
	}}, nil
}

func (c *clef) feeds(r markerRow) map[string]ort.Tensor { return r.extra }
