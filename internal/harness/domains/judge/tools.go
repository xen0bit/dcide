package judge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // decoders for fitting images
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // webp images
)

// MaxImageSide is the longest image side ingest keeps.
const MaxImageSide = 1568

// MaxPages is the most pages of one file that get an image.
const MaxPages = 300

// ScanTextLimit: a page with less text than this has no usable text layer.
const ScanTextLimit = 40

// Tools are the programs ingest needs beyond Go: Poppler for PDF text and
// page images, LibreOffice for office files laid out as pages. A tool that is
// missing leaves out what it would add, with a warning.
type Tools interface {
	// PDFPages is each page's text.
	PDFPages(ctx context.Context, pdf []byte) ([]string, error)
	// RenderPages are PNGs of the first maxPages pages, no side over maxSide.
	RenderPages(ctx context.Context, pdf []byte, maxSide, maxPages int) ([][]byte, error)
	// ToPDF lays out an office file (by extension) as a PDF.
	ToPDF(ctx context.Context, file []byte, ext string) ([]byte, error)
	// DocText is a legacy .doc file's text.
	DocText(ctx context.Context, doc []byte) (string, error)
	// RecalculateXlsx fills in uncached formula values.
	RecalculateXlsx(ctx context.Context, xlsx []byte) ([]byte, error)
	// Versions are the version of each program, for the case's record.
	Versions(ctx context.Context) map[string]string
}

// SystemTools are the installed programs: pdftotext, pdftoppm, soffice.
type SystemTools struct {
	// OfficeTimeout bounds one LibreOffice conversion; 3 minutes when 0.
	OfficeTimeout time.Duration
}

func inTemp(work func(dir string) error) error {
	dir, err := os.MkdirTemp("", "dcide-ingest-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	return work(dir)
}

func runTool(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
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

// PDFPages runs pdftotext once and splits its pages at form feeds.
func (SystemTools) PDFPages(ctx context.Context, pdf []byte) ([]string, error) {
	var pages []string
	err := inTemp(func(dir string) error {
		if err := os.WriteFile(filepath.Join(dir, "in.pdf"), pdf, 0o600); err != nil {
			return err
		}
		out, err := runTool(ctx, dir, "pdftotext", "-enc", "UTF-8", "in.pdf", "-")
		if err != nil {
			return err
		}
		parts := strings.Split(string(out), "\f")
		if len(parts) > 0 && strings.TrimSpace(parts[len(parts)-1]) == "" {
			parts = parts[:len(parts)-1]
		}
		for _, p := range parts {
			pages = append(pages, strings.TrimSpace(p))
		}
		return nil
	})
	return pages, err
}

var pageName = regexp.MustCompile(`^page-(\d+)\.png$`)

// RenderPages runs pdftoppm.
func (SystemTools) RenderPages(ctx context.Context, pdf []byte, maxSide, maxPages int) ([][]byte, error) {
	var out [][]byte
	err := inTemp(func(dir string) error {
		if err := os.WriteFile(filepath.Join(dir, "in.pdf"), pdf, 0o600); err != nil {
			return err
		}
		if _, err := runTool(ctx, dir, "pdftoppm", "-png", "-scale-to", strconv.Itoa(maxSide), "-l", strconv.Itoa(maxPages), "in.pdf", "page"); err != nil {
			return err
		}
		ents, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		type page struct {
			name string
			n    int
		}
		var pages []page
		for _, e := range ents {
			if m := pageName.FindStringSubmatch(e.Name()); m != nil {
				n, _ := strconv.Atoi(m[1])
				pages = append(pages, page{e.Name(), n})
			}
		}
		sort.Slice(pages, func(i, j int) bool { return pages[i].n < pages[j].n })
		for _, p := range pages {
			b, err := os.ReadFile(filepath.Join(dir, p.name))
			if err != nil {
				return err
			}
			out = append(out, b)
		}
		return nil
	})
	return out, err
}

func (t SystemTools) office(ctx context.Context, file []byte, ext, target string) ([]byte, error) {
	timeout := t.OfficeTimeout
	if timeout == 0 {
		timeout = 3 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var out []byte
	err := inTemp(func(dir string) error {
		if err := os.WriteFile(filepath.Join(dir, "in."+ext), file, 0o600); err != nil {
			return err
		}
		profile := "-env:UserInstallation=file://" + filepath.ToSlash(filepath.Join(dir, "profile"))
		_, runErr := runTool(ctx, dir, "soffice", profile, "--headless", "--convert-to", target, "--outdir", filepath.Join(dir, "out"), "in."+ext)
		b, err := os.ReadFile(filepath.Join(dir, "out", "in."+strings.SplitN(target, ":", 2)[0]))
		if err != nil {
			if runErr != nil {
				return runErr
			}
			return errors.New("LibreOffice could not convert the file: it wrote no output")
		}
		out = b
		return nil
	})
	return out, err
}

// ToPDF converts with LibreOffice.
func (t SystemTools) ToPDF(ctx context.Context, file []byte, ext string) ([]byte, error) {
	return t.office(ctx, file, ext, "pdf")
}

// DocText converts a .doc to text with LibreOffice.
func (t SystemTools) DocText(ctx context.Context, doc []byte) (string, error) {
	b, err := t.office(ctx, doc, "doc", "txt:Text")
	return string(b), err
}

// RecalculateXlsx round-trips a workbook through LibreOffice Calc.
func (t SystemTools) RecalculateXlsx(ctx context.Context, xlsx []byte) ([]byte, error) {
	return t.office(ctx, xlsx, "xlsx", "xlsx")
}

// Versions are the first line each program prints for its version.
func (SystemTools) Versions(ctx context.Context) map[string]string {
	out := map[string]string{}
	for _, p := range [][2]string{{"pdftoppm", "-v"}, {"pdftotext", "-v"}, {"soffice", "--version"}} {
		cmd := exec.CommandContext(ctx, p[0], p[1])
		b, err := cmd.CombinedOutput()
		if err != nil && len(b) == 0 {
			out[p[0]] = "not installed"
			continue
		}
		line := ""
		for _, l := range strings.Split(string(b), "\n") {
			if strings.TrimSpace(l) != "" {
				line = strings.TrimSpace(l)
				break
			}
		}
		out[p[0]] = line
	}
	return out
}

// FitImage is an image with no side over maxSide: a PNG or JPEG that fits
// is kept as it is; anything else becomes a PNG, scaled down when too big.
func FitImage(b []byte, maxSide int) ([]byte, string, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, "", err
	}
	fits := cfg.Width <= maxSide && cfg.Height <= maxSide
	if fits && format == "png" {
		return b, "image/png", nil
	}
	if fits && format == "jpeg" {
		return b, "image/jpeg", nil
	}
	img, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, "", err
	}
	w, h := cfg.Width, cfg.Height
	if !fits {
		if w >= h {
			h, w = max(1, h*maxSide/w), maxSide
		} else {
			w, h = max(1, w*maxSide/h), maxSide
		}
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, img.Bounds(), draw.Over, nil)
		img = dst
	}
	var out bytes.Buffer
	if format == "jpeg" {
		if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 90}); err != nil {
			return nil, "", err
		}
		return out.Bytes(), "image/jpeg", nil
	}
	if err := png.Encode(&out, img); err != nil {
		return nil, "", err
	}
	return out.Bytes(), "image/png", nil
}
