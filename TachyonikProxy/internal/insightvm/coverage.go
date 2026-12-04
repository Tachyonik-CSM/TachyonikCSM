// TachyonikProxy
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Which hosts the console scans on a schedule, and how often — the InsightVM
// counterpart of an OPENVAS SCAN appliance's scan coverage, as the same
// "target|scan-interval" table (internal/scancoverage,
// docs/plans/insightvm-results-and-coverage.md).
//
// The answer is spread over the console's sites: a site has scan schedules
// and a scope — included and excluded addresses and asset groups — and a
// schedule may scan a subset of that scope instead of all of it. So every
// site is read with its schedules, and for each schedule that will run again:
//
//   - Left out: disabled; without a repeat (one-off); without a next run
//     (nothing left to run); repeating in a unit this client does not know.
//   - Interval, in whole days, at least 1: hour n → ⌈n/24⌉, day n → n, week n
//     → 7n, date-of-month n → 31n, day-of-month n ("the third Friday") → 35n
//     — the longest wait between two runs, as for GMP.
//   - Targets: the schedule's own subset where it names one, else the site's
//     scope. Addresses, CIDR networks, ranges and hostnames are taken as
//     written (a range "a - b" becomes "a-b"); excluded addresses are cut out.
//     An asset group stands for the addresses of its current members, and a
//     dynamic site — whose hosts come from a discovery connection — for those
//     of its current assets: membership as of the call.
//
// A target scanned by several schedules keeps the shortest interval.

package insightvm

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"

	sc "tachyonik/tachyonikproxy/internal/scancoverage"
)

type site struct {
	ID   json.RawMessage `json:"id"`
	Name string          `json:"name"`
	Type string          `json:"type"`
}

type scanSchedule struct {
	ID           json.RawMessage `json:"id"`
	ScanName     string          `json:"scanName"`
	Enabled      *bool           `json:"enabled"`
	NextRuntimes []string        `json:"nextRuntimes"`
	Repeat       *struct {
		Every    string `json:"every"`
		Interval int    `json:"interval"`
	} `json:"repeat"`
	Assets *struct {
		IncludedTargets *struct {
			Addresses []string `json:"addresses"`
		} `json:"includedTargets"`
		ExcludedTargets *struct {
			Addresses []string `json:"addresses"`
		} `json:"excludedTargets"`
		IncludedAssetGroups *struct {
			AssetGroupIDs []json.RawMessage `json:"assetGroupIDs"`
		} `json:"includedAssetGroups"`
		ExcludedAssetGroups *struct {
			AssetGroupIDs []json.RawMessage `json:"assetGroupIDs"`
		} `json:"excludedAssetGroups"`
	} `json:"assets"`
}

// repeatDays is the longest wait between two runs of a repeat, in days.
func repeatDays(every string, interval int) (int, error) {
	if interval < 1 {
		interval = 1
	}
	switch every {
	case "hour":
		return int(math.Ceil(float64(interval) / 24)), nil
	case "day":
		return interval, nil
	case "week":
		return 7 * interval, nil
	case "date-of-month":
		return 31 * interval, nil
	case "day-of-month":
		return 35 * interval, nil
	}
	return 0, fmt.Errorf("it repeats every %q, which this client does not know", every)
}

// coverageReader reads what the schedules need, each thing once.
type coverageReader struct {
	c   *Client
	ctx context.Context

	assetIPs map[string][]string // asset id → its addresses
	groups   map[string][]string // asset group id → its members' addresses
}

// ScanCoverage works out the table. Whether a schedule will run again is the
// console's word (its next run times).
func (c *Client) ScanCoverage() (*sc.Table, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.Timeout)
	defer cancel()
	r := &coverageReader{c: c, ctx: ctx, groups: map[string][]string{}}

	var sites []site
	if _, err := c.readAll(ctx, "/api/3/sites", "id,ASC", "sites", func(raw json.RawMessage) error {
		var s site
		if err := json.Unmarshal(raw, &s); err != nil {
			return fmt.Errorf("a site could not be read: %w", err)
		}
		sites = append(sites, s)
		return nil
	}); err != nil {
		return nil, err
	}

	table := &sc.Table{}
	var rows sc.Collector
	for _, s := range sites {
		id := string(s.ID)
		var schedules []scanSchedule
		if _, err := c.readAll(ctx, "/api/3/sites/"+id+"/scan_schedules", "", "scan schedules of site "+id, func(raw json.RawMessage) error {
			var sch scanSchedule
			if err := json.Unmarshal(raw, &sch); err != nil {
				return fmt.Errorf("a scan schedule of site %s could not be read: %w", id, err)
			}
			schedules = append(schedules, sch)
			return nil
		}); err != nil {
			return nil, err
		}

		var scope []sc.Spec // the site's, read when a schedule needs it
		scopeRead := false
		for _, sch := range schedules {
			name := fmt.Sprintf("site %q, schedule %s", s.Name, string(sch.ID))
			if sch.ScanName != "" {
				name = fmt.Sprintf("site %q, schedule %q", s.Name, sch.ScanName)
			}
			skip := func(reason string) { table.Skipped = append(table.Skipped, sc.Skipped{Task: name, Reason: reason}) }
			switch {
			case sch.Enabled != nil && !*sch.Enabled:
				skip("disabled")
				continue
			case sch.Repeat == nil || sch.Repeat.Every == "":
				skip("does not repeat")
				continue
			case len(sch.NextRuntimes) == 0:
				skip("has no run left")
				continue
			}
			days, err := repeatDays(sch.Repeat.Every, sch.Repeat.Interval)
			if err != nil {
				skip(err.Error())
				continue
			}

			var targets []sc.Spec
			if sub := sch.Assets; sub != nil && (sub.IncludedTargets != nil && len(sub.IncludedTargets.Addresses) > 0 ||
				sub.IncludedAssetGroups != nil && len(sub.IncludedAssetGroups.AssetGroupIDs) > 0) {
				var inc, exc []sc.Spec
				if sub.IncludedTargets != nil {
					inc = append(inc, specs(sub.IncludedTargets.Addresses)...)
				}
				if sub.IncludedAssetGroups != nil {
					got, err := r.groupSpecs(sub.IncludedAssetGroups.AssetGroupIDs)
					if err != nil {
						return nil, err
					}
					inc = append(inc, got...)
				}
				if sub.ExcludedTargets != nil {
					exc = append(exc, specs(sub.ExcludedTargets.Addresses)...)
				}
				if sub.ExcludedAssetGroups != nil {
					got, err := r.groupSpecs(sub.ExcludedAssetGroups.AssetGroupIDs)
					if err != nil {
						return nil, err
					}
					exc = append(exc, got...)
				}
				targets = sc.Subtract(inc, exc)
			} else {
				if !scopeRead {
					if scope, err = r.siteScope(s); err != nil {
						return nil, err
					}
					scopeRead = true
				}
				targets = scope
			}
			if len(targets) == 0 {
				skip("scans no address")
				continue
			}
			table.Scheduled++
			rows.Add(targets, days)
		}
	}
	table.Rows = rows.Rows()
	return table, nil
}

// specs reads addresses as the console writes them; what is no address form
// nor hostname is left out.
func specs(addresses []string) []sc.Spec {
	var out []sc.Spec
	for _, a := range addresses {
		if s, ok := sc.Parse(a); ok {
			out = append(out, s)
		}
	}
	return out
}

// siteScope is what a site scans when a schedule names no subset: its
// included targets and asset groups without its excluded ones; for a dynamic
// site, the addresses of its current assets.
func (r *coverageReader) siteScope(s site) ([]sc.Spec, error) {
	id := string(s.ID)
	base := "/api/3/sites/" + id
	if s.Type == "dynamic" {
		var ips []string
		if _, err := r.c.readAll(r.ctx, base+"/assets", "id,ASC", "assets of site "+id, func(raw json.RawMessage) error {
			ips = append(ips, assetAddresses(raw)...)
			return nil
		}); err != nil {
			return nil, err
		}
		return specs(ips), nil
	}

	var inc, exc struct {
		Addresses []string `json:"addresses"`
	}
	if err := r.c.getObject(r.ctx, base+"/included_targets", &inc); err != nil {
		return nil, err
	}
	if err := r.c.getObject(r.ctx, base+"/excluded_targets", &exc); err != nil {
		return nil, err
	}
	include := specs(inc.Addresses)
	exclude := specs(exc.Addresses)
	for _, which := range []string{"included_asset_groups", "excluded_asset_groups"} {
		var ids []json.RawMessage
		if _, err := r.c.readAll(r.ctx, base+"/"+which, "", which+" of site "+id, func(raw json.RawMessage) error {
			var g struct {
				ID json.RawMessage `json:"id"`
			}
			if err := json.Unmarshal(raw, &g); err == nil && len(g.ID) > 0 {
				ids = append(ids, g.ID)
			}
			return nil
		}); err != nil {
			return nil, err
		}
		got, err := r.groupSpecs(ids)
		if err != nil {
			return nil, err
		}
		if which == "included_asset_groups" {
			include = append(include, got...)
		} else {
			exclude = append(exclude, got...)
		}
	}
	return sc.Subtract(include, exclude), nil
}

// groupSpecs is the addresses of the current members of the asset groups.
func (r *coverageReader) groupSpecs(ids []json.RawMessage) ([]sc.Spec, error) {
	var out []sc.Spec
	for _, raw := range ids {
		id := string(raw)
		if n, err := strconv.Unquote(id); err == nil {
			id = n
		}
		ips, ok := r.groups[id]
		if !ok {
			var members []string
			if _, err := r.c.readAll(r.ctx, "/api/3/asset_groups/"+id+"/assets", "", "members of asset group "+id, func(m json.RawMessage) error {
				members = append(members, string(m))
				return nil
			}); err != nil {
				return nil, err
			}
			if err := r.loadAssetIPs(); err != nil {
				return nil, err
			}
			for _, m := range members {
				ips = append(ips, r.assetIPs[m]...)
			}
			r.groups[id] = ips
		}
		out = append(out, specs(ips)...)
	}
	return out, nil
}

// loadAssetIPs reads the inventory once, for the members of asset groups.
func (r *coverageReader) loadAssetIPs() error {
	if r.assetIPs != nil {
		return nil
	}
	r.assetIPs = map[string][]string{}
	assets, _, err := r.c.allAssets(r.ctx, 0)
	if err != nil {
		return err
	}
	for _, a := range assets {
		var x struct {
			ID json.RawMessage `json:"id"`
		}
		if json.Unmarshal(a, &x) == nil && len(x.ID) > 0 {
			r.assetIPs[string(x.ID)] = assetAddresses(a)
		}
	}
	return nil
}

// assetAddresses is an asset's addresses: "ip" and those of "addresses",
// each once.
func assetAddresses(raw json.RawMessage) []string {
	var a struct {
		IP        string `json:"ip"`
		Addresses []struct {
			IP string `json:"ip"`
		} `json:"addresses"`
	}
	if json.Unmarshal(raw, &a) != nil {
		return nil
	}
	all := []string{a.IP}
	for _, x := range a.Addresses {
		all = append(all, x.IP)
	}
	seen := map[string]bool{}
	var out []string
	for _, ip := range all {
		if ip != "" && !seen[ip] {
			seen[ip] = true
			out = append(out, ip)
		}
	}
	return out
}
