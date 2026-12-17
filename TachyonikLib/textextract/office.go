// TachyonikLib
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// The text of Word documents (DOCX) and Excel workbooks (XLSX), so analysis
// rules, import routines and the AI read them as they read a CSV or a PDF
// (docs/plans/office-documents-as-text.md). Both are ZIP files of XML parts,
// read here with the standard library alone.
//
// The text form is a contract — a kept import rule's routine reads it — and
// only ever grows:
//
//   - Word: one line per paragraph, in document order, text boxes included;
//     a table row is one line, its cells separated by a tab (a cell's
//     paragraphs joined by a space); tracked insertions count, deletions do
//     not; headers, footers, footnotes, comments and images are left out.
//   - Excel: one CSV block (comma, RFC 4180 quoting) per sheet in workbook
//     order, each after a line "=== Sheet n: name ===" (" (hidden)" appended
//     for a hidden sheet), blocks separated by a blank line. Cells keep their
//     column; rows without a value are not written. Shared and inline strings
//     are resolved, formulas give their cached value, booleans TRUE/FALSE,
//     numbers as stored, cells with a date format ISO 8601.
//
// The input is a file someone uploaded: only the needed parts are opened, each
// through a 64 MiB limit whatever the ZIP's directory claims, a ZIP with more
// than 10,000 entries is not read, and the text is capped like a PDF's.
// encoding/xml neither loads external entities nor expands user-defined ones.

package textextract

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"strconv"
	"strings"
	"time"

	"tachyonik/lib/logger"
)

// The media types of the two formats.
const (
	MIMEDOCX = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	MIMEXLSX = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
)

const (
	// maxZipEntries: a ZIP with more entries is not read.
	maxZipEntries = 10000
	// maxPartBytes bounds what one XML part may decompress to.
	maxPartBytes = 64 << 20
)

// The WordprocessingML namespaces, transitional and strict.
var wordNamespaces = map[string]bool{
	"http://schemas.openxmlformats.org/wordprocessingml/2006/main": true,
	"http://purl.oclc.org/ooxml/wordprocessingml/main":             true,
}

const markupCompatibility = "http://schemas.openxmlformats.org/markup-compatibility/2006"

var zipSignature = []byte("PK\x03\x04")

// IsDocument reports whether text of this media type was extracted from the
// file rather than taken from its bytes: PDF, Word and Excel.
func IsDocument(mimeType string) bool {
	return mimeType == MIMEPDF || mimeType == MIMEDOCX || mimeType == MIMEXLSX
}

// NeedsWholeFile reports whether the start of a file is not enough to read
// its text: a PDF, or a ZIP (whose directory sits at its end) that may be a
// Word or Excel file. A caller that read only a prefix fetches the whole file.
func NeedsWholeFile(raw []byte) bool {
	return bytes.HasPrefix(raw, []byte("%PDF-")) || bytes.HasPrefix(raw, zipSignature)
}

// officeType returns MIMEDOCX or MIMEXLSX for a whole Word or Excel file, ""
// otherwise (another ZIP, or only the start of one).
func officeType(raw []byte) string {
	if !bytes.HasPrefix(raw, zipSignature) {
		return ""
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil || len(zr.File) > maxZipEntries {
		return ""
	}
	for _, f := range zr.File {
		switch f.Name {
		case "word/document.xml":
			return MIMEDOCX
		case "xl/workbook.xml":
			return MIMEXLSX
		}
	}
	return ""
}

// cappedText collects the text up to a limit; full says when it is reached.
type cappedText struct {
	b         strings.Builder
	max       int
	truncated bool
}

func (c *cappedText) Write(p []byte) (int, error) {
	if c.truncated {
		return len(p), nil
	}
	if room := c.max - c.b.Len(); len(p) > room {
		c.b.Write(p[:room])
		c.truncated = true
		return len(p), nil
	}
	c.b.Write(p)
	return len(p), nil
}

func (c *cappedText) full() bool { return c.truncated }

// partReader bounds a part's decompressed bytes and remembers when the bound
// was hit, so the caller keeps what it read instead of failing.
type partReader struct {
	r        io.Reader
	left     int64
	exceeded bool
}

func (p *partReader) Read(b []byte) (int, error) {
	if p.left <= 0 {
		p.exceeded = true
		return 0, io.EOF
	}
	if int64(len(b)) > p.left {
		b = b[:p.left]
	}
	n, err := p.r.Read(b)
	p.left -= int64(n)
	return n, err
}

// openPart opens a part of the ZIP through the limit, or returns nil when the
// part does not exist.
func openPart(files map[string]*zip.File, name string) (io.ReadCloser, *partReader, error) {
	f := files[name]
	if f == nil {
		return nil, nil, nil
	}
	rc, err := f.Open()
	if err != nil {
		return nil, nil, err
	}
	return rc, &partReader{r: rc, left: maxPartBytes}, nil
}

// endOfPart tells a decoder's error at the end of a part apart from a broken
// part: io.EOF ends it, and so does the limit (with a warning).
func endOfPart(err error, pr *partReader, name string) error {
	if errors.Is(err, io.EOF) {
		return nil
	}
	if pr.exceeded {
		logger.Warnf("textextract: part %s exceeds %d bytes — reading stops there", name, maxPartBytes)
		return nil
	}
	return err
}

// extractOffice returns the text of a Word or Excel file, at most maxText
// bytes. A malformed file must degrade to "no text", never crash the daemon.
func extractOffice(raw []byte, mimeType string, maxText int) (text string, err error) {
	defer func() {
		if r := recover(); r != nil {
			text = ""
			err = fmt.Errorf("office extraction panicked: %v", r)
		}
	}()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return "", fmt.Errorf("open zip: %w", err)
	}
	if len(zr.File) > maxZipEntries {
		return "", fmt.Errorf("zip has %d entries, more than %d", len(zr.File), maxZipEntries)
	}
	files := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		files[f.Name] = f
	}
	out := &cappedText{max: maxText}
	if mimeType == MIMEDOCX {
		err = docxText(files, out)
	} else {
		err = xlsxText(files, out)
	}
	if err != nil {
		return "", err
	}
	if out.truncated {
		logger.Warnf("textextract: document text exceeds the %d byte limit — truncating; rules match against the leading portion only", maxText)
	}
	return out.b.String(), nil
}

// ---- Word ----

// docFrame is an open paragraph, table row or table cell.
type docFrame struct {
	kind  string // "p", "tr" or "tc"
	text  strings.Builder
	parts []string // a cell's paragraphs, or a row's cells
}

func docxText(files map[string]*zip.File, out *cappedText) error {
	const name = "word/document.xml"
	rc, pr, err := openPart(files, name)
	if err != nil {
		return err
	}
	if rc == nil {
		return errors.New("no word/document.xml")
	}
	defer rc.Close()

	var stack []*docFrame
	inText := 0
	top := func(kind string) *docFrame {
		for i := len(stack) - 1; i >= 0; i-- {
			if stack[i].kind == kind {
				return stack[i]
			}
		}
		return nil
	}
	// deliver hands a finished paragraph or row to what encloses it: a cell
	// takes it as a part, otherwise it is a line of the text.
	deliver := func(s string) {
		if len(stack) > 0 && stack[len(stack)-1].kind == "tc" {
			cell := stack[len(stack)-1]
			s = strings.Join(strings.Fields(strings.NewReplacer("\t", " ", "\n", " ").Replace(s)), " ")
			if s != "" {
				cell.parts = append(cell.parts, s)
			}
			return
		}
		_, _ = io.WriteString(out, s+"\n")
	}

	dec := xml.NewDecoder(pr)
	for !out.full() {
		tok, err := dec.Token()
		if err != nil {
			return endOfPart(err, pr, name)
		}
		switch el := tok.(type) {
		case xml.StartElement:
			if el.Name.Space == markupCompatibility && el.Name.Local == "Fallback" {
				// The same content again, for older readers (text boxes as VML).
				if err := dec.Skip(); err != nil {
					return endOfPart(err, pr, name)
				}
				continue
			}
			if !wordNamespaces[el.Name.Space] {
				continue
			}
			switch el.Name.Local {
			case "p", "tr", "tc":
				stack = append(stack, &docFrame{kind: el.Name.Local})
			case "t":
				inText++
			case "tab":
				if p := top("p"); p != nil {
					p.text.WriteByte('\t')
				}
			case "br", "cr":
				if p := top("p"); p != nil {
					p.text.WriteByte('\n')
				}
			}
		case xml.EndElement:
			if !wordNamespaces[el.Name.Space] {
				continue
			}
			switch el.Name.Local {
			case "t":
				if inText > 0 {
					inText--
				}
			case "p", "tr", "tc":
				if len(stack) == 0 || stack[len(stack)-1].kind != el.Name.Local {
					continue
				}
				f := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				switch f.kind {
				case "p":
					deliver(f.text.String())
				case "tc":
					if row := top("tr"); row != nil {
						row.parts = append(row.parts, strings.Join(f.parts, " "))
					}
				case "tr":
					deliver(strings.Join(f.parts, "\t"))
				}
			}
		case xml.CharData:
			if inText > 0 {
				if p := top("p"); p != nil {
					p.text.Write(el)
				}
			}
		}
	}
	return nil
}

// ---- Excel ----

type xlsxSheet struct {
	name   string
	target string
	hidden bool
}

type xlsxStyles struct {
	dateStyle []bool // per cell format index (the c element's s attribute)
}

func xlsxText(files map[string]*zip.File, out *cappedText) error {
	sheets, date1904, err := xlsxWorkbook(files)
	if err != nil {
		return err
	}
	shared, err := xlsxSharedStrings(files)
	if err != nil {
		return err
	}
	styles, err := xlsxStyleTable(files)
	if err != nil {
		return err
	}
	for i, sh := range sheets {
		if out.full() {
			break
		}
		if files[sh.target] == nil {
			continue
		}
		if i > 0 {
			_, _ = io.WriteString(out, "\n")
		}
		marker := fmt.Sprintf("=== Sheet %d: %s ===", i+1, sh.name)
		if sh.hidden {
			marker = fmt.Sprintf("=== Sheet %d: %s (hidden) ===", i+1, sh.name)
		}
		_, _ = io.WriteString(out, marker+"\n")
		if err := xlsxSheetText(files, sh.target, shared, styles, date1904, out); err != nil {
			return err
		}
	}
	return nil
}

// xlsxWorkbook reads the sheets in workbook order and the date system.
func xlsxWorkbook(files map[string]*zip.File) ([]xlsxSheet, bool, error) {
	rels, err := xlsxRelationships(files, "xl/_rels/workbook.xml.rels", "xl")
	if err != nil {
		return nil, false, err
	}
	const name = "xl/workbook.xml"
	rc, pr, err := openPart(files, name)
	if err != nil || rc == nil {
		return nil, false, fmt.Errorf("open %s: %v", name, err)
	}
	defer rc.Close()
	var sheets []xlsxSheet
	date1904 := false
	dec := xml.NewDecoder(pr)
	for {
		tok, err := dec.Token()
		if err != nil {
			return sheets, date1904, endOfPart(err, pr, name)
		}
		el, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch el.Name.Local {
		case "workbookPr":
			v := xmlAttr(el, "date1904")
			date1904 = v == "1" || v == "true"
		case "sheet":
			id := ""
			for _, a := range el.Attr {
				if a.Name.Local == "id" && a.Name.Space != "" {
					id = a.Value
				}
			}
			state := xmlAttr(el, "state")
			sheets = append(sheets, xlsxSheet{
				name:   xmlAttr(el, "name"),
				target: rels[id],
				hidden: state == "hidden" || state == "veryHidden",
			})
		}
	}
}

// xlsxRelationships maps a part's relationship ids to the ZIP names of their
// targets, resolved against dir.
func xlsxRelationships(files map[string]*zip.File, name, dir string) (map[string]string, error) {
	rels := map[string]string{}
	rc, pr, err := openPart(files, name)
	if err != nil {
		return nil, err
	}
	if rc == nil {
		return rels, nil
	}
	defer rc.Close()
	dec := xml.NewDecoder(pr)
	for {
		tok, err := dec.Token()
		if err != nil {
			return rels, endOfPart(err, pr, name)
		}
		el, ok := tok.(xml.StartElement)
		if !ok || el.Name.Local != "Relationship" {
			continue
		}
		target := xmlAttr(el, "Target")
		if strings.HasPrefix(target, "/") {
			target = strings.TrimPrefix(target, "/")
		} else {
			target = path.Join(dir, target)
		}
		rels[xmlAttr(el, "Id")] = path.Clean(target)
	}
}

// xlsxSharedStrings reads the shared string table: each entry's text without
// its phonetic runs.
func xlsxSharedStrings(files map[string]*zip.File) ([]string, error) {
	const name = "xl/sharedStrings.xml"
	rc, pr, err := openPart(files, name)
	if err != nil || rc == nil {
		return nil, err
	}
	defer rc.Close()
	var list []string
	var cur strings.Builder
	inSI, inPhonetic, inText := false, 0, 0
	dec := xml.NewDecoder(pr)
	for {
		tok, err := dec.Token()
		if err != nil {
			return list, endOfPart(err, pr, name)
		}
		switch el := tok.(type) {
		case xml.StartElement:
			switch el.Name.Local {
			case "si":
				inSI = true
				cur.Reset()
			case "rPh":
				inPhonetic++
			case "t":
				inText++
			}
		case xml.EndElement:
			switch el.Name.Local {
			case "si":
				inSI = false
				list = append(list, cur.String())
			case "rPh":
				inPhonetic--
			case "t":
				inText--
			}
		case xml.CharData:
			if inSI && inText > 0 && inPhonetic == 0 {
				cur.Write(el)
			}
		}
	}
}

// Built-in number formats that show a date or time.
func builtinDateFormat(id int) bool {
	return (id >= 14 && id <= 22) || (id >= 45 && id <= 47)
}

// customDateFormat tells a format code that shows a date or time: a d, m, y
// or h outside quoted text, brackets and escaped characters.
func customDateFormat(code string) bool {
	if strings.EqualFold(code, "General") {
		return false
	}
	quoted, bracket, escaped := false, false, false
	for _, r := range strings.ToLower(code) {
		switch {
		case escaped:
			escaped = false
		case quoted:
			quoted = r != '"'
		case bracket:
			bracket = r != ']'
		case r == '\\':
			escaped = true
		case r == '"':
			quoted = true
		case r == '[':
			bracket = true
		case r == 'd' || r == 'm' || r == 'y' || r == 'h':
			return true
		}
	}
	return false
}

// xlsxStyleTable reads which cell formats show dates.
func xlsxStyleTable(files map[string]*zip.File) (*xlsxStyles, error) {
	st := &xlsxStyles{}
	const name = "xl/styles.xml"
	rc, pr, err := openPart(files, name)
	if err != nil || rc == nil {
		return st, err
	}
	defer rc.Close()
	custom := map[int]bool{}
	inCellXfs := false
	dec := xml.NewDecoder(pr)
	for {
		tok, err := dec.Token()
		if err != nil {
			return st, endOfPart(err, pr, name)
		}
		switch el := tok.(type) {
		case xml.StartElement:
			switch el.Name.Local {
			case "numFmt":
				if id, err := strconv.Atoi(xmlAttr(el, "numFmtId")); err == nil {
					custom[id] = customDateFormat(xmlAttr(el, "formatCode"))
				}
			case "cellXfs":
				inCellXfs = true
			case "xf":
				if inCellXfs {
					id, _ := strconv.Atoi(xmlAttr(el, "numFmtId"))
					isDate, known := custom[id]
					if !known {
						isDate = builtinDateFormat(id)
					}
					st.dateStyle = append(st.dateStyle, isDate)
				}
			}
		case xml.EndElement:
			if el.Name.Local == "cellXfs" {
				inCellXfs = false
			}
		}
	}
}

func (s *xlsxStyles) isDate(style string) bool {
	i, err := strconv.Atoi(style)
	return err == nil && i >= 0 && i < len(s.dateStyle) && s.dateStyle[i]
}

// excelDate turns a date serial into ISO 8601: a date, a time, or both.
func excelDate(v string, date1904 bool) string {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f < 0 || f > 2958466 { // after 9999-12-31: not a date
		return v
	}
	var base time.Time
	switch {
	case date1904:
		base = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
	case f < 60:
		// Before Excel's phantom 29 February 1900.
		base = time.Date(1899, 12, 31, 0, 0, 0, 0, time.UTC)
	default:
		base = time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
	}
	days := math.Floor(f)
	secs := int64(math.Round((f - days) * 86400))
	if secs == 86400 {
		days++
		secs = 0
	}
	t := base.AddDate(0, 0, int(days)).Add(time.Duration(secs) * time.Second)
	switch {
	case days == 0 && !date1904 && secs > 0:
		return t.Format("15:04:05")
	case secs == 0:
		return t.Format("2006-01-02")
	default:
		return t.Format("2006-01-02T15:04:05")
	}
}

// columnIndex turns a cell reference ("C5") into its zero-based column, or -1.
func columnIndex(ref string) int {
	col := 0
	n := 0
	for _, r := range ref {
		if r >= 'A' && r <= 'Z' {
			col = col*26 + int(r-'A'+1)
			n++
		} else if r >= 'a' && r <= 'z' {
			col = col*26 + int(r-'a'+1)
			n++
		} else {
			break
		}
		if col > 16384 { // XFD, Excel's last column
			return -1
		}
	}
	if n == 0 {
		return -1
	}
	return col - 1
}

// xlsxSheetText writes one sheet's rows as CSV.
func xlsxSheetText(files map[string]*zip.File, name string, shared []string, styles *xlsxStyles, date1904 bool, out *cappedText) error {
	rc, pr, err := openPart(files, name)
	if err != nil || rc == nil {
		return err
	}
	defer rc.Close()

	w := csv.NewWriter(out)
	defer w.Flush()
	var row []string
	hasValue := false
	inRow := false
	nextCol := 0
	// The cell being read.
	var cType, cStyle string
	col := -1
	var value, inline strings.Builder
	inV, inInlineText, inCell := false, 0, false

	dec := xml.NewDecoder(pr)
	for !out.full() {
		tok, err := dec.Token()
		if err != nil {
			return endOfPart(err, pr, name)
		}
		switch el := tok.(type) {
		case xml.StartElement:
			switch el.Name.Local {
			case "extLst":
				if err := dec.Skip(); err != nil {
					return endOfPart(err, pr, name)
				}
			case "row":
				inRow, hasValue, row, nextCol = true, false, row[:0], 0
			case "c":
				if !inRow {
					continue
				}
				inCell = true
				cType, cStyle = xmlAttr(el, "t"), xmlAttr(el, "s")
				col = columnIndex(xmlAttr(el, "r"))
				if col < 0 {
					col = nextCol
				}
				value.Reset()
				inline.Reset()
			case "v":
				inV = inCell
			case "t":
				if inCell && cType == "inlineStr" {
					inInlineText++
				}
			}
		case xml.EndElement:
			switch el.Name.Local {
			case "v":
				inV = false
			case "t":
				if inInlineText > 0 {
					inInlineText--
				}
			case "c":
				if !inCell {
					continue
				}
				inCell = false
				text := cellText(cType, cStyle, value.String(), inline.String(), shared, styles, date1904)
				nextCol = col + 1
				if text == "" {
					continue
				}
				for len(row) <= col {
					row = append(row, "")
				}
				row[col] = text
				hasValue = true
			case "row":
				inRow = false
				if hasValue {
					_ = w.Write(row)
				}
			}
		case xml.CharData:
			if inV {
				value.Write(el)
			} else if inInlineText > 0 {
				inline.Write(el)
			}
		}
	}
	return nil
}

// cellText is a cell's value as written in the text.
func cellText(cType, style, v, inline string, shared []string, styles *xlsxStyles, date1904 bool) string {
	switch cType {
	case "s":
		i, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || i < 0 || i >= len(shared) {
			return ""
		}
		return shared[i]
	case "inlineStr":
		return inline
	case "b":
		switch strings.TrimSpace(v) {
		case "1":
			return "TRUE"
		case "0":
			return "FALSE"
		}
		return v
	case "str", "e", "d":
		return v
	default: // a number
		if v != "" && styles.isDate(style) {
			return excelDate(strings.TrimSpace(v), date1904)
		}
		return v
	}
}

// xmlAttr returns an attribute's value by its local name.
func xmlAttr(el xml.StartElement, local string) string {
	for _, a := range el.Attr {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}
