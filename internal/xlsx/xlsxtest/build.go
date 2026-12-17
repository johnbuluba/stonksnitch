// Package xlsxtest builds small workbooks for tests.
package xlsxtest

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"strings"
)

// Sheet is one sheet of a workbook to build.
type Sheet struct {
	Name string
	Rows [][]string
}

func column(i int) string {
	name := ""
	for i >= 0 {
		name = string(rune('A'+i%26)) + name
		i = i/26 - 1
	}
	return name
}

func escape(text string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(text))
	return b.String()
}

// Build returns a workbook the way eToro writes one: prefixed XML names,
// texts in the shared-strings table, empty cells left out.
func Build(sheets ...Sheet) []byte {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	add := func(name, content string) {
		w, err := z.Create(name)
		if err != nil {
			panic(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			panic(err)
		}
	}
	const ns = `xmlns:x="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`
	var book, rels, shared strings.Builder
	index := map[string]int{}
	var texts []string
	for i, s := range sheets {
		fmt.Fprintf(&book, `<x:sheet name="%s" sheetId="%d" r:id="rId%d" />`, escape(s.Name), i+1, i+2)
		fmt.Fprintf(&rels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="/xl/worksheets/sheet%d.xml" />`, i+2, i+1)
		var data strings.Builder
		for r, row := range s.Rows {
			fmt.Fprintf(&data, `<x:row r="%d">`, r+1)
			for c, cell := range row {
				if cell == "" {
					continue
				}
				n, seen := index[cell]
				if !seen {
					n = len(texts)
					index[cell], texts = n, append(texts, cell)
				}
				fmt.Fprintf(&data, `<x:c r="%s%d" t="s"><x:v>%d</x:v></x:c>`, column(c), r+1, n)
			}
			data.WriteString(`</x:row>`)
		}
		add(fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1), `<?xml version="1.0" encoding="utf-8"?><x:worksheet `+ns+`><x:sheetData>`+data.String()+`</x:sheetData></x:worksheet>`)
	}
	for _, t := range texts {
		shared.WriteString(`<x:si><x:t>` + escape(t) + `</x:t></x:si>`)
	}
	add("xl/workbook.xml", `<?xml version="1.0" encoding="utf-8"?><x:workbook `+ns+`><x:sheets>`+book.String()+`</x:sheets></x:workbook>`)
	add("xl/_rels/workbook.xml.rels", `<?xml version="1.0" encoding="utf-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`+rels.String()+`</Relationships>`)
	add("xl/sharedStrings.xml", `<?xml version="1.0" encoding="utf-8"?><x:sst `+ns+`>`+shared.String()+`</x:sst>`)
	if err := z.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}
