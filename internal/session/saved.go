package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xen0bit/dcide/internal/engine"
)

// A saved ask or batch: the questions, what they are asked about and how,
// as the window's Ask and Batch tabs hold them, in a JSON file (".dcide")
// to open again later. Its "questions" member is the --schema object, so
// `dcide -s FILE` asks a saved file's questions too.
//
// Answers are not kept: an ask is asked again when it is opened (Save
// answer and a batch's Export keep those).

// SavedVersion is the format's version; a file of a later one is refused.
const SavedVersion = 1

// SavedExt is a saved ask or batch's file name ending.
const SavedExt = ".dcide"

// What a saved file holds.
const (
	SavedAsk   = "ask"
	SavedBatch = "batch"
	// SavedRun is a harness run's setup, as the Run tab holds it.
	SavedRun = "run"
)

// Saved is an ask or batch as saved.
type Saved struct {
	Dcide     int             `json:"dcide"`
	Kind      string          `json:"kind"`
	Questions json.RawMessage `json:"questions"`
	Options   SavedOptions    `json:"options,omitzero"`
	// Inputs are the Ask tab's: what an ask is about, and in a batch what
	// goes with every item when Batch.SharedInputs is set.
	Inputs SavedInputs `json:"inputs,omitzero"`
	Batch  *BatchSetup `json:"batch,omitempty"`
	Run    *RunSetup   `json:"run,omitempty"`
}

// RunSetup is a harness run: what dcide run's flags say.
type RunSetup struct {
	Domain string            `json:"domain"`
	Flags  map[string]string `json:"flags,omitempty"`
	Cases  []string          `json:"cases,omitempty"`
	Set    string            `json:"set,omitempty"`
	Model  string            `json:"model,omitempty"`
	Out    string            `json:"out,omitempty"`
	Jobs   int               `json:"jobs,omitempty"`
	Rerun  bool              `json:"rerun,omitempty"`
	Budget float64           `json:"budget,omitempty"`
}

// SavedOptions are how the questions are asked, as the flags.
type SavedOptions struct {
	engine.Options
	// Threshold is the probability of yes that counts as yes (--threshold).
	Threshold *float64 `json:"threshold,omitempty"`
}

// SavedInputs are what an ask is about.
type SavedInputs struct {
	Files   []string `json:"files,omitempty"`
	Text    string   `json:"text,omitempty"`
	ReadAs  string   `json:"read_as,omitempty"` // the text as "text" or "json"; "": detected
	Each    bool     `json:"each,omitempty"`    // each file asked about on its own
	Start   float64  `json:"start,omitempty"`
	End     float64  `json:"end,omitempty"`
	NoAudio bool     `json:"no_audio,omitempty"`
}

// Where a batch's items come from.
const (
	SourceFiles  = "files"  // Items are paths
	SourceFolder = "folder" // the files in Folder matching Glob
	SourceLines  = "lines"  // Items are texts
	SourceJSONL  = "jsonl"  // Items are JSON values
	SourceFollow = "follow" // the lines added to Follow
)

// BatchSetup is a batch: its items and how they are run.
type BatchSetup struct {
	Source       string   `json:"source"`
	Items        []string `json:"items,omitempty"`
	Folder       string   `json:"folder,omitempty"`
	Glob         string   `json:"glob,omitempty"`
	Recurse      bool     `json:"recurse,omitempty"`
	Follow       string   `json:"follow,omitempty"`
	LinesAsJSON  bool     `json:"lines_as_json,omitempty"`
	SharedInputs bool     `json:"shared_inputs,omitempty"`
	Jobs         int      `json:"jobs,omitempty"`
	Unordered    bool     `json:"unordered,omitempty"`
	FailFast     bool     `json:"fail_fast,omitempty"`
	// Mark is "yes" or "no": mark the items so answered, as -e and
	// --invert-match pick them; "": none.
	Mark string `json:"mark,omitempty"`
}

var sources = []string{SourceFiles, SourceFolder, SourceLines, SourceJSONL, SourceFollow}

// Check refuses a saved file dcide cannot open.
func (s *Saved) Check() error {
	switch {
	case s.Dcide < 1:
		return errors.New(`not a saved ask or batch: no "dcide" version`)
	case s.Dcide > SavedVersion:
		return fmt.Errorf("saved by a newer dcide (format %d; this one reads %d): update dcide", s.Dcide, SavedVersion)
	case s.Kind == SavedRun:
		if s.Run == nil || s.Run.Domain == "" {
			return errors.New(`a saved run without its "run" and domain`)
		}
		return nil
	case s.Kind != SavedAsk && s.Kind != SavedBatch:
		return fmt.Errorf(`"kind" is %q, not "ask", "batch" or "run"`, s.Kind)
	case s.Kind == SavedBatch && s.Batch == nil:
		return errors.New(`a saved batch without its "batch"`)
	case s.Inputs.ReadAs != "" && s.Inputs.ReadAs != "text" && s.Inputs.ReadAs != "json":
		return fmt.Errorf(`"read_as" is %q, not "text" or "json"`, s.Inputs.ReadAs)
	}
	if b := s.Batch; b != nil {
		if !slices.Contains(sources, b.Source) {
			return fmt.Errorf("the batch's source is %q, not one of %s", b.Source, strings.Join(sources, ", "))
		}
		if b.Mark != "" && b.Mark != "yes" && b.Mark != "no" {
			return fmt.Errorf(`the batch's "mark" is %q, not "yes" or "no"`, b.Mark)
		}
	}
	if _, err := ParseSchema(s.Questions); err != nil {
		return fmt.Errorf("its questions: %w", err)
	}
	return nil
}

// ReadSaved reads a saved ask or batch. Its paths are made absolute: a
// relative one is relative to the file's folder.
func ReadSaved(path string) (*Saved, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Saved
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := s.Check(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	s.paths(filepath.Dir(path), func(dir, p string) string {
		if p == "" || filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(dir, filepath.FromSlash(p))
	})
	return &s, nil
}

// WriteSaved saves s to path. Paths in the file's folder, or below it, are
// written relative to it, so a folder of inputs and its saved ask can be
// moved or shared together.
func WriteSaved(path string, s Saved) error {
	s.Dcide = SavedVersion
	if err := s.Check(); err != nil {
		return err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	// Copy what paths rewrites, so the caller's s is left as it was.
	s.Inputs.Files = slices.Clone(s.Inputs.Files)
	if s.Batch != nil {
		b := *s.Batch
		b.Items = slices.Clone(b.Items)
		s.Batch = &b
	}
	if s.Run != nil {
		r := *s.Run
		r.Cases = slices.Clone(r.Cases)
		s.Run = &r
	}
	s.paths(filepath.Dir(abs), func(dir, p string) string {
		if !filepath.IsAbs(p) {
			return p
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return p
		}
		return filepath.ToSlash(rel)
	})
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(s); err != nil {
		return err
	}
	tmp := abs + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, abs)
}

// paths rewrites every path s holds with f.
func (s *Saved) paths(dir string, f func(dir, p string) string) {
	for i, p := range s.Inputs.Files {
		s.Inputs.Files[i] = f(dir, p)
	}
	if r := s.Run; r != nil {
		for i, p := range r.Cases {
			r.Cases[i] = f(dir, p)
		}
		if r.Set != "" {
			r.Set = f(dir, r.Set)
		}
		if r.Out != "" {
			r.Out = f(dir, r.Out)
		}
	}
	b := s.Batch
	if b == nil {
		return
	}
	if b.Source == SourceFiles {
		for i, p := range b.Items {
			b.Items[i] = f(dir, p)
		}
	}
	if b.Folder != "" {
		b.Folder = f(dir, b.Folder)
	}
	if b.Follow != "" {
		b.Follow = f(dir, b.Follow)
	}
}
