package runs

import (
	"fmt"
	"os"
	"path/filepath"
)

// ExpandCases are the case folders paths name: a case folder (one with a
// case.json), or a folder of them, or a folder whose cases/ holds them.
func ExpandCases(paths []string) ([]string, error) {
	var out []string
	for _, a := range paths {
		if _, err := os.Stat(filepath.Join(a, "case.json")); err == nil {
			out = append(out, a)
			continue
		}
		st, err := os.Stat(a)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			return nil, fmt.Errorf("%s is not a case folder", a)
		}
		found := CaseFolders(a)
		if len(found) == 0 {
			found = CaseFolders(filepath.Join(a, "cases"))
		}
		if len(found) == 0 {
			return nil, fmt.Errorf("%s holds no case folders (folders with a case.json)", a)
		}
		out = append(out, found...)
	}
	return out, nil
}

// SetOfRun is the set in file, else the one the run at out records, if
// that file is still there; nil for none.
func SetOfRun(file, out string) (*Set, error) {
	if file != "" {
		return LoadSet(file)
	}
	rec, err := ReadRecord(out)
	if err != nil || rec.Set == nil || rec.Set.File == "" {
		return nil, err
	}
	if _, err := os.Stat(rec.Set.File); err != nil {
		return nil, nil
	}
	return LoadSet(rec.Set.File)
}
