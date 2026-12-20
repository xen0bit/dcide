// Package runs keeps harness runs in run folders, in switch's layout:
// run.json at the top, then cases/<id>/ with each case's result.json,
// trace.jsonl and requests.jsonl, and sessions/<name>/ below it for child
// sessions, nesting as sessions/<a>/sessions/<b>/.
package runs

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/xen0bit/dcide/internal/harness"
)

// RunFile is a run folder's run.json.
func RunFile(out string) string { return filepath.Join(out, "run.json") }

// CasesFolder holds a run's case folders.
func CasesFolder(out string) string { return filepath.Join(out, "cases") }

// Files are the files of one case or child session.
type Files struct {
	Folder   string
	Result   string
	Trace    string
	Requests string
	Sessions string
}

// FilesIn are the files of the case or session folder.
func FilesIn(folder string) Files {
	return Files{
		Folder:   folder,
		Result:   filepath.Join(folder, "result.json"),
		Trace:    filepath.Join(folder, "trace.jsonl"),
		Requests: filepath.Join(folder, "requests.jsonl"),
		Sessions: filepath.Join(folder, "sessions"),
	}
}

// CaseFiles are case id's files in run folder out.
func CaseFiles(out, id string) Files { return FilesIn(filepath.Join(CasesFolder(out), id)) }

// SessionFiles are a child session's files at path under a case's sessions
// folder.
func SessionFiles(sessionsRoot string, path []string) Files {
	cur := sessionsRoot
	for i, seg := range path {
		if i == 0 {
			cur = filepath.Join(cur, seg)
		} else {
			cur = filepath.Join(cur, "sessions", seg)
		}
	}
	return FilesIn(cur)
}

// lines is a JSON Lines file written from the start, one value a line, in
// order, flushed after each so a viewer can follow it live.
type lines struct {
	mu  sync.Mutex
	f   *os.File
	w   *bufio.Writer
	err error
}

func newLines(path string) (*lines, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	return &lines{f: f, w: bufio.NewWriter(f)}, nil
}

func (l *lines) add(v any) {
	b, err := harness.MarshalJSON(v)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return
	}
	if err != nil {
		l.err = err
		return
	}
	if _, err := l.w.Write(append(b, '\n')); err != nil {
		l.err = err
		return
	}
	l.err = l.w.Flush()
}

func (l *lines) close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.w.Flush(); err != nil && l.err == nil {
		l.err = err
	}
	if err := l.f.Close(); err != nil && l.err == nil {
		l.err = err
	}
	return l.err
}

// writeJSON writes v indented by one space, as switch does, atomically.
func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
