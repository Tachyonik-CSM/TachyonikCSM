// TachyonikProxy
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests reading host lists — every form, InsightVM's spaced range included —
// cutting exclusions out of them, and the table's shortest interval and order.

package scancoverage

import (
	"strings"
	"testing"
)

func TestAHostListBecomesOneEntryEach(t *testing.T) {
	specs, invalid := ParseList("192.168.1.5, 10.0.0.0/24,10.1.1.1-20 ,10.2.0.1-10.2.0.9, web-01.example.org, 2001:db8::1, 192.168.2.7/32, bad|name, 10.3.0.1 - 10.3.0.9")
	var got []string
	for _, s := range specs {
		got = append(got, s.String())
	}
	want := "192.168.1.5 10.0.0.0/24 10.1.1.1-10.1.1.20 10.2.0.1-10.2.0.9 web-01.example.org 2001:db8::1 192.168.2.7 10.3.0.1-10.3.0.9"
	if strings.Join(got, " ") != want {
		t.Errorf("got %v\nwant %s", got, want)
	}
	if len(invalid) != 1 || invalid[0] != "bad|name" {
		t.Errorf("invalid = %v", invalid)
	}
}

func TestExcludedHostsAreCutOut(t *testing.T) {
	inc, _ := ParseList("10.0.0.0/24, 10.9.9.9, host-a, host-b")
	exc, _ := ParseList("10.0.0.5, 10.0.0.10-10.0.0.20, 10.0.0.255, host-b, 2001:db8::1")
	var got []string
	for _, s := range Subtract(inc, exc) {
		got = append(got, s.String())
	}
	want := "10.0.0.0-10.0.0.4 10.0.0.6-10.0.0.9 10.0.0.21-10.0.0.254 10.9.9.9 host-a"
	if strings.Join(got, " ") != want {
		t.Errorf("got %v\nwant %s", got, want)
	}
}

func TestATargetKeepsItsShortestIntervalInOrder(t *testing.T) {
	var c Collector
	a, _ := ParseList("10.0.0.9, host-b, 10.0.0.0/30")
	b, _ := ParseList("10.0.0.9, host-a")
	c.Add(a, 7)
	c.Add(b, 1)
	table := Table{Rows: c.Rows()}
	want := Header + "\n10.0.0.0/30|7\n10.0.0.9|1\nhost-a|1\nhost-b|7\n"
	if got := string(table.Render()); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}
