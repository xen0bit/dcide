package flow

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"
)

// Where the flows that a flow's nodes run are found: under "subflows" in
// the flow itself, or in one it is embedded in; else in files beside it.

// scope is a flow, and where the names its nodes give are looked up.
type scope struct {
	f *Flow
	// outer is the flow this one is embedded in; nil for one in a file.
	outer *scope
	// path is the file it is in, itself or embedded, "" for none.
	path string
	// key tells the flow from every other that a run reads.
	key string
}

// file is the flow's own file, "" for an embedded one.
func (s *scope) file() string {
	if s.outer != nil {
		return ""
	}
	return s.path
}

// embedded is the flow that name is in s or a flow around it, or nil.
func (s *scope) embedded(name string) *scope {
	for o := s; o != nil; o = o.outer {
		if f := o.f.Subflows[name]; f != nil {
			return &scope{f: f, outer: o, path: o.path, key: o.key + "\x00" + name}
		}
	}
	return nil
}

// find is the flow that a node of s calls name, read by load when it is
// not embedded.
func (s *scope) find(name string, load func(string) (*Flow, error)) (*scope, error) {
	if e := s.embedded(name); e != nil {
		return e, nil
	}
	p := subPath(s.path, name)
	f, err := load(p)
	if err != nil {
		var missing *MissingError
		if errors.Is(err, fs.ErrNotExist) {
			err = &MissingError{Name: name, Path: p}
		} else if errors.As(err, &missing) {
			err = &MissingError{Name: name}
		}
		return nil, err
	}
	return &scope{f: f, path: p, key: p}, nil
}

// MissingError is a flow that a node runs and that is nowhere to be found.
type MissingError struct {
	Name string // as the node gives it
	Path string // the file looked for, "" when none could be
}

func (e *MissingError) Error() string {
	if e.Path != "" {
		return fmt.Sprintf("missing sub-flow %s: there is no file %s, nor is it under \"subflows\" in the flow", e.Name, e.Path)
	}
	return fmt.Sprintf("missing sub-flow %s: it is not under \"subflows\" in the flow, nor was it given with it", e.Name)
}

// NotGiven is the Load of a flow given whole: no file is read for it.
func NotGiven(p string) (*Flow, error) { return nil, &MissingError{Name: p} }

// Needed is a flow that a flow runs, itself or through another.
type Needed struct {
	// Name is how node At ("scan", or "review/scan") names it.
	Name, At string
	// Embedded says it is in the flow's own file; Path is its file if not.
	Embedded bool
	Path     string
	Flow     *Flow // nil when Err says why there is none
	Err      error
}

// Needs are the flows that f, whose file is path, runs, and those they run,
// each once. load reads a file (nil: Load).
func (f *Flow) Needs(path string, load func(string) (*Flow, error)) []Needed {
	if load == nil {
		load = Load
	}
	var out []Needed
	seen := map[string]bool{path: true}
	var walk func(s *scope, at string, depth int)
	walk = func(s *scope, at string, depth int) {
		for _, n := range s.f.Nodes {
			if !RunsFlow(n.Kind) || strings.TrimSpace(n.Flow) == "" || depth >= maxDepth {
				continue
			}
			sub, err := s.find(n.Flow, load)
			if err != nil {
				if key := s.key + "\x01" + n.Flow; !seen[key] {
					seen[key] = true
					out = append(out, Needed{Name: n.Flow, At: at + n.ID, Err: err})
				}
				continue
			}
			if seen[sub.key] {
				continue
			}
			seen[sub.key] = true
			out = append(out, Needed{Name: n.Flow, At: at + n.ID, Embedded: sub.outer != nil, Path: sub.file(), Flow: sub.f})
			walk(sub, at+n.ID+"/", depth+1)
		}
	}
	walk(&scope{f: f, path: path, key: path}, "", 0)
	return out
}

// Missing are the names of the flows f runs that are nowhere to be found.
func (f *Flow) Missing(path string, load func(string) (*Flow, error)) []string {
	var out []string
	said := map[string]bool{}
	for _, n := range f.Needs(path, load) {
		var m *MissingError
		if errors.As(n.Err, &m) && !said[m.Name] {
			said[m.Name] = true
			out = append(out, m.Name)
		}
	}
	return out
}

// With is f with the flows it runs that it does not embed, and those they
// run, taken from subs: by the name a node gives, or that name's last part.
// One in neither is left for a file.
func (f *Flow) With(subs map[string]*Flow) *Flow {
	if len(subs) == 0 {
		return f
	}
	out := f.Clone()
	if out == nil {
		return f
	}
	for {
		added := false
		for _, n := range out.Needs("", NotGiven) {
			if n.Err == nil || out.Subflows[n.Name] != nil {
				continue
			}
			sub := subs[n.Name]
			if sub == nil {
				sub = subs[path.Base(filepath.ToSlash(n.Name))]
			}
			if sub == nil {
				continue
			}
			if out.Subflows == nil {
				out.Subflows = map[string]*Flow{}
			}
			out.Subflows[n.Name], added = sub.Clone(), true
		}
		if !added {
			return out
		}
	}
}
