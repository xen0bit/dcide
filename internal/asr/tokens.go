package asr

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// tokens is the model's vocabulary as tokenizer.json gives it: enough to
// build the decoder's prompt and to turn generated ids back into text.
// Text is never encoded, so the BPE merges are not read.
type tokens struct {
	pieces  []string // by id
	special []bool   // added special tokens, which decoding skips
	ids     map[string]int
}

func parseTokens(raw []byte) (*tokens, error) {
	var tj struct {
		Model struct {
			Type  string         `json:"type"`
			Vocab map[string]int `json:"vocab"`
		} `json:"model"`
		Added []struct {
			ID      int    `json:"id"`
			Content string `json:"content"`
			Special bool   `json:"special"`
		} `json:"added_tokens"`
	}
	if err := json.Unmarshal(raw, &tj); err != nil {
		return nil, err
	}
	if tj.Model.Type != "BPE" || len(tj.Model.Vocab) == 0 {
		return nil, fmt.Errorf("not the speech model's tokenizer (a %q model of %d tokens)", tj.Model.Type, len(tj.Model.Vocab))
	}
	t := &tokens{ids: map[string]int{}}
	set := func(piece string, id int) error {
		if id < 0 || id > 1<<20 {
			return fmt.Errorf("token %q has id %d", piece, id)
		}
		for len(t.pieces) <= id {
			t.pieces = append(t.pieces, "")
			t.special = append(t.special, false)
		}
		t.pieces[id] = piece
		t.ids[piece] = id
		return nil
	}
	for piece, id := range tj.Model.Vocab {
		if err := set(piece, id); err != nil {
			return nil, err
		}
	}
	for _, a := range tj.Added {
		if err := set(a.Content, a.ID); err != nil {
			return nil, err
		}
		t.special[a.ID] = a.Special
	}
	return t, nil
}

func (t *tokens) id(piece string) (int, error) {
	id, ok := t.ids[piece]
	if !ok {
		return 0, fmt.Errorf("the tokenizer has no %s", piece)
	}
	return id, nil
}

// decode is tokenizers' decode with skip_special_tokens for this
// tokenizer's decoder: ▁ is a space, <0xNN> pieces are bytes (a run of them
// that is not UTF-8 is a U+FFFD each), and one leading space is dropped.
func (t *tokens) decode(ids []int) string {
	var b strings.Builder
	var bytes []byte
	flush := func() {
		if utf8.Valid(bytes) {
			b.Write(bytes)
		} else {
			for range bytes {
				b.WriteRune(utf8.RuneError)
			}
		}
		bytes = bytes[:0]
	}
	for _, id := range ids {
		if id < 0 || id >= len(t.pieces) || t.special[id] {
			continue
		}
		p := t.pieces[id]
		if c, ok := byteToken(p); ok {
			bytes = append(bytes, c)
			continue
		}
		flush()
		b.WriteString(strings.ReplaceAll(p, "▁", " "))
	}
	flush()
	return strings.TrimPrefix(b.String(), " ")
}

// byteToken reads a byte-fallback piece, <0x41>.
func byteToken(p string) (byte, bool) {
	if len(p) != 6 || !strings.HasPrefix(p, "<0x") || p[5] != '>' {
		return 0, false
	}
	v, err := strconv.ParseUint(p[3:5], 16, 8)
	return byte(v), err == nil
}

// Languages are those the model was trained on, by the code --language
// takes.
var Languages = []string{"ar", "de", "el", "en", "es", "fr", "it", "ja", "ko", "nl", "pl", "pt", "vi", "zh"}

// unspaced reports whether text in language (or, with the language left to
// the model, text mostly in Chinese characters or kana) is written without
// spaces between words, so the texts of long audio's windows are joined
// without one.
func unspaced(language, text string) bool {
	switch language {
	case "ja", "zh":
		return true
	case "":
		var letters, cj int
		for _, r := range text {
			if unicode.IsLetter(r) {
				letters++
				if chineseOrJapanese(r) {
					cj++
				}
			}
		}
		return 2*cj > letters
	}
	return false
}

// chineseOrJapanese is the processor's _is_chinese_or_japanese_char: CJK
// ideographs, kana and halfwidth katakana.
func chineseOrJapanese(r rune) bool {
	switch {
	case 0x4E00 <= r && r <= 0x9FFF, 0x3400 <= r && r <= 0x4DBF,
		0x20000 <= r && r <= 0x2A6DF, 0x2A700 <= r && r <= 0x2B73F,
		0x2B740 <= r && r <= 0x2B81F, 0x2B820 <= r && r <= 0x2CEAF,
		0xF900 <= r && r <= 0xFAFF, 0x2F800 <= r && r <= 0x2FA1F,
		0x3040 <= r && r <= 0x30FF, 0x31F0 <= r && r <= 0x31FF,
		0xFF66 <= r && r <= 0xFF9F:
		return true
	}
	return false
}
