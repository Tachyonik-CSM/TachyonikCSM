// SourceImporter
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests a test that returns its records (SI-IMP-16, Import with AI,
// docs/plans/resource-import-with-ai.md): the records are stored at
// ResourceManager as the test's result file before the test is marked
// Tested, and a test that did not ask for them stores none.

package importer

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"tachyonik/lib/aicode"
	"tachyonik/sourceimporter/internal/aiimporter"
	"tachyonik/sourceimporter/internal/aimanager"
	"tachyonik/sourceimporter/internal/config"
	"tachyonik/sourceimporter/internal/rscmanager"
)

const twoHostsRoutine = `
var importFunction = function (ctx) {
  return {
    assets: [{ name: "h1", type: "Host", lastSeen: "2026-12-01" }, { name: "h2", type: "Host", lastSeen: "2026-12-01" }],
    vulnerabilities: [],
    detections: [{ name: "ssh", host: "h1", port: "22/tcp", lastSeen: "2026-12-01" }]
  };
};
`

// fakeServices answers as AIManager (the routine) and ResourceManager (the
// file, the result, the status) on one server, and records what was stored.
type fakeServices struct {
	mu     sync.Mutex
	order  []string
	result map[string][]interface{}
	status string
	srv    *httptest.Server
}

func newFakeServices(t *testing.T) *fakeServices {
	f := &fakeServices{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/internal/routines/5":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 5, "code": twoHostsRoutine, "sha256": aicode.Checksum(twoHostsRoutine)})
		case r.Method == "GET" && r.URL.Path == "/api/sources/9/file":
			w.Header().Set("X-Original-Filename", "export.csv")
			_, _ = w.Write([]byte("host,port\nh1,22\n"))
		case r.Method == "PUT" && r.URL.Path == "/api/internal/sources/9/test-result":
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &f.result)
			f.order = append(f.order, "result")
			w.WriteHeader(http.StatusNoContent)
		case r.Method == "PATCH" && r.URL.Path == "/api/sources/9":
			var req struct {
				Status string `json:"status"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			f.status = req.Status
			f.order = append(f.order, "status "+req.Status)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id": 9}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func runTest(t *testing.T, testResult *string) *fakeServices {
	t.Helper()
	f := newFakeServices(t)
	rm := rscmanager.NewClient(f.srv.URL, "k")
	ai := aiimporter.New(rm, aimanager.NewClient(f.srv.URL, "k"), nil, nil, &config.Config{})
	imp := New(nil, rm, ai)
	routine, module := int64(5), "SourceImporter"
	source := &rscmanager.Source{ID: 9, Filename: "export.csv", SourceType: "Unknown", Status: "Analysed",
		TestRoutineID: &routine, TestModule: &module, TestResult: testResult}
	if err := imp.processTestSource(source); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestATestThatAsksForItsRecordsStoresThemBeforeItIsTested(t *testing.T) {
	records := "records"
	f := runTest(t, &records)
	if len(f.order) != 2 || f.order[0] != "result" || f.order[1] != "status Tested" {
		t.Fatalf("calls = %v, want the result stored, then Tested", f.order)
	}
	if len(f.result["assets"]) != 2 || len(f.result["detections"]) != 1 || f.result["vulnerabilities"] == nil || f.result["scanCoverage"] == nil {
		t.Errorf("result = %v, want 2 assets, 1 detection and every kind present", f.result)
	}
}

func TestATestThatOnlyCountsStoresNoRecords(t *testing.T) {
	f := runTest(t, nil)
	if len(f.order) != 1 || f.order[0] != "status Tested" || f.result != nil {
		t.Errorf("calls = %v, result %v; want only Tested", f.order, f.result)
	}
}
