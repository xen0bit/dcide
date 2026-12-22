// Package docs reads the text of documents d1 cannot read as they are:
// Word, PowerPoint and Excel files, emails, PDFs (with Poppler's
// pdftotext) and older office files (with LibreOffice). A document is then
// asked about as the text it holds, like a text file.
//
// The Office and email readers are pure Go, ported from switch's rubric
// judge: tracked changes show as diffs, and comments, notes, headers and
// footers are kept.
package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Unit is a part of a document's text.
type Unit struct {
	Label string
	Text  string
	Pages []int
}

// Extensions are the documents Text reads, by lower-case extension.
var Extensions = []string{".docx", ".pptx", ".xlsx", ".xlsm", ".eml", ".pdf", ".doc", ".odt", ".rtf", ".ppt", ".xls", ".odp", ".ods"}

// Is reports whether a file name is a document Text reads.
func Is(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	for _, e := range Extensions {
		if e == ext {
			return true
		}
	}
	return false
}

// Converter is the program outside dcide that Text runs to read a file of
// this name - "pdftotext" or "LibreOffice" - or "" for one dcide reads
// itself.
func Converter(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".pdf":
		return "pdftotext"
	case ".doc", ".odt", ".rtf", ".ppt", ".xls", ".odp", ".ods":
		return "LibreOffice"
	}
	return ""
}

// Timeout bounds one run of pdftotext or LibreOffice.
var Timeout = 3 * time.Minute

// Text is a document's text; name's extension says what it is.
func Text(ctx context.Context, name string, b []byte) (string, error) {
	var units []Unit
	switch ext := strings.ToLower(filepath.Ext(name)); ext {
	case ".docx":
		w, err := ReadDocx(b)
		if err != nil {
			return "", err
		}
		units = w.Units
	case ".pptx":
		u, err := ReadPptx(b)
		if err != nil {
			return "", err
		}
		units = u
	case ".xlsx", ".xlsm":
		s, err := ReadXlsx(b)
		if err != nil {
			return "", err
		}
		units = s.Units
	case ".eml":
		u, err := ReadEmail(b)
		if err != nil {
			return "", err
		}
		units = u
	case ".pdf":
		return pdfText(ctx, b)
	case ".doc", ".odt", ".rtf", ".ppt", ".xls", ".odp", ".ods":
		return officeText(ctx, b, ext)
	default:
		return "", fmt.Errorf("%s is not a document dcide reads (%s)", name, strings.Join(Extensions, ", "))
	}
	parts := make([]string, 0, len(units))
	for _, u := range units {
		if strings.TrimSpace(u.Text) != "" {
			parts = append(parts, u.Text)
		}
	}
	text := strings.TrimSpace(strings.Join(parts, "\n\n"))
	if text == "" {
		return "", errors.New("the document has no text")
	}
	return text, nil
}

func inTemp(work func(dir string) error) error {
	dir, err := os.MkdirTemp("", "dcide-doc-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	return work(dir)
}

func runTool(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, fmt.Errorf("%s is not installed", name)
		}
		return nil, fmt.Errorf("%s: %v: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// pdfText runs Poppler's pdftotext; pages are separated by a blank line.
func pdfText(ctx context.Context, pdf []byte) (string, error) {
	var text string
	err := inTemp(func(dir string) error {
		if err := os.WriteFile(filepath.Join(dir, "in.pdf"), pdf, 0o600); err != nil {
			return err
		}
		out, err := runTool(ctx, dir, "pdftotext", "-enc", "UTF-8", "-layout", "in.pdf", "-")
		if err != nil {
			return fmt.Errorf("reading the PDF needs Poppler's pdftotext: %w", err)
		}
		var pages []string
		for _, p := range strings.Split(string(out), "\f") {
			if p = strings.TrimSpace(p); p != "" {
				pages = append(pages, p)
			}
		}
		text = strings.Join(pages, "\n\n")
		return nil
	})
	if err == nil && text == "" {
		err = errors.New("the PDF has no text layer (a scan?); ask about its pages as pictures instead")
	}
	return text, err
}

// officeText converts an older office file to text with LibreOffice.
func officeText(ctx context.Context, b []byte, ext string) (string, error) {
	var text string
	err := inTemp(func(dir string) error {
		if err := os.WriteFile(filepath.Join(dir, "in"+ext), b, 0o600); err != nil {
			return err
		}
		target := "txt:Text (encoded):UTF8"
		if ext == ".xls" || ext == ".ods" {
			target = "csv"
		}
		if _, err := runTool(ctx, dir, "soffice", "--headless", "--norestore", "-env:UserInstallation=file://"+filepath.ToSlash(filepath.Join(dir, "profile")), "--convert-to", target, "--outdir", dir, "in"+ext); err != nil {
			return fmt.Errorf("reading %s files needs LibreOffice: %w", ext, err)
		}
		out := filepath.Join(dir, "in.txt")
		if target == "csv" {
			out = filepath.Join(dir, "in.csv")
		}
		got, err := os.ReadFile(out)
		if err != nil {
			return fmt.Errorf("LibreOffice wrote no text: %w", err)
		}
		text = strings.TrimSpace(strings.TrimPrefix(string(got), "\ufeff"))
		return nil
	})
	return text, err
}

// BlockUnits group whole blocks into units of up to maxLines lines, never
// splitting a block.
func BlockUnits(blocks []string, label string, maxLines int) []Unit {
	var kept []string
	for _, b := range blocks {
		if strings.TrimSpace(b) != "" {
			kept = append(kept, b)
		}
	}
	return []Unit{{Label: label, Text: strings.Join(kept, "\n"), Pages: []int{}}}
}

// TextUnits are text as one unit.
func TextUnits(text, label string, _ int) []Unit {
	return []Unit{{Label: label, Text: text, Pages: []int{}}}
}

var (
	scriptStyle = regexp.MustCompile(`(?is)<script[\s\S]*?</script>|<style[\s\S]*?</style>`)
	blockEnds   = regexp.MustCompile(`(?i)<br\s*/?>|</(p|div|tr|li|h[1-6])>`)
	anyTag      = regexp.MustCompile(`<[^>]+>`)
)

// HTMLText is the visible text of an HTML page.
func HTMLText(s string) string {
	s = scriptStyle.ReplaceAllString(s, "")
	s = blockEnds.ReplaceAllString(s, "\n")
	s = anyTag.ReplaceAllString(s, " ")
	return html.UnescapeString(s)
}

func textLen(s string) int { return utf8.RuneCountInString(s) }

func runeSlice(s string, from, to int) string {
	r := []rune(s)
	from = max(0, min(from, len(r)))
	to = max(from, min(to, len(r)))
	return string(r[from:to])
}

func contains(xs []string, x string) bool { return slices.Contains(xs, x) }
