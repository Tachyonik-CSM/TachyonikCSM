// SourceImporter
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests which resources a pass tries again after a rule change.
//
// The case behind it: a resource failed to import, a working routine for its
// type arrived later, and the resource stayed "Import failed" for good, because
// only "Analysed" and "No import routine" were ever looked at again.

package importer

import (
	"sort"
	"testing"

	"tachyonik/sourceimporter/internal/rscmanager"
)

var sources = []rscmanager.Source{
	{ID: 1, Status: "Analysed", SourceType: "Nmap XML Report"},
	{ID: 2, Status: "No import routine", SourceType: "Unknown CSV"},
	{ID: 86, Status: "Import failed", SourceType: "OPENVAS GMP Host Assets XML"},
	{ID: 4, Status: "Import failed", SourceType: "Nessus XML Report"},
	{ID: 5, Status: "Imported", SourceType: "OPENVAS GMP Host Assets XML"},
}

func selectedIDs(r *Revisit) []int64 {
	var ids []int64
	for _, s := range selectSources(sources, r.take()) {
		ids = append(ids, s.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func equal(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestAnOrdinaryPassTakesOnlyAnalysed(t *testing.T) {
	if got := selectedIDs(&Revisit{}); !equal(got, []int64{1}) {
		t.Errorf("selected %v, want only the analysed source", got)
	}
}

// The regression: a rule change for a type retries its failed imports, and
// only those — another type's routine has not changed.
func TestARuleChangeRetriesFailedImportsOfItsType(t *testing.T) {
	r := &Revisit{}
	r.RuleChanged("OPENVAS GMP Host Assets XML")
	if got := selectedIDs(r); !equal(got, []int64{1, 2, 86}) {
		t.Errorf("selected %v, want analysed, parked, and the failed GMP import", got)
	}
	// Used once: the next pass is ordinary again.
	if got := selectedIDs(r); !equal(got, []int64{1}) {
		t.Errorf("second pass selected %v, want the request used up", got)
	}
}

func TestADeletedRuleRetriesOnlyParked(t *testing.T) {
	r := &Revisit{}
	r.RuleChanged("")
	if got := selectedIDs(r); !equal(got, []int64{1, 2}) {
		t.Errorf("selected %v, want analysed and parked only", got)
	}
}

func TestAFullReloadRetriesEveryFailedImport(t *testing.T) {
	r := &Revisit{}
	r.RulesReloaded()
	if got := selectedIDs(r); !equal(got, []int64{1, 2, 4, 86}) {
		t.Errorf("selected %v, want every failed import too", got)
	}
}

func TestANilRevisitIsAnOrdinaryPass(t *testing.T) {
	var r *Revisit
	if got := selectedIDs(r); !equal(got, []int64{1}) {
		t.Errorf("selected %v", got)
	}
}

// Failed re-imports (SI-IMP-03, IMP question 3): a rule change
// re-imports those of its type again, a full reload all of them, an ordinary
// pass none; a source in "Imported" is re-imported when its version is
// outdated, as before.
var reImportSources = []rscmanager.Source{
	{ID: 10, Status: "Re-import failed", SourceType: "Nmap XML Report"},
	{ID: 11, Status: "Re-import failed", SourceType: "Nessus XML Report"},
	{ID: 12, Status: "Imported", SourceType: "Nmap XML Report", ImporterVersion: strPtr("AI-Nmap XML Report-v1")},
	{ID: 13, Status: "Imported", SourceType: "Nessus XML Report", ImporterVersion: strPtr("AI-Nessus XML Report-v2")},
	{ID: 14, Status: "Re-import failed", SourceType: "Unknown CSV"},
	{ID: 15, Status: "Re-import failed", SourceType: "Nmap XML Report", TestRoutineID: int64Ptr(7)},
}

func strPtr(s string) *string { return &s }
func int64Ptr(n int64) *int64 { return &n }

// The loaded routines' versions; Unknown CSV has none.
func versionOf(sourceType string) string {
	switch sourceType {
	case "Nmap XML Report":
		return "AI-Nmap XML Report-v2"
	case "Nessus XML Report":
		return "AI-Nessus XML Report-v2"
	}
	return ""
}

func reImportIDs(r *Revisit) []int64 {
	var ids []int64
	for _, s := range selectReImports(reImportSources, r.takeReImports(), versionOf) {
		ids = append(ids, s.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func TestAnOrdinaryReImportPassTakesOnlyOutdatedVersions(t *testing.T) {
	if got := reImportIDs(&Revisit{}); !equal(got, []int64{12}) {
		t.Errorf("re-imported %v, want [12]", got)
	}
}

func TestARuleChangeRetriesFailedReImportsOfItsType(t *testing.T) {
	r := &Revisit{}
	r.RuleChanged("Nmap XML Report")
	if got := reImportIDs(r); !equal(got, []int64{10, 12}) {
		t.Errorf("re-imported %v, want [10 12]", got)
	}
	// Once: the next pass is ordinary again.
	if got := reImportIDs(r); !equal(got, []int64{12}) {
		t.Errorf("second pass re-imported %v, want [12]", got)
	}
}

func TestAFullReloadRetriesEveryFailedReImportWithARoutine(t *testing.T) {
	r := &Revisit{}
	r.RulesReloaded()
	if got := reImportIDs(r); !equal(got, []int64{10, 11, 12}) {
		t.Errorf("re-imported %v, want [10 11 12]", got)
	}
}

// The import pass and the re-import pass each take their own share: the
// import pass taking its requests leaves the re-import pass's.
func TestTheTwoPassesTakeTheirOwnRequests(t *testing.T) {
	r := &Revisit{}
	r.RuleChanged("Nmap XML Report")
	r.take()
	if got := reImportIDs(r); !equal(got, []int64{10, 12}) {
		t.Errorf("re-imported %v after the import pass took its share, want [10 12]", got)
	}
}

// SI-IMP-20: the first passes after startup take up what an earlier run left
// half way — "Importing" imported again, "Re-importing" re-imported again,
// even without a routine loaded — once; test sources never.
var interruptedSources = []rscmanager.Source{
	{ID: 20, Status: "Importing", SourceType: "Nmap XML Report"},
	{ID: 21, Status: "Re-importing", SourceType: "Nmap XML Report"},
	{ID: 22, Status: "Re-importing", SourceType: "Unknown CSV"},
	{ID: 23, Status: "Importing", SourceType: "Nmap XML Report", TestRoutineID: int64Ptr(7)},
	{ID: 24, Status: "Analysed", SourceType: "Nmap XML Report"},
}

func ids(list []rscmanager.Source) []int64 {
	var out []int64
	for _, s := range list {
		out = append(out, s.ID)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func TestStartupTakesUpInterruptedImports(t *testing.T) {
	r := &Revisit{}
	r.Started()
	if got := ids(selectSources(interruptedSources, r.take())); !equal(got, []int64{20, 24}) {
		t.Errorf("imported %v, want [20 24]", got)
	}
	if got := ids(selectSources(interruptedSources, r.take())); !equal(got, []int64{24}) {
		t.Errorf("second pass imported %v, want [24]", got)
	}
}

func TestStartupTakesUpInterruptedReImports(t *testing.T) {
	r := &Revisit{}
	r.Started()
	r.take() // the import pass takes its share first
	if got := ids(selectReImports(interruptedSources, r.takeReImports(), versionOf)); !equal(got, []int64{21, 22}) {
		t.Errorf("re-imported %v, want [21 22]", got)
	}
	if got := ids(selectReImports(interruptedSources, r.takeReImports(), versionOf)); len(got) != 0 {
		t.Errorf("second pass re-imported %v, want none", got)
	}
}

// Without a start, a source in "Importing" is being imported by this run and
// must not be taken again.
func TestAnOrdinaryPassLeavesImportingAlone(t *testing.T) {
	r := &Revisit{}
	if got := ids(selectSources(interruptedSources, r.take())); !equal(got, []int64{24}) {
		t.Errorf("imported %v, want [24]", got)
	}
	if got := ids(selectReImports(interruptedSources, r.takeReImports(), versionOf)); len(got) != 0 {
		t.Errorf("re-imported %v, want none", got)
	}
}
