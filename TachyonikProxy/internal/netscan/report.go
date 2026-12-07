// TachyonikProxy
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// The last sweep as the platform keeps it (netscan/get,
// docs/plans/proxy-scan-results-and-orphaned-tools.md): what answered, with
// each page's title and Server header instead of its body. The bodies stay on
// the proxy, for the routines: they can be large and hold the content of
// internal web pages, which the platform has no reason to store.

package netscan

import (
	"html"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// maxReportText is the most characters kept of a page title or Server header.
const maxReportText = 200

// ReportHost is one answering address and port, without its body.
type ReportHost struct {
	IP           string   `json:"ip"`
	Network      string   `json:"network"`
	Port         int      `json:"port"`
	URL          string   `json:"url"`
	FinalURL     string   `json:"finalUrl"`
	Status       int      `json:"status"`
	Title        string   `json:"title"`
	Server       string   `json:"server"`
	TLSTrusted   bool     `json:"tlsTrusted"`
	CertSubject  string   `json:"certSubject"`
	CertIssuer   string   `json:"certIssuer"`
	CertDNSNames []string `json:"certDnsNames"`
	CertNotAfter string   `json:"certNotAfter"`
	Error        string   `json:"error"`
}

// Report is the last completed sweep. Ready is false before the first one
// finished; then there are no hosts and no times.
type Report struct {
	Ready      bool         `json:"ready"`
	Network    string       `json:"network"`
	Networks   []string     `json:"networks"`
	Ports      []int        `json:"ports"`
	Trigger    string       `json:"trigger,omitempty"`
	StartedAt  *time.Time   `json:"startedAt,omitempty"`
	FinishedAt *time.Time   `json:"finishedAt,omitempty"`
	DurationMS int64        `json:"durationMs"`
	Hosts      []ReportHost `json:"hosts"`
}

// Report builds the report of the last completed sweep. A nil receiver
// (netscan disabled) reports one that is not ready.
func (s *Scanner) Report() Report {
	return ReportOf(s.Snapshot())
}

// ReportOf builds the report of a snapshot.
func ReportOf(snap Snapshot) Report {
	r := Report{
		Ready:    snap.Ready,
		Network:  snap.Network,
		Networks: append([]string{}, snap.Networks...),
		Ports:    append([]int{}, snap.Ports...),
		Hosts:    []ReportHost{},
	}
	if !snap.Ready {
		return r
	}
	r.Trigger = snap.Trigger
	r.DurationMS = snap.DurationMS
	if !snap.LastScan.IsZero() {
		started := snap.LastScan
		finished := started.Add(time.Duration(snap.DurationMS) * time.Millisecond)
		r.StartedAt, r.FinishedAt = &started, &finished
	}
	for _, h := range snap.Hosts {
		names := append([]string{}, h.CertDNSNames...)
		r.Hosts = append(r.Hosts, ReportHost{
			IP: h.IP, Network: h.Network, Port: h.Port, URL: h.URL, FinalURL: h.FinalURL, Status: h.Status,
			Title:      PageTitle(h.Body),
			Server:     shortText(h.Headers["server"]),
			TLSTrusted: h.TLSTrusted, CertSubject: h.CertSubject, CertIssuer: h.CertIssuer,
			CertDNSNames: names, CertNotAfter: h.CertNotAfter, Error: h.Error,
		})
	}
	return r
}

var titlePattern = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title\s*>`)

// PageTitle is the text of a page's first <title>, entities decoded,
// whitespace collapsed and cut to maxReportText characters; "" without one.
func PageTitle(body string) string {
	m := titlePattern.FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	return shortText(html.UnescapeString(m[1]))
}

// shortText collapses whitespace, drops control characters and cuts to
// maxReportText characters.
func shortText(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) > maxReportText {
		s = string([]rune(s)[:maxReportText])
	}
	return s
}
