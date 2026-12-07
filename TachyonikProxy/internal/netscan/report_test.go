// TachyonikProxy
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests the last sweep's report for the platform and the sweep started on its
// request (docs/plans/proxy-scan-results-and-orphaned-tools.md): titles and
// Server headers instead of bodies, times and trigger, nothing before the
// first sweep, and one sweep at a time.

package netscan

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPageTitle(t *testing.T) {
	for body, want := range map[string]string{
		"<html><head><TITLE lang=en>\n  Greenbone\tSecurity &amp; Assistant </TITLE></head>": "Greenbone Security & Assistant",
		"<title></title>":          "",
		"no title here":            "",
		"<title>a</title><title>b": "a",
		"<title>" + strings.Repeat("x", 300) + "</title>": strings.Repeat("x", 200),
	} {
		if got := PageTitle(body); got != want {
			t.Errorf("PageTitle(%.40q) = %q, want %q", body, got, want)
		}
	}
}

func TestReportBeforeTheFirstSweep(t *testing.T) {
	r := ReportOf(Snapshot{Network: "10.0.0.0/24"})
	if r.Ready || r.FinishedAt != nil || len(r.Hosts) != 0 || r.Hosts == nil {
		t.Fatalf("report %+v", r)
	}
	var nilScanner *Scanner
	if nilScanner.Report().Ready {
		t.Fatal("a nil scanner reported a sweep")
	}
}

func TestReportLeavesTheBodiesOut(t *testing.T) {
	started := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	r := ReportOf(Snapshot{
		Ready: true, Network: "10.0.0.0/24", Networks: []string{"10.0.0.0/24"}, Ports: []int{443},
		LastScan: started, DurationMS: 1500, Trigger: TriggerManual,
		Hosts: []Host{{IP: "10.0.0.5", Port: 443, Status: 200, Body: "<title>OPENVAS SCAN</title>secret page",
			Headers: map[string]string{"server": "nginx/1.25"}, CertSubject: "CN=gsa"}},
	})
	if !r.Ready || r.Trigger != "manual" || !r.StartedAt.Equal(started) || !r.FinishedAt.Equal(started.Add(1500*time.Millisecond)) {
		t.Fatalf("report %+v", r)
	}
	h := r.Hosts[0]
	if h.Title != "OPENVAS SCAN" || h.Server != "nginx/1.25" || h.CertSubject != "CN=gsa" {
		t.Fatalf("host %+v", h)
	}
	raw, _ := json.Marshal(r)
	if strings.Contains(string(raw), "secret page") || strings.Contains(string(raw), `"body"`) {
		t.Fatalf("the body reached the report: %s", raw)
	}
}

func TestRunNowSweepsOnceAtATime(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		fmt.Fprint(w, "<title>lab</title>")
	}))
	defer srv.Close()
	host, port := splitHostPort(t, srv.URL)
	s, err := New(Config{Network: host + "/32", Ports: []int{port}, Concurrency: 2, TimeoutSeconds: 10})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if !s.RunNow() {
		t.Fatal("the first sweep did not start")
	}
	if s.RunNow() {
		t.Fatal("a second sweep started while the first ran")
	}
	// The schedule's sweep is skipped meanwhile, returning at once.
	done := make(chan struct{})
	go func() { s.sweep(context.Background(), TriggerSchedule); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the scheduled sweep waited for the manual one")
	}

	close(release)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && !s.Report().Ready; time.Sleep(5 * time.Millisecond) {
	}
	r := s.Report()
	if !r.Ready || r.Trigger != TriggerManual || len(r.Hosts) != 1 || r.Hosts[0].Title != "lab" || len(r.Ports) != 1 {
		t.Fatalf("report %+v", r)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && s.busy.Load(); time.Sleep(5 * time.Millisecond) {
	}
	if !s.RunNow() {
		t.Fatal("no sweep could start after the first finished")
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && s.busy.Load(); time.Sleep(5 * time.Millisecond) {
	}
}
