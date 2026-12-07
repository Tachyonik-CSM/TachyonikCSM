// TachyonikProxy
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests netscan/run and netscan/get
// (docs/plans/proxy-scan-results-and-orphaned-tools.md): a sweep started or
// refused as already running, the last sweep's report, and an error on a
// proxy without a sweep.

package mcpserver

import (
	"encoding/json"
	"testing"

	"tachyonik/tachyonikproxy/internal/netscan"
)

// runnableSweep stands in for a scanner that can be asked to sweep now.
type runnableSweep struct {
	running bool
	runs    int
	report  netscan.Report
}

func (s *runnableSweep) Snapshot() netscan.Snapshot { return netscan.Snapshot{Ready: true} }
func (s *runnableSweep) Report() netscan.Report     { return s.report }
func (s *runnableSweep) RunNow() bool {
	if s.running {
		return false
	}
	s.running = true
	s.runs++
	return true
}

func call(t *testing.T, s *Server, method string) *Response {
	t.Helper()
	return s.HandleRequest([]byte(`{"jsonrpc":"2.0","id":1,"method":"` + method + `"}`))
}

func TestNetScanRunStartsOneSweep(t *testing.T) {
	sweep := &runnableSweep{}
	s, _ := newTestServer(t, sweep)
	for _, want := range []string{"started", "alreadyRunning"} {
		resp := call(t, s, "netscan/run")
		if resp.Error != nil {
			t.Fatalf("netscan/run: %+v", resp.Error)
		}
		if got := resp.Result.(NetScanRunResult).Status; got != want {
			t.Errorf("status %q, want %q", got, want)
		}
	}
	if sweep.runs != 1 {
		t.Errorf("%d sweeps started, want 1", sweep.runs)
	}
}

func TestNetScanGetAnswersTheReport(t *testing.T) {
	sweep := &runnableSweep{report: netscan.Report{Ready: true, Trigger: "schedule",
		Hosts: []netscan.ReportHost{{IP: "10.0.0.5", Port: 443, Title: "OPENVAS SCAN"}}}}
	s, _ := newTestServer(t, sweep)
	resp := call(t, s, "netscan/get")
	if resp.Error != nil {
		t.Fatalf("netscan/get: %+v", resp.Error)
	}
	raw, _ := json.Marshal(resp.Result)
	var got netscan.Report
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Ready || got.Trigger != "schedule" || len(got.Hosts) != 1 || got.Hosts[0].Title != "OPENVAS SCAN" {
		t.Fatalf("report %s", raw)
	}
}

func TestNetScanWithoutASweep(t *testing.T) {
	var nilScanner *netscan.Scanner
	for name, provider := range map[string]interface{ Snapshot() netscan.Snapshot }{"nil": nil, "nil scanner": nilScanner} {
		s, _ := newTestServer(t, provider)
		for _, m := range []string{"netscan/run", "netscan/get"} {
			resp := call(t, s, m)
			if resp.Error == nil || resp.Error.Code != codeServerError || resp.Error.Message != errNetScanDisabled {
				t.Errorf("%s, %s: %+v", name, m, resp)
			}
		}
	}
}
