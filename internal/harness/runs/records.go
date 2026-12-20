package runs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/xen0bit/dcide/internal/harness"
)

// CaseResult is a case's result.json.
type CaseResult struct {
	Case    string `json:"case"`
	Domain  string `json:"domain"`
	Version string `json:"version"`
	Model   string `json:"model"`
	Steps   int    `json:"steps"`
	// Ended is nil when the case threw before its run ended.
	Ended *harness.Ending `json:"ended"`
	// Error is why the run failed.
	Error *string `json:"error"`
	// Outcome is how the case ended in the domain's terms.
	Outcome json.RawMessage `json:"outcome"`
	// Thrown is the error that stopped the case; a run that goes on runs
	// such a case again.
	Thrown *string `json:"thrown"`
	// Folder is the case folder the case ran from, a dcide addition so a
	// replay or the window can find it again.
	Folder string `json:"folder,omitempty"`
}

// Failed reports a case that threw or whose run failed.
func (r CaseResult) Failed() bool {
	return r.Thrown != nil || (r.Ended != nil && *r.Ended == harness.Failed)
}

// Failure is why the case failed, or "".
func (r CaseResult) Failure() string {
	if r.Thrown != nil {
		return *r.Thrown
	}
	if r.Error != nil {
		return *r.Error
	}
	return ""
}

// MarshalJSON writes null for a missing outcome.
func (r CaseResult) MarshalJSON() ([]byte, error) {
	type plain CaseResult
	p := plain(r)
	if len(p.Outcome) == 0 {
		p.Outcome = json.RawMessage("null")
	}
	return json.Marshal(p)
}

// Source is the harness that ran: switch's record names it "switch".
type Source struct {
	Version string  `json:"version"`
	Commit  *string `json:"commit"`
	Changed *bool   `json:"changed"`
}

// SetRef names the eval set a run's cases came from.
type SetRef struct {
	Name string `json:"name"`
	File string `json:"file"`
}

// ReplayRef is the trace a replay repeats and its fork's step.
type ReplayRef struct {
	Trace string `json:"trace"`
	Fork  *int   `json:"fork"`
}

// Totals are a finished run's counts and summed usage.
type Totals struct {
	Cases    int           `json:"cases"`
	Failed   int           `json:"failed"`
	Requests int           `json:"requests"`
	Usage    harness.Usage `json:"usage"`
	// Seconds is the summed time the model took, a dcide addition.
	Seconds float64 `json:"seconds,omitempty"`
}

// Record is a run's run.json.
type Record struct {
	Domain     string             `json:"domain"`
	Version    string             `json:"version"`
	Definition harness.Definition `json:"definition"`
	Model      string             `json:"model"`
	Limits     harness.Limits     `json:"limits"`
	Switch     Source             `json:"switch"`
	Set        *SetRef            `json:"set"`
	Replay     *ReplayRef         `json:"replay"`
	Started    string             `json:"started"`
	Finished   *string            `json:"finished"`
	Totals     *Totals            `json:"totals"`
	// Flags are the domain's own flags the run was set up with, a dcide
	// addition so the GUI can run it again.
	Flags map[string]string `json:"flags,omitempty"`
}

// ReadRecord reads a run folder's run.json.
func ReadRecord(out string) (*Record, error) {
	b, err := os.ReadFile(RunFile(out))
	if err != nil {
		return nil, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", RunFile(out), err)
	}
	return &r, nil
}

// ReadResult is a case's result, or nil when it has none yet.
func ReadResult(out, id string) (*CaseResult, error) {
	return readResultFile(CaseFiles(out, id).Result)
}

func readResultFile(path string) (*CaseResult, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r CaseResult
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &r, nil
}

// CaseIDs are the ids of a run's case folders, sorted.
func CaseIDs(out string) ([]string, error) {
	ents, err := os.ReadDir(CasesFolder(out))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range ents {
		if e.IsDir() {
			ids = append(ids, e.Name())
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// ReadResults are the results of every case of a run that has one.
func ReadResults(out string) ([]CaseResult, error) {
	ids, err := CaseIDs(out)
	if err != nil {
		return nil, err
	}
	var rs []CaseResult
	for _, id := range ids {
		r, err := ReadResult(out, id)
		if err != nil {
			return nil, err
		}
		if r != nil {
			rs = append(rs, *r)
		}
	}
	return rs, nil
}

// ReadTrace reads a trace file.
func ReadTrace(path string) ([]harness.Entry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return harness.ParseTrace(f)
}

// RequestFiles are every requests.jsonl inside folder, its child sessions'
// included.
func RequestFiles(folder string) []string {
	var out []string
	_ = filepath.WalkDir(folder, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "requests.jsonl" {
			out = append(out, path)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

// ReadRequests reads every request of a case folder, its child sessions'
// included.
func ReadRequests(folder string) ([]harness.RecordedRequest, error) {
	var all []harness.RecordedRequest
	for _, p := range RequestFiles(folder) {
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		rs, err := harness.ParseRequests(f)
		_ = f.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		all = append(all, rs...)
	}
	return all, nil
}

// SumTotals are the totals of every case in a run folder.
func SumTotals(out string) (Totals, error) {
	var t Totals
	results, err := ReadResults(out)
	if err != nil {
		return t, err
	}
	for _, r := range results {
		reqs, err := ReadRequests(CaseFiles(out, r.Case).Folder)
		if err != nil {
			return t, err
		}
		t.Cases++
		if r.Failed() {
			t.Failed++
		}
		t.Requests += len(reqs)
		for _, q := range reqs {
			if q.Result.Usage != nil {
				t.Usage = t.Usage.Add(*q.Result.Usage)
			}
			t.Seconds += q.Result.Milliseconds / 1000
		}
	}
	return t, nil
}

// Session is one child session folder of a case.
type Session struct {
	// Path is the session's names below the case.
	Path  []string
	Files Files
}

// Sessions are every child session of a case folder, depth first.
func Sessions(caseFolder string) []Session {
	var out []Session
	var walk func(dir string, path []string)
	walk = func(dir string, path []string) {
		ents, err := os.ReadDir(filepath.Join(dir, "sessions"))
		if err != nil {
			return
		}
		names := []string{}
		for _, e := range ents {
			if e.IsDir() {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, n := range names {
			d := filepath.Join(dir, "sessions", n)
			p := append(append([]string(nil), path...), n)
			out = append(out, Session{Path: p, Files: FilesIn(d)})
			walk(d, p)
		}
	}
	walk(caseFolder, nil)
	return out
}

// Summary is one run folder, as a list of runs shows it.
type Summary struct {
	Folder string
	Record *Record
	// Done is how many cases have a result.
	Done int
	// Cases is how many case folders it has.
	Cases int
	// Modified is when run.json last changed.
	Modified time.Time
}

// FindRuns are the run folders under root, at most depth folders down,
// newest first.
func FindRuns(root string, depth int) []Summary {
	var out []Summary
	var walk func(dir string, d int)
	walk = func(dir string, d int) {
		if exists(RunFile(dir)) {
			if s, err := Summarize(dir); err == nil {
				out = append(out, s)
			}
			return
		}
		if d >= depth {
			return
		}
		ents, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range ents {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && e.Name() != "node_modules" {
				walk(filepath.Join(dir, e.Name()), d+1)
			}
		}
	}
	walk(root, 0)
	sort.Slice(out, func(i, j int) bool { return out[i].Modified.After(out[j].Modified) })
	return out
}

// Summarize reads one run folder's summary.
func Summarize(dir string) (Summary, error) {
	rec, err := ReadRecord(dir)
	if err != nil {
		return Summary{}, err
	}
	s := Summary{Folder: dir, Record: rec}
	if st, err := os.Stat(RunFile(dir)); err == nil {
		s.Modified = st.ModTime()
	}
	ids, _ := CaseIDs(dir)
	s.Cases = len(ids)
	for _, id := range ids {
		if exists(CaseFiles(dir, id).Result) {
			s.Done++
		}
	}
	return s, nil
}
