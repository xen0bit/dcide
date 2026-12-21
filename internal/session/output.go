package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/xen0bit/dcide/internal/d1/prompt"
)

// Envelope is a request's default output. Answers keep the questions'
// order.
type Envelope struct {
	Answers     json.RawMessage `json:"answers"`
	InputTokens int             `json:"input_tokens"`
	Seconds     float64         `json:"seconds"`
	Device      string          `json:"device"`
	Fallback    string          `json:"fallback,omitempty"`
	// Segments is how many passes read a video in segments (0, left out:
	// none was); each answer then has its own .segments.
	Segments int `json:"segments,omitempty"`
}

// BatchRecord is one NDJSON line of a batch.
type BatchRecord struct {
	Input       string          `json:"input"`
	Line        int             `json:"line,omitempty"`
	Answers     json.RawMessage `json:"answers,omitempty"`
	Error       string          `json:"error,omitempty"`
	InputTokens *int            `json:"input_tokens,omitempty"`
	Seconds     *float64        `json:"seconds,omitempty"`
}

// Scalar is an answer as one shell-friendly value: a noul's probability of
// yes, a choice's pick (a multiple choice's picks, comma-separated), a
// score's level, a read's value ("" when not found), an estimate's median,
// a box or boxes as compact JSON.
func Scalar(a any) (string, error) {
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
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSpace(b.String()), nil
}

// ErrExitCode is --exit-code on anything but one noul question.
var ErrExitCode = errors.New("--exit-code needs exactly one yes-or-no (noul) question")

// Verdict is whether a noul answer is yes: its probability of yes reaches
// threshold.
func Verdict(a any, threshold float64) (bool, error) {
	m, ok := a.(map[string]any)
	if !ok || m["type"] != prompt.Noul {
		return false, ErrExitCode
	}
	p, ok := m["noul"].(float64)
	if !ok {
		return false, ErrExitCode
	}
	return p >= threshold, nil
}

// TSVEscape keeps a value on its line and in its column.
func TSVEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`, "\r", `\r`).Replace(s)
}
