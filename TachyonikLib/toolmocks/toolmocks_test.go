// TachyonikLib
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests how the scenarios' tools are decided (D2 of
// docs/plans/live-tool-catalogue-mocks.md): none without tools, every
// capability managed, available and missing somewhere, the mixed scenarios
// mixed, and the statuses following from the tools.

package toolmocks

import (
	"testing"

	"tachyonik/lib/apicatalogue"
)

func catalogue() Catalogue {
	return Catalogue{
		Kinds: []Kind{
			{ID: 3, Name: "Nmap", Enabled: true, AutomatedCapabilityIDs: []int64{1}},
			{ID: 7, Name: "Greenbone", Enabled: true, CredentialType: "username-password", ManualCapabilityIDs: []int64{2}},
			{ID: 8, Name: "InsightVM", Enabled: true, CredentialType: "username-password", AutomatedCapabilityIDs: []int64{3}},
			{ID: 9, Name: "Unused", Enabled: true},
			{ID: 10, Name: "Disabled", Enabled: false, AutomatedCapabilityIDs: []int64{1}},
		},
		Capabilities: []Capability{
			{ID: 1, Name: "Host detection", Enabled: true},
			{ID: 2, Name: "Vulnerability detection", Enabled: true},
			{ID: 3, Name: "Host information", Enabled: true},
			{ID: 4, Name: "Firewall", Enabled: true},
			{ID: 5, Name: "Hidden", Enabled: false},
		},
	}
}

func TestTheScenariosWithoutToolsHaveNone(t *testing.T) {
	for _, sc := range []string{"anonymous-at-source-limit", "admin-empty", "unknown"} {
		if tools := Tools(catalogue(), sc); len(tools) != 0 {
			t.Errorf("%s: %d tools, want none", sc, len(tools))
		}
		for _, s := range Capabilities(catalogue(), sc) {
			if s.Status != Missing {
				t.Errorf("%s: %s is %s, want missing", sc, s.Name, s.Status)
			}
		}
	}
}

func TestEveryCapabilityTakesEveryStatusItCan(t *testing.T) {
	seen := map[string]map[string]bool{}
	for _, sc := range apicatalogue.Scenarios {
		for _, s := range Capabilities(catalogue(), sc) {
			if seen[s.Name] == nil {
				seen[s.Name] = map[string]bool{}
			}
			seen[s.Name][s.Status] = true
		}
	}
	for _, name := range []string{"Host detection", "Host information"} {
		for _, st := range []string{Managed, Available, Missing} {
			if !seen[name][st] {
				t.Errorf("%s is never %s", name, st)
			}
		}
	}
	// Covered only by hand: available or missing, never managed.
	if seen["Vulnerability detection"][Managed] || !seen["Vulnerability detection"][Available] {
		t.Errorf("Vulnerability detection = %v", seen["Vulnerability detection"])
	}
	// No kind provides it.
	if len(seen["Firewall"]) != 1 || !seen["Firewall"][Missing] {
		t.Errorf("Firewall = %v, want only missing", seen["Firewall"])
	}
	if _, ok := seen["Hidden"]; ok {
		t.Error("a disabled capability is listed")
	}
}

func TestToolsAndStatusesAgree(t *testing.T) {
	for _, sc := range apicatalogue.Scenarios {
		has := map[string]bool{}
		for _, tool := range Tools(catalogue(), sc) {
			if tool.Kind.Name == "Unused" || tool.Kind.Name == "Disabled" {
				t.Errorf("%s: a tool of %s, which provides nothing or is disabled", sc, tool.Kind.Name)
			}
			has[tool.Kind.Name+map[bool]string{true: "+", false: "-"}[tool.Connected]] = true
		}
		for _, s := range Capabilities(catalogue(), sc) {
			for _, k := range s.Kinds {
				if s.Status == Managed && !has[k+"+"] {
					t.Errorf("%s: %s managed by %s without a connected tool of it", sc, s.Name, k)
				}
				if s.Status == Available && !has[k+"+"] && !has[k+"-"] {
					t.Errorf("%s: %s available by %s without a tool of it", sc, s.Name, k)
				}
			}
		}
	}
}

func TestTheMixedScenariosDiffer(t *testing.T) {
	var mixed []string
	r := 0
	for _, sc := range apicatalogue.Scenarios {
		if NoTools(sc) {
			continue
		}
		if r >= 3 {
			mixed = append(mixed, sc)
		}
		r++
	}
	for _, sc := range mixed {
		states := map[bool]int{}
		for _, tool := range Tools(catalogue(), sc) {
			states[tool.Connected]++
		}
		if len(Tools(catalogue(), sc)) == 3 && len(states) == 1 {
			t.Errorf("%s: every kind in the same state, want a mix", sc)
		}
	}
}
