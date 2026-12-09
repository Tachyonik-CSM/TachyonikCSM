// TachyonikLib
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package toolmocks decides, from the live tool catalogue, which tools the
// user has in each mock scenario, and what that makes of their capabilities
// (docs/plans/live-tool-catalogue-mocks.md, PA-CAT-08).
//
// Routines are validated against the mock answers of several managers:
// ResourceManager's tools.list, ToolManager's capabilities.get and AIManager's
// tool catalogue lists. They must tell one story: when capabilities.get calls
// a capability managed by a tool kind, tools.list has a tool of that kind.
// So the decision is made once, here, from the same catalogue, and each
// manager builds its own answers from it.
//
// The two scenarios without tools have none. In the registered scenarios each
// enabled tool kind that provides a capability is connected (ready to use),
// not connected (lacking its credential or, for a kind that needs none, not
// reporting) or absent: in the first three registered scenarios every kind is
// connected, not connected and absent in turn, so every capability is managed,
// available and missing at least once; in the others kind j is in state
// (j + r) mod 3 for registered scenario r, so kinds differ and rules that
// combine capabilities meet a mix (D2). A capability's status follows by the
// rules of docs/specs/02-tool-and-capability-status.md.
package toolmocks

import (
	"sort"

	"tachyonik/lib/apicatalogue"
)

// Kind is a tool kind of the catalogue, as far as the mocks need it.
type Kind struct {
	ID      int64
	Name    string
	Enabled bool
	// CredentialType is what a tool of the kind signs in with; "" for none.
	CredentialType string
	// The capabilities the kind performs with its tool rules, and those it
	// covers only by hand.
	AutomatedCapabilityIDs []int64
	ManualCapabilityIDs    []int64
}

// Capability is a capability of the catalogue.
type Capability struct {
	ID      int64
	Name    string
	Enabled bool
}

// Catalogue is the live tool catalogue.
type Catalogue struct {
	Kinds        []Kind
	Capabilities []Capability
}

// Tool is a tool the user has in a scenario.
type Tool struct {
	Kind Kind
	// Connected: ready to be used. A tool that is not connected lacks its
	// credential (for a kind that needs one).
	Connected bool
}

// Capability statuses, as capabilities.get answers them.
const (
	Managed   = "managed"
	Available = "available"
	Missing   = "missing"
)

// Status is one capability's status in a scenario, with the tool kinds that
// make it so: for managed those connected that automate it, for available
// those the user has that cover it. Kinds are by name, sorted.
type Status struct {
	Name   string
	Status string
	Kinds  []string
}

// state of a kind in a scenario.
const (
	connected = iota
	notConnected
	absent
)

// NoTools reports whether the user has no tools in scenario.
func NoTools(scenario string) bool {
	return scenario == "anonymous-at-source-limit" || scenario == "admin-empty"
}

// registeredIndex is the scenario's position among those with tools, or -1.
func registeredIndex(scenario string) int {
	r := 0
	for _, sc := range apicatalogue.Scenarios {
		if NoTools(sc) {
			continue
		}
		if sc == scenario {
			return r
		}
		r++
	}
	return -1
}

// providingKinds are the enabled kinds that provide at least one capability,
// by id.
func providingKinds(cat Catalogue) []Kind {
	var out []Kind
	for _, k := range cat.Kinds {
		if k.Enabled && len(k.AutomatedCapabilityIDs)+len(k.ManualCapabilityIDs) > 0 {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Tools are the tools the user has in scenario, by kind id. None in an
// unknown scenario.
func Tools(cat Catalogue, scenario string) []Tool {
	r := registeredIndex(scenario)
	if r < 0 {
		return nil
	}
	var out []Tool
	for j, k := range providingKinds(cat) {
		state := r
		if r >= 3 {
			state = (j + r) % 3
		}
		switch state {
		case connected:
			out = append(out, Tool{Kind: k, Connected: true})
		case notConnected:
			out = append(out, Tool{Kind: k, Connected: false})
		}
	}
	return out
}

// Capabilities are the enabled capabilities by name with their status in
// scenario.
func Capabilities(cat Catalogue, scenario string) []Status {
	tools := Tools(cat, scenario)
	var caps []Capability
	for _, c := range cat.Capabilities {
		if c.Enabled {
			caps = append(caps, c)
		}
	}
	sort.Slice(caps, func(i, j int) bool { return caps[i].Name < caps[j].Name })

	out := make([]Status, 0, len(caps))
	for _, c := range caps {
		var managedBy, coveredBy []string
		for _, t := range tools {
			automates := contains(t.Kind.AutomatedCapabilityIDs, c.ID)
			if automates && t.Connected {
				managedBy = append(managedBy, t.Kind.Name)
			}
			if automates || contains(t.Kind.ManualCapabilityIDs, c.ID) {
				coveredBy = append(coveredBy, t.Kind.Name)
			}
		}
		s := Status{Name: c.Name, Status: Missing}
		switch {
		case len(managedBy) > 0:
			s.Status, s.Kinds = Managed, sorted(managedBy)
		case len(coveredBy) > 0:
			s.Status, s.Kinds = Available, sorted(coveredBy)
		}
		out = append(out, s)
	}
	return out
}

func contains(ids []int64, id int64) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

func sorted(names []string) []string {
	sort.Strings(names)
	return names
}
