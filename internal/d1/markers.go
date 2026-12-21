package d1

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/ort"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/d1/tokenizer"
	"github.com/xen0bit/dcide/internal/progress"
)

// A marker family's graph is an encoder that reads a question, its options
// and the state in one sequence and returns one logit per option marker; an
// answer is the softmax over a question's markers. Julia-1 reads one
// question a sequence, GLiNER2 all of a request's questions in one.
type markerFamily interface {
	// rows serializes the state and the questions as the family's authors
	// do, each row one forward pass.
	rows(state any, qs []prompt.Named) ([]markerRow, error)
	// feeds are a row's graph inputs.
	feeds(r markerRow) map[string]ort.Tensor
	// labels are a question's options in marker order.
	labels(q prompt.Question) []string
	// noulTrue is the marker of a noul's "true" option.
	noulTrue() int
}

// markerRow is one sequence and its markers; Spans give each question's
// share of the markers, in order. perToken says the graph returns a logit
// for every token, read at the markers, rather than one a marker.
type markerRow struct {
	ids      []int64
	markers  []int64
	qtype    int64
	spans    []markerSpan
	perToken bool
	extra    map[string]ort.Tensor // inputs besides the ids the family's feeds add
}

type markerSpan struct {
	question int   // index in the request's questions
	n        int   // markers
	order    []int // the question's option each marker scores, when not in order
}

// newMarkerFamily picks a family's serializer.
func newMarkerFamily(family string, tok *tokenizer.Tokenizer, config []byte) (markerFamily, error) {
	switch family {
	case assets.FamilyJulia:
		return newJulia(tok)
	case assets.FamilyGLiNER:
		return newGLiNER(tok)
	case assets.FamilyKev:
		return newKev(tok)
	case assets.FamilyClef:
		return newClef(tok, config)
	case assets.FamilyVLX:
		return newVLX(tok, config)
	}
	return nil, nil
}

func tokenID(tok *tokenizer.Tokenizer, s string) (int64, error) {
	id, ok := tok.ID(s)
	if !ok {
		return 0, fmt.Errorf("tokenizer.json has no %s token", s)
	}
	return int64(id), nil
}

func encode64(tok *tokenizer.Tokenizer, s string) []int64 {
	ids := tok.Encode(s)
	out := make([]int64, len(ids))
	for i, id := range ids {
		out[i] = int64(id)
	}
	return out
}

// stateText is the state as the families read it: text as given, JSON as
// Python's json.dumps(ensure_ascii=False) writes it.
func stateText(state any) (string, error) {
	switch s := state.(type) {
	case nil:
		return "", nil
	case string:
		return s, nil
	}
	return prompt.PythonJSON(state, -1)
}

// askMarkers answers a request on a marker family's graph.
func (m *Model) askMarkers(ctx context.Context, req Request, start time.Time) (*Response, error) {
	for _, q := range req.Questions {
		if q.Question.Multiple {
			return nil, fmt.Errorf("%w: %s answers one choice a question, not several (%s)", ErrUnsupported, m.info.Model, q.Name)
		}
	}
	var rows []markerRow
	var err error
	mf, reads := m.marker.(mediaFamily)
	if !reads || len(req.Media) == 0 {
		if rows, err = m.marker.rows(req.State, req.Questions); err != nil {
			return nil, err
		}
	}
	limit, tokens := m.MaxTokens(), 0
	for _, r := range rows {
		tokens += len(r.ids)
		if len(r.ids) > limit {
			return nil, fmt.Errorf("the state and its questions are %d tokens; %s reads at most %d in one pass (trim the state, or raise DCIDE_MAX_TOKENS (--max-tokens) up to %d)", len(r.ids), m.info.Model, limit, MaxRowTokens)
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dec == nil {
		return nil, fmt.Errorf("the model is closed")
	}
	setStatus(Status{State: StateBusy, Device: m.info.Device})
	defer setStatus(Status{State: StateReady, Device: m.info.Device})

	if rows == nil {
		// The media, encoded once for every question's pass.
		media, err := qwenPrepare(req.Media, mf.rules())
		if err != nil {
			return nil, err
		}
		features, err := m.features(ctx, media.inputs, "picture")
		if err != nil {
			return nil, err
		}
		if rows, err = mf.rowsWith(req.State, req.Questions, media, features); err != nil {
			return nil, err
		}
		for _, r := range rows {
			tokens += len(r.ids)
			if len(r.ids) > limit {
				return nil, fmt.Errorf("the media, state and question are %d tokens; %s reads at most %d in one pass (send smaller pictures or fewer frames, trim the state, or raise DCIDE_MAX_TOKENS (--max-tokens) up to %d)", len(r.ids), m.info.Model, limit, MaxRowTokens)
			}
		}
	}

	progress.Stage(ctx, progress.Thinking)
	probs := make([][]float64, len(req.Questions))
	for _, r := range rows {
		out, err := m.dec.Run(ctx, m.marker.feeds(r), []string{"logits"})
		if err != nil {
			return nil, m.outOfMemory(err, len(r.ids), "forward pass")
		}
		logits, ok := out["logits"]
		z := logits.F32
		if r.perToken {
			if len(z) != len(r.ids) {
				return nil, fmt.Errorf("%s returned %d logits for %d tokens", m.info.Model, len(z), len(r.ids))
			}
			picked := make([]float32, len(r.markers))
			for i, at := range r.markers {
				picked[i] = z[at]
			}
			z = picked
		}
		if !ok || len(z) < len(r.markers) {
			return nil, fmt.Errorf("%s returned no logits for its %d markers", m.info.Model, len(r.markers))
		}
		off := 0
		for _, s := range r.spans {
			p := softmax32(z[off : off+s.n])
			if s.order != nil {
				ordered := make([]float64, len(p))
				for i, at := range s.order {
					ordered[at] = p[i]
				}
				p = ordered
			}
			probs[s.question] = p
			off += s.n
		}
	}
	answers := map[string]any{}
	for i, q := range req.Questions {
		answers[q.Name] = markerAnswer(q.Question, probs[i], m.marker.noulTrue(), req.Answer)
	}
	return &Response{Answers: answers, InputTokens: tokens, Seconds: time.Since(start).Seconds()}, nil
}

func softmax32(z []float32) []float64 {
	peak := math.Inf(-1)
	for _, x := range z {
		peak = math.Max(peak, float64(x))
	}
	out := make([]float64, len(z))
	total := 0.0
	for i, x := range z {
		out[i] = math.Exp(float64(x) - peak)
		total += out[i]
	}
	for i := range out {
		out[i] /= total
	}
	return out
}

// markerAnswer shapes option probabilities as d1's answers are shaped; a
// noul's "true" is option noulTrue.
func markerAnswer(q prompt.Question, p []float64, noulTrue int, opts prompt.AnswerOptions) map[string]any {
	best := 0
	for i, x := range p {
		if x > p[best] {
			best = i
		}
	}
	switch q.Type {
	case prompt.Noul:
		return map[string]any{"type": prompt.Noul, "noul": p[noulTrue]}
	case prompt.Choice:
		ps := map[string]any{}
		for i, o := range q.Options {
			ps[o.Name] = p[i]
		}
		return map[string]any{"type": prompt.Choice, "choice": q.Options[best].Name, "confidence": p[best], "probabilities": ps}
	}
	readout := opts.ScoreReadout
	if readout == "" {
		readout = prompt.ScoreMean
	}
	ps, legend := map[string]any{}, map[string]any{}
	for i, x := range p {
		ps[strconv.Itoa(i)] = x
		legend[strconv.Itoa(i)] = q.Levels[i]
	}
	return map[string]any{"type": prompt.Score, "score": prompt.ScoreOf(p, readout), "confidence": p[best], "probabilities": ps, "legend": legend}
}

// --- Julia-1 ----------------------------------------------------------------

// julia serializes as SupersonicLabs' julia/data.py `sequence` does under
// inference-policy.json (strict, 8192 tokens, a 512-token head): [BOS], the
// question's head, [EOS], each option as <mask> and its first 48 tokens,
// [EOS], the state, [EOS]; the markers are the <mask> positions. Its options
// are julia/typed.py's: a choice's descriptions (its names when not
// described), a score's levels, a noul's false and true.
type julia struct {
	tok                  *tokenizer.Tokenizer
	cls, sep, mask       int64
	maskText             string
	maxLength, headLimit int
}

const (
	juliaMaxLength  = 8192
	juliaHeadLength = 512
	juliaOption     = 48
)

func newJulia(tok *tokenizer.Tokenizer) (*julia, error) {
	j := &julia{tok: tok, maskText: "<mask>", maxLength: juliaMaxLength, headLimit: juliaHeadLength}
	var err error
	if j.cls, err = tokenID(tok, "<bos>"); err != nil {
		return nil, err
	}
	if j.sep, err = tokenID(tok, "<eos>"); err != nil {
		return nil, err
	}
	if j.mask, err = tokenID(tok, j.maskText); err != nil {
		return nil, err
	}
	return j, nil
}

func (j *julia) noulTrue() int { return 1 }

func (j *julia) labels(q prompt.Question) []string {
	switch q.Type {
	case prompt.Choice:
		out := make([]string, len(q.Options))
		for i, o := range q.Options {
			out[i] = o.Name
			if o.Desc != nil && *o.Desc != "" {
				out[i] = *o.Desc
			}
		}
		return out
	case prompt.Score:
		return q.Levels
	}
	no, yes := "false", "true"
	if q.NoulNo != nil && *q.NoulNo != "" {
		no = *q.NoulNo
	}
	if q.NoulYes != nil && *q.NoulYes != "" {
		yes = *q.NoulYes
	}
	return []string{no, yes}
}

var juliaTypes = map[string]int64{prompt.Choice: 0, prompt.Score: 1, prompt.Noul: 2}

func (j *julia) rows(stateValue any, qs []prompt.Named) ([]markerRow, error) {
	state, err := stateText(stateValue)
	if err != nil {
		return nil, err
	}
	if strings.Contains(state, j.maskText) {
		return nil, fmt.Errorf("the state holds %s, which Julia reserves for its option markers", j.maskText)
	}
	stateIDs := encode64(j.tok, state)
	out := make([]markerRow, 0, len(qs))
	for qi, nq := range qs {
		q := nq.Question
		labels := j.labels(q)
		if len(labels) < 2 || len(labels) > 20 {
			return nil, fmt.Errorf("%s: Julia reads 2 to 20 options, not %d", nq.Name, len(labels))
		}
		for _, s := range append([]string{q.Instructions}, labels...) {
			if strings.Contains(s, j.maskText) {
				return nil, fmt.Errorf("%s: %s is reserved for Julia's option markers", nq.Name, j.maskText)
			}
		}
		head := encode64(j.tok, string(q.Type)+" question: "+q.Instructions)
		budget := j.headLimit
		opts := make([][]int64, len(labels))
		for i, l := range labels {
			ids := encode64(j.tok, " "+l)
			if len(ids) > juliaOption {
				return nil, fmt.Errorf("%s: option %q is %d tokens; Julia reads options of up to %d", nq.Name, l, len(ids), juliaOption)
			}
			opts[i] = append([]int64{j.mask}, ids...)
			budget -= len(opts[i])
		}
		if budget < 16 {
			per := max(4, (j.headLimit-16)/len(opts))
			for _, o := range opts {
				if len(o) > per {
					return nil, fmt.Errorf("%s: the options are more than Julia's %d-token head holds", nq.Name, j.headLimit)
				}
			}
		}
		if len(head) > budget {
			return nil, fmt.Errorf("%s: the question and its options are more than Julia's %d-token head", nq.Name, j.headLimit)
		}
		ids := append([]int64{j.cls}, head...)
		ids = append(ids, j.sep)
		markers := make([]int64, 0, len(opts))
		for _, o := range opts {
			markers = append(markers, int64(len(ids)))
			ids = append(ids, o...)
		}
		ids = append(ids, j.sep)
		if room := j.maxLength - len(ids) - 1; len(stateIDs) > room {
			return nil, fmt.Errorf("%s: the state is %d tokens; with this question Julia reads at most %d", nq.Name, len(stateIDs), max(room, 0))
		}
		ids = append(ids, stateIDs...)
		ids = append(ids, j.sep)
		out = append(out, markerRow{ids: ids, markers: markers, qtype: juliaTypes[q.Type],
			spans: []markerSpan{{question: qi, n: len(markers)}}})
	}
	return out, nil
}

func (j *julia) feeds(r markerRow) map[string]ort.Tensor {
	n, k := int64(len(r.ids)), int64(len(r.markers))
	mask := make([]bool, k)
	ones := make([]int64, n)
	for i := range mask {
		mask[i] = true
	}
	for i := range ones {
		ones[i] = 1
	}
	return map[string]ort.Tensor{
		"input_ids":      ort.I64Tensor(r.ids, 1, n),
		"attention_mask": ort.I64Tensor(ones, 1, n),
		"marker_pos":     ort.I64Tensor(r.markers, 1, k),
		"marker_mask":    ort.BoolTensor(mask, 1, k),
		"qtype":          ort.I64Tensor([]int64{r.qtype}, 1),
	}
}

// --- GLiNER2 ----------------------------------------------------------------

// gliner serializes as gliner2's processor does for classification tasks:
// each question a schema "( [P] task ( [L] label [L] label ... ) )", with
// " [DESCRIPTION] label: what it means" after the task for each described
// label, the schemas joined by [SEP_STRUCT], then [SEP_TEXT] and the state's
// words, lowercased; every piece tokenized on its own. The markers are the
// [L] positions. A choice's labels are its option names, a score's its
// levels, a noul's "yes" and "no".
type gliner struct {
	tok *tokenizer.Tokenizer
}

func newGLiNER(tok *tokenizer.Tokenizer) (*gliner, error) {
	for _, s := range []string{"[SEP_STRUCT]", "[SEP_TEXT]", "[P]", "[L]", "[DESCRIPTION]"} {
		if _, err := tokenID(tok, s); err != nil {
			return nil, err
		}
	}
	return &gliner{tok: tok}, nil
}

func (g *gliner) noulTrue() int { return 0 }

func (g *gliner) labels(q prompt.Question) []string {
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
	return []string{"yes", "no"}
}

// descriptions are a question's described labels, in label order.
func (g *gliner) descriptions(q prompt.Question) [][2]string {
	var out [][2]string
	switch q.Type {
	case prompt.Choice:
		for _, o := range q.Options {
			if o.Desc != nil && *o.Desc != "" {
				out = append(out, [2]string{o.Name, *o.Desc})
			}
		}
	case prompt.Noul:
		if q.NoulYes != nil && *q.NoulYes != "" {
			out = append(out, [2]string{"yes", *q.NoulYes})
		}
		if q.NoulNo != nil && *q.NoulNo != "" {
			out = append(out, [2]string{"no", *q.NoulNo})
		}
	}
	return out
}

// pySpace is Python's str.isspace, which re's \s matches in Unicode text.
const pySpace = `\t\n\v\f\r\x{1c}-\x{1f} \x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}`

// glinerWord is gliner2's WhitespaceTokenSplitter: URLs, emails, mentions,
// words joined by - or _, and any other non-space character alone.
var glinerWord = func() *regexp.Regexp {
	word := `[\p{L}\p{N}\p{M}_\x{200c}\x{200d}]`
	return regexp.MustCompile(`(?i)(?:https?://[^` + pySpace + `]+|www\.[^` + pySpace + `]+)` +
		`|[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}` +
		`|@[a-z0-9_]+` +
		`|` + word + `+(?:[-_]` + word + `+)*` +
		`|[^` + pySpace + `]`)
}()

func (g *gliner) rows(stateValue any, qs []prompt.Named) ([]markerRow, error) {
	state, err := stateText(stateValue)
	if err != nil {
		return nil, err
	}
	var ids, markers []int64
	put := func(s string) { ids = append(ids, encode64(g.tok, s)...) }
	var spans []markerSpan
	for qi, nq := range qs {
		q := nq.Question
		if qi > 0 {
			put("[SEP_STRUCT]")
		}
		task := q.Instructions
		for _, d := range g.descriptions(q) {
			task += " [DESCRIPTION] " + d[0] + ": " + d[1]
		}
		put("(")
		put("[P]")
		put(task)
		put("(")
		labels := g.labels(q)
		for _, l := range labels {
			markers = append(markers, int64(len(ids)))
			put("[L]")
			put(l)
		}
		put(")")
		put(")")
		spans = append(spans, markerSpan{question: qi, n: len(labels)})
	}
	put("[SEP_TEXT]")
	if state == "" {
		state = "."
	} else if !strings.HasSuffix(state, ".") && !strings.HasSuffix(state, "!") && !strings.HasSuffix(state, "?") {
		state += "."
	}
	for _, w := range glinerWord.FindAllString(state, -1) {
		put(strings.ToLower(w))
	}
	return []markerRow{{ids: ids, markers: markers, spans: spans}}, nil
}

func (g *gliner) feeds(r markerRow) map[string]ort.Tensor {
	n, k := int64(len(r.ids)), int64(len(r.markers))
	ones := make([]int64, n)
	for i := range ones {
		ones[i] = 1
	}
	return map[string]ort.Tensor{
		"input_ids":        ort.I64Tensor(r.ids, 1, n),
		"attention_mask":   ort.I64Tensor(ones, 1, n),
		"marker_positions": ort.I64Tensor(r.markers, 1, k),
	}
}

// --- kev ----------------------------------------------------------------------

// kev packs as Jared Palmer's kev.model.encode does, over kev.api.to_record's
// texts: <state> and the state, then each question's branch,
//
//	<q> instructions <opt> option </opt> ... <decide>
//
// the delimiters Qwen's <|fim_prefix|>, <|fim_middle|>, <|box_start|>,
// <|box_end|>, <|fim_suffix|>, and caller text escaped so it cannot forge
// one. The graph derives the block-causal mask from the delimiters and
// returns a logit for every token: an option's is read at its </opt>.
type kev struct {
	tok                           *tokenizer.Tokenizer
	state, q, opt, optEnd, decide int64
	maxState, maxBranch           int
}

func newKev(tok *tokenizer.Tokenizer) (*kev, error) {
	k := &kev{tok: tok, maxState: 8192, maxBranch: 8192}
	for s, p := range map[string]*int64{
		"<|fim_prefix|>": &k.state, "<|fim_middle|>": &k.q, "<|box_start|>": &k.opt,
		"<|box_end|>": &k.optEnd, "<|fim_suffix|>": &k.decide,
	} {
		id, err := tokenID(tok, s)
		if err != nil {
			return nil, err
		}
		*p = id
	}
	return k, nil
}

func (k *kev) noulTrue() int { return 1 }

func (k *kev) labels(q prompt.Question) []string {
	_, opts, _ := prompt.KevQuestion(q)
	return opts
}

func (k *kev) enc(s string) []int64 {
	return encode64(k.tok, omniSpecial.ReplaceAllString(s, "<¦$1¦>"))
}

func (k *kev) rows(stateValue any, qs []prompt.Named) ([]markerRow, error) {
	state, err := prompt.KevText(stateValue)
	if err != nil {
		return nil, err
	}
	stateIDs := k.enc(state)
	if len(stateIDs)+1 > k.maxState {
		return nil, fmt.Errorf("the state is %d tokens; kev reads at most %d", len(stateIDs)+1, k.maxState)
	}
	ids := append([]int64{k.state}, stateIDs...)
	head := len(ids)
	r := markerRow{perToken: true}
	for qi, nq := range qs {
		instr, opts, err := prompt.KevQuestion(nq.Question)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", nq.Name, err)
		}
		br := append([]int64{k.q}, k.enc(instr)...)
		var ends []int64
		for _, o := range opts {
			br = append(br, k.opt)
			br = append(br, k.enc(o)...)
			br = append(br, k.optEnd)
			ends = append(ends, int64(len(br)-1))
		}
		br = append(br, k.decide)
		if len(br) > k.maxBranch-head {
			return nil, fmt.Errorf("%s: the question is %d tokens; with a %d-token state kev reads %d", nq.Name, len(br), head, k.maxBranch-head)
		}
		base := int64(len(ids))
		for _, e := range ends {
			r.markers = append(r.markers, base+e)
		}
		ids = append(ids, br...)
		r.spans = append(r.spans, markerSpan{question: qi, n: len(opts)})
	}
	r.ids = ids
	return []markerRow{r}, nil
}

func (k *kev) feeds(r markerRow) map[string]ort.Tensor {
	n := int64(len(r.ids))
	ones := make([]int64, n)
	for i := range ones {
		ones[i] = 1
	}
	return map[string]ort.Tensor{
		"input_ids":      ort.I64Tensor(r.ids, 1, n),
		"attention_mask": ort.I64Tensor(ones, 1, n),
	}
}
