package harness

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
)

// Member is one member of an ordered JSON object.
type Member struct {
	Key   string
	Value json.RawMessage
}

// Object is a JSON object that keeps its members' order, as switch's
// TypeScript objects do.
type Object []Member

// With is o with key set to v, marshaled; a key already there is replaced in
// place.
func (o Object) With(key string, v any) Object {
	b, err := marshalNoEscape(v)
	if err != nil {
		b = []byte("null")
	}
	for i, m := range o {
		if m.Key == key {
			out := append(Object(nil), o...)
			out[i].Value = b
			return out
		}
	}
	return append(o[:len(o):len(o)], Member{key, b})
}

// Get is the raw value of key.
func (o Object) Get(key string) (json.RawMessage, bool) {
	for _, m := range o {
		if m.Key == key {
			return m.Value, true
		}
	}
	return nil, false
}

// MarshalJSON writes the members in order.
func (o Object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, err := marshalNoEscape(m.Key)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		if len(m.Value) == 0 {
			b.WriteString("null")
		} else {
			b.Write(m.Value)
		}
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// UnmarshalJSON reads an object, keeping its order.
func (o *Object) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	t, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := t.(json.Delim); !ok || d != '{' {
		return errors.New("not a JSON object")
	}
	out := Object{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return err
		}
		key, _ := kt.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return err
		}
		out = append(out, Member{key, append(json.RawMessage(nil), v...)})
	}
	*o = out
	return nil
}

// marshalNoEscape is json.Marshal without HTML escaping, as JSON.stringify
// writes: a trace reads the same in both.
func marshalNoEscape(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// MarshalJSON is v as compact JSON without HTML escaping.
func MarshalJSON(v any) ([]byte, error) { return marshalNoEscape(v) }

// EstimateTokens is the estimated size of v as JSON, in tokens of
// charsPerToken characters.
func EstimateTokens(v any, charsPerToken float64) int {
	b, err := marshalNoEscape(v)
	if err != nil || charsPerToken <= 0 {
		return 0
	}
	return int(math.Ceil(float64(len([]rune(string(b)))) / charsPerToken))
}

// HashOf is the SHA-256 of v as compact JSON, in hex. Raw JSON is compacted
// first, so formatting does not count.
func HashOf(v any) string {
	var b []byte
	if raw, ok := v.(json.RawMessage); ok {
		var buf bytes.Buffer
		if json.Compact(&buf, raw) == nil {
			b = buf.Bytes()
		} else {
			b = raw
		}
	} else {
		b, _ = marshalNoEscape(v)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// DefinitionOf is the definition called name with content.
func DefinitionOf(name string, content any) (Definition, error) {
	var raw json.RawMessage
	if r, ok := content.(json.RawMessage); ok {
		var buf bytes.Buffer
		if err := json.Compact(&buf, r); err != nil {
			return Definition{}, fmt.Errorf("the definition of %s: %w", name, err)
		}
		raw = buf.Bytes()
	} else {
		b, err := marshalNoEscape(content)
		if err != nil {
			return Definition{}, fmt.Errorf("the definition of %s: %w", name, err)
		}
		raw = b
	}
	return Definition{Name: name, Hash: HashOf(raw), Content: raw}, nil
}

// LimitsDefinition is the definition of a domain without one of its own:
// its limits.
func LimitsDefinition(name string, l Limits) Definition {
	d, _ := DefinitionOf(name, struct {
		Limits Limits `json:"limits"`
	}{l})
	return d
}

// RawOf is v marshaled, or null.
func RawOf(v any) json.RawMessage {
	b, err := marshalNoEscape(v)
	if err != nil {
		return json.RawMessage("null")
	}
	return b
}
