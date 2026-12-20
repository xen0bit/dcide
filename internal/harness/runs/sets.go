package runs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// SetFile is an eval set's file: a name, the folder of its case folders
// (relative to the file), and the ids of the cases it schedules. Expected,
// a dcide addition, holds each case's expected outcome for scoring: the
// outcome's fields that must match.
type SetFile struct {
	Name     string                     `json:"name"`
	Cases    string                     `json:"cases"`
	IDs      []string                   `json:"ids"`
	Expected map[string]json.RawMessage `json:"expected,omitempty"`
	// Labels is rubric-judge's labels file (JSON lines), relative to the
	// set file.
	Labels string `json:"labels,omitempty"`
}

// LabelsPath is the set's labels file, or "" when it names none.
func (s Set) LabelsPath() string {
	if s.Labels == "" {
		return ""
	}
	if filepath.IsAbs(s.Labels) {
		return s.Labels
	}
	return filepath.Join(filepath.Dir(s.File), s.Labels)
}

// Set is a loaded eval set.
type Set struct {
	SetFile
	File string
	// Folders are each scheduled case's folder, in the set's order.
	Folders []string
}

// Check reports what is wrong with a set file.
func (s SetFile) Check() error {
	if s.Name == "" {
		return errors.New("a set has a name")
	}
	if s.Cases == "" {
		return errors.New("a set names the folder of its cases")
	}
	if len(s.IDs) == 0 {
		return errors.New("a set schedules at least one case")
	}
	seen := map[string]bool{}
	for _, id := range s.IDs {
		if id == "" {
			return errors.New("a set's case id is empty")
		}
		if seen[id] {
			return fmt.Errorf("the set names %s twice", id)
		}
		seen[id] = true
	}
	return nil
}

// LoadSet reads an eval set.
func LoadSet(file string) (*Set, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var sf SetFile
	if err := json.Unmarshal(b, &sf); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if err := sf.Check(); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	abs, err := filepath.Abs(file)
	if err != nil {
		return nil, err
	}
	root := filepath.Join(filepath.Dir(abs), sf.Cases)
	s := &Set{SetFile: sf, File: abs}
	for _, id := range sf.IDs {
		s.Folders = append(s.Folders, filepath.Join(root, id))
	}
	return s, nil
}

// Missing are the set's ids whose case folder is not there.
func (s *Set) Missing() []string {
	var out []string
	for i, f := range s.Folders {
		if st, err := os.Stat(f); err != nil || !st.IsDir() {
			out = append(out, s.IDs[i])
		}
	}
	return out
}

// WriteSet writes a set file, indented.
func WriteSet(file string, s SetFile) error {
	if err := s.Check(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, append(b, '\n'), 0o644)
}

// CaseFolders are the case folders directly in dir: those holding a
// case.json, sorted.
func CaseFolders(dir string) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() && exists(filepath.Join(dir, e.Name(), "case.json")) {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(out)
	return out
}
