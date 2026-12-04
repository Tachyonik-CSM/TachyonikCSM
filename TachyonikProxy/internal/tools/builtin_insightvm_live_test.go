// TachyonikProxy
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// End-to-end checks of the InsightVM built-ins against a real Security
// Console, skipped unless one is named — the first contact of this code with a
// console rather than the API document. The flow is the user's: test with no
// certificate confirmed, confirm the one offered, test again, then fetch the
// host assets, the vulnerability findings and the scan coverage, logging what
// came back so a shape the document did not promise shows here.
//
//	INSIGHTVM_LIVE_HOST=192.168.178.170 INSIGHTVM_LIVE_USER=nxadmin INSIGHTVM_LIVE_PASSWORD=… \
//	[INSIGHTVM_LIVE_PORT=3780] go test ./internal/tools/ -run LiveInsightVM -v -timeout 20m

package tools

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"tachyonik/tachyonikproxy/internal/config"
)

func TestLiveInsightVMFlow(t *testing.T) {
	host := os.Getenv("INSIGHTVM_LIVE_HOST")
	if host == "" {
		t.Skip("set INSIGHTVM_LIVE_HOST to run this against a real console")
	}
	args := map[string]interface{}{"host": host}
	if p := os.Getenv("INSIGHTVM_LIVE_PORT"); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil {
			t.Fatalf("INSIGHTVM_LIVE_PORT: %v", err)
		}
		args["port"] = float64(n)
	}
	secrets := Secrets{Login: os.Getenv("INSIGHTVM_LIVE_USER"), Password: os.Getenv("INSIGHTVM_LIVE_PASSWORD")}

	// 1. No certificate confirmed: its fingerprint comes back, the password does not go out.
	first := TestInsightVMCredential(args, secrets)
	t.Logf("1st test: %+v", first)
	if first.OK || !first.HostKeyUnconfirmed || first.HostKeyFingerprint == "" {
		t.Fatalf("expected an unconfirmed certificate with its fingerprint, got %+v", first)
	}

	// 2. Confirmed: the credential is tested.
	secrets.HostKey = first.HostKeyFingerprint
	second := TestInsightVMCredential(args, secrets)
	t.Logf("2nd test: %+v", second)
	if !second.OK {
		t.Fatalf("credential test failed after confirming the certificate: %+v", second)
	}

	run := func(name, command string, timeout, maxBytes int) (*ToolResult, []byte) {
		t.Helper()
		reg := NewRegistry([]config.ToolConfig{{Name: name, Command: command, Timeout: timeout, MaxOutputBytes: maxBytes}}, nil)
		res, err := reg.CallTool(name, args, secrets)
		if err != nil || res.IsError {
			t.Fatalf("%s: err=%v result=%+v", name, err, res)
		}
		t.Logf("%s: %s (tool version %q)", name, res.Content, res.ToolVersion)
		if len(res.OutputFiles) != 1 {
			t.Fatalf("%s: %d output files, want 1", name, len(res.OutputFiles))
		}
		doc, err := base64.StdEncoding.DecodeString(res.OutputFiles[0].Data)
		if err != nil {
			t.Fatalf("%s: output is not base64: %v", name, err)
		}
		return res, doc
	}

	// 3. The host assets.
	_, doc := run("insightvm get host assets", builtinInsightVMGetAssets, 300, 10<<20)
	var assets struct {
		Resources []json.RawMessage `json:"resources"`
	}
	if err := json.Unmarshal(doc, &assets); err != nil {
		t.Fatalf("assets: not JSON: %v", err)
	}
	if len(assets.Resources) > 0 {
		t.Logf("first asset: %.600s", assets.Resources[0])
	}

	// 4. The vulnerability findings.
	_, doc = run("insightvm get latest vulnerability results", builtinInsightVMGetResults, 900, 50<<20)
	var findings struct {
		Resources       []json.RawMessage `json:"resources"`
		Vulnerabilities []json.RawMessage `json:"vulnerabilities"`
	}
	if err := json.Unmarshal(doc, &findings); err != nil {
		t.Fatalf("results: not JSON: %v", err)
	}
	if len(findings.Resources) > 0 {
		t.Logf("first asset with findings: %.800s", findings.Resources[0])
	}
	if len(findings.Vulnerabilities) > 0 {
		t.Logf("first vulnerability: %.600s", findings.Vulnerabilities[0])
	}

	// 5. The scan coverage.
	_, table := run("insightvm get scan coverage", builtinInsightVMGetScanCoverage, 120, 2<<20)
	t.Logf("scan coverage:\n%s", table)
	if !strings.HasPrefix(string(table), "target|scan-interval\n") {
		t.Errorf("the table does not start with its header: %.80s", table)
	}
}
