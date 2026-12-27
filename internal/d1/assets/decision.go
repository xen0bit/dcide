package assets

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Modalities a decision model reads. Text covers a JSON state too.
const (
	Text  = "text"
	Image = "image"
	Video = "video"
	Audio = "audio"
)

// Families of decision model: how dcide runs one. Every variant of a family
// shares its graphs' inputs and outputs, its prompt and its readout.
const (
	// FamilyD1 is LiquidAI's d1 layout: one decoder pass over a packed row
	// (input_ids, question_ids, slot_positions, the media's features) that
	// returns logits at the answer slots, with a vision encoder beside it and,
	// for an omni model, an audio encoder.
	FamilyD1 = "d1"
	// FamilyJulia is SupersonicLabs' Julia-1: an encoder that reads one
	// question, its options behind <mask> markers, and the state, and returns
	// a logit per marker.
	FamilyJulia = "julia"
	// FamilyGLiNER is fastino's GLiNER2 classification path: an encoder that
	// reads every question as a schema of [L] label markers ahead of the
	// state's words, and returns a logit per marker.
	FamilyGLiNER = "gliner2"
	// FamilyOmni is LiquidAI's d1-omni: a bidirectional encoder that reads
	// one question, its options behind <|mask|> markers and the state, after
	// a prefix of picture or sound embeddings, and returns a logit per
	// marker. Its decision graph takes embeddings, so a token embedding
	// graph sits beside it.
	FamilyOmni = "d1-omni"
	// FamilyKev is Jared Palmer's kev: a Qwen decoder that reads a state and
	// every question's branch in one block-causal pass and scores each
	// option's </opt> token against its question's <decide> token.
	FamilyKev = "kev"
	// FamilyClef is Cloudflare's clef: a Qwen decoder (clef-flash's Qwen3.5,
	// clef-2's Qwen4 mixture of experts) that reads the
	// state and a schema of every question and its options, and a joint
	// schema head over the question and option spans that returns a logit
	// per option.
	FamilyClef = "clef"
	// FamilyVLX is omlab's VLX-Decide: a Qwen3.5 decoder with noncausal
	// full attention that reads one question a pass, its options under
	// answer codes, and scores them with a code readout and a pointer
	// readout over each option's last token.
	FamilyVLX = "vlx"
)

// Graphs name a variant's ONNX graphs. An empty name is a graph the variant
// does not have: no Vision, no pictures or video; no Audio, no native sound
// (sound is then written down by the speech model first).
type Graphs struct {
	Decoder    string `json:"decoder"`               // run on the CPU and WebGPU
	DecoderGPU string `json:"decoder_gpu,omitempty"` // run on CUDA
	Vision     string `json:"vision,omitempty"`
	Audio      string `json:"audio,omitempty"`
	Embed      string `json:"embed,omitempty"` // token embedding, for a decoder that takes embeddings
}

// DecisionVariant is one pinned decision model.
type DecisionVariant struct {
	Label    string `json:"label"` // a line for people: what it is, its size
	Family   string `json:"family"`
	Repo     string `json:"repo"`
	Revision string `json:"revision"`
	License  string `json:"license,omitempty"`
	// Modalities are what the model reads itself; sound it does not read is
	// written down by the speech model, and video it does not read is read
	// as its sound track.
	Modalities []string `json:"modalities"`
	// Questions are the question types it answers; empty means all of them.
	Questions []string `json:"questions,omitempty"`
	// MaxTokens is what the variant reads in one pass, where that is not its
	// family's number (see Tokens).
	MaxTokens int             `json:"max_tokens,omitempty"`
	Graphs    Graphs          `json:"graphs"`
	CPU       []string        `json:"cpu"`
	GPU       []string        `json:"gpu,omitempty"` // fetched only for CUDA, in place of Graphs.Decoder's files
	Files     map[string]File `json:"files"`
}

// Reads reports whether the variant reads a modality itself.
func (v DecisionVariant) Reads(modality string) bool {
	return modality == Text || slices.Contains(v.Modalities, modality)
}

// Answers reports whether the variant answers a question type.
func (v DecisionVariant) Answers(typ string) bool {
	return len(v.Questions) == 0 || slices.Contains(v.Questions, typ)
}

// AnswersOf says which question types the pinned model called name answers;
// nil for a model that is not in the lock, of which nothing is known.
func AnswersOf(name string) func(typ string) bool {
	if name == "" {
		return nil
	}
	_, v, err := DecisionVariantOf(name)
	if err != nil {
		return nil
	}
	return v.Answers
}

// Tokens is the most tokens the variant reads in one pass, questions and
// all. (--max-tokens may lower it, and a GPU's memory may end sooner.)
func (v DecisionVariant) Tokens() int {
	if v.MaxTokens > 0 {
		return v.MaxTokens
	}
	switch v.Family {
	case FamilyClef:
		return 4096
	case FamilyKev, FamilyJulia:
		return 8192
	case FamilyOmni:
		return 16384
	}
	return 65536
}

// TokensOf is Tokens of the pinned model called name; 0 for a model that is
// not in the lock, of which nothing is known.
func TokensOf(name string) int {
	if name == "" {
		return 0
	}
	_, v, err := DecisionVariantOf(name)
	if err != nil {
		return 0
	}
	return v.Tokens()
}

// Size is the bytes the variant downloads for the CPU.
func (v DecisionVariant) Size() int64 {
	var n int64
	for _, name := range v.CPU {
		n += v.Files[name].Size
	}
	return n
}

// Short is the variant's name for messages: its label up to the colon.
func (v DecisionVariant) Short() string {
	if i := strings.Index(v.Label, ":"); i > 0 {
		return v.Label[:i]
	}
	return v.Label
}

// DefaultDecision is the decision model used unless another is chosen.
func DefaultDecision() string {
	l, err := Locked()
	if err != nil {
		return ""
	}
	return l.Decision.Default
}

// DecisionVariants are the pinned decision models' names, the default first
// and the rest in order.
func DecisionVariants() []string {
	l, err := Locked()
	if err != nil {
		return nil
	}
	out := []string{l.Decision.Default}
	var rest []string
	for name := range l.Decision.Variants {
		if name != l.Decision.Default {
			rest = append(rest, name)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// DecisionVariantOf is the named decision model ("" is the default) and its
// name. Names are matched without regard to case.
func DecisionVariantOf(name string) (string, DecisionVariant, error) {
	l, err := Locked()
	if err != nil {
		return "", DecisionVariant{}, err
	}
	if name == "" {
		name = l.Decision.Default
	}
	if v, ok := l.Decision.Variants[name]; ok {
		return name, v, nil
	}
	for n, v := range l.Decision.Variants {
		if strings.EqualFold(n, name) {
			return n, v, nil
		}
	}
	return "", DecisionVariant{}, fmt.Errorf("decision model %q: want one of %s", name, strings.Join(DecisionVariants(), ", "))
}

// IsDecisionVariant reports whether name is a pinned decision model.
func IsDecisionVariant(name string) bool {
	_, _, err := DecisionVariantOf(name)
	return name != "" && err == nil
}

// DecisionCacheDir is where a pinned decision model is kept: by repository
// and revision, so d1-2B stays where earlier dcides put it.
func DecisionCacheDir(o *Options, variant string) (string, error) {
	_, v, err := DecisionVariantOf(variant)
	if err != nil {
		return "", err
	}
	return filepath.Join(o.Cache(), "models", safeName(v.Repo), v.Revision), nil
}
