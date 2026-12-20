package judge

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/harness/deciders"
	"github.com/xen0bit/dcide/internal/harness/runs"
)

// noTools are tools that are all missing, as on a machine without Poppler
// or LibreOffice.
type noTools struct{}

var errMissing = errors.New("not installed")

func (noTools) PDFPages(context.Context, []byte) ([]string, error) { return nil, errMissing }
func (noTools) RenderPages(context.Context, []byte, int, int) ([][]byte, error) {
	return nil, errMissing
}
func (noTools) ToPDF(context.Context, []byte, string) ([]byte, error)   { return nil, errMissing }
func (noTools) DocText(context.Context, []byte) (string, error)         { return "", errMissing }
func (noTools) RecalculateXlsx(context.Context, []byte) ([]byte, error) { return nil, errMissing }
func (noTools) Versions(context.Context) map[string]string              { return map[string]string{} }

func ingestExample(t *testing.T) (string, Case) {
	t.Helper()
	out := t.TempDir()
	c, err := Ingest(context.Background(), filepath.Join("examples", "inputs", "memo-summary"), out, IngestOptions{Tools: noTools{}})
	if err != nil {
		t.Fatal(err)
	}
	return out, c
}

// TestExampleCase keeps the embedded example case in step with its input
// folder; DCIDE_UPDATE=1 writes it again.
func TestExampleCase(t *testing.T) {
	out, c := ingestExample(t)
	if c.ID != "memo-summary" || len(c.Files) != 2 || c.Files[0].Role != RoleAnswer || c.Files[1].ID != "d1" {
		t.Fatalf("case %+v", c)
	}
	got, err := os.ReadFile(filepath.Join(out, "case.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join("examples", "cases", "memo-summary", "case.json")
	if os.Getenv("DCIDE_UPDATE") == "1" {
		if err := os.WriteFile(want, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w, err := os.ReadFile(want)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.ReplaceAll(w, []byte("\r\n"), []byte("\n")), got) {
		t.Fatalf("%s is out of date; run DCIDE_UPDATE=1 go test ./internal/harness/domains/judge/", want)
	}
	if _, err := LoadCase(filepath.Dir(want)); err != nil {
		t.Fatal(err)
	}
}

func judgeNamed(t *testing.T, name string) Judge {
	t.Helper()
	j, err := BuiltinJudge(name)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestBuiltinJudges(t *testing.T) {
	names := BuiltinJudges()
	if len(names) != 3 {
		t.Fatalf("judges %v", names)
	}
	for _, n := range names {
		j := judgeNamed(t, n)
		if j.Hash == "" || j.Definition.Name != n {
			t.Fatalf("%s: %+v", n, j)
		}
	}
	if _, err := ParseJudge([]byte(`{"name":"x","domain":"rubric-judge","extra":1}`)); err == nil {
		t.Fatal("an unknown field passed")
	}
}

func TestTerms(t *testing.T) {
	got := TermsIn(`Pay "the full deposit" of $2,400 within 60 days under Section 4.2 to Harbour Road Ltd.`)
	for _, want := range []string{"the full deposit", "$2,400", "60 days", "Section 4.2", "Harbour Road Ltd"} {
		if !contains(got, want) {
			t.Errorf("terms %q lack %q", got, want)
		}
	}
}

func TestMachineGathersThenChecks(t *testing.T) {
	_, c := ingestExample(t)
	j := judgeNamed(t, "general")
	m, err := NewMachine(j.Definition, Folder{Case: c})
	if err != nil {
		t.Fatal(err)
	}
	s, _ := m.Initial(context.Background())
	if len(s.Evidence) == 0 || !strings.HasPrefix(s.Evidence[0].Key, "read:a1:") {
		t.Fatalf("opened %+v", s.Evidence)
	}
	qs, err := m.Questions(s)
	if err != nil || len(qs) != 1 || qs[0].ID != harness.PickID {
		t.Fatalf("questions %v %v", qs, err)
	}
	// The document is offered to read, and stop is always there.
	keys := harness.PickKeys(qs[0].Question)
	var hasDoc, hasStop bool
	for _, k := range keys {
		hasDoc = hasDoc || strings.HasPrefix(k, "read:d1:")
		hasStop = hasStop || k == "stop:stop"
	}
	if !hasDoc || !hasStop {
		t.Fatalf("keys %v", keys)
	}
	v, err := m.View(context.Background(), s, 20000, 3)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(v.State)
	if !strings.Contains(string(b), `"rubric"`) || !strings.Contains(string(b), `"steps_taken"`) {
		t.Fatalf("view %s", b)
	}
	f := &deciders.Fake{Policy: deciders.Answering(0.8, func(ls []string) string { return ls[0] })}
	r, err := harness.Run[State](context.Background(), SharedOf(j), m, f, harness.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Ended != harness.Done || r.State.Checks == nil {
		t.Fatalf("ended %v checks %v (%s)", r.Ended, r.State.Checks, r.Error)
	}
	o := OutcomeOf(j.Definition, r.State)
	if len(o.Verdicts) != 4 {
		t.Fatalf("verdicts %v", o.Verdicts)
	}
}

func TestItemScopeAndSubChecks(t *testing.T) {
	dir, c := ingestExample(t)
	ctx := context.Background()
	f := &deciders.Fake{Policy: deciders.Answering(0.9, func(ls []string) string { return ls[len(ls)-1] })}
	res, err := Runner(judgeNamed(t, "general-by-item")).Run(ctx, dir, f, harness.CaseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var o Outcome
	if err := json.Unmarshal(res.Outcome, &o); err != nil || len(o.Verdicts) != len(c.Items) {
		t.Fatalf("outcome %s %v", res.Outcome, err)
	}
	// Sub-checks with a rule: any of two checks on the answer's text.
	c.Items[0].Checks = []Check{
		{ID: "rent", Instructions: "Does the answer state the rent?", Yes: "yes", No: "no"},
		{ID: "comments", Instructions: "Is there a comment?", Yes: "yes", No: "no", Part: PartComments},
	}
	var rule harness.Rule
	if err := json.Unmarshal([]byte(`{"any":["rent","comments"]}`), &rule); err != nil {
		t.Fatal(err)
	}
	c.Items[0].Rule = &rule
	b, _ := json.Marshal(c)
	if err := os.WriteFile(filepath.Join(dir, "case.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = Runner(judgeNamed(t, "general")).Run(ctx, dir, f, harness.CaseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	o = Outcome{}
	if err := json.Unmarshal(res.Outcome, &o); err != nil || o.Verdicts["1"] != 1 || o.Checks["1"]["rent"] < 0.5 {
		t.Fatalf("outcome %s %v", res.Outcome, err)
	}
}

func TestChunkUnits(t *testing.T) {
	u := []ChunkUnit{{"a", "aaaa"}, {"b", "bbbb"}, {"c", "cccc"}, {"d", "dddd"}}
	got := ChunkUnits(u, 8, 1)
	if len(got) != 3 || got[1][0].Source != "b" {
		t.Fatalf("chunks %v", got)
	}
	if n := len(ChunkUnits(u, 100, 1)); n != 1 {
		t.Fatalf("one chunk, not %d", n)
	}
}

func zipOf(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, body := range parts {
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

const wNS = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"`

func TestReadDocx(t *testing.T) {
	doc := `<w:document ` + wNS + `><w:body>
<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Title</w:t></w:r></w:p>
<w:p><w:r><w:t xml:space="preserve">Rent is </w:t></w:r><w:del w:id="1"><w:r><w:delText>$2,000</w:delText></w:r></w:del><w:ins w:id="2"><w:r><w:t>$2,400</w:t></w:r></w:ins></w:p>
<w:p><w:commentRangeStart w:id="0"/><w:r><w:rPr><w:b/></w:rPr><w:t>Bold words</w:t></w:r><w:commentRangeEnd w:id="0"/></w:p>
<w:tbl><w:tr><w:tc><w:p><w:r><w:t>a</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>b</w:t></w:r></w:p></w:tc></w:tr></w:tbl>
</w:body></w:document>`
	comments := `<w:comments ` + wNS + `><w:comment w:id="0" w:author="Ann"><w:p><w:r><w:t>Check this</w:t></w:r></w:p></w:comment></w:comments>`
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
	if len(s.Units) != 1 || s.Units[0].Label != "sheet Costs" || !strings.Contains(s.Units[0].Text, "row 1: Item |  | 5") || s.Marks != 1 {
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

func TestUnitPages(t *testing.T) {
	units := []Unit{{Text: "the quick brown fox jumps over the lazy dog"}, {Text: "short"}, {Text: "pack my box with five dozen liquor jugs now"}}
	pages := []string{"header the quick brown fox jumps over the lazy dog", "nothing here at all", "pack my box with five dozen liquor jugs now"}
	got := UnitPages(units, pages)
	if len(got[0]) != 1 || got[0][0] != 1 || len(got[2]) != 1 || got[2][0] != 3 || len(got[1]) != 3 {
		t.Fatalf("pages %v", got)
	}
}

func TestScore(t *testing.T) {
	ls := []Label{}
	if err := json.Unmarshal([]byte(`[{"id":"a","items":[{"id":"1","pass":true},{"id":"2","pass":false}]},{"id":"b","items":[{"id":"1","pass":true}]}]`), &ls); err != nil {
		t.Fatal(err)
	}
	r := Score(ls, map[string]map[string]float64{"a": {"1": 0.9, "2": 0.8}}, map[string]string{"a/1": "x"})
	if r.ValidAnswers != 1 || r.Items != 3 || r.ItemMetrics.FalsePasses != 1 || r.ByCategory["x"] != 1 || r.Invalid[0] != "b" {
		t.Fatalf("report %+v", r)
	}
	if !strings.Contains(r.Text(), "Invalid: b") {
		t.Fatal(r.Text())
	}
}

func TestScoreRun(t *testing.T) {
	dir, _ := ingestExample(t)
	root := t.TempDir()
	cases := filepath.Join(root, "cases")
	if err := os.MkdirAll(cases, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, filepath.Join(cases, "memo-summary")); err != nil {
		t.Fatal(err)
	}
	labels, _ := os.ReadFile(filepath.Join("examples", "inputs", "memo-summary", "labels.jsonl"))
	if err := os.WriteFile(filepath.Join(root, "labels.jsonl"), labels, 0o644); err != nil {
		t.Fatal(err)
	}
	setFile := filepath.Join(root, "set.json")
	if err := os.WriteFile(setFile, []byte(`{"name":"s","cases":"cases","ids":["memo-summary"],"labels":"labels.jsonl"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	set, err := runs.LoadSet(setFile)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(root, "run")
	f := &deciders.Fake{Policy: deciders.Answering(0.9, func(ls []string) string { return ls[len(ls)-1] })}
	if err := runs.RunCases(context.Background(), Runner(judgeNamed(t, "general")), set.Folders, f, runs.Options{Out: out, Concurrency: 1}); err != nil {
		t.Fatal(err)
	}
	rep, err := ScoreRun(out, set)
	if err != nil {
		t.Fatal(err)
	}
	if rep.ValidAnswers != 1 || rep.Items != 4 {
		t.Fatalf("report %+v", rep)
	}
	_, text, err := CompareRuns([]string{out, out}, set)
	if err != nil || !strings.Contains(text, "1 cases that every run answered") {
		t.Fatalf("%s %v", text, err)
	}
}
