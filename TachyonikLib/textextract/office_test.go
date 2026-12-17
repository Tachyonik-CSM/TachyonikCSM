// TachyonikLib
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests for the text of Word documents and Excel workbooks: the text form the
// routines rely on (paragraphs, tables, tracked changes, text boxes; sheets as
// CSV with their markers, strings, booleans, formulas, dates, sparse cells),
// and the bounds against a hostile ZIP. The files are built here with
// archive/zip, so no binary fixtures are committed.

package textextract

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

// zipOf builds a ZIP of the given parts, in order.
func zipOf(t *testing.T, parts ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for i := 0; i+1 < len(parts); i += 2 {
		w, err := zw.Create(parts[i])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(parts[i+1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

const contentTypes = `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`

func docx(t *testing.T, body string) []byte {
	return zipOf(t,
		"[Content_Types].xml", contentTypes,
		"word/document.xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"
 xmlns:mc="http://schemas.openxmlformats.org/markup-compatibility/2006"
 xmlns:wps="http://schemas.microsoft.com/office/word/2010/wordprocessingShape"><w:body>`+body+`</w:body></w:document>`,
	)
}

func TestAWordDocumentReadsAsParagraphsAndTableRows(t *testing.T) {
	raw := docx(t, `
<w:p><w:r><w:t>Penetration test report</w:t></w:r></w:p>
<w:p><w:r><w:t xml:space="preserve">Host </w:t></w:r><w:ins><w:r><w:t>srv-01</w:t></w:r></w:ins><w:del><w:r><w:delText>srv-99</w:delText></w:r></w:del><w:r><w:tab/><w:t>critical</w:t><w:br/><w:t>second line</w:t></w:r></w:p>
<w:tbl>
 <w:tr><w:tc><w:p><w:r><w:t>Host</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>CVE</w:t></w:r></w:p></w:tc></w:tr>
 <w:tr><w:tc><w:p><w:r><w:t>srv-01</w:t></w:r></w:p><w:p><w:r><w:t>(DMZ)</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>CVE-2024-1234</w:t></w:r></w:p></w:tc></w:tr>
</w:tbl>
<w:p><w:r><mc:AlternateContent><mc:Choice Requires="wps"><w:drawing><wps:txbx><w:txbxContent><w:p><w:r><w:t>In a text box</w:t></w:r></w:p></w:txbxContent></wps:txbx></w:drawing></mc:Choice><mc:Fallback><w:pict><w:txbxContent><w:p><w:r><w:t>In a text box</w:t></w:r></w:p></w:txbxContent></w:pict></mc:Fallback></mc:AlternateContent><w:t>After the box</w:t></w:r></w:p>
`)
	text, mime := Analyze(raw)
	if mime != MIMEDOCX {
		t.Fatalf("media type %q, want %q", mime, MIMEDOCX)
	}
	want := "Penetration test report\n" +
		"Host srv-01\tcritical\nsecond line\n" +
		"Host\tCVE\n" +
		"srv-01 (DMZ)\tCVE-2024-1234\n" +
		"In a text box\n" +
		"After the box\n"
	if text != want {
		t.Errorf("text:\n%q\nwant:\n%q", text, want)
	}
}

// workbook builds an XLSX with the given sheets (name, hidden, sheet XML rows).
func workbook(t *testing.T, date1904 bool, sheets ...[3]string) []byte {
	t.Helper()
	wbPr := ""
	if date1904 {
		wbPr = `<workbookPr date1904="1"/>`
	}
	var wbSheets, rels strings.Builder
	parts := []string{"[Content_Types].xml", contentTypes}
	for i, s := range sheets {
		n := string(rune('1' + i))
		state := ""
		if s[1] == "hidden" {
			state = ` state="hidden"`
		}
		wbSheets.WriteString(`<sheet name="` + strings.ReplaceAll(s[0], "&", "&amp;") + `" sheetId="` + n + `"` + state + ` r:id="rId` + n + `"/>`)
		rels.WriteString(`<Relationship Id="rId` + n + `" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet` + n + `.xml"/>`)
		parts = append(parts, "xl/worksheets/sheet"+n+".xml",
			`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`+s[2]+`</sheetData></worksheet>`)
	}
	parts = append(parts,
		"xl/workbook.xml", `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">`+wbPr+`<sheets>`+wbSheets.String()+`</sheets></workbook>`,
		"xl/_rels/workbook.xml.rels", `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`+rels.String()+`</Relationships>`,
		"xl/sharedStrings.xml", `<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><si><t>Hostname</t></si><si><t>IP address</t></si><si><r><t>Debian 12, </t></r><r><t>"patched"</t></r><rPh><t>phonetic</t></rPh></si><si><t>Last seen</t></si></sst>`,
		// Style 0 General, 1 built-in date 14, 2 custom date, 3 percent, 4 custom
		// number with a quoted "d", 5 time.
		"xl/styles.xml", `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts><numFmt numFmtId="164" formatCode="yyyy\-mm\-dd\ hh:mm"/><numFmt numFmtId="165" formatCode="#,##0&quot; days&quot;"/></numFmts><cellXfs><xf numFmtId="0"/><xf numFmtId="14"/><xf numFmtId="164"/><xf numFmtId="10"/><xf numFmtId="165"/><xf numFmtId="21"/></cellXfs></styleSheet>`,
	)
	return zipOf(t, parts...)
}

func TestAnExcelWorkbookReadsAsCSVPerSheet(t *testing.T) {
	hosts := `
<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c><c r="C1" t="inlineStr"><is><t>OS</t></is></c><c r="D1" t="s"><v>3</v></c></row>
<row r="2"><c r="A2" t="str"><f>LOWER("SRV-01")</f><v>srv-01</v></c><c r="B2"><v>10.0.0.5</v></c><c r="D2" s="1"><v>46357</v></c></row>
<row r="3"><c r="A3" s="0"/></row>
<row r="5"><c r="A5" t="inlineStr"><is><t>srv-02</t></is></c><c r="C5" t="s"><v>2</v></c><c r="D5" s="2"><v>46357.5</v></c><c r="E5" t="b"><v>1</v></c><c r="F5"><f>SUM(1,2)</f></c></row>
`
	lookup := `<row r="1"><c r="A1" s="3"><v>0.15</v></c><c r="B1" s="4"><v>12</v></c><c r="C1" s="5"><v>0.75</v></c><c r="D1" t="e"><v>#N/A</v></c></row>`
	raw := workbook(t, false, [3]string{"Hosts", "", hosts}, [3]string{"Lookup & more", "hidden", lookup})
	text, mime := Analyze(raw)
	if mime != MIMEXLSX {
		t.Fatalf("media type %q, want %q", mime, MIMEXLSX)
	}
	want := "=== Sheet 1: Hosts ===\n" +
		"Hostname,IP address,OS,Last seen\n" +
		"srv-01,10.0.0.5,,2026-12-01\n" +
		`srv-02,,"Debian 12, ""patched""",2026-12-01T12:00:00,TRUE` + "\n" +
		"\n=== Sheet 2: Lookup & more (hidden) ===\n" +
		"0.15,12,18:00:00,#N/A\n"
	if text != want {
		t.Errorf("text:\n%s\nwant:\n%s", text, want)
	}
}

func TestExcelDates(t *testing.T) {
	cases := []struct {
		v        string
		date1904 bool
		want     string
	}{
		{"1", false, "1900-01-01"},
		{"59", false, "1900-02-28"},
		{"61", false, "1900-03-01"},
		{"46357", false, "2026-12-01"},
		{"0.5", false, "12:00:00"},
		{"46357.999999", false, "2026-12-02"},
		{"0", true, "1904-01-01"},
		{"44895", true, "2026-12-01"},
		{"not a number", false, "not a number"},
		{"3000000", false, "3000000"},
	}
	for _, c := range cases {
		if got := excelDate(c.v, c.date1904); got != c.want {
			t.Errorf("excelDate(%q, %v) = %q, want %q", c.v, c.date1904, got, c.want)
		}
	}
}

func TestDateFormatCodes(t *testing.T) {
	for code, want := range map[string]bool{
		"General":            false,
		"0.00%":              false,
		`#,##0" days"`:       false,
		`[Red]0.00`:          false,
		`\d0`:                false,
		"dd/mm/yyyy":         true,
		"[$-407]mmmm yy;@":   true,
		"h:mm AM/PM":         true,
		`yyyy\-mm\-dd hh:mm`: true,
	} {
		if got := customDateFormat(code); got != want {
			t.Errorf("customDateFormat(%q) = %v, want %v", code, got, want)
		}
	}
}

func TestTheStartOfAnOfficeFileIsAZipThatNeedsTheWholeFile(t *testing.T) {
	raw := docx(t, `<w:p><w:r><w:t>x</w:t></w:r></w:p>`)
	if got := DetectMIME(raw[:30]); got != "application/zip" {
		t.Errorf("start of a DOCX detected as %q, want application/zip", got)
	}
	if !NeedsWholeFile(raw[:30]) || !NeedsWholeFile([]byte("%PDF-1.4")) || NeedsWholeFile([]byte("a,b\n")) {
		t.Error("NeedsWholeFile: want true for a ZIP or PDF start, false for text")
	}
	for _, m := range []string{MIMEPDF, MIMEDOCX, MIMEXLSX} {
		if !IsDocument(m) {
			t.Errorf("IsDocument(%q) = false", m)
		}
	}
	if IsDocument("text/plain; charset=utf-8") || IsDocument("application/zip") {
		t.Error("IsDocument is true for a type whose bytes are the text")
	}
}

func TestAnotherZipStaysAZipWithItsBytes(t *testing.T) {
	raw := zipOf(t, "readme.txt", "hello")
	text, mime := Analyze(raw)
	if mime != "application/zip" || text != string(raw) {
		t.Errorf("got %q with %d bytes of text, want application/zip with the raw bytes", mime, len(text))
	}
}

func TestABrokenOfficeFileHasNoText(t *testing.T) {
	raw := zipOf(t, "word/document.xml", `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:t>&undefined;</w:t>`)
	text, mime := Analyze(raw)
	if mime != MIMEDOCX || text != "" {
		t.Errorf("got %q / %q, want the DOCX type and no text", mime, text)
	}
}

func TestAZipBombIsReadOnlyUpToTheLimit(t *testing.T) {
	// One paragraph whose text decompresses to more than the part limit.
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	w, _ := zw.Create("word/document.xml")
	_, _ = w.Write([]byte(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>`))
	chunk := bytes.Repeat([]byte("A"), 1<<20)
	for i := 0; i < (maxPartBytes>>20)+4; i++ {
		_, _ = w.Write(chunk)
	}
	_, _ = w.Write([]byte(`</w:t></w:r></w:p></w:body></w:document>`))
	_ = zw.Close()
	if b.Len() > 2<<20 {
		t.Fatalf("test ZIP is %d bytes; expected it to compress well", b.Len())
	}
	text, mime := analyze(b.Bytes(), MaxInputBytes, 1<<20)
	if mime != MIMEDOCX {
		t.Fatalf("media type %q", mime)
	}
	if len(text) > 1<<20 {
		t.Errorf("text is %d bytes, want at most the 1 MiB text limit", len(text))
	}
}

func TestAZipWithTooManyEntriesIsNotRead(t *testing.T) {
	parts := []string{"word/document.xml", `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>x</w:t></w:r></w:p></w:body></w:document>`}
	for i := 0; i < maxZipEntries; i++ {
		parts = append(parts, "f/"+strings.Repeat("x", 3)+string(rune('a'+i%26))+itoa(i), "")
	}
	text, mime := Analyze(zipOf(t, parts...))
	if text == "x\n" {
		t.Errorf("a ZIP with %d entries was read (type %q)", maxZipEntries+1, mime)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var d []byte
	for ; i > 0; i /= 10 {
		d = append([]byte{byte('0' + i%10)}, d...)
	}
	return string(d)
}

func TestTheTextOfALargeWorkbookIsCut(t *testing.T) {
	var rows strings.Builder
	for i := 1; i <= 2000; i++ {
		rows.WriteString(`<row><c t="inlineStr"><is><t>host-` + itoa(i) + `</t></is></c><c><v>` + itoa(i) + `</v></c></row>`)
	}
	raw := workbook(t, false, [3]string{"Big", "", rows.String()})
	text, _ := analyze(raw, MaxInputBytes, 4096)
	if len(text) != 4096 {
		t.Errorf("text is %d bytes, want cut at 4096", len(text))
	}
	if !strings.HasPrefix(text, "=== Sheet 1: Big ===\nhost-1,1\nhost-2,2\n") {
		t.Errorf("text starts %q", text[:60])
	}
}
