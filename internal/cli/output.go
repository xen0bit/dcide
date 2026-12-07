package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/xen0bit/dcide/internal/d1/prompt"
)

// envelope is the default output. Answers keep the questions' order.
type envelope struct {
	Answers     json.RawMessage `json:"answers"`
	InputTokens int             `json:"input_tokens"`
	Seconds     float64         `json:"seconds"`
	Device      string          `json:"device"`
	Fallback    string          `json:"fallback,omitempty"`
}

func writeJSON(w io.Writer, v any, indent bool) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(v)
}

// scalar is an answer as one shell-friendly value: a noul's probability of
// yes, a choice's pick (a multiple choice's picks, comma-separated), a
// score's level, a read's value ("" when not found), an estimate's median,
// a box or boxes as compact JSON.
func scalar(a any) (string, error) {
	m, ok := a.(map[string]any)
	if !ok {
		return "", fmt.Errorf("unexpected answer %T", a)
	}
	typ, _ := m["type"].(string)
	var v any
	switch typ {
	case prompt.Choice:
		if cs, ok := m["choices"].([]any); ok {
			parts := make([]string, len(cs))
			for i, c := range cs {
				parts[i] = fmt.Sprint(c)
			}
			return strings.Join(parts, ","), nil
		}
		v = m["choice"]
	case prompt.Box:
		v = m["box"] // nil when nothing was found
	case prompt.Boxes:
		v = m["boxes"]
	default:
		v = m[typ]
	}
	switch x := v.(type) {
	case nil:
		return "", nil
	case string:
		return x, nil
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), nil
	case int:
		return strconv.Itoa(x), nil
	}
	var b bytes.Buffer
	if err := writeJSON(&b, v, false); err != nil {
		return "", err
	}
	return strings.TrimSpace(b.String()), nil
}

// errExitCode is --exit-code on anything but one noul question.
var errExitCode = errors.New("--exit-code needs exactly one yes-or-no (noul) question")

// verdict is --exit-code's status for a noul answer: 0 when the probability
// of yes reaches threshold, else 1.
func verdict(a any, threshold float64) (int, error) {
	m, ok := a.(map[string]any)
	if !ok || m["type"] != prompt.Noul {
		return 0, errExitCode
	}
	p, ok := m["noul"].(float64)
	if !ok {
		return 0, errExitCode
	}
	if p >= threshold {
		return 0, nil
	}
	return 1, nil
}
