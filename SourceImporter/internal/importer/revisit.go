// SourceImporter
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Revisit: which resources the next import pass should try again after the
// import rules changed.
//
// Two kinds of resource wait on a rule change. One parked in "No import
// routine" may be matched by a rule that now exists. One in "Import failed" may
// succeed with a routine that has since been generated or fixed — but only one
// of the type whose rule changed, since another type's routine is the same as
// before and would fail the same way.
//
// A resource in "Re-import failed" waits the same way, on its own type's rule
// or a full reload, and is re-imported again rather than imported (SI-IMP-03):
// its records of the last good import are still there. The re-import pass
// takes its share of the requests separately (takeReImports), since it runs
// after the import pass has taken its own.
//
// At startup, a resource an earlier run left in "Importing" or "Re-importing"
// — stopped or crashed half way — is imported or re-imported again, once
// (SI-IMP-20, Started): no other request selects it, and both are idempotent,
// as AssetManager deduplicates records.
//
// Each request is used once, by the next pass, so a resource that cannot be
// imported is tried again when something changed rather than on every sweep.

package importer

import "sync"

// Revisit collects the rule watcher's requests for the next pass. The zero
// value is ready to use, and safe for concurrent use: the watcher's callbacks
// write it while the worker's sweep reads it.
type Revisit struct {
	mu          sync.Mutex
	parked      bool
	allFailed   bool
	failedTypes map[string]bool
	// For the re-import pass: failed re-imports of every type, or of these.
	allReFailed   bool
	reFailedTypes map[string]bool
	// Left half way by an earlier run, for the import pass and the re-import
	// pass (Started).
	interruptedImports, interruptedReImports bool
	// notify asks for a sweep after a rule change (setNotify).
	notify func()
}

// setNotify sets what RuleChanged and RulesReloaded call once their request
// is recorded: the worker's sweep request.
func (r *Revisit) setNotify(fn func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notify = fn
}

// notified calls the notify function outside the lock.
func (r *Revisit) notified() {
	r.mu.Lock()
	fn := r.notify
	r.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// Started asks the first passes after startup to take up the resources an
// earlier run left in "Importing" (imported again) and "Re-importing"
// (re-imported again) (SI-IMP-20).
func (r *Revisit) Started() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.interruptedImports = true
	r.interruptedReImports = true
}

// RuleChanged asks the next pass to revisit resources parked without a
// routine, and failed imports of sourceType. An empty sourceType — a rule
// that was deleted, whose type is no longer known — revisits only the parked
// ones.
func (r *Revisit) RuleChanged(sourceType string) {
	defer r.notified()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.parked = true
	if sourceType != "" {
		if r.failedTypes == nil {
			r.failedTypes = map[string]bool{}
		}
		r.failedTypes[sourceType] = true
		if r.reFailedTypes == nil {
			r.reFailedTypes = map[string]bool{}
		}
		r.reFailedTypes[sourceType] = true
	}
}

// RulesReloaded asks the next pass to revisit resources parked without a
// routine, and every failed import: after a full reload any routine may have
// changed.
func (r *Revisit) RulesReloaded() {
	defer r.notified()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.parked = true
	r.allFailed = true
	r.allReFailed = true
}

// revisitPlan is one pass's share of the requests.
type revisitPlan struct {
	parked      bool
	allFailed   bool
	failedTypes map[string]bool
	// interrupted: take up the sources an earlier run left half way.
	interrupted bool
}

// retriesFailed reports whether a failed import of sourceType is due a retry.
func (p revisitPlan) retriesFailed(sourceType string) bool {
	return p.allFailed || p.failedTypes[sourceType]
}

// take hands over the pending requests and clears them. A nil Revisit has
// none.
func (r *Revisit) take() revisitPlan {
	if r == nil {
		return revisitPlan{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	p := revisitPlan{parked: r.parked, allFailed: r.allFailed, failedTypes: r.failedTypes, interrupted: r.interruptedImports}
	r.parked, r.allFailed, r.failedTypes, r.interruptedImports = false, false, nil, false
	return p
}

// takeReImports hands over the requests for failed re-imports and clears
// them; retriesFailed of the plan answers which are due. A nil Revisit has
// none.
func (r *Revisit) takeReImports() revisitPlan {
	if r == nil {
		return revisitPlan{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	p := revisitPlan{allFailed: r.allReFailed, failedTypes: r.reFailedTypes, interrupted: r.interruptedReImports}
	r.allReFailed, r.reFailedTypes, r.interruptedReImports = false, nil, false
	return p
}
