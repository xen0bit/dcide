package flow

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

//go:embed examples
var examplesFS embed.FS

// ExamplesFS is the built-in flows: a folder an example, holding its flow,
// test set and sample inputs.
func ExamplesFS() fs.FS {
	sub, err := fs.Sub(examplesFS, "examples")
	if err != nil {
		panic(err)
	}
	return sub
}

// Example is a built-in flow, with its inputs and test set.
type Example struct {
	Name    string
	Summary string
	// Flow and Tests are the files' names in the example's folder: the same
	// one when the flow holds its tests.
	Flow, Tests string
}

// Examples are the built-in flows.
func Examples() []Example {
	des, _ := examplesFS.ReadDir("examples")
	var out []Example
	for _, d := range des {
		if !d.IsDir() {
			continue
		}
		name := d.Name()
		b, err := examplesFS.ReadFile(path.Join("examples", name, name+".flow.json"))
		if err != nil {
			continue
		}
		f, err := Parse(b)
		if err != nil {
			continue
		}
		ex := Example{Name: name, Summary: f.Summary, Flow: name + ".flow.json", Tests: name + ".tests.json"}
		if len(f.Tests) > 0 {
			ex.Tests = ex.Flow
		}
		out = append(out, ex)
	}
	return out
}

// ExamplesDir is where the window copies the examples to be opened and
// changed: examples/ in dcide's config folder (DCIDE_EXAMPLES names
// another).
func ExamplesDir() string {
	if d := os.Getenv("DCIDE_EXAMPLES"); d != "" {
		return d
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "dcide", "examples")
}

// CopyExample writes example name into dir/name and returns its flow
// file's path. Files already there are kept unless overwrite is set, so
// changes made to an example survive opening it again.
func CopyExample(name, dir string, overwrite bool) (string, error) {
	root := path.Join("examples", name)
	if _, err := fs.Stat(examplesFS, path.Join(root, name+".flow.json")); err != nil {
		var names []string
		for _, e := range Examples() {
			names = append(names, e.Name)
		}
		return "", fmt.Errorf("no example %q; the examples are %s", name, strings.Join(names, ", "))
	}
	err := fs.WalkDir(examplesFS, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(p, root), "/")
		dst := filepath.Join(dir, name, filepath.FromSlash(rel))
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		if !overwrite {
			if _, err := os.Stat(dst); err == nil {
				return nil
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		b, err := examplesFS.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	})
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name, name+".flow.json"), nil
}
