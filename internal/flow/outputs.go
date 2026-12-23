package flow

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
)

// WriteOutputs writes the files run made into dir, over any there, and
// returns where they are. Nothing is written outside dir, whatever a name
// or a link in dir says.
func WriteOutputs(run *Run, dir string) ([]string, error) {
	if len(run.Outputs) == 0 {
		return nil, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	var out []string
	for _, name := range sortedKeys(run.Outputs) {
		if !validOutput(name) {
			return out, fmt.Errorf("%q does not name a file in the folder", name)
		}
		if d := path.Dir(name); d != "." {
			if err := root.MkdirAll(filepath.FromSlash(d), 0o755); err != nil {
				return out, err
			}
		}
		if err := root.WriteFile(filepath.FromSlash(name), []byte(run.Outputs[name]), 0o644); err != nil {
			return out, err
		}
		out = append(out, filepath.Join(dir, filepath.FromSlash(name)))
	}
	return out, nil
}
