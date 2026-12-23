package flow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// History is where runs are kept: one JSON file a run, in a folder.
type History struct{ Dir string }

// HistoryKeep is how many runs a history keeps; older ones are removed.
const HistoryKeep = 2000

// DefaultHistory is DCIDE_HISTORY, else history/ in dcide's config folder.
func DefaultHistory() History {
	if d := os.Getenv("DCIDE_HISTORY"); d != "" {
		return History{Dir: d}
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = os.TempDir()
	}
	return History{Dir: filepath.Join(dir, "dcide", "history")}
}

func (h History) runsDir() string    { return filepath.Join(h.Dir, "runs") }
func (h History) summaryDir() string { return filepath.Join(h.Dir, "summaries") }

func validID(id string) bool {
	return id != "" && !strings.ContainsAny(id, `/\.`) && len(id) < 100
}

// Save keeps a run (and gives it an id when it has none).
func (h History) Save(r *Run) error {
	if r.ID == "" {
		r.ID = NewID(r.Started)
	}
	if !validID(r.ID) {
		return fmt.Errorf("%q is not a run id", r.ID)
	}
	if err := os.MkdirAll(h.runsDir(), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", " ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(h.runsDir(), r.ID+".json.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(h.runsDir(), r.ID+".json")); err != nil {
		return err
	}
	// The summary beside it, so a list need not read every run whole.
	if err := os.MkdirAll(h.summaryDir(), 0o755); err != nil {
		return err
	}
	sb, err := json.Marshal(SummaryOf(r))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(h.summaryDir(), r.ID+".json"), sb, 0o644); err != nil {
		return err
	}
	return h.prune()
}

func (h History) prune() error {
	ids, err := h.ids()
	if err != nil || len(ids) <= HistoryKeep {
		return err
	}
	for _, id := range ids[HistoryKeep:] {
		if err := h.Delete(id); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// ids are the runs' ids, newest first.
func (h History) ids() ([]string, error) {
	des, err := os.ReadDir(h.runsDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range des {
		if id, ok := strings.CutSuffix(d.Name(), ".json"); ok && !d.IsDir() {
			out = append(out, id)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out, nil
}

// Load reads a run.
func (h History) Load(id string) (*Run, error) {
	if !validID(id) {
		return nil, fmt.Errorf("%q is not a run id", id)
	}
	b, err := os.ReadFile(filepath.Join(h.runsDir(), id+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no run %s in the history (%s)", id, h.Dir)
	}
	if err != nil {
		return nil, err
	}
	var r Run
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("run %s: %w", id, err)
	}
	return &r, nil
}

// Delete removes a run.
func (h History) Delete(id string) error {
	if !validID(id) {
		return fmt.Errorf("%q is not a run id", id)
	}
	_ = os.Remove(filepath.Join(h.summaryDir(), id+".json"))
	return os.Remove(filepath.Join(h.runsDir(), id+".json"))
}

// Summary is a run in a list.
type Summary struct {
	ID      string    `json:"id"`
	Kind    string    `json:"kind"`
	Name    string    `json:"name"`
	Path    string    `json:"path,omitempty"`
	Started time.Time `json:"started"`
	Outcome string    `json:"outcome"`
	Steps   int       `json:"steps"`
	Inputs  string    `json:"inputs"`
	Model   string    `json:"model,omitempty"`
	Test    string    `json:"test,omitempty"`
	Parent  string    `json:"parent,omitempty"`
	Batch   string    `json:"batch,omitempty"`
	// Warnings are how many the run ended with.
	Warnings int `json:"warnings,omitempty"`
}

// Ended is the outcome, marked when the run ended with a warning.
func (s Summary) Ended() string {
	if s.Warnings > 0 {
		return s.Outcome + " ⚠"
	}
	return s.Outcome
}

// summaryNames is how many inputs a summary names.
const summaryNames = 20

// SummaryOf is a run's summary.
func SummaryOf(r *Run) Summary {
	names := make([]string, len(r.Inputs))
	for i, in := range r.Inputs {
		names[i] = in.Label()
	}
	if n := len(names); n > summaryNames {
		names = append(names[:summaryNames], fmt.Sprintf("and %d more", n-summaryNames))
	}
	return Summary{ID: r.ID, Warnings: len(r.Warnings), Kind: r.Kind, Name: r.Name, Path: r.Path, Started: r.Started, Outcome: r.Outcome(),
		Steps: len(r.Steps), Inputs: strings.Join(names, ", "), Model: r.Model, Test: r.Test, Parent: r.Parent, Batch: r.Batch}
}

// List is the runs, newest first, that keep says to (nil: all), at most
// limit of them (0: all).
func (h History) List(keep func(Summary) bool, limit int) ([]Summary, error) {
	ids, err := h.ids()
	if err != nil {
		return nil, err
	}
	var out []Summary
	for _, id := range ids {
		s, ok := h.summary(id)
		if !ok {
			continue // a run being written, or not dcide's
		}
		if keep == nil || keep(s) {
			out = append(out, s)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

// summary is a run's summary: the one kept beside it, else the run's own.
func (h History) summary(id string) (Summary, bool) {
	var s Summary
	if b, err := os.ReadFile(filepath.Join(h.summaryDir(), id+".json")); err == nil && json.Unmarshal(b, &s) == nil {
		return s, true
	}
	r, err := h.Load(id)
	if err != nil {
		return s, false
	}
	return SummaryOf(r), true
}

// OfFlow keeps the runs of the flow file path (by its absolute path), or
// of a flow named name when path is "".
func OfFlow(path, name string) func(Summary) bool {
	abs, _ := filepath.Abs(path)
	return func(s Summary) bool {
		if path != "" {
			return s.Path == abs || s.Path == path
		}
		return s.Name == name && s.Path == ""
	}
}

// InBatch keeps the runs made together as batch, one for each file.
func InBatch(batch string) func(Summary) bool {
	return func(s Summary) bool { return batch != "" && s.Batch == batch }
}

func (h History) reportPath(suite string) string {
	abs, err := filepath.Abs(suite)
	if err != nil {
		abs = suite
	}
	sum := sha256.Sum256([]byte(abs))
	return filepath.Join(h.Dir, "tests", hex.EncodeToString(sum[:8])+".json")
}

// SaveReport keeps a suite's report, the last for that suite file.
func (h History) SaveReport(suite string, r *Report) error {
	p := h.reportPath(suite)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o644)
}

// LastReport is the report a suite file's last test run kept, nil when
// there is none.
func (h History) LastReport(suite string) (*Report, error) {
	b, err := os.ReadFile(h.reportPath(suite))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Report
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	return &r, nil
}
