package flow

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/xen0bit/dcide/internal/files"
)

// TakeFolders is ins with each folder among them replaced by the files in
// it that the flow wants (its files patterns), or include and exclude do,
// each in place of the flow's own when given. notes say what was taken of
// each folder.
func (f *Flow) TakeFolders(ins []Input, include, exclude []string) (out []Input, notes []string, err error) {
	o := files.Options{}
	o.Include, o.Exclude = files.Split(f.Files)
	if len(include) > 0 {
		o.Include = include
	}
	if len(exclude) > 0 {
		o.Exclude = exclude
	}
	named := map[string]bool{} // files given by themselves, once
	for _, in := range ins {
		if in.Path != "" {
			named[filepath.Clean(in.Path)] = true
		}
	}
	for _, in := range ins {
		st, serr := os.Stat(in.Path)
		if in.Path == "" || serr != nil || !st.IsDir() {
			out = append(out, in)
			continue
		}
		found, err := files.Folder(in.Path, o)
		if err != nil {
			return nil, nil, err
		}
		left := found.Note()
		if left != "" {
			left = "; left out " + left
		}
		if len(found.Files) == 0 {
			return nil, nil, fmt.Errorf("%s: the folder has no file to read%s", in.Path, left)
		}
		for _, p := range found.Files {
			if named[p] {
				continue
			}
			named[p] = true
			x := Input{Path: p, Kind: in.Kind}
			if in.Name != "" {
				if rel, err := filepath.Rel(in.Path, p); err == nil {
					x.Name = in.Name + "/" + filepath.ToSlash(rel)
				}
			}
			out = append(out, x)
		}
		notes = append(notes, fmt.Sprintf("%s from %s%s", plural(len(found.Files), "file"), in.Path, left))
	}
	return out, notes, nil
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// takeFolders is TakeFolders with the flow's own patterns; ins as they are
// when that fails.
func (f *Flow) takeFolders(ins []Input) ([]Input, []string, error) {
	out, notes, err := f.TakeFolders(ins, nil, nil)
	if err != nil {
		return ins, nil, err
	}
	return out, notes, nil
}
