package xlsx_test

import (
	"archive/zip"
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/johnbuluba/stonksnitch/internal/xlsx"
	"github.com/johnbuluba/stonksnitch/internal/xlsx/xlsxtest"
)

func TestReadsSheetsByName(t *testing.T) {
	book, err := xlsx.Open(xlsxtest.Build(
		xlsxtest.Sheet{Name: "First", Rows: [][]string{{"a", "b"}, {"1"}}},
		xlsxtest.Sheet{Name: "Account Activity", Rows: [][]string{{"Date", "", "Amount <&>"}, {}, {"", "", "-0.01", "", "x"}}},
	))
	if err != nil {
		t.Fatal(err)
	}
	if got := book.Sheets(); !reflect.DeepEqual(got, []string{"First", "Account Activity"}) {
		t.Errorf("sheets %v", got)
	}
	rows, err := book.Rows("Account Activity")
	want := [][]string{{"Date", "", "Amount <&>"}, {}, {"", "", "-0.01", "", "x"}}
	if err != nil || !reflect.DeepEqual(rows, want) {
		t.Errorf("rows %q, %v", rows, err)
	}
	if _, err := book.Rows("Missing"); err == nil {
		t.Error("a missing sheet was read")
	}
}

// pack zips the given parts.
func pack(parts map[string]string) []byte {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for name, content := range parts {
		w, _ := z.Create(name)
		_, _ = w.Write([]byte(content))
	}
	_ = z.Close()
	return buf.Bytes()
}

func TestReadsNumbersInlineTextAndRichText(t *testing.T) {
	const ns = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`
	book, err := xlsx.Open(pack(map[string]string{
		"xl/workbook.xml":            `<workbook ` + ns + `><sheets><sheet name="S" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/sharedStrings.xml":       `<sst ` + ns + `><si><r><t>rich </t></r><r><t>text</t></r></si></sst>`,
		"xl/worksheets/sheet1.xml": `<worksheet ` + ns + `><sheetData><row r="2">
			<c r="B2"><v>44742</v></c><c r="C2" t="inlineStr"><is><t>inline</t></is></c><c r="D2" t="s"><v>0</v></c>
			<c r="AA2" t="str"><v>formula</v></c><c r="AB2"/></row></sheetData></worksheet>`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := book.Rows("S")
	if err != nil || len(rows) != 2 || len(rows[0]) != 0 {
		t.Fatalf("rows %q, %v", rows, err)
	}
	row := rows[1]
	if len(row) != 27 || row[0] != "" || row[1] != "44742" || row[2] != "inline" || row[3] != "rich text" || row[26] != "formula" {
		t.Errorf("row %q", row)
	}
}

func TestRefusesWhatIsNotAWorkbookOrTooLarge(t *testing.T) {
	if _, err := xlsx.Open([]byte("not a zip")); err == nil {
		t.Error("text was opened as a workbook")
	}
	if _, err := xlsx.Open(pack(map[string]string{"hello.txt": "x"})); err == nil {
		t.Error("a zip without a workbook was opened")
	}
	// A part that unpacks to more than the limit is not read into memory.
	huge := xlsxtest.Build(xlsxtest.Sheet{Name: "S", Rows: [][]string{{strings.Repeat("a", 4<<20)}}})
	if _, err := xlsx.OpenLimit(huge, 1<<20); err == nil || !strings.Contains(err.Error(), "large") {
		t.Errorf("an oversized workbook: %v", err)
	}
	bad := pack(map[string]string{
		"xl/workbook.xml":            `<workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="../../etc/passwd"/></Relationships>`,
	})
	if book, err := xlsx.Open(bad); err == nil {
		if _, err := book.Rows("S"); err == nil {
			t.Error("a sheet outside the workbook was read")
		}
	}
}

func sheetOf(data string) []byte {
	return pack(map[string]string{
		"xl/workbook.xml":            `<workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml":   `<worksheet><sheetData>` + data + `</sheetData></worksheet>`,
	})
}

func TestRefusesASmallFileThatUnfoldsIntoManyCells(t *testing.T) {
	// A cell in the last column makes its row sixteen thousand cells wide:
	// a few hundred such rows are a small file and a great deal of memory.
	var wide strings.Builder
	for r := 1; r <= 400; r++ {
		fmt.Fprintf(&wide, `<row r="%d"><c r="XFD%d"><v>1</v></c></row>`, r, r)
	}
	// The same without row and cell numbers, in rows of their own.
	many := strings.Repeat(`<row><c><v>1</v></c></row>`, 2<<20)
	for name, c := range map[string]struct{ data, want string }{
		"wide rows": {wide.String(), "too many cells"}, "rows without a number": {many, "beyond the last row"},
	} {
		data := c.data
		book, err := xlsx.Open(sheetOf(data))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := book.Rows("S"); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// What one sheet used is not there for the next.
	book, err := xlsx.Open(sheetOf(strings.Repeat(`<row><c><v>1</v></c></row>`, 1<<20)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := book.Rows("S"); err != nil {
		t.Fatal(err)
	}
	if _, err := book.Rows("S"); err == nil || !strings.Contains(err.Error(), "too many cells") {
		t.Errorf("read twice: %v", err)
	}
}
