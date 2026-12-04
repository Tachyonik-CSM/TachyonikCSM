// TachyonikProxy
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Pins the InsightVM built-in end to end against a fake console over TLS: the
// path through the registry with its argument checks, the output file, and the
// credential test's answers for an unconfirmed certificate, a refused account
// and a working one.

package tools

import (
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"tachyonik/tachyonikproxy/internal/config"
	"tachyonik/tachyonikproxy/internal/insightvm"
)

func TestInsightVMTargetDefaultsAndValidation(t *testing.T) {
	got, err := insightvmTargetFromArgs(map[string]interface{}{"host": " 192.168.178.170 "})
	if err != nil || got.Host != "192.168.178.170" || got.Port != 3780 {
		t.Errorf("defaults not applied: %+v, %v", got, err)
	}
	got, err = insightvmTargetFromArgs(map[string]interface{}{"host": "console.local", "port": float64(443)})
	if err != nil || got.Port != 443 {
		t.Errorf("explicit port not taken: %+v, %v", got, err)
	}
	for _, bad := range []map[string]interface{}{
		{},
		{"host": "https://console"},
		{"host": "user@console"},
		{"host": "console", "port": float64(0)},
	} {
		if _, err := insightvmTargetFromArgs(bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}

func TestInsightVMAssetsFilename(t *testing.T) {
	at := time.Date(2026, 10, 13, 15, 30, 5, 0, time.FixedZone("CEST", 2*3600))
	if got, want := insightvmAssetsFilename("192.168.178.170", at), "insightvm-host-assets-192.168.178.170-20261013T133005Z.json"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestInsightVMWithoutACredentialSaysSo(t *testing.T) {
	res, err := insightvmGetAssets(&config.ToolConfig{Command: builtinInsightVMGetAssets},
		map[string]interface{}{"host": "192.0.2.1"}, Secrets{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Content, "no credential") {
		t.Errorf("missing credential not reported plainly: %+v", res)
	}
}

// fakeInsightVM answers /api/3/assets with n assets, all on one page, and 401
// for any other password than "right".
func fakeInsightVM(t *testing.T, n int) (host string, port int, fingerprint string) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pw, _ := r.BasicAuth(); pw != "right" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"status":"UNAUTHORIZED","message":"Invalid username or password."}`))
			return
		}
		size, _ := strconv.Atoi(r.URL.Query().Get("size"))
		res := []map[string]interface{}{}
		for i := 0; i < n && i < size; i++ {
			res = append(res, map[string]interface{}{"id": i + 1, "ip": "10.0.0." + strconv.Itoa(i+1), "software": []string{"big"}})
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"resources": res,
			"page":      map[string]int{"number": 0, "size": size, "totalPages": 1, "totalResources": n},
		})
	}))
	t.Cleanup(srv.Close)
	h, p, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "https://"))
	port, _ = strconv.Atoi(p)
	return h, port, insightvm.Fingerprint(srv.Certificate())
}

func TestInsightVMGetAssetsThroughTheRegistry(t *testing.T) {
	host, port, fp := fakeInsightVM(t, 3)
	tool := config.ToolConfig{
		Name:         "insightvm get host assets",
		Command:      builtinInsightVMGetAssets,
		AllowedChars: `a-zA-Z0-9.:_\-`,
		Timeout:      10,
		ArgsSchema:   config.JSONSchemaString(`{"properties":{"host":{"type":"string"},"port":{"type":"integer"}},"required":["host"]}`),
	}
	reg := NewRegistry([]config.ToolConfig{tool}, nil)

	res, err := reg.CallTool(tool.Name, map[string]interface{}{"host": host, "port": float64(port)},
		Secrets{Login: "nxadmin", Password: "right", HostKey: fp})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || len(res.OutputFiles) != 1 {
		t.Fatalf("got %+v", res)
	}
	f := res.OutputFiles[0]
	if f.MimeType != "application/json" || !strings.HasPrefix(f.Filename, "insightvm-host-assets-") {
		t.Errorf("output file %s (%s)", f.Filename, f.MimeType)
	}
	raw, _ := base64.StdEncoding.DecodeString(f.Data)
	if !strings.Contains(string(raw), `"page":{"number":0,"size":3,"totalPages":1,"totalResources":3}`) || strings.Contains(string(raw), "software") {
		t.Errorf("document not as intended: %s", raw)
	}
	if !strings.Contains(res.Content, "Retrieved 3 host assets") {
		t.Errorf("summary %q", res.Content)
	}

	// An unconfirmed certificate stops the call with advice, not a document.
	res, _ = reg.CallTool(tool.Name, map[string]interface{}{"host": host, "port": float64(port)},
		Secrets{Login: "nxadmin", Password: "right"})
	if !res.IsError || !strings.Contains(res.Content, "has not been confirmed") {
		t.Errorf("unconfirmed certificate: %+v", res)
	}
}

func TestInsightVMCredentialTest(t *testing.T) {
	host, port, fp := fakeInsightVM(t, 7)
	args := map[string]interface{}{"host": host, "port": float64(port)}

	// First contact: the certificate is reported for confirmation.
	r := TestInsightVMCredential(args, Secrets{Login: "nxadmin", Password: "right"})
	if r.OK || !r.HostKeyUnconfirmed || r.HostKeyFingerprint != fp || r.KeyKind != "tls" {
		t.Errorf("unconfirmed: %+v", r)
	}

	// Confirmed, wrong password.
	r = TestInsightVMCredential(args, Secrets{Login: "nxadmin", Password: "wrong", HostKey: fp})
	if r.OK || !r.AuthFailed || r.KeyKind != "tls" {
		t.Errorf("refused: %+v", r)
	}

	// Confirmed, right password.
	r = TestInsightVMCredential(args, Secrets{Login: "nxadmin", Password: "right", HostKey: fp})
	if !r.OK || !strings.Contains(r.Message, "7 assets") || r.HostKeyFingerprint != fp {
		t.Errorf("working: %+v", r)
	}
}

func TestInsightVMResultsAndCoverageAreBuiltIns(t *testing.T) {
	names := strings.Join(BuiltinNames(), " ")
	for _, want := range []string{"insightvm-get-assets", "insightvm-get-results", "insightvm-get-scan-coverage"} {
		if !strings.Contains(names, want) {
			t.Errorf("%s missing from %s", want, names)
		}
	}
	at := time.Date(2026, 12, 4, 15, 30, 5, 0, time.UTC)
	if got := insightvmResultsFilename("10.0.0.9", at); got != "insightvm-results-10.0.0.9-20261204T153005Z.json" {
		t.Errorf("results file %q", got)
	}
	if got := insightvmScanCoverageFilename("10.0.0.9", at); got != "insightvm-scan-coverage-10.0.0.9-20261204T153005Z.txt" {
		t.Errorf("coverage file %q", got)
	}
	for name, run := range map[string]builtinFunc{"results": insightvmGetResults, "coverage": insightvmGetScanCoverage} {
		res, err := run(&config.ToolConfig{}, map[string]interface{}{"host": "192.0.2.1"}, Secrets{})
		if err != nil || !res.IsError || !strings.Contains(res.Content, "no credential") {
			t.Errorf("%s without a credential: %+v, %v", name, res, err)
		}
	}
}

// fakeInsightVMConsole answers the paths the results and the coverage read,
// for the password "right".
func fakeInsightVMConsole(t *testing.T) (host string, port int, fingerprint string) {
	t.Helper()
	answers := map[string]interface{}{
		"/api/3/assets": map[string]interface{}{
			"resources": []interface{}{map[string]interface{}{"id": 1, "ip": "10.0.0.1", "vulnerabilities": map[string]int{"total": 1}}},
			"page":      map[string]int{"number": 0, "size": 100, "totalPages": 1, "totalResources": 1},
		},
		"/api/3/assets/1/vulnerabilities": map[string]interface{}{
			"resources": []interface{}{map[string]interface{}{"id": "v1", "status": "vulnerable",
				"results": []interface{}{map[string]interface{}{"port": 22, "protocol": "tcp", "status": "vulnerable"}}}},
			"page": map[string]int{"number": 0, "size": 100, "totalPages": 1, "totalResources": 1},
		},
		"/api/3/vulnerabilities/v1":  map[string]interface{}{"id": "v1", "title": "Weak SSH", "severityScore": 4},
		"/api/3/administration/info": map[string]interface{}{"version": map[string]interface{}{"semantic": "6.6.282", "build": "2026-11-30"}},
		"/api/3/sites": map[string]interface{}{
			"resources": []interface{}{map[string]interface{}{"id": 5, "name": "Lab", "type": "static"}},
			"page":      map[string]int{"number": 0, "size": 100, "totalPages": 1, "totalResources": 1},
		},
		"/api/3/sites/5/scan_schedules": map[string]interface{}{"resources": []interface{}{map[string]interface{}{
			"id": 1, "enabled": true, "repeat": map[string]interface{}{"every": "day", "interval": 1}, "nextRuntimes": []string{"2026-12-05T01:00:00Z"}}}},
		"/api/3/sites/5/included_targets":      map[string]interface{}{"addresses": []string{"10.0.0.0/30"}},
		"/api/3/sites/5/excluded_targets":      map[string]interface{}{"addresses": []string{}},
		"/api/3/sites/5/included_asset_groups": map[string]interface{}{"resources": []interface{}{}},
		"/api/3/sites/5/excluded_asset_groups": map[string]interface{}{"resources": []interface{}{}},
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pw, _ := r.BasicAuth(); pw != "right" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		a, ok := answers[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(a)
	}))
	t.Cleanup(srv.Close)
	h, p, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "https://"))
	port, _ = strconv.Atoi(p)
	return h, port, insightvm.Fingerprint(srv.Certificate())
}

func TestInsightVMResultsAndCoverageThroughTheRegistry(t *testing.T) {
	host, port, fp := fakeInsightVMConsole(t)
	schema := config.JSONSchemaString(`{"properties":{"host":{"type":"string"},"port":{"type":"integer"}},"required":["host"]}`)
	results := config.ToolConfig{Name: "insightvm get latest vulnerability results", Command: builtinInsightVMGetResults,
		AllowedChars: `a-zA-Z0-9.:_\-`, Timeout: 10, ArgsSchema: schema}
	coverage := config.ToolConfig{Name: "insightvm get scan coverage", Command: builtinInsightVMGetScanCoverage,
		AllowedChars: `a-zA-Z0-9.:_\-`, Timeout: 10, ArgsSchema: schema}
	reg := NewRegistry([]config.ToolConfig{results, coverage}, nil)
	args := map[string]interface{}{"host": host, "port": float64(port)}
	secrets := Secrets{Login: "nxadmin", Password: "right", HostKey: fp}

	res, err := reg.CallTool(results.Name, args, secrets)
	if err != nil || res.IsError || len(res.OutputFiles) != 1 {
		t.Fatalf("results: %+v, %v", res, err)
	}
	if res.ToolVersion != "6.6.282" {
		t.Errorf("results: tool version %q, want the console's release", res.ToolVersion)
	}
	doc, _ := base64.StdEncoding.DecodeString(res.OutputFiles[0].Data)
	if !strings.Contains(string(doc), `"title":"Weak SSH"`) || !strings.Contains(res.Content, "Retrieved 1 vulnerability finding (1 distinct vulnerabilities) on 1 asset") {
		t.Errorf("results: %s / %s", res.Content, doc)
	}

	res, err = reg.CallTool(coverage.Name, args, secrets)
	if err != nil || res.IsError || len(res.OutputFiles) != 1 || res.OutputFiles[0].MimeType != "text/plain" {
		t.Fatalf("coverage: %+v, %v", res, err)
	}
	if res.ToolVersion != "6.6.282" {
		t.Errorf("coverage: tool version %q", res.ToolVersion)
	}
	table, _ := base64.StdEncoding.DecodeString(res.OutputFiles[0].Data)
	if string(table) != "target|scan-interval\n10.0.0.0/30|1\n" {
		t.Errorf("coverage table %q", table)
	}

	// A refused password is said as such.
	secrets.Password = "wrong"
	res, _ = reg.CallTool(coverage.Name, args, secrets)
	if !res.IsError || !strings.Contains(res.Content, "refused the credential") {
		t.Errorf("refused: %+v", res)
	}
}

// The credential test reports the console's release where the account may read
// it, and still succeeds where it may not (fakeInsightVM answers the
// information with an asset list, which states no version).
func TestInsightVMCredentialTestReportsTheVersion(t *testing.T) {
	host, port, fp := fakeInsightVMConsole(t)
	r := TestInsightVMCredential(map[string]interface{}{"host": host, "port": float64(port)},
		Secrets{Login: "nxadmin", Password: "right", HostKey: fp})
	if !r.OK || r.Version != "6.6.282" || !strings.Contains(r.Message, "InsightVM 6.6.282") {
		t.Errorf("with the information readable: %+v", r)
	}

	host, port, fp = fakeInsightVM(t, 2)
	r = TestInsightVMCredential(map[string]interface{}{"host": host, "port": float64(port)},
		Secrets{Login: "nxadmin", Password: "right", HostKey: fp})
	if !r.OK || r.Version != "" {
		t.Errorf("without a version: %+v", r)
	}
}
