package files

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xen0bit/dcide/internal/input"
)

// Options say which of a folder's files are taken.
type Options struct {
	// Include are patterns of the files wanted (none: every text file, or,
	// in a folder without text, every picture, video, sound and document).
	// Exclude are patterns of those not wanted. See Match.
	Include, Exclude []string
	// Plain takes the folder as it is: whatever files match, unread, not
	// asking git which are ignored. Flat stays out of the folders in it.
	Plain, Flat bool
}

// Split are patterns as a flow lists them, "!" before those not wanted.
func Split(patterns []string) (include, exclude []string) {
	for _, p := range patterns {
		if x, not := strings.CutPrefix(p, "!"); not {
			exclude = append(exclude, x)
		} else {
			include = append(include, p)
		}
	}
	return include, exclude
}

// CheckPattern says what is wrong with a pattern, if anything.
func CheckPattern(p string) error {
	if strings.Trim(p, "/ ") == "" {
		return errors.New("a pattern is empty")
	}
	for _, s := range strings.Split(p, "/") {
		if _, err := path.Match(s, ""); err != nil {
			return fmt.Errorf("the pattern %q: %w", p, err)
		}
	}
	return nil
}

// Match reports whether pattern takes the file at rel, a slashed path from
// the folder. A pattern without a slash is of a name, at any depth ("*.c");
// one with a slash is of the whole path, ** for any number of folders. One
// that ends in a plain name takes all that is in a folder called so too.
func Match(pattern, rel string) bool {
	pattern = strings.TrimPrefix(pattern, "./")
	pattern = strings.TrimPrefix(pattern, "/")
	whole := strings.TrimSuffix(pattern, "/")
	pat, parts := strings.Split(whole, "/"), strings.Split(rel, "/")
	if len(pat) == 1 && whole != "**" {
		pat = append([]string{"**"}, pat...)
	}
	if whole == pattern && matchSegs(pat, parts) {
		return true
	}
	return !hasMeta(pat[len(pat)-1]) && matchSegs(append(slices.Clone(pat), "**", "*"), parts)
}

func matchAny(patterns []string, rel string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool { return Match(p, rel) })
}

// skippedDir says whether a folder of this name holds other people's code, or git's own files.
func skippedDir(name string) bool {
	return strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor"
}

// Found are a folder's files, absolute and sorted, and how many were left
// out for each reason.
type Found struct {
	Files []string
	Left  []Left
}

// Left is how many files were left out, and why.
type Left struct {
	Count int
	Why   string
}

// Note says how many files were left out and why, or "".
func (f Found) Note() string {
	var parts []string
	for _, l := range f.Left {
		parts = append(parts, fmt.Sprintf("%d %s", l.Count, l.Why))
	}
	return strings.Join(parts, ", ")
}

func (f Found) none(dir string) error {
	if n := f.Note(); n != "" {
		return fmt.Errorf("%s: no file in the folder is one to read (left out: %s)", dir, n)
	}
	return fmt.Errorf("%s: the folder has no files to read", dir)
}

// Why files are left out.
const (
	whyPattern = "the patterns do not take"
	whyBinary  = "not text"
	whyMedia   = "of pictures, sound, video or documents"
	whyEmpty   = "empty"
	whyUnread  = "unreadable"
	whyLink    = "links out of the folder"
)

// Folder finds the files in dir that o wants. It stays out of dot folders,
// node_modules and vendor, and, in a git repository, leaves out what git
// ignores.
func Folder(dir string, o Options) (Found, error) {
	for _, p := range slices.Concat(o.Include, o.Exclude) {
		if err := CheckPattern(p); err != nil {
			return Found{}, err
		}
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return Found{}, err
	}
	var rels []string
	if !o.Plain && !o.Flat {
		rels = gitFiles(dir)
	}
	if rels == nil { // no repository, or a folder git ignores whole
		if rels, err = walk(dir, o); err != nil {
			return Found{}, err
		}
	}
	slices.Sort(rels)
	left := map[string]int{}
	var texts, media []string
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		root = dir
	}
	for _, rel := range slices.Compact(rels) {
		if matchAny(o.Exclude, rel) || len(o.Include) > 0 && !matchAny(o.Include, rel) {
			left[whyPattern]++
			continue
		}
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if o.Plain {
			texts = append(texts, full)
			continue
		}
		st, err := os.Lstat(full)
		if err != nil {
			continue // git knows it, and it is gone
		}
		if st.Mode()&fs.ModeSymlink != 0 {
			to, err := filepath.EvalSymlinks(full)
			if err != nil {
				left[whyUnread]++
				continue
			}
			in, err := filepath.Rel(root, to)
			if err != nil || !filepath.IsLocal(in) {
				left[whyLink]++
				continue
			}
			if st, err = os.Stat(full); err != nil {
				left[whyUnread]++
				continue
			}
		}
		if !st.Mode().IsRegular() {
			continue // a folder: a git submodule
		}
		switch why := kindOf(full, st.Size()); why {
		case "":
			texts = append(texts, full)
		case whyMedia:
			media = append(media, full)
		default:
			left[why]++
		}
	}
	out := Found{Files: texts}
	switch {
	case len(o.Include) > 0:
		out.Files = append(out.Files, media...)
		slices.Sort(out.Files)
	case len(texts) == 0:
		out.Files = media
	case len(media) > 0:
		left[whyMedia] = len(media)
	}
	if len(out.Files) > maxMatches {
		return Found{}, fmt.Errorf("%s: %w", dir, errTooMany)
	}
	for _, why := range []string{whyPattern, whyMedia, whyBinary, whyEmpty, whyLink, whyUnread} {
		if left[why] > 0 {
			out.Left = append(out.Left, Left{left[why], why})
		}
	}
	return out, nil
}

// walk are the files under dir, as slashed paths from it.
func walk(dir string, o Options) ([]string, error) {
	out := []string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == dir || o.Plain {
				return err
			}
			return nil // an unreadable folder is passed over
		}
		if d.IsDir() {
			if p != dir && (o.Flat || strings.HasPrefix(d.Name(), ".") || !o.Plain && skippedDir(d.Name())) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if len(out) >= 10*maxMatches {
			return errTooMany
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	return out, err
}

// gitFiles are the files under dir that git tracks, or would: nil when dir
// is in no repository, git is not there, or it lists none.
func gitFiles(dir string) []string {
	git, err := exec.LookPath("git")
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// The repository may be a stranger's: its settings run no program here.
	cmd := exec.CommandContext(ctx, git, "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false",
		"ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", ".")
	cmd.Dir = dir
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "GIT_") {
			cmd.Env = append(cmd.Env, e)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_OPTIONAL_LOCKS=0")
	b, err := cmd.Output()
	if err != nil {
		return nil
	}
	var out []string
	for _, f := range bytes.Split(b, []byte{0}) {
		rel := string(f)
		if rel == "" || slices.ContainsFunc(strings.Split(path.Dir(rel), "/"), func(s string) bool { return s != "." && skippedDir(s) }) {
			continue
		}
		out = append(out, rel)
	}
	return out
}

// sniffWhole is the size up to which a file is read whole to see whether it
// is text; of a larger one, the start is.
const sniffWhole = 4 << 20

// kindOf is "" for a text, or why the file is not one.
func kindOf(p string, size int64) string {
	if size == 0 {
		return whyEmpty
	}
	if input.IsDocument(p) {
		return whyMedia
	}
	f, err := os.Open(p)
	if err != nil {
		return whyUnread
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, sniffWhole))
	if err != nil {
		return whyUnread
	}
	if int64(len(b)) < size { // the cut may be inside a character
		for n := 0; n < utf8.UTFMax && len(b) > 0 && !utf8.Valid(b); n++ {
			b = b[:len(b)-1]
		}
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return whyEmpty
	}
	switch k, err := input.SniffStart(b); {
	case err != nil || bytes.IndexByte(b, 0) >= 0 && k != input.Image && k != input.Video && k != input.Audio:
		return whyBinary
	case k == input.Text:
		return ""
	default:
		return whyMedia
	}
}
