// SourceAnalyser
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests that an Excel workbook larger than the content window is fetched whole
// and matched as text (SA-ANA-07, SA-ANA-08): a ZIP's directory sits at its
// end, so its first bytes say nothing.

package analyzer

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"tachyonik/lib/aicode"
	"tachyonik/lib/textextract"
	"tachyonik/sourceanalyser/internal/aianalyser"
	"tachyonik/sourceanalyser/internal/aimanager"
	"tachyonik/sourceanalyser/internal/config"
	"tachyonik/sourceanalyser/internal/resourcemanager"
)

const routineForWorkbooks = `var rules = [{
  name: "host inventory",
  ruleId: 1,
  analyze: function (ctx) {
    if (ctx.mimeType === "` + textextract.MIMEXLSX + `"
        && ctx.content.indexOf("=== Sheet 1: Hosts ===\nHostname,IP address") === 0
        && ctx.content.indexOf("srv-99,10.0.0.99") > 0) {
      return { sourceType: "Host Inventory Workbook" };
    }
    return null;
  }
}];`

// hostWorkbook builds an uncompressed XLSX of n hosts, so it is larger than
// the content window.
func hostWorkbook(t *testing.T, n int) []byte {
	t.Helper()
	var rows bytes.Buffer
	rows.WriteString(`<row><c t="inlineStr"><is><t>Hostname</t></is></c><c t="inlineStr"><is><t>IP address</t></is></c></row>`)
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&rows, `<row><c t="inlineStr"><is><t>srv-%02d</t></is></c><c t="inlineStr"><is><t>10.0.0.%d</t></is></c></row>`, i, i)
	}
	parts := []struct{ name, body string }{
		{"[Content_Types].xml", `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`},
		{"xl/workbook.xml", `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Hosts" sheetId="1" r:id="rId1"/></sheets></workbook>`},
		{"xl/_rels/workbook.xml.rels", `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`},
		{"xl/worksheets/sheet1.xml", `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` + rows.String() + `</sheetData></worksheet>`},
	}
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for _, p := range parts {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: p.name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(p.body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestAWorkbookLargerThanTheWindowIsReadWhole(t *testing.T) {
	routineID := int64(7)
	aim := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/internal/routines/7" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(aimanager.Routine{ID: routineID, Code: routineForWorkbooks, SHA256: aicode.Checksum(routineForWorkbooks)})
	}))
	t.Cleanup(aim.Close)

	source := resourcemanager.Source{ID: 1, Filename: "hosts.xlsx", Status: "Analysing", TestRoutineID: &routineID}
	rm, rmClient := newFakeRM(t, source)
	rm.content = hostWorkbook(t, 99)
	if len(rm.content) <= 1024 {
		t.Fatalf("workbook is %d bytes, want more than the 1024 byte window", len(rm.content))
	}
	cfg := &config.Config{Analyzer: config.AnalyzerConfig{MaxContentBytes: 1024, MaxPDFBytes: 1 << 20, JSExecTimeoutSeconds: 5}}
	a := New(rmClient, cfg)
	a.SetAIAnalyser(aianalyser.New(aimanager.NewClient(aim.URL, "key"), nil, cfg))

	s := rm.sources[1]
	if err := a.processSource(s); err != nil {
		t.Fatalf("processSource: %v", err)
	}
	if s.SourceType != "Host Inventory Workbook" {
		t.Errorf("type = %q, want the workbook recognised from its text", s.SourceType)
	}
}
