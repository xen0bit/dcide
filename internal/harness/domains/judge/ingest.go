package judge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/xen0bit/dcide/internal/harness"
)

// extracted is a file's text, parts and pages.
type extracted struct {
	format     string
	units      []Unit
	pages      []extractedPage
	formatting *string
	comments   []string
	marks      int
	warnings   []string
}

type extractedPage struct {
	number  int
	image   []byte
	mime    string
	hasText bool
}

const messageChars = 300

func errorText(err error) string { return runeSlice(err.Error(), 0, messageChars) }

var (
	imageExts = set("png", "jpg", "jpeg", "gif", "webp")
	textExts  = set("", "md", "txt", "csv", "json", "xml", "rels", "html", "htm")
	mdHeading = regexp.MustCompile(`(?m)^#{1,6}\s+\S`)
	mdTable   = regexp.MustCompile(`(?m)^\|.+\|\s*\n\|[\s:|-]+\|`)
	mdBold    = regexp.MustCompile(`\*\*[^*\n]+\*\*|__[^_\n]+__`)
	mdList    = regexp.MustCompile(`(?m)^[ \t]*(?:[-*+]|\d+[.)])\s+\S`)
)

func extOf(p string) string {
	name := path.Base(p)
	if i := strings.LastIndex(name, "."); i >= 0 {
		return strings.ToLower(name[i+1:])
	}
	return ""
}

func plain(format string, units []Unit) extracted {
	return extracted{format: format, units: units}
}

func renderWarnings(pageCount, images int) []string {
	rendered := min(pageCount, MaxPages)
	var out []string
	if pageCount > MaxPages {
		out = append(out, fmt.Sprintf("only the first %d of %d pages have images", MaxPages, pageCount))
	}
	if images < rendered {
		out = append(out, fmt.Sprintf("%d of %d pages could not be rendered", rendered-images, rendered))
	}
	return out
}

func laidOut(ctx context.Context, pdf []byte, pageTexts []string, t Tools) ([]extractedPage, []string) {
	images, err := t.RenderPages(ctx, pdf, MaxImageSide, MaxPages)
	var warnings []string
	if err != nil {
		warnings = []string{"the pages could not be rendered: " + errorText(err)}
	} else {
		warnings = renderWarnings(len(pageTexts), len(images))
	}
	pages := make([]extractedPage, len(pageTexts))
	for i, text := range pageTexts {
		pages[i] = extractedPage{number: i + 1, hasText: utf8.RuneCountInString(text) >= ScanTextLimit}
		if i < len(images) {
			pages[i].image, pages[i].mime = images[i], "image/png"
		}
	}
	return pages, warnings
}

func readPDF(ctx context.Context, b []byte, t Tools) (extracted, error) {
	texts, err := t.PDFPages(ctx, b)
	if err != nil {
		return extracted{}, err
	}
	pages, warnings := laidOut(ctx, b, texts, t)
	units := make([]Unit, len(texts))
	for i, text := range texts {
		units[i] = Unit{Label: "page " + strconv.Itoa(i+1), Text: text, Pages: []int{i + 1}}
	}
	return extracted{format: FormatPDF, units: units, pages: pages, warnings: warnings}, nil
}

// officeFile lays a read office file out as pages and finds each unit's.
func officeFile(ctx context.Context, read extracted, b []byte, ext string, t Tools) extracted {
	pdf, err := t.ToPDF(ctx, b, ext)
	if err != nil {
		read.warnings = []string{"the file could not be laid out as pages: " + errorText(err)}
		return read
	}
	texts, err := t.PDFPages(ctx, pdf)
	if err != nil {
		read.warnings = []string{"the laid-out pages could not be read: " + errorText(err)}
		return read
	}
	read.pages, read.warnings = laidOut(ctx, pdf, texts, t)
	found := UnitPages(read.units, texts)
	for i := range read.units {
		read.units[i].Pages = found[i]
		if read.units[i].Pages == nil {
			read.units[i].Pages = []int{}
		}
	}
	return read
}

func markdownFormatting(text string) string {
	return fmt.Sprintf("Headings: %d; tables: %d; bold spans: %d; list items: %d.",
		len(mdHeading.FindAllString(text, -1)), len(mdTable.FindAllString(text, -1)), len(mdBold.FindAllString(text, -1)), len(mdList.FindAllString(text, -1)))
}

func extractFile(ctx context.Context, p string, b []byte, t Tools) (extracted, error) {
	ext := extOf(p)
	switch {
	case imageExts[ext]:
		fitted, mime, err := FitImage(b, MaxImageSide)
		if err != nil {
			return extracted{}, err
		}
		e := plain(FormatImage, []Unit{})
		e.pages = []extractedPage{{number: 1, image: fitted, mime: mime}}
		return e, nil
	case ext == "pdf":
		return readPDF(ctx, b, t)
	case ext == "docx":
		w, err := ReadDocx(b)
		if err != nil {
			return extracted{}, err
		}
		f := w.Formatting
		return officeFile(ctx, extracted{format: FormatDocx, units: w.Units, formatting: &f, comments: w.Comments, marks: w.Marks}, b, "docx", t), nil
	case ext == "pptx":
		u, err := ReadPptx(b)
		if err != nil {
			return extracted{}, err
		}
		return officeFile(ctx, plain(FormatSlides, u), b, "pptx", t), nil
	case ext == "xlsx" || ext == "xlsm":
		var warnings []string
		if HasUncachedFormulas(b) {
			if nb, err := t.RecalculateXlsx(ctx, b); err == nil {
				b = nb
			} else {
				warnings = append(warnings, "spreadsheet formulas could not be recalculated: "+errorText(err))
			}
		}
		s, err := ReadXlsx(b)
		if err != nil {
			return extracted{}, err
		}
		return extracted{format: FormatSheet, units: s.Units, formatting: s.Formatting, marks: s.Marks, warnings: warnings}, nil
	case ext == "eml":
		u, err := ReadEmail(b)
		if err != nil {
			return extracted{}, err
		}
		return plain(FormatEmail, u), nil
	case ext == "doc":
		text, err := t.DocText(ctx, b)
		if err != nil {
			return extracted{}, err
		}
		return officeFile(ctx, plain(FormatText, TextUnits(text, "lines", 60)), b, "doc", t), nil
	case textExts[ext]:
		text := string(b)
		body := text
		if ext == "html" || ext == "htm" {
			body = HTMLText(text)
		}
		e := plain(FormatText, TextUnits(body, "lines", 60))
		if ext == "md" {
			f := markdownFormatting(text)
			e.formatting = &f
		}
		return e, nil
	}
	return plain(FormatOther, []Unit{}), nil
}

// RubricFile is an input folder's rubric.json.
type RubricFile struct {
	Items []Item `json:"items"`
}

type source struct{ file, path, role, id string }

func listFiles(root string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && p == root {
				return fs.SkipDir
			}
			return err
		}
		if d.Type().IsRegular() {
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	sort.Strings(out)
	return out, err
}

func sources(input string) ([]source, error) {
	var out []source
	for _, r := range []struct{ folder, prefix, role, id string }{
		{"answer", "output", RoleAnswer, "a"},
		{"documents", "documents", RoleDocument, "d"},
	} {
		names, err := listFiles(filepath.Join(input, r.folder))
		if err != nil {
			return nil, err
		}
		for i, n := range names {
			out = append(out, source{filepath.Join(input, r.folder, filepath.FromSlash(n)), r.prefix + "/" + n, r.role, r.id + strconv.Itoa(i+1)})
		}
	}
	return out, nil
}

func storePage(s source, isImage bool, p extractedPage, output string) (Page, error) {
	if p.image == nil {
		return Page{Number: p.number, HasText: p.hasText}, nil
	}
	ext := "png"
	if p.mime == "image/jpeg" {
		ext = "jpg"
	}
	rel := "images/" + s.id + "-" + strconv.Itoa(p.number) + "." + ext
	if err := os.WriteFile(filepath.Join(output, filepath.FromSlash(rel)), p.image, 0o644); err != nil {
		return Page{}, err
	}
	label := s.path
	if !isImage {
		label += " page " + strconv.Itoa(p.number)
	}
	return Page{Number: p.number, Image: &Render{Label: label, Path: rel, MimeType: p.mime}, HasText: p.hasText}, nil
}

// IngestOptions shape an ingest.
type IngestOptions struct {
	ID    string
	Tools Tools
}

// Ingest turns an input folder (request.md, rubric.json, documents/,
// answer/) into a case folder: case.json and the images it names.
func Ingest(ctx context.Context, input, output string, o IngestOptions) (Case, error) {
	t := o.Tools
	if t == nil {
		t = SystemTools{}
	}
	id := o.ID
	if id == "" {
		id = filepath.Base(filepath.Clean(input))
	}
	req, err := os.ReadFile(filepath.Join(input, "request.md"))
	if err != nil {
		return Case{}, err
	}
	rb, err := os.ReadFile(filepath.Join(input, "rubric.json"))
	if err != nil {
		return Case{}, err
	}
	var rubric RubricFile
	if err := json.Unmarshal(rb, &rubric); err != nil {
		return Case{}, fmt.Errorf("rubric.json: %w", err)
	}
	if len(rubric.Items) == 0 {
		return Case{}, errors.New("rubric.json has no items")
	}
	if err := os.MkdirAll(filepath.Join(output, "images"), 0o755); err != nil {
		return Case{}, err
	}
	srcs, err := sources(input)
	if err != nil {
		return Case{}, err
	}
	var files []File
	for _, s := range srcs {
		b, err := os.ReadFile(s.file)
		if err != nil {
			return Case{}, err
		}
		e, xerr := extractFile(ctx, s.path, b, t)
		f := File{ID: s.id, Path: s.path, Role: s.role, Pages: []Page{}, Warnings: []string{}}
		if xerr != nil {
			msg := errorText(xerr)
			f.Format, f.Units, f.Error = FormatOther, []Unit{}, &msg
		} else {
			f.Format, f.Units, f.Formatting, f.Comments, f.Marks = e.format, e.units, e.formatting, e.comments, e.marks
			if e.warnings != nil {
				f.Warnings = e.warnings
			}
			for _, p := range e.pages {
				pg, err := storePage(s, e.format == FormatImage, p, output)
				if err != nil {
					return Case{}, err
				}
				f.Pages = append(f.Pages, pg)
			}
		}
		if f.Units == nil {
			f.Units = []Unit{}
		}
		f.Words = unitWords(f.Units)
		files = append(files, f)
	}
	if files == nil {
		files = []File{}
	}
	c := Case{Domain: Name, Schema: CaseSchema, ID: id, Request: string(req), Items: rubric.Items, Files: files, Rendering: Rendering{PageSide: MaxImageSide, Programs: t.Versions(ctx)}}
	if err := c.CheckCase(); err != nil {
		return Case{}, err
	}
	b, err := harness.MarshalJSON(c)
	if err != nil {
		return Case{}, err
	}
	return c, os.WriteFile(filepath.Join(output, "case.json"), append(indentOne(b), '\n'), 0o644)
}

func indentOne(b []byte) []byte {
	var out bytes.Buffer
	if json.Indent(&out, b, "", " ") != nil {
		return b
	}
	return out.Bytes()
}
