// Package domains is the registry of the harness's domains: each one's
// flags, how it is set up, its case template and its starter examples. The
// command line, the window and the starter gallery all read it.
package domains

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/xen0bit/dcide/internal/harness"
)

// Flag is a domain's own flag, which run and replay take as --<Name>.
type Flag struct {
	Name    string
	Value   string // what the value is, for usage: file, n, ...
	Usage   string
	Default string
	// File says the value is a path, which the window offers to browse for.
	File bool
}

// Setup is one domain of the registry.
type Setup struct {
	Name    string
	Summary string
	Flags   []Flag
	// New makes the domain's runner from its flags' values by name; a flag
	// not given has its default.
	New func(flags map[string]string) (harness.Runner, error)
	// NewCase is a new case.json for id, the template the window starts a
	// case from.
	NewCase func(id string) json.RawMessage
	// CheckCase reports what is wrong with a case.json, as the domain
	// would refuse it.
	CheckCase func(raw json.RawMessage) error
	// Examples holds starter cases (cases/<id>/case.json ...) and other
	// files, such as judge files, under its root.
	Examples fs.FS
	// Network says a run reads the network.
	Network bool
}

var registry = map[string]Setup{}

// Register adds a domain; a second of the same name panics.
func Register(s Setup) {
	if _, dup := registry[s.Name]; dup {
		panic("domain registered twice: " + s.Name)
	}
	registry[s.Name] = s
}

// Names are the registered domains, sorted.
func Names() []string {
	out := make([]string, 0, len(registry))
	for n := range registry {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Get is the domain called name.
func Get(name string) (Setup, error) {
	s, ok := registry[name]
	if !ok {
		return Setup{}, fmt.Errorf("no domain %q; known: %s", name, strings.Join(Names(), ", "))
	}
	return s, nil
}

// All are every registered domain, sorted by name.
func All() []Setup {
	out := []Setup{}
	for _, n := range Names() {
		out = append(out, registry[n])
	}
	return out
}

// Runner sets up the domain called name with flags, filling in defaults and
// refusing flags it does not have.
func Runner(name string, flags map[string]string) (harness.Runner, error) {
	s, err := Get(name)
	if err != nil {
		return nil, err
	}
	vals := map[string]string{}
	known := map[string]bool{}
	for _, f := range s.Flags {
		known[f.Name] = true
		vals[f.Name] = f.Default
	}
	for k, v := range flags {
		if !known[k] {
			return nil, fmt.Errorf("the %s domain has no flag --%s", name, k)
		}
		vals[k] = v
	}
	return s.New(vals)
}

// DomainOfCase is the domain a case folder's case.json says it is of
// ("domain"), or "" when it names none.
func DomainOfCase(folder string) string {
	b, err := os.ReadFile(filepath.Join(folder, "case.json"))
	if err != nil {
		return ""
	}
	var c struct {
		Domain string `json:"domain"`
	}
	_ = json.Unmarshal(b, &c)
	return c.Domain
}

// ExampleCases are the ids of a domain's starter cases.
func (s Setup) ExampleCases() []string {
	if s.Examples == nil {
		return nil
	}
	ents, err := fs.ReadDir(s.Examples, "cases")
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// CopyExamples copies a domain's starter files into dir: its cases under
// dir/cases, and its other files beside them. A file already there is kept,
// so nothing of the user's is overwritten; the paths written are returned.
func (s Setup) CopyExamples(dir string) ([]string, error) {
	if s.Examples == nil {
		return nil, errors.New("the " + s.Name + " domain has no examples")
	}
	var written []string
	err := fs.WalkDir(s.Examples, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == "." {
			return err
		}
		dst := filepath.Join(dir, filepath.FromSlash(p))
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		if _, err := os.Stat(dst); err == nil {
			return nil
		}
		b, err := fs.ReadFile(s.Examples, p)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			return err
		}
		written = append(written, dst)
		return nil
	})
	return written, err
}

// ReadCaseJSON reads a case folder's case.json.
func ReadCaseJSON(folder string) (json.RawMessage, error) {
	b, err := os.ReadFile(filepath.Join(folder, "case.json"))
	if err != nil {
		return nil, err
	}
	return b, nil
}

// CaseIDFromJSON is a case.json's "id", or the folder's name.
func CaseIDFromJSON(folder string) (string, error) {
	b, err := ReadCaseJSON(folder)
	if err != nil {
		return "", err
	}
	var c struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return "", fmt.Errorf("%s: %w", filepath.Join(folder, "case.json"), err)
	}
	if c.ID == "" {
		return path.Base(filepath.ToSlash(folder)), nil
	}
	return c.ID, nil
}

// StrictJSON decodes raw into v, refusing unknown fields.
func StrictJSON(raw []byte, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
