package tokenizer

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
	"golang.org/x/text/unicode/norm"
)

// The parts of a tokenizer.json pipeline beyond d1's own: what the other
// decision models' tokenizers use (Qwen3.5's for clef and kev, Gemma's for
// Julia, DeBERTa-v3's for GLiNER2, LFM2.5's for d1-3B). Each is checked
// against Hugging Face tokenizers by internal/tools/d1fixtures/tokenizer_fixtures.py.

// normalizer is one step of a normalizer: NFC, a Replace, or a Strip.
type normalizer struct {
	kind   string // "nfc", "replace", "strip", "lowercase"
	from   string
	re     *regexp2.Regexp
	to     string
	stripL bool
	stripR bool
}

func parseNormalizer(raw json.RawMessage) ([]normalizer, error) {
	if s := strings.TrimSpace(string(raw)); s == "" || s == "null" {
		return nil, nil
	}
	var n struct {
		Type        string            `json:"type"`
		Normalizers []json.RawMessage `json:"normalizers"`
		Pattern     struct {
			String *string `json:"String"`
			Regex  *string `json:"Regex"`
		} `json:"pattern"`
		Content    string `json:"content"`
		StripLeft  bool   `json:"strip_left"`
		StripRight bool   `json:"strip_right"`
	}
	if err := json.Unmarshal(raw, &n); err != nil {
		return nil, err
	}
	switch n.Type {
	case "Sequence":
		var out []normalizer
		for _, c := range n.Normalizers {
			steps, err := parseNormalizer(c)
			if err != nil {
				return nil, err
			}
			out = append(out, steps...)
		}
		return out, nil
	case "NFC":
		return []normalizer{{kind: "nfc"}}, nil
	case "Lowercase":
		return []normalizer{{kind: "lowercase"}}, nil
	case "Strip":
		return []normalizer{{kind: "strip", stripL: n.StripLeft, stripR: n.StripRight}}, nil
	case "Replace":
		step := normalizer{kind: "replace", to: n.Content}
		switch {
		case n.Pattern.String != nil:
			step.from = *n.Pattern.String
		case n.Pattern.Regex != nil:
			re, err := regexp2.Compile(*n.Pattern.Regex, regexp2.Unicode)
			if err != nil {
				return nil, fmt.Errorf("normalizer pattern %q: %w", *n.Pattern.Regex, err)
			}
			step.re = re
		default:
			return nil, fmt.Errorf("a Replace normalizer with no pattern")
		}
		return []normalizer{step}, nil
	}
	return nil, fmt.Errorf("unsupported normalizer %s", n.Type)
}

func normalize(steps []normalizer, s string) string {
	for _, n := range steps {
		switch n.kind {
		case "nfc":
			s = norm.NFC.String(s)
		case "lowercase":
			s = strings.ToLower(s)
		case "strip":
			if n.stripL {
				s = strings.TrimLeftFunc(s, isS)
			}
			if n.stripR {
				s = strings.TrimRightFunc(s, isS)
			}
		case "replace":
			if n.re == nil {
				s = strings.ReplaceAll(s, n.from, n.to)
			} else if out, err := n.re.Replace(s, n.to, -1, -1); err == nil {
				s = out
			}
		}
	}
	return s
}

// metaspace is SentencePiece's pre-tokenizer: spaces become replacement,
// one is put before the text, and the text is cut before each.
type metaspace struct {
	replacement string
	prepend     string // "always", "first" or "never"
	split       bool
}

func (m *metaspace) pieces(s string, first bool) []string {
	s = strings.ReplaceAll(s, " ", m.replacement)
	if (m.prepend == "always" || m.prepend == "first" && first) && !strings.HasPrefix(s, m.replacement) {
		s = m.replacement + s
	}
	if !m.split {
		return []string{s}
	}
	var out []string
	last := 0
	for i := 1; i < len(s); {
		if strings.HasPrefix(s[i:], m.replacement) {
			out = append(out, s[last:i])
			last = i
			i += len(m.replacement)
			continue
		}
		_, sz := utf8.DecodeRuneInString(s[i:])
		i += sz
	}
	if last < len(s) {
		out = append(out, s[last:])
	}
	return out
}

// splitRegex cuts text at a Split pre-tokenizer's matches, keeping both the
// matches and what lies between them ("Isolated").
func splitRegex(re *regexp2.Regexp, s string) []string {
	rs := []rune(s)
	off := make([]int, len(rs)+1)
	o := 0
	for i, r := range rs {
		off[i] = o
		o += utf8.RuneLen(r)
	}
	off[len(rs)] = len(s)
	var out []string
	last := 0
	m, _ := re.FindRunesMatch(rs)
	for m != nil {
		if m.Index > last {
			out = append(out, s[off[last]:off[m.Index]])
		}
		if m.Length > 0 {
			out = append(out, s[off[m.Index]:off[m.Index+m.Length]])
		}
		last = m.Index + m.Length
		m, _ = re.FindNextMatch(m)
	}
	if last < len(rs) {
		out = append(out, s[off[last]:])
	}
	return out
}

// unigram is SentencePiece's unigram model: the segmentation of most total
// score, by Viterbi.
type unigram struct {
	scores   []float64
	unk      int32
	unkScore float64
	longest  int // in bytes
}

func parseUnigram(raw json.RawMessage) (*unigram, map[string]int32, error) {
	var m struct {
		Vocab [][2]json.RawMessage `json:"vocab"`
		UnkID *int32               `json:"unk_id"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, nil, err
	}
	u := &unigram{scores: make([]float64, len(m.Vocab)), unk: -1}
	vocab := make(map[string]int32, len(m.Vocab))
	lowest := math.Inf(1)
	for i, e := range m.Vocab {
		var piece string
		if err := json.Unmarshal(e[0], &piece); err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal(e[1], &u.scores[i]); err != nil {
			return nil, nil, err
		}
		if _, dup := vocab[piece]; !dup {
			vocab[piece] = int32(i)
		}
		lowest = math.Min(lowest, u.scores[i])
		u.longest = max(u.longest, len(piece))
	}
	if m.UnkID != nil {
		u.unk = *m.UnkID
	}
	u.unkScore = lowest - 10 // tokenizers' K_UNK_PENALTY
	return u, vocab, nil
}

func (t *Tokenizer) unigramEncode(piece string) []int32 {
	u := t.uni
	n := len(piece)
	best := make([]float64, n+1)
	from := make([]int, n+1)
	ids := make([]int32, n+1)
	for i := 1; i <= n; i++ {
		best[i] = math.Inf(-1)
	}
	for i := 0; i < n; i++ {
		if math.IsInf(best[i], -1) || !utf8.RuneStart(piece[i]) {
			continue
		}
		_, first := utf8.DecodeRuneInString(piece[i:])
		single := false
		for j := i + 1; j <= n && j-i <= u.longest; j++ {
			if j < n && !utf8.RuneStart(piece[j]) {
				continue
			}
			id, ok := t.vocab[piece[i:j]]
			if !ok {
				continue
			}
			if j-i == first {
				single = true
			}
			if s := best[i] + u.scores[id]; s > best[j] {
				best[j], from[j], ids[j] = s, i, id
			}
		}
		if !single && u.unk >= 0 {
			if s := best[i] + u.unkScore; s > best[i+first] {
				best[i+first], from[i+first], ids[i+first] = s, i, u.unk
			}
		}
	}
	var out []int32
	for j := n; j > 0; j = from[j] {
		out = append(out, ids[j])
	}
	for a, b := 0, len(out)-1; a < b; a, b = a+1, b-1 {
		out[a], out[b] = out[b], out[a]
	}
	// unknowns side by side are one (fuse_unk)
	fused := out[:0]
	for i, id := range out {
		if id == u.unk && i > 0 && out[i-1] == u.unk {
			continue
		}
		fused = append(fused, id)
	}
	return fused
}

// byteToken is the vocabulary's <0xXX> token for a byte (byte_fallback).
func byteToken(b byte) string { return fmt.Sprintf("<0x%02X>", b) }
