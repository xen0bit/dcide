// Package judge is the rubric-judge domain: it grades a saved answer to a
// task against the task's rubric. The model gathers what it needs from the
// answer and the task's documents one step at a time, then answers the
// judge's questions about each rubric item.
package judge

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/xen0bit/dcide/internal/harness"
)

// CaseSchema is the version of case.json this code reads.
const CaseSchema = 2

// Unit is one readable part of a file: a PDF page, a group of paragraphs,
// a sheet's rows, an email.
type Unit struct {
	Label string `json:"label"`
	Text  string `json:"text"`
	// Pages are the file's pages that hold the unit's text.
	Pages []int `json:"pages"`
}

// Render is an image stored next to the case.
type Render struct {
	Label    string `json:"label"`
	Path     string `json:"path"`
	MimeType string `json:"mimeType"`
}

// Page is one page of a file as laid out.
type Page struct {
	Number  int     `json:"number"`
	Image   *Render `json:"image"`
	HasText bool    `json:"hasText"`
}

// File formats.
const (
	FormatText   = "text"
	FormatPDF    = "pdf"
	FormatDocx   = "docx"
	FormatSheet  = "sheet"
	FormatEmail  = "email"
	FormatSlides = "slides"
	FormatImage  = "image"
	FormatOther  = "other"
)

// Roles of a file.
const (
	RoleAnswer   = "answer"
	RoleDocument = "document"
)

// File is one file of a case.
type File struct {
	ID         string   `json:"id"`
	Path       string   `json:"path"`
	Role       string   `json:"role"`
	Format     string   `json:"format"`
	Units      []Unit   `json:"units"`
	Words      int      `json:"words"`
	Pages      []Page   `json:"pages"`
	Formatting *string  `json:"formatting"`
	Comments   []string `json:"comments,omitempty"`
	Marks      int      `json:"marks"`
	Error      *string  `json:"error"`
	Warnings   []string `json:"warnings"`
}

// Rendering is how ingest made the page images.
type Rendering struct {
	PageSide int               `json:"pageSide"`
	Programs map[string]string `json:"programs"`
}

// Check parts.
const (
	PartText       = "text"
	PartComments   = "comments"
	PartFormatting = "formatting"
)

// Check is one atomic yes-or-no sub-check of a rubric item.
type Check struct {
	ID           string   `json:"id"`
	Instructions string   `json:"instructions"`
	Yes          string   `json:"yes"`
	No           string   `json:"no"`
	Files        []string `json:"files,omitempty"`
	Part         string   `json:"part,omitempty"`
}

// Item is one rubric item.
type Item struct {
	ID       string        `json:"id"`
	Category *string       `json:"category"`
	Text     string        `json:"text"`
	Checks   []Check       `json:"checks,omitempty"`
	Rule     *harness.Rule `json:"rule,omitempty"`
}

// CheckItem reports an item whose checks or rule are wrong.
func (it Item) CheckItem() error {
	if it.Checks == nil {
		if it.Rule != nil {
			return fmt.Errorf("item %s has a rule but no checks", it.ID)
		}
		return nil
	}
	ids := map[string]bool{}
	for _, c := range it.Checks {
		if c.ID == "" || c.Instructions == "" || c.Yes == "" || c.No == "" {
			return fmt.Errorf("item %s: a check has an id, instructions, yes and no", it.ID)
		}
		switch c.Part {
		case "", PartText, PartComments, PartFormatting:
		default:
			return fmt.Errorf("item %s check %s: a part is text, comments or formatting, not %q", it.ID, c.ID, c.Part)
		}
		if ids[c.ID] {
			return fmt.Errorf("item %s: two checks share the id %s", it.ID, c.ID)
		}
		ids[c.ID] = true
	}
	if it.Rule != nil {
		if err := it.Rule.Check(ids); err != nil {
			return fmt.Errorf("item %s: %w", it.ID, err)
		}
	}
	return nil
}

// Case is one answer to one task.
type Case struct {
	// Domain names the domain, so a folder of cases says what it is.
	Domain    string    `json:"domain,omitempty"`
	Schema    int       `json:"schema"`
	ID        string    `json:"id"`
	Request   string    `json:"request"`
	Items     []Item    `json:"items"`
	Files     []File    `json:"files"`
	Rendering Rendering `json:"rendering"`
}

// CheckCase reports what is wrong with a case.
func (c Case) CheckCase() error {
	if c.Schema != CaseSchema {
		return fmt.Errorf("case.json has schema %d, and this code reads schema %d; ingest the input folder again", c.Schema, CaseSchema)
	}
	if len(c.Items) == 0 {
		return errors.New("a case has at least one rubric item")
	}
	for _, it := range c.Items {
		if err := it.CheckItem(); err != nil {
			return err
		}
	}
	return nil
}

// Folder is a case as its folder gives it.
type Folder struct {
	Dir  string
	Case Case
}

// Image loads one of the case's images.
func (f Folder) Image(r Render) (harness.Image, error) {
	b, err := os.ReadFile(filepath.Join(f.Dir, filepath.FromSlash(r.Path)))
	if err != nil {
		return harness.Image{}, err
	}
	return harness.Image{Label: r.Label, MimeType: r.MimeType, Data: b}, nil
}

// LoadCase reads a case folder.
func LoadCase(dir string) (Folder, error) {
	b, err := os.ReadFile(filepath.Join(dir, "case.json"))
	if err != nil {
		return Folder{}, err
	}
	var v struct {
		Schema any `json:"schema"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return Folder{}, fmt.Errorf("%s: %w", filepath.Join(dir, "case.json"), err)
	}
	var c Case
	if err := json.Unmarshal(b, &c); err != nil {
		return Folder{}, fmt.Errorf("%s: %w", filepath.Join(dir, "case.json"), err)
	}
	if err := c.CheckCase(); err != nil {
		return Folder{}, fmt.Errorf("%s: %w", dir, err)
	}
	for i := range c.Files {
		normalizeFile(&c.Files[i])
	}
	return Folder{Dir: dir, Case: c}, nil
}

func normalizeFile(f *File) {
	if f.Units == nil {
		f.Units = []Unit{}
	}
	if f.Pages == nil {
		f.Pages = []Page{}
	}
	if f.Warnings == nil {
		f.Warnings = []string{}
	}
	for i := range f.Units {
		if f.Units[i].Pages == nil {
			f.Units[i].Pages = []int{}
		}
	}
}

func dataURL(im harness.Image) string {
	return "data:" + im.MimeType + ";base64," + base64.StdEncoding.EncodeToString(im.Data)
}
