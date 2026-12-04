// TachyonikProxy
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// The console's current vulnerability findings, the InsightVM counterpart of
// an OPENVAS SCAN appliance's latest report results
// (docs/plans/insightvm-results-and-coverage.md).
//
// InsightVM keeps no per-scan result list in its API; it keeps each asset's
// current findings — the outcome of its latest assessment. They are read in
// three steps: the inventory (as HostAssets reads it), the findings of every
// asset whose vulnerability counts are not all zero, and the definition of
// each distinct vulnerability found, once. Findings and definitions are read
// at most findingsWorkers at a time.
//
// The console's exceptions apply, as an appliance's overrides do: a finding
// whose every instance is excepted ("invulnerable") and every result
// "…-with-exception-applied" are left out; an asset left without findings is
// left out of the document.
//
// The document is the console's own field names, joined and trimmed — trimming
// only deletes:
//
//	{"resources": [ <asset as HostAssets keeps it, plus "findings": [<finding>…]> ],
//	 "vulnerabilities": [ <definition>… ]}
//
// A finding keeps id, status, since, instances and its results' port,
// protocol, status, since, checkId, key and reintroduced; the result's proof
// (HTML, often several KB) and exceptions go. A definition keeps what names
// and scores it; its description and PCI detail go. Links go everywhere.

package insightvm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
)

// findingsWorkers bounds the requests in flight for findings and definitions.
const findingsWorkers = 4

// keptResultStatuses are the result statuses that report a vulnerability
// without an exception applied.
var keptResultStatuses = map[string]bool{
	"vulnerable":           true,
	"vulnerable-version":   true,
	"vulnerable-potential": true,
}

var keptResultFields = []string{"port", "protocol", "status", "since", "checkId", "key", "reintroduced"}

var keptVulnerabilityFields = []string{
	"id", "title", "severity", "severityScore", "riskScore", "cvss", "cves",
	"categories", "added", "published", "modified", "exploits", "malwareKits",
	"denialOfService", "fixAvailable",
}

// Findings is the console's current findings, cut down and joined.
type Findings struct {
	// Document is the JSON document described in the file comment.
	Document []byte
	// Assets is how many assets have findings; Findings and Vulnerabilities
	// how many findings and distinct vulnerabilities the document holds.
	Assets, Findings, Vulnerabilities int
}

type findingsDocument struct {
	Resources       []json.RawMessage `json:"resources"`
	Vulnerabilities []json.RawMessage `json:"vulnerabilities"`
}

// Findings returns the current findings of every asset the account may see.
func (c *Client) Findings() (*Findings, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.Timeout)
	defer cancel()

	assets, _, err := c.allAssets(ctx, 0)
	if err != nil {
		return nil, err
	}

	// Which assets to ask: those whose counts are not all zero. An asset that
	// states no counts is asked too.
	type job struct {
		index int
		id    string
	}
	var jobs []job
	for i, raw := range assets {
		var a struct {
			ID              json.RawMessage `json:"id"`
			Vulnerabilities *struct {
				Total *int `json:"total"`
			} `json:"vulnerabilities"`
		}
		if json.Unmarshal(raw, &a) != nil || len(a.ID) == 0 {
			continue
		}
		if a.Vulnerabilities != nil && a.Vulnerabilities.Total != nil && *a.Vulnerabilities.Total == 0 {
			continue
		}
		jobs = append(jobs, job{index: i, id: string(a.ID)})
	}

	findings := make([][]json.RawMessage, len(assets))
	err = parallel(ctx, len(jobs), func(ctx context.Context, n int) error {
		j := jobs[n]
		var kept []json.RawMessage
		path := "/api/3/assets/" + url.PathEscape(j.id) + "/vulnerabilities"
		_, err := c.readAll(ctx, path, "", "findings of asset "+j.id, func(raw json.RawMessage) error {
			f, ok, err := trimFinding(raw)
			if err != nil {
				return fmt.Errorf("a finding of asset %s: %w", j.id, err)
			}
			if ok {
				kept = append(kept, f)
			}
			return nil
		})
		findings[j.index] = kept
		return err
	})
	if err != nil {
		return nil, err
	}

	// The distinct vulnerabilities, each read once.
	seen := map[string]bool{}
	var ids []string
	for _, fs := range findings {
		for _, f := range fs {
			var x struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(f, &x) == nil && x.ID != "" && !seen[x.ID] {
				seen[x.ID] = true
				ids = append(ids, x.ID)
			}
		}
	}
	sort.Strings(ids)
	definitions := make([]json.RawMessage, len(ids))
	err = parallel(ctx, len(ids), func(ctx context.Context, n int) error {
		var full map[string]json.RawMessage
		if err := c.getObject(ctx, "/api/3/vulnerabilities/"+url.PathEscape(ids[n]), &full); err != nil {
			return fmt.Errorf("vulnerability %s: %w", ids[n], err)
		}
		def, err := keep(full, keptVulnerabilityFields)
		if err != nil {
			return err
		}
		definitions[n] = def
		return nil
	})
	if err != nil {
		return nil, err
	}

	doc := findingsDocument{Resources: []json.RawMessage{}, Vulnerabilities: nonNil(definitions)}
	result := &Findings{Vulnerabilities: len(ids)}
	size := 0
	for i, fs := range findings {
		if len(fs) == 0 {
			continue
		}
		withFindings, err := addField(assets[i], "findings", fs)
		if err != nil {
			return nil, err
		}
		size += len(withFindings) + 1
		if c.MaxDocumentBytes > 0 && size > c.MaxDocumentBytes {
			return nil, &DocumentTooLargeError{Limit: c.MaxDocumentBytes}
		}
		doc.Resources = append(doc.Resources, withFindings)
		result.Assets++
		result.Findings += len(fs)
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("could not build the findings document: %w", err)
	}
	if c.MaxDocumentBytes > 0 && len(b) > c.MaxDocumentBytes {
		return nil, &DocumentTooLargeError{Limit: c.MaxDocumentBytes}
	}
	result.Document = b
	return result, nil
}

// trimFinding cuts a finding down and reports whether it stays: not when every
// instance is excepted, nor when none of its results is a kept status. A
// finding that lists no results at all stays as the console sent its status.
func trimFinding(raw json.RawMessage) (json.RawMessage, bool, error) {
	var full map[string]json.RawMessage
	if err := json.Unmarshal(raw, &full); err != nil {
		return nil, false, fmt.Errorf("not a finding object: %w", err)
	}
	var status string
	_ = json.Unmarshal(full["status"], &status)
	if status == "invulnerable" || status == "no-results" {
		return nil, false, nil
	}
	out, err := keepMap(full, []string{"id", "status", "since", "instances"})
	if err != nil {
		return nil, false, err
	}
	if rs, ok := full["results"]; ok && string(rs) != "null" {
		var results []map[string]json.RawMessage
		if err := json.Unmarshal(rs, &results); err != nil {
			return nil, false, fmt.Errorf("its results could not be read: %w", err)
		}
		var kept []json.RawMessage
		for _, r := range results {
			var st string
			_ = json.Unmarshal(r["status"], &st)
			if !keptResultStatuses[st] {
				continue
			}
			k, err := keep(r, keptResultFields)
			if err != nil {
				return nil, false, err
			}
			kept = append(kept, k)
		}
		if len(results) > 0 && len(kept) == 0 {
			return nil, false, nil
		}
		b, _ := json.Marshal(nonNil(kept))
		out["results"] = b
	}
	b, err := json.Marshal(out)
	return b, err == nil, err
}

// keep returns obj with only the named fields, links never among them.
func keep(obj map[string]json.RawMessage, fields []string) (json.RawMessage, error) {
	out, err := keepMap(obj, fields)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func keepMap(obj map[string]json.RawMessage, fields []string) (map[string]json.RawMessage, error) {
	out := make(map[string]json.RawMessage, len(fields))
	for _, k := range fields {
		if v, ok := obj[k]; ok {
			out[k] = dropLinks(v)
		}
	}
	return out, nil
}

// dropLinks removes "links" from an object value at any depth (cvss carries
// its own); other values pass unchanged.
func dropLinks(v json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(v))
	if !strings.HasPrefix(trimmed, "{") {
		return v
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(v, &m) != nil {
		return v
	}
	delete(m, "links")
	for k, sub := range m {
		m[k] = dropLinks(sub)
	}
	b, err := json.Marshal(m)
	if err != nil {
		return v
	}
	return b
}

// addField returns the object raw with one more field.
func addField(raw json.RawMessage, name string, value interface{}) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	b, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	m[name] = b
	return json.Marshal(m)
}

// parallel runs work(0..n-1) with at most findingsWorkers at a time and
// returns the first error, cancelling the rest.
func parallel(ctx context.Context, n int, work func(context.Context, int) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg      sync.WaitGroup
		once    sync.Once
		firstEr error
		next    = make(chan int)
	)
	for w := 0; w < findingsWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				if err := work(ctx, i); err != nil {
					once.Do(func() { firstEr = err; cancel() })
				}
			}
		}()
	}
feed:
	for i := 0; i < n; i++ {
		select {
		case next <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(next)
	wg.Wait()
	if firstEr == nil && ctx.Err() != nil && ctx.Err() != context.Canceled {
		firstEr = ctx.Err()
	}
	return firstEr
}
