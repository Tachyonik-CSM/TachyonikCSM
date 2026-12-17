// SourceImporter
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package importer is the core import engine. Its worker (worker.go) imports
// the sources queued for it one after the other: a source ResourceManager
// announces as "Analysed", and what a sweep of the whole source list finds
// (SI-IMP-01, SI-IMP-21). An import runs the matching AI-generated routine over
// the file, and writes the assets, vulnerabilities and detections it yields to
// AssetManager, moving the source to "Imported" or "Import failed".
//
// A re-import: a source already "Imported" is revisited when the rule that
// produced it has moved on, and records the new run no longer produces are
// deleted as stale rather than left behind. Sources parked in "No import
// routine" are revisited whenever the rules change, and sources in "Import
// failed" or "Re-import failed" whenever the rule of their type does — see
// Revisit, which the daemon shares with the rule watcher, and which asks the
// worker for a sweep at once.
//
// Transient test sources take a dry-run path that counts what a routine would
// produce and writes that summary into the source's import notes without ever
// touching AssetManager.
package importer

import (
	"encoding/json"
	"fmt"
	"time"

	"tachyonik/lib/logger"
	"tachyonik/sourceimporter/internal/aiimporter"
	"tachyonik/sourceimporter/internal/aimanager"
	"tachyonik/sourceimporter/internal/assetmanager"
	"tachyonik/sourceimporter/internal/rscmanager"
)

// AuditEmitter is the minimal interface Importer needs to report audit events
// to SystemManager. The concrete implementation lives in
// tachyonik/sourceimporter/internal/systemmanager.
type AuditEmitter interface {
	CreateAuditEvent(userID int64, level, module, message string) error
}

type Importer struct {
	assetManagerAPI *assetmanager.Client
	rscManagerAPI   *rscmanager.Client
	aiImporter      *aiimporter.AIImporter // nil if AI not configured
	auditEmitter    AuditEmitter
	// revisit is filled by the daemon's rule-change paths with what the next
	// sweep should try again; see Revisit.
	revisit *Revisit
	// The queue and the worker (worker.go).
	queue queue
	// sweepCh asks the worker for a sweep; requests made while one is
	// pending are one sweep.
	sweepCh chan struct{}
}

// New builds an Importer.
//
// It deliberately takes no build version. The version stamped on an imported
// source is the RULE's — aiimporter.GetImporterVersion, "AI-<type>-v<version>"
// — because that is what decides whether a source is worth importing again.
// The daemon's own build version used to be passed here and stored unread,
// which suggested a relationship that does not exist.
func New(assetManagerAPI *assetmanager.Client, rscManagerAPI *rscmanager.Client, aiImporter *aiimporter.AIImporter) *Importer {
	return &Importer{
		assetManagerAPI: assetManagerAPI,
		rscManagerAPI:   rscManagerAPI,
		aiImporter:      aiImporter,
		queue:           newQueue(),
		sweepCh:         make(chan struct{}, 1),
	}
}

// SetAuditEmitter wires the SystemManager audit-event client. Optional.
func (i *Importer) SetAuditEmitter(e AuditEmitter) {
	i.auditEmitter = e
}

// SetRevisit wires the shared "rules changed, try these again" requests.
//
// Shared rather than a method on this type because the import-rule watcher's
// closures are built in main before the Importer exists and write it directly.
func (i *Importer) SetRevisit(r *Revisit) {
	i.revisit = r
	if r != nil {
		// A rule change is announced by no message about a source: the
		// worker sweeps at once (SI-IMP-21).
		r.setNotify(i.RequestSweep)
	}
}

func (i *Importer) emitAudit(userID int64, level, message string) {
	if i.auditEmitter == nil || userID == 0 {
		return
	}
	if err := i.auditEmitter.CreateAuditEvent(userID, level, "SourceImporter", message); err != nil {
		logger.Warnf("audit event emit failed: %v", err)
	}
}

func (i *Importer) processSource(source *rscmanager.Source) error {
	// Import-routine test source: dry-run the one routine and write the result
	// summary back — never persist to AssetManager.
	if source.IsImporterTest() {
		return i.processTestSource(source)
	}

	if i.aiImporter != nil {
		if rule := i.aiImporter.FindMatchingRule(source.SourceType); rule != nil {
			if i.aiImporter.HasExecutor(rule.ID) {
				return i.processSourceWithAI(source, rule)
			}
			logger.Infof("No code generated yet for rule %d (%s)", rule.ID, rule.Type)
		}
	}

	// No matching rule or no executor available. If this resource was already
	// parked in "No import routine" (a re-visit after a rule change that still
	// didn't match), leave it quietly — only the first transition merits an
	// audit event and a status write.
	if source.Status == "No import routine" {
		logger.Debugf("Source %d still has no import routine for type: %s", source.ID, source.SourceType)
		return nil
	}
	logger.Infof("Source %d has no import routine for type: %s", source.ID, source.SourceType)
	i.emitAudit(source.UserID, "Warning", fmt.Sprintf(
		"Resource %q (id %d): format %q is not supported (no import routine)",
		source.Filename, source.ID, source.SourceType,
	))
	if _, err := i.rscManagerAPI.UpdateSource(source.ID, source.SourceType, "No import routine", nil, nil); err != nil {
		return fmt.Errorf("failed to update status to No import routine: %w", err)
	}
	return nil
}

// processSourceWithAI handles import using AI-generated JS code
func (i *Importer) processSourceWithAI(source *rscmanager.Source, rule *aimanager.ImportRule) error {
	importerVersion := i.aiImporter.GetImporterVersion(rule)

	// Set status to "Importing"
	logger.Infof("Starting AI import for source %d (%s) using %s", source.ID, source.SourceType, importerVersion)
	if _, err := i.rscManagerAPI.UpdateSource(source.ID, source.SourceType, "Importing", nil, &importerVersion); err != nil {
		return fmt.Errorf("failed to update status to Importing: %w", err)
	}

	// Execute AI import
	importNotes, err := i.aiImporter.ImportSource(source)
	// The records are created and stay, so the source is imported; its notes
	// say the scan coverage is missing (SI-IMP-13).
	if aiimporter.ImportedWithoutScanCoverage(importNotes, err) {
		logger.Warnf("AI import of source %d without its scan coverage: %v", source.ID, err)
		err = nil
	}

	if err != nil {
		logger.Errorf("AI import failed for source %d: %v", source.ID, err)
		i.emitAudit(source.UserID, "Warning", fmt.Sprintf(
			"Import failed for resource %q (id %d): %v", source.Filename, source.ID, err,
		))
		// The reason goes into the import notes, which the resource list shows:
		// "Import failed" alone leaves the user reading logs.
		notes := err.Error()
		if _, updateErr := i.rscManagerAPI.UpdateSource(source.ID, source.SourceType, "Import failed", &notes, &importerVersion); updateErr != nil {
			return fmt.Errorf("failed to update status to Import failed: %w", updateErr)
		}
		return err
	}

	logger.Infof("AI import successful for source %d: %s", source.ID, importNotes)
	i.emitAudit(source.UserID, "Info", fmt.Sprintf(
		"Resource %q (id %d) imported: %s", source.Filename, source.ID, importNotes,
	))
	if _, err := i.rscManagerAPI.UpdateSource(source.ID, source.SourceType, "Imported", &importNotes, &importerVersion); err != nil {
		return fmt.Errorf("failed to update status to Imported: %w", err)
	}

	return nil
}

// processTestSource dry-runs a single import routine against a transient test
// source and writes the {assets, vulnerabilities, detections, assetTypes}
// summary back into the source's import notes (status "Tested"), or an error
// message (status "Test failed"). It never writes to AssetManager and emits no
// audit events. The WebUI reads the summary and then deletes the test source.
func (i *Importer) processTestSource(source *rscmanager.Source) error {
	if i.aiImporter == nil {
		notes := "AI importer unavailable"
		if _, err := i.rscManagerAPI.UpdateSource(source.ID, source.SourceType, "Test failed", &notes, nil); err != nil {
			return fmt.Errorf("failed to update test status: %w", err)
		}
		return nil
	}

	summary, err := i.aiImporter.RunImportTest(source, *source.TestRoutineID)
	if err != nil {
		logger.Errorf("Import test routine %d failed for source %d: %v", *source.TestRoutineID, source.ID, err)
		notes := err.Error()
		if _, uerr := i.rscManagerAPI.UpdateSource(source.ID, source.SourceType, "Test failed", &notes, nil); uerr != nil {
			return fmt.Errorf("failed to update test status: %w", uerr)
		}
		return nil
	}

	payload, merr := json.Marshal(summary)
	if merr != nil {
		notes := "failed to encode test result"
		if _, uerr := i.rscManagerAPI.UpdateSource(source.ID, source.SourceType, "Test failed", &notes, nil); uerr != nil {
			return fmt.Errorf("failed to update test status: %w", uerr)
		}
		return nil
	}

	// A test asked for its records (Import with AI) gets them stored as its
	// result file, before it is marked Tested: whoever waits for the status
	// finds the result there (SI-IMP-16).
	if source.WantsRecords() {
		if reason := i.storeTestRecords(source, summary); reason != "" {
			logger.Errorf("Import test routine %d for source %d: %s", *source.TestRoutineID, source.ID, reason)
			if _, uerr := i.rscManagerAPI.UpdateSource(source.ID, source.SourceType, "Test failed", &reason, nil); uerr != nil {
				return fmt.Errorf("failed to update test status: %w", uerr)
			}
			return nil
		}
	}

	notes := string(payload)
	logger.Infof("Import test routine %d for source %d: %s", *source.TestRoutineID, source.ID, notes)
	if _, err := i.rscManagerAPI.UpdateSource(source.ID, source.SourceType, "Tested", &notes, nil); err != nil {
		return fmt.Errorf("failed to update test status: %w", err)
	}
	return nil
}

// MaxTestRecords bounds the records a test returns as its result file
// (SI-IMP-16). A routine that finds more is reported, not cut: a partial
// result would be imported as if it were the file.
const MaxTestRecords = 50000

// storeTestRecords stores a test's records as its result file at
// ResourceManager; the reason it could not, or "".
func (i *Importer) storeTestRecords(source *rscmanager.Source, summary *aiimporter.ImportTestSummary) string {
	records := summary.Records()
	total := 0
	for _, list := range records {
		total += len(list)
	}
	if total > MaxTestRecords {
		return fmt.Sprintf("the routine returned %d records, more than the %d a test may return", total, MaxTestRecords)
	}
	encoded, err := json.Marshal(records)
	if err != nil {
		return "failed to encode the records"
	}
	if err := i.rscManagerAPI.PutTestResult(source.ID, encoded); err != nil {
		return fmt.Sprintf("failed to store the records: %v", err)
	}
	return ""
}

// getImporterVersion returns the current importer version for a given source type.
func (i *Importer) getImporterVersion(sourceType string) string {
	if i.aiImporter != nil {
		if rule := i.aiImporter.FindMatchingRule(sourceType); rule != nil {
			if i.aiImporter.HasExecutor(rule.ID) {
				return i.aiImporter.GetImporterVersion(rule)
			}
		}
	}
	return ""
}

// reImportSource performs a re-import of a source, updating existing records and cleaning up stale ones
func (i *Importer) reImportSource(source *rscmanager.Source) error {
	// Record the start time for stale record cleanup
	reImportStartTime := time.Now()

	// Get the current importer version
	importerVersion := i.getImporterVersion(source.SourceType)
	oldVersion := "unknown"
	if source.ImporterVersion != nil {
		oldVersion = *source.ImporterVersion
	}

	logger.Infof("Starting re-import for source %d (%s): upgrading from %s to %s",
		source.ID, source.SourceType, oldVersion, importerVersion)

	// Set status to "Re-importing"
	if _, err := i.rscManagerAPI.UpdateSource(source.ID, source.SourceType, "Re-importing", nil, &importerVersion); err != nil {
		return fmt.Errorf("failed to update status to Re-importing: %w", err)
	}

	// Execute import via AI routine
	var importErr error
	var importNotes string

	if i.aiImporter != nil {
		if rule := i.aiImporter.FindMatchingRule(source.SourceType); rule != nil {
			if i.aiImporter.HasExecutor(rule.ID) {
				// A scan coverage table that fails stays a failure here: the
				// clean-up would remove the coverage of the last good import,
				// which this run could not touch (SI-IMP-14).
				importNotes, importErr = i.aiImporter.ImportSource(source)
			} else {
				importErr = fmt.Errorf("no code generated for rule %d (%s)", rule.ID, rule.Type)
			}
		} else {
			importErr = fmt.Errorf("no import rule for type: %s", source.SourceType)
		}
	} else {
		importErr = fmt.Errorf("AI importer not available")
	}
	// If import failed, update status and return. The audit events are an
	// import's (SI-IMP-19).
	if importErr != nil {
		logger.Errorf("Re-import failed for source %d: %v", source.ID, importErr)
		i.emitAudit(source.UserID, "Warning", fmt.Sprintf(
			"Re-import failed for resource %q (id %d): %v", source.Filename, source.ID, importErr,
		))
		if _, err := i.rscManagerAPI.UpdateSource(source.ID, source.SourceType, "Re-import failed", nil, &importerVersion); err != nil {
			return fmt.Errorf("failed to update status to Re-import failed: %w", err)
		}
		return importErr
	}

	// Clean up stale records (those not updated during re-import)
	sourceRef := fmt.Sprintf("%s (ID: %d)", source.Filename, source.ID)

	staleAssets, err := i.assetManagerAPI.DeleteStaleAssets(sourceRef, reImportStartTime)
	if err != nil {
		logger.Warnf("Failed to delete stale assets for source %d: %v", source.ID, err)
	} else if staleAssets > 0 {
		logger.Infof("Deleted %d stale assets for source %d", staleAssets, source.ID)
	}

	staleVulns, err := i.assetManagerAPI.DeleteStaleVulnerabilities(sourceRef, reImportStartTime)
	if err != nil {
		logger.Warnf("Failed to delete stale vulnerabilities for source %d: %v", source.ID, err)
	} else if staleVulns > 0 {
		logger.Infof("Deleted %d stale vulnerabilities for source %d", staleVulns, source.ID)
	}

	staleDetections, err := i.assetManagerAPI.DeleteStaleDetections(sourceRef, reImportStartTime)
	if err != nil {
		logger.Warnf("Failed to delete stale detections for source %d: %v", source.ID, err)
	} else if staleDetections > 0 {
		logger.Infof("Deleted %d stale detections for source %d", staleDetections, source.ID)
	}

	// Update import notes with cleanup info
	if staleAssets > 0 || staleVulns > 0 || staleDetections > 0 {
		importNotes = fmt.Sprintf("%s; Cleaned up: %d assets, %d vulns, %d detections",
			importNotes, staleAssets, staleVulns, staleDetections)
	}

	// Update status to "Imported" with new version
	logger.Infof("Re-import successful for source %d: %s", source.ID, importNotes)
	i.emitAudit(source.UserID, "Info", fmt.Sprintf(
		"Resource %q (id %d) re-imported: %s", source.Filename, source.ID, importNotes,
	))
	if _, err := i.rscManagerAPI.UpdateSource(source.ID, source.SourceType, "Imported", &importNotes, &importerVersion); err != nil {
		return fmt.Errorf("failed to update status to Imported: %w", err)
	}

	return nil
}

// selectReImports picks the sources the re-import pass takes: one in
// "Imported" whose importer version differs from its type's (SI-IMP-04), and
// one in "Re-import failed" whose type the plan retries (SI-IMP-03) — both
// need a routine loaded for the type (versionOf answers "") — and, at the
// first pass after startup, one an earlier run left in "Re-importing"
// (SI-IMP-20). Test sources are never re-imported.
func selectReImports(allSources []rscmanager.Source, revisit revisitPlan, versionOf func(sourceType string) string) []rscmanager.Source {
	var out []rscmanager.Source
	for _, source := range allSources {
		if source.TestRoutineID != nil {
			continue
		}
		switch source.Status {
		case "Imported":
			v := versionOf(source.SourceType)
			if v != "" && (source.ImporterVersion == nil || *source.ImporterVersion != v) {
				out = append(out, source)
			}
		case "Re-import failed":
			if revisit.retriesFailed(source.SourceType) && versionOf(source.SourceType) != "" {
				out = append(out, source)
			}
		case "Re-importing":
			// Left half way by an earlier run (SI-IMP-20). Taken whether or
			// not a routine is loaded now: without one the re-import fails
			// with the reason, and a rule change takes it up from there.
			if revisit.interrupted {
				out = append(out, source)
			}
		}
	}
	return out
}

// selectSources picks the sources that need an import attempt this pass.
func selectSources(allSources []rscmanager.Source, revisit revisitPlan) []rscmanager.Source {
	var sources []rscmanager.Source
	for _, source := range allSources {
		if source.TestRoutineID != nil {
			// Our own import-routine test sources are dry-run once, while still
			// in their initial "Analysed" state (they become "Tested" after).
			// Test sources for other modules are never imported.
			if source.IsImporterTest() && source.Status == "Analysed" {
				sources = append(sources, source)
			}
			continue
		}
		if source.Status == "Analysed" ||
			(revisit.parked && source.Status == "No import routine") ||
			(source.Status == "Import failed" && revisit.retriesFailed(source.SourceType)) ||
			// Left half way by an earlier run (SI-IMP-20).
			(revisit.interrupted && source.Status == "Importing") {
			sources = append(sources, source)
		}
	}
	return sources
}
