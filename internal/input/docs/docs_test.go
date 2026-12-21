package docs

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, body := range files {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

const wordNS = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"`

func TestDocx(t *testing.T) {
	doc := `<w:document ` + wordNS + `><w:body>
<w:p><w:r><w:t>First paragraph.</w:t></w:r></w:p>
<w:p><w:r><w:t xml:space="preserve">Second </w:t></w:r><w:ins><w:r><w:t>added</w:t></w:r></w:ins></w:p>
</w:body></w:document>`
	text, err := Text(context.Background(), "memo.docx", zipOf(t, map[string]string{"word/document.xml": doc}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "First paragraph.") || !strings.Contains(text, "added") {
		t.Fatalf("%q", text)
	}
}

func TestExampleDocx(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "flow", "examples", "grade-memo", "memos", "move-to-annual.docx"))
	if err != nil {
		t.Fatal(err)
	}
	text, err := Text(context.Background(), "move-to-annual.docx", b)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Recommendation. Launch the annual plan") {
		t.Fatalf("%q", text)
	}
}

func TestEmailAndErrors(t *testing.T) {
	raw := "From: a@example.com\r\nSubject: Hello\r\nContent-Type: text/plain\r\n\r\nThe body.\r\n"
	text, err := Text(context.Background(), "m.eml", []byte(raw))
	if err != nil || !strings.Contains(text, "The body.") || !strings.Contains(text, "Hello") {
		t.Fatalf("%q %v", text, err)
	}
	if _, err := Text(context.Background(), "x.txt", nil); err == nil {
		t.Fatal("a text file read as a document")
	}
	if !Is("A.PDF") || Is("a.png") {
		t.Fatal("Is")
	}
}

func TestPDF(t *testing.T) {
	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("no pdftotext")
	}
	// A one-page PDF saying "Hello PDF".
	pdf := "%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj\n3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 300 100]/Contents 4 0 R/Resources<</Font<</F1 5 0 R>>>>>>endobj\n4 0 obj<</Length 44>>stream\nBT /F1 18 Tf 20 40 Td (Hello PDF) Tj ET\nendstream endobj\n5 0 obj<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>endobj\ntrailer<</Root 1 0 R>>\n%%EOF\n"
	text, err := Text(context.Background(), "a.pdf", []byte(pdf))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Hello PDF") {
		t.Fatalf("%q", text)
	}
}

func TestReadDocx(t *testing.T) {
	doc := `<w:document ` + wordNS + `><w:body>
<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Title</w:t></w:r></w:p>
<w:p><w:r><w:t xml:space="preserve">Rent is </w:t></w:r><w:del w:id="1"><w:r><w:delText>$2,000</w:delText></w:r></w:del><w:ins w:id="2"><w:r><w:t>$2,400</w:t></w:r></w:ins></w:p>
<w:p><w:commentRangeStart w:id="0"/><w:r><w:rPr><w:b/></w:rPr><w:t>Bold words</w:t></w:r><w:commentRangeEnd w:id="0"/></w:p>
<w:tbl><w:tr><w:tc><w:p><w:r><w:t>a</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>b</w:t></w:r></w:p></w:tc></w:tr></w:tbl>
</w:body></w:document>`
	comments := `<w:comments ` + wordNS + `><w:comment w:id="0" w:author="Ann"><w:p><w:r><w:t>Check this</w:t></w:r></w:p></w:comment></w:comments>`
	w, err := ReadDocx(zipOf(t, map[string]string{"word/document.xml": doc, "word/comments.xml": comments}))
	if err != nil {
		t.Fatal(err)
	}
	text := w.Units[0].Text
	for _, want := range []string{"P1 [Heading1]: Title", "- Rent is $2,000", "+ Rent is $2,400", "TABLE 1:", "  row 1: a | b", `[Comment #0 by Ann on "Bold words"]: Check this`} {
		if !strings.Contains(text, want) {
			t.Errorf("docx text lacks %q:\n%s", want, text)
		}
	}
	if w.Marks != 3 || !strings.Contains(w.Formatting, "bold_runs=1") || len(w.Comments) != 1 {
		t.Fatalf("marks %d formatting %s", w.Marks, w.Formatting)
	}
}

func TestReadXlsx(t *testing.T) {
	ns := `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`
	x := zipOf(t, map[string]string{
		"xl/workbook.xml":            `<workbook ` + ns + `><sheets><sheet name="Costs" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/sharedStrings.xml":       `<sst ` + ns + `><si><t>Item</t></si></sst>`,
		"xl/worksheets/sheet1.xml":   `<worksheet ` + ns + `><sheetData><row r="1"><c r="A1" t="s"><v>0</v></c><c r="C1"><v>5</v></c></row><row r="2"><c r="A2"><f>1/0</f><v>#DIV/0!</v></c></row></sheetData></worksheet>`,
	})
	s, err := ReadXlsx(x)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Units) != 1 || !strings.HasPrefix(s.Units[0].Label, "sheet Costs") || !strings.Contains(s.Units[0].Text, "row 1: Item |  | 5") || s.Marks != 1 {
		t.Fatalf("sheet %+v", s)
	}
	if HasUncachedFormulas(x) {
		t.Fatal("every formula has a value")
	}
}

func TestReadEmail(t *testing.T) {
	raw := "From: Ann <ann@example.com>\r\nTo: bob@example.com\r\nSubject: =?utf-8?q?Caf=C3=A9?=\r\nContent-Type: multipart/mixed; boundary=XX\r\n\r\n--XX\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\nHello =E2=80=94 world\r\n--XX\r\nContent-Type: application/pdf; name=a.pdf\r\nContent-Disposition: attachment; filename=a.pdf\r\n\r\nxx\r\n--XX--\r\n"
	u, err := ReadEmail([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Subject: Café", "Hello — world", "[attachment: a.pdf]"} {
		if !strings.Contains(u[0].Text, want) {
			t.Errorf("email lacks %q: %s", want, u[0].Text)
		}
	}
}
