// Package files finds the files that paths, globs and folders name.
package files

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

// maxMatches bounds what one glob may match, so a pattern such as /** cannot
// walk a whole disk into memory.
const maxMatches = 100000

// errTooMany is a glob matching more than maxMatches files.
var errTooMany = errors.New("matches too many files")

// Expand turns paths and glob patterns into the files they name,
// sorted and without duplicates, each absolute. Relative patterns are
// relative to base. A pattern takes *, ? and [...] within one path segment,
// as filepath.Match does, and ** for any number of folders; ** does not go
// into folders whose names start with a dot, unless the pattern names one.
// A plain path must name a file, or a folder when folders says how one is
// read; a pattern must match at least one, so a
// typo is reported rather than quietly asking about nothing.
func Expand(patterns []string, base string, folders *Options) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		files, err := expandOne(p, base, folders)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if !seen[f] {
				seen[f] = true
				out = append(out, f)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

func expandOne(pattern, base string, folders *Options) ([]string, error) {
	pattern = Home(pattern)
	full := pattern
	if !filepath.IsAbs(full) {
		full = filepath.Join(base, full)
	}
	if !hasMeta(pattern) {
		st, err := os.Stat(full)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", pattern, err)
		}
		if st.IsDir() && folders != nil {
			found, err := Folder(full, *folders)
			if err == nil && len(found.Files) == 0 {
				err = found.none(pattern)
			}
			return found.Files, err
		}
		if st.IsDir() {
			return nil, fmt.Errorf("%s is a folder: name its files, e.g. %s", pattern, filepath.ToSlash(filepath.Join(pattern, "**", "*")))
		}
		return []string{filepath.Clean(full)}, nil
	}
	var files []string
	var err error
	if strings.Contains(pattern, "**") {
		files, err = walkGlob(full)
	} else {
		files, err = flatGlob(full)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", pattern, err)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("%s matches no file", pattern)
	}
	return files, nil
}

// flatGlob is filepath.Glob without folders.
func flatGlob(pattern string) ([]string, error) {
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range matches {
		if st, err := os.Stat(m); err == nil && !st.IsDir() {
			out = append(out, filepath.Clean(m))
		}
	}
	if len(out) > maxMatches {
		return nil, errTooMany
	}
	return out, nil
}

// walkGlob matches a pattern with ** by walking from its last folder
// before the first wildcard.
func walkGlob(pattern string) ([]string, error) {
	slashed := filepath.ToSlash(pattern)
	segs := strings.Split(slashed, "/")
	first := 0
	for first < len(segs) && !hasMeta(segs[first]) {
		first++
	}
	root := strings.Join(segs[:first], "/")
	if root == "" {
		root = "/"
	}
	// A volume name alone ("C:") is the current folder of that drive, not
	// its root.
	if vol := filepath.VolumeName(root); vol != "" && vol == root {
		root += "/"
	}
	rest := segs[first:]
	for _, s := range rest {
		if _, err := path.Match(s, ""); err != nil && s != "**" {
			return nil, err
		}
	}
	rootPath := filepath.FromSlash(root)
	var out []string
	err := filepath.WalkDir(rootPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == rootPath {
				return err
			}
			return nil // an unreadable folder is passed over, as a shell does
		}
		rel, rerr := filepath.Rel(rootPath, p)
		if rerr != nil || rel == "." {
			return nil
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && !namesDot(rest, len(parts)-1) {
				return filepath.SkipDir
			}
			return nil
		}
		if matchSegs(rest, parts) {
			if len(out) >= maxMatches {
				return errTooMany
			}
			out = append(out, filepath.Clean(p))
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return out, err
}

// namesDot reports whether the pattern names a dot folder at depth i
// outright, rather than through ** or *.
func namesDot(pat []string, i int) bool {
	return i < len(pat) && strings.HasPrefix(pat[i], ".")
}

// matchSegs matches path segments against pattern segments, ** matching
// any number of them (none included).
func matchSegs(pat, parts []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			pat = pat[1:]
			if len(pat) == 0 {
				return true
			}
			for i := range len(parts) + 1 {
				if matchSegs(pat, parts[i:]) {
					return true
				}
			}
			return false
		}
		if len(parts) == 0 {
			return false
		}
		if ok, err := path.Match(pat[0], parts[0]); err != nil || !ok {
			return false
		}
		pat, parts = pat[1:], parts[1:]
	}
	return len(parts) == 0
}

func hasMeta(s string) bool { return strings.ContainsAny(s, "*?[") }

// Home turns a leading ~ into the home folder, as a shell would
// before dcide saw the pattern.
func Home(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") && !strings.HasPrefix(p, `~\`) {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Join(home, p[1:])
}

// Shown is how a path is named back to the client: relative to base when
// it is inside it, else as it is.
func Shown(p, base string) string {
	if rel, err := filepath.Rel(base, p); err == nil && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
		return filepath.ToSlash(rel)
	}
	return p
}
