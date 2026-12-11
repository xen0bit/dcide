package cli

import (
	"encoding/json"
	"io"

	"github.com/xen0bit/dcide/internal/session"
)

func writeJSON(w io.Writer, v any, indent bool) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(v)
}

// verdict is --exit-code's status for a noul answer: 0 when the probability
// of yes reaches threshold, else 1.
func verdict(a any, threshold float64) (int, error) {
	yes, err := session.Verdict(a, threshold)
	if err != nil {
		return 0, err
	}
	if yes {
		return ExitOK, nil
	}
	return ExitNo, nil
}

// tsvEscape keeps a value on its line and in its column.
func tsvEscape(s string) string { return session.TSVEscape(s) }
