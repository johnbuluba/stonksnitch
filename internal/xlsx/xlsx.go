// Package xlsx reads the cells of an Excel workbook as text. It reads
// values only: no styles, no formulas, no dates (a date cell is the number
// Excel stores).
package xlsx

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
)

// DefaultLimit is how many bytes a workbook may unpack to.
const DefaultLimit = 96 << 20

const (
	maxRows    = 1 << 20
	maxColumns = 1 << 14
	// maxCells is how many rows, cells and texts a workbook may be read
	// into, empty ones included: a file of a few bytes can name a cell in
	// the last column of the last row.
	maxCells = 3 << 20
)

// Book is an opened workbook.
type Book struct {
	parts  map[string]*zip.File
	names  []string
	target map[string]string // sheet name -> part
	shared []string
	limit  int64
	cells  int // how many more may be read
}

// Open reads a workbook that unpacks to at most DefaultLimit bytes.
func Open(content []byte) (*Book, error) { return OpenLimit(content, DefaultLimit) }

// OpenLimit reads a workbook that unpacks to at most limit bytes.
func OpenLimit(content []byte, limit int64) (*Book, error) {
	z, err := zip.NewReader(bytes.NewReader(content), int64(len(content)))
	if err != nil {
		return nil, fmt.Errorf("xlsx: not a workbook: %w", err)
	}
	b := &Book{parts: map[string]*zip.File{}, target: map[string]string{}, limit: limit, cells: maxCells}
	// Reading a part fails once it gives more than it declares here.
	var total uint64
	for _, f := range z.File {
		b.parts[strings.TrimPrefix(f.Name, "/")] = f
		if total += f.UncompressedSize64; f.UncompressedSize64 > uint64(limit) || total > uint64(limit) {
			return nil, fmt.Errorf("xlsx: the workbook is too large: it unpacks to more than %d bytes", limit)
		}
	}
	rels := map[string]string{}
	if err := b.walk("xl/_rels/workbook.xml.rels", func(d *xml.Decoder, el xml.StartElement) error {
		if el.Name.Local == "Relationship" {
			rels[attr(el, "Id")] = attr(el, "Target")
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := b.walk("xl/workbook.xml", func(d *xml.Decoder, el xml.StartElement) error {
		if el.Name.Local != "sheet" {
			return nil
		}
		name, target := attr(el, "name"), rels[attr(el, "id")]
		if strings.HasPrefix(target, "/") {
			target = strings.TrimPrefix(target, "/")
		} else {
			target = path.Join("xl", target)
		}
		b.names = append(b.names, name)
		b.target[name] = target
		return nil
	}); err != nil {
		return nil, err
	}
	if len(b.names) == 0 {
		return nil, errors.New("xlsx: the workbook has no sheets")
	}
	if _, ok := b.parts["xl/sharedStrings.xml"]; ok {
		if err := b.walk("xl/sharedStrings.xml", func(d *xml.Decoder, el xml.StartElement) error {
			if el.Name.Local != "si" {
				return nil
			}
			if err := b.spend(1); err != nil {
				return err
			}
			text, err := richText(d)
			b.shared = append(b.shared, text)
			return err
		}); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// Sheets returns the sheet names in the workbook's order.
func (b *Book) Sheets() []string { return append([]string(nil), b.names...) }

// Has reports whether the workbook has a sheet of that name.
func (b *Book) Has(name string) bool { _, ok := b.target[name]; return ok }

// Rows returns a sheet's cells as text, row by row. A row is as long as
// its last filled cell; cells and rows that are not in the file are empty.
func (b *Book) Rows(name string) ([][]string, error) {
	part, ok := b.target[name]
	if !ok {
		return nil, fmt.Errorf("xlsx: there is no sheet %q", name)
	}
	rows := [][]string{}
	err := b.walk(part, func(d *xml.Decoder, el xml.StartElement) error {
		if el.Name.Local != "row" {
			return nil
		}
		at := len(rows)
		if text := attr(el, "r"); text != "" {
			n, err := strconv.Atoi(text)
			if err != nil || n < 1 {
				return fmt.Errorf("row %q is not a row number", text)
			}
			at = n - 1
		}
		if at < len(rows) {
			return fmt.Errorf("row %d comes twice or out of order", at+1)
		}
		if at >= maxRows {
			return fmt.Errorf("row %d is beyond the last row a sheet can have", at+1)
		}
		if err := b.spend(at - len(rows) + 1); err != nil {
			return err
		}
		for len(rows) < at {
			rows = append(rows, []string{})
		}
		row, err := b.row(d)
		rows = append(rows, row)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("xlsx: sheet %q: %w", name, err)
	}
	return rows, nil
}

// row reads the cells up to the end of the row element.
func (b *Book) row(d *xml.Decoder) ([]string, error) {
	row := []string{}
	for {
		tok, err := d.Token()
		if err != nil {
			return row, err
		}
		switch el := tok.(type) {
		case xml.EndElement:
			if el.Name.Local == "row" {
				return row, nil
			}
		case xml.StartElement:
			if el.Name.Local != "c" {
				continue
			}
			col := len(row)
			if ref := attr(el, "r"); ref != "" {
				if col, err = column(ref); err != nil {
					return row, err
				}
			}
			value, err := b.cell(d, attr(el, "t"))
			if err != nil {
				return row, err
			}
			if value == "" {
				continue
			}
			if col >= len(row) {
				if err := b.spend(col + 1 - len(row)); err != nil {
					return row, err
				}
				row = append(row, make([]string, col+1-len(row))...)
			}
			row[col] = value
		}
	}
}

// cell reads one cell's value up to the end of its element.
func (b *Book) cell(d *xml.Decoder, kind string) (string, error) {
	value := ""
	for {
		tok, err := d.Token()
		if err != nil {
			return "", err
		}
		switch el := tok.(type) {
		case xml.EndElement:
			if el.Name.Local != "c" {
				continue
			}
			if kind == "s" && value != "" {
				n, err := strconv.Atoi(value)
				if err != nil || n < 0 || n >= len(b.shared) {
					return "", fmt.Errorf("shared string %q does not exist", value)
				}
				return b.shared[n], nil
			}
			return value, nil
		case xml.StartElement:
			switch el.Name.Local {
			case "v":
				if value, err = text(d); err != nil {
					return "", err
				}
			case "is":
				if value, err = richText(d); err != nil {
					return "", err
				}
			}
		}
	}
}

// spend takes n rows, cells or texts from what the workbook may still be
// read into.
func (b *Book) spend(n int) error {
	if b.cells -= n; b.cells < 0 {
		return fmt.Errorf("too many cells: a workbook is read up to %d", maxCells)
	}
	return nil
}

// column turns a cell reference (AB12) into the index of its column.
func column(ref string) (int, error) {
	n := 0
	for i := 0; i < len(ref) && ref[i] >= 'A' && ref[i] <= 'Z'; i++ {
		n = n*26 + int(ref[i]-'A') + 1
		if n > maxColumns {
			break
		}
	}
	if n < 1 || n > maxColumns {
		return 0, fmt.Errorf("cell %q is not a cell reference", ref)
	}
	return n - 1, nil
}

func attr(el xml.StartElement, name string) string {
	for _, a := range el.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// text reads character data up to the end of the current element.
func text(d *xml.Decoder) (string, error) {
	var b strings.Builder
	for depth := 1; depth > 0; {
		tok, err := d.Token()
		if err != nil {
			return "", err
		}
		switch el := tok.(type) {
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 1 {
				b.Write(el)
			}
		}
	}
	return b.String(), nil
}

// richText joins the text runs of a string item, without the phonetic
// guides, up to the end of the current element.
func richText(d *xml.Decoder) (string, error) {
	var b strings.Builder
	for depth := 1; depth > 0; {
		tok, err := d.Token()
		if err != nil {
			return "", err
		}
		switch el := tok.(type) {
		case xml.StartElement:
			switch el.Name.Local {
			case "t":
				run, err := text(d)
				if err != nil {
					return "", err
				}
				b.WriteString(run)
			case "rPh":
				if err := d.Skip(); err != nil {
					return "", err
				}
			default:
				depth++
			}
		case xml.EndElement:
			depth--
		}
	}
	return b.String(), nil
}

// walk calls each for every element of a part. each may read on from the
// decoder, up to the end of the element it was given.
func (b *Book) walk(part string, each func(d *xml.Decoder, el xml.StartElement) error) error {
	f, ok := b.parts[part]
	if !ok {
		return fmt.Errorf("xlsx: not a workbook: %s is missing", part)
	}
	r, err := f.Open()
	if err != nil {
		return fmt.Errorf("xlsx: %s: %w", part, err)
	}
	defer func() { _ = r.Close() }()
	// The sizes a zip file declares are not to be trusted.
	d := xml.NewDecoder(io.LimitReader(r, b.limit))
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("xlsx: %s: %w", part, err)
		}
		if el, ok := tok.(xml.StartElement); ok {
			if err := each(d, el); err != nil {
				return fmt.Errorf("xlsx: %s: %w", part, err)
			}
		}
	}
}
