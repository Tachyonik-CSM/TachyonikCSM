// SourceImporter
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests that a scan coverage table AssetManager does not take leaves an import
// standing: the failure goes into the import notes rather than failing the
// source, whose records were created already (SI-IMP-13). A table that was
// all the file held leaves nothing, and that import still fails.

package aiimporter

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tachyonik/sourceimporter/internal/assetmanager"
	"tachyonik/sourceimporter/internal/jsruntime"
	"tachyonik/sourceimporter/internal/rscmanager"
)

func coverageImporter(t *testing.T, status int, body string) *AIImporter {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &AIImporter{assetManagerAPI: assetmanager.NewClient(srv.URL, "k")}
}

var coverageRows = []jsruntime.ScanCoverageResult{
	{Target: "10.0.0.0/24", ScanCoverageIntervalDays: 7},
	{Target: "10.0.1.5", ScanCoverageIntervalDays: 1},
}

func TestAScanCoverageTableIsNoted(t *testing.T) {
	ai := coverageImporter(t, http.StatusOK, `{"covered":[4,5],"created":[5],"hostnames":0,"unmatched":1,"invalid":0,"refused":0}`)
	note, failure := ai.applyScanCoverage(&rscmanager.Source{ID: 40, Filename: "cov.txt", UserID: 52}, coverageRows)
	if failure != "" {
		t.Fatalf("failure = %q", failure)
	}
	if note != "; scan coverage of 2 targets applied to 2 assets (1 created, 1 ranges without a known host)" {
		t.Errorf("note = %q", note)
	}
}

func TestAScanCoverageTableThatFailsIsAFailureInTheNotes(t *testing.T) {
	ai := coverageImporter(t, http.StatusBadRequest, `{"error":"too many entries"}`)
	note, failure := ai.applyScanCoverage(&rscmanager.Source{ID: 40, Filename: "cov.txt", UserID: 52}, coverageRows)
	if note != "" || !strings.HasPrefix(failure, "The scan coverage of 2 targets could not be applied: ") {
		t.Errorf("note = %q, failure = %q", note, failure)
	}
}

func TestNoScanCoverageTableSendsNothing(t *testing.T) {
	ai := &AIImporter{} // no AssetManager: a request would panic
	if note, failure := ai.applyScanCoverage(&rscmanager.Source{ID: 40}, nil); note != "" || failure != "" {
		t.Errorf("note = %q, failure = %q", note, failure)
	}
}

func TestOnlyAnImportWithRecordsStandsWithoutItsScanCoverage(t *testing.T) {
	coverage := &ScanCoverageError{Failure: "The scan coverage of 2 targets could not be applied: 400"}
	for _, c := range []struct {
		notes string
		err   error
		want  bool
	}{
		{"Imported 3 assets, 0 vulnerabilities, 0 detections. The scan coverage …", coverage, true},
		{"", coverage, false}, // the table was all there was
		{"Imported 3 assets", nil, false},
		{"", errors.New("JS import execution failed"), false},
	} {
		if got := ImportedWithoutScanCoverage(c.notes, c.err); got != c.want {
			t.Errorf("(%q, %v) = %v, want %v", c.notes, c.err, got, c.want)
		}
	}
}
