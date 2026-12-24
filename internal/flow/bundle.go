package flow

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// maxBundled bounds the sample inputs' bytes that a bundle holds.
const maxBundled = 16 << 20

// Bundle is f, whose file is at p, as one file that needs no other: the
// flows it runs under "subflows", its sample inputs whole, and the cases of
// suite (nil: none), whose file is at suitePath, under "tests". load reads
// a flow (nil: Load). notes are what was left out.
func (f *Flow) Bundle(p string, load func(string) (*Flow, error), suite *Suite, suitePath string) (out *Flow, notes []string, err error) {
	if load == nil {
		load = Load
	}
	out = f.Clone()
	if out == nil {
		return nil, nil, errors.New("the flow cannot be copied")
	}
	if err := out.embedFlows(p, load); err != nil {
		return nil, nil, err
	}
	left := maxBundled
	dir := filepath.Dir(p)
	if out.Inputs, err = f.wholeInputs(out.Inputs, dir, &left, &notes); err != nil {
		return nil, nil, fmt.Errorf("sample inputs: %w", err)
	}
	if suite != nil {
		out.Tests = nil
		for _, c := range suite.Cases {
			if c.Inputs, err = f.wholeInputs(c.Inputs, filepath.Dir(suitePath), &left, &notes); err != nil {
				return nil, nil, fmt.Errorf("test %s: %w", c.Name, err)
			}
			out.Tests = append(out.Tests, c)
		}
	}
	return out, notes, nil
}

// BundleFile is Bundle of the flow file at p, with the test set at tests
// ("" for none). It refuses a flow that would not run.
func BundleFile(p, tests string) (*Flow, []string, error) {
	f, err := Load(p)
	if err != nil {
		return nil, nil, err
	}
	var suite *Suite
	if tests != "" {
		if suite, err = LoadSuite(tests); err != nil {
			return nil, nil, err
		}
		if at := suite.FlowPath(tests); filepath.Clean(at) != filepath.Clean(p) {
			return nil, nil, fmt.Errorf("%s tests %s, not this flow", tests, at)
		}
	}
	b, notes, err := f.Bundle(p, nil, suite, tests)
	if err == nil {
		err = b.Err()
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", p, err)
	}
	return b, notes, nil
}

// embedFlows puts every flow file that f, at p, runs into it: in its own
// subflows, or, when another file goes by the same name there, in those of
// the flow that runs it.
func (f *Flow) embedFlows(p string, load func(string) (*Flow, error)) error {
	from := map[*Flow]string{f: p} // the file each came from
	done := map[*Flow]bool{}
	put := func(in *Flow, name string, sub *Flow) {
		if in.Subflows == nil {
			in.Subflows = map[string]*Flow{}
		}
		in.Subflows[name] = sub
	}
	var walk func(s *scope, depth int) error
	walk = func(s *scope, depth int) error {
		if done[s.f] {
			return nil
		}
		done[s.f] = true
		file := from[s.f]
		var runs []*scope
		// All that this flow runs find their places before what those run:
		// a namesake further in then goes into the flow that runs it.
		for i := range s.f.Nodes {
			n := &s.f.Nodes[i]
			if !RunsFlow(n.Kind) || strings.TrimSpace(n.Flow) == "" {
				continue
			}
			if depth >= maxDepth {
				return fmt.Errorf("%s: sub-flows nest more than %d deep", n.ID, maxDepth)
			}
			at := subPath(file, n.Flow)
			e := s.embedded(n.Flow)
			if e == nil && filepath.IsAbs(n.Flow) {
				n.Flow = s.f.freeName(path.Base(filepath.ToSlash(n.Flow))) // not where it was on this machine
				e = s.embedded(n.Flow)
			}
			// One that came in its flow's own file is what was meant; one
			// put here from another file may be a namesake.
			if e == nil || from[e.f] != at && from[e.f] != file {
				sub, err := load(at)
				if err != nil {
					if errors.Is(err, fs.ErrNotExist) {
						err = &MissingError{Name: n.Flow, Path: at}
					}
					return fmt.Errorf("%s: %w", n.ID, err)
				}
				sub.Inputs, sub.Tests = nil, nil
				if e == nil {
					put(f, n.Flow, sub)
				} else {
					put(s.f, n.Flow, sub)
				}
				e = s.embedded(n.Flow)
			}
			runs = append(runs, e)
		}
		for _, e := range runs {
			if err := walk(e, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	// The flows already embedded came from the file they are in.
	var mark func(f *Flow, at string)
	mark = func(f *Flow, at string) {
		from[f] = at
		for _, s := range f.Subflows {
			if s != nil {
				mark(s, at)
			}
		}
	}
	mark(f, p)
	read := load
	load = func(p string) (*Flow, error) {
		sub, err := read(p)
		if err != nil {
			return nil, err
		}
		sub = sub.Clone()
		mark(sub, p)
		return sub, nil
	}
	return walk(&scope{f: f, path: p, key: p}, 0)
}

// freeName is name, numbered if a node of f already runs a flow called so.
func (f *Flow) freeName(name string) string {
	taken := func(name string) bool {
		return slices.ContainsFunc(f.Nodes, func(n Node) bool { return n.Flow == name })
	}
	stem := strings.TrimSuffix(name, ".flow.json")
	for i := 2; taken(name); i++ {
		name = fmt.Sprintf("%s-%d.flow.json", stem, i)
	}
	return name
}

// wholeInputs are inputs, relative to dir, with their files' bytes in them:
// a folder's are those f takes. left is how many bytes there is room for.
func (f *Flow) wholeInputs(ins []Input, dir string, left *int, notes *[]string) ([]Input, error) {
	var named []Input
	for _, in := range ins {
		if in.Path != "" && in.Name == "" {
			in.Name = path.Base(filepath.ToSlash(in.Path))
			if filepath.IsLocal(in.Path) {
				in.Name = path.Clean(filepath.ToSlash(in.Path))
			} else if rel, err := filepath.Rel(dir, in.Path); err == nil && filepath.IsLocal(rel) {
				in.Name = filepath.ToSlash(rel)
			}
		}
		named = append(named, in.Resolve(dir))
	}
	taken, _, err := f.TakeFolders(named, nil, nil)
	if err != nil {
		return nil, err
	}
	var out []Input
	for _, in := range taken {
		if in.Path != "" {
			st, err := os.Stat(in.Path)
			if err != nil {
				return nil, err
			}
			if st.Size() == 0 || st.Size() > int64(*left) {
				why := "it is empty"
				if st.Size() > 0 {
					why = fmt.Sprintf("a bundle holds at most %d MB of inputs", maxBundled>>20)
				}
				*notes = append(*notes, fmt.Sprintf("%s was left out: %s", in.Name, why))
				continue
			}
			if in.Data, err = os.ReadFile(in.Path); err != nil {
				return nil, err
			}
			*left -= len(in.Data)
			in.Path = ""
		}
		out = append(out, in)
	}
	return out, nil
}

// Slim is a copy of the flow as a run records it: without its tests, or the
// inputs it holds whole, which the run has when they are its own.
func (f *Flow) Slim() *Flow {
	out := f.Clone()
	if out == nil {
		return nil
	}
	out.Tests = nil
	out.Inputs = slices.DeleteFunc(out.Inputs, func(in Input) bool { return in.Data != nil })
	if len(out.Inputs) == 0 {
		out.Inputs = nil
	}
	return out
}

// Recorded reports whether was, a run's record of its flow, is of f as it
// is now.
func (f *Flow) Recorded(was *Flow) bool {
	if was == nil {
		return false
	}
	a, errA := f.Slim().Marshal()
	b, errB := was.Slim().Marshal()
	return errA == nil && errB == nil && string(a) == string(b)
}
