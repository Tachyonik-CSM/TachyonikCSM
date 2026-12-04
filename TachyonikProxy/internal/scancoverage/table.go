// TachyonikProxy
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package scancoverage is the scan coverage table every scanner's coverage
// built-in answers with: which hosts a scanner scans on a schedule, and how
// often, as "target|scan-interval" — one row per address, CIDR network, range
// or hostname, with the longest wait between two scans of it in whole days.
//
// It holds what does not depend on the scanner: reading host lists and cutting
// exclusions out of them (hosts.go), keeping the shortest interval of a target
// several schedules scan, the row order, and the rendering. Reading a
// scanner's own configuration — GMP's tasks, targets and iCalendar schedules
// (internal/gmp/scancoverage), InsightVM's sites and schedules
// (internal/insightvm) — stays with the scanner.
package scancoverage

import (
	"bytes"
	"math"
	"sort"
	"strconv"
	"time"
)

// Header is the table's first line, which is what identifies the file.
const Header = "target|scan-interval"

// Row is one target and its scan interval in days.
type Row struct {
	Target       string
	IntervalDays int
}

// Skipped is a scan task or schedule that contributes no row, and why.
type Skipped struct {
	Task   string
	Reason string
}

// Table is the scan coverage of one scanner.
type Table struct {
	Rows []Row
	// Scheduled is how many tasks or schedules contributed rows.
	Scheduled int
	// Skipped is every task or schedule left out, for the log.
	Skipped []Skipped
}

// Render writes the table: the header, then one "target|days" line per row.
func (t *Table) Render() []byte {
	var b bytes.Buffer
	b.WriteString(Header + "\n")
	for _, r := range t.Rows {
		b.WriteString(r.Target + "|" + strconv.Itoa(r.IntervalDays) + "\n")
	}
	return b.Bytes()
}

// IntervalDays rounds a wait up to whole days, at least one.
func IntervalDays(gap time.Duration) int {
	days := int(math.Ceil(gap.Hours() / 24))
	if days < 1 {
		days = 1
	}
	return days
}

// Collector gathers the targets of every scheduled scan; a target scanned by
// several keeps the shortest interval.
type Collector struct {
	shortest map[string]int
	specs    map[string]Spec
}

// Add records specs as scanned every days days.
func (c *Collector) Add(specs []Spec, days int) {
	if c.shortest == nil {
		c.shortest = map[string]int{}
		c.specs = map[string]Spec{}
	}
	for _, spec := range specs {
		key := spec.String()
		if cur, seen := c.shortest[key]; !seen || days < cur {
			c.shortest[key] = days
		}
		c.specs[key] = spec
	}
}

// Rows returns the rows: addresses in address order, then hostnames
// alphabetically.
func (c *Collector) Rows() []Row {
	rows := make([]Row, 0, len(c.shortest))
	for key, days := range c.shortest {
		rows = append(rows, Row{Target: key, IntervalDays: days})
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := c.specs[rows[i].Target], c.specs[rows[j].Target]
		switch {
		case a.IsAddr() != b.IsAddr():
			return a.IsAddr()
		case !a.IsAddr():
			return a.name < b.name
		case a.lo != b.lo:
			return a.lo.Less(b.lo)
		default:
			return a.hi.Less(b.hi)
		}
	})
	return rows
}
