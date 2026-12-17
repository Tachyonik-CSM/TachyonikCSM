// SourceImporter
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package aiimporter owns the import rules and the JavaScript routines generated
// from them. It loads the rules from AIManager, keeps one executor per rule, and
// asks the configured AI to generate a routine for a rule that has none — then
// stores the result back in AIManager with its version, model and checksum.
//
// Generation and execution are deliberately separable: an AI is needed only to
// *write* a routine, so an importer with no AI configured still loads and runs
// every routine already marked "passed". The rule watcher calls in here when a
// rule changes, so a running daemon picks up new and edited rules live.
//
// GetImporterVersion composes the per-rule version string ("AI-<type>-v<rule
// version>") that is stamped onto each imported source and later compared to
// decide whether that source deserves a re-import.
package aiimporter

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"tachyonik/lib/aiclient"
	"tachyonik/lib/aicode"
	"tachyonik/lib/aipick"
	"tachyonik/lib/logger"
	"tachyonik/lib/outputschema"
	"tachyonik/lib/textextract"
	"tachyonik/sourceimporter/internal/aimanager"
	"tachyonik/sourceimporter/internal/assetmanager"
	"tachyonik/sourceimporter/internal/codegen"
	"tachyonik/sourceimporter/internal/config"
	"tachyonik/sourceimporter/internal/importrulewatcher"
	"tachyonik/sourceimporter/internal/jsruntime"
	"tachyonik/sourceimporter/internal/rscmanager"
)

// ChatClientFactory creates a ChatClient from an AIEntry. Returns nil if the
// entry cannot be used (e.g. unreachable provider).
type ChatClientFactory func(entry *aimanager.AIEntry) codegen.ChatClient

// AIImporter orchestrates AI-powered source imports.
// It manages import rules, generates JS code via AI, and executes
// the generated code to extract assets/vulnerabilities/detections.
type AIImporter struct {
	rscManagerAPI     *rscmanager.Client
	aiMgrClient       *aimanager.Client
	assetManagerAPI   *assetmanager.Client
	chatClient        codegen.ChatClient
	chatClientFactory ChatClientFactory
	cfg               *config.Config
	rules             map[int64]*aimanager.ImportRule       // by ID
	typeToRule        map[string]*aimanager.ImportRule      // sourceType → rule
	executors         map[int64]*jsruntime.JSImportExecutor // by rule ID
	// temporary are the temporary rules (Import with AI) seen since start:
	// generated for, never imported with, and no reason to revisit anything.
	temporary map[int64]bool
	// outputSchemas are the records' schemas from AssetManager's document in
	// the platform API catalogue; holds none until the catalogue is loaded.
	outputSchemas *outputschema.Holder
	mu            sync.RWMutex
}

// New creates a new AIImporter
func New(rscManagerAPI *rscmanager.Client, aiMgrClient *aimanager.Client, assetManagerAPI *assetmanager.Client, chatClient codegen.ChatClient, cfg *config.Config) *AIImporter {
	return &AIImporter{
		rscManagerAPI:   rscManagerAPI,
		aiMgrClient:     aiMgrClient,
		assetManagerAPI: assetManagerAPI,
		chatClient:      chatClient,
		cfg:             cfg,
		rules:           make(map[int64]*aimanager.ImportRule),
		typeToRule:      make(map[string]*aimanager.ImportRule),
		temporary:       make(map[int64]bool),
		executors:       make(map[int64]*jsruntime.JSImportExecutor),
		outputSchemas:   &outputschema.Holder{},
	}
}

// OutputSchemas is where the daemon loads the record schemas from the
// platform API catalogue, at startup and on API_CATALOGUE_UPDATED.
func (ai *AIImporter) OutputSchemas() *outputschema.Holder { return ai.outputSchemas }

// LoadRules fetches all import rules from AIManager, builds lookup maps,
// and loads the active routine for each rule that has one.
func (ai *AIImporter) LoadRules() error {
	rules, err := ai.aiMgrClient.GetImportRules()
	if err != nil {
		return fmt.Errorf("failed to fetch import rules: %w", err)
	}

	ai.mu.Lock()
	defer ai.mu.Unlock()

	ai.rules = make(map[int64]*aimanager.ImportRule, len(rules))
	ai.typeToRule = make(map[string]*aimanager.ImportRule, len(rules))

	for i := range rules {
		rule := &rules[i]
		if rule.Temporary {
			// AIManager leaves them out of the list; never imported with.
			continue
		}
		ai.rules[rule.ID] = rule
		ai.typeToRule[rule.Type] = rule
		ai.loadExecutorForRuleLocked(rule)
	}

	logger.Infof("Loaded %d import rules (%d with active routines)", len(rules), len(ai.executors))
	return nil
}

// loadExecutorForRuleLocked (re)loads ai.executors[rule.ID] to match the rule's
// current active_routine: it loads the active routine's code when that routine
// is "passed", and otherwise removes any stale executor. This keeps the running
// executor in sync with what the admin has activated. Callers MUST hold ai.mu.
//
// Note: this performs a network fetch (GetRoutine) while holding the lock, which
// matches the pre-existing LoadRules behaviour.
func (ai *AIImporter) loadExecutorForRuleLocked(rule *aimanager.ImportRule) {
	if rule.ActiveRoutine == nil {
		if _, existed := ai.executors[rule.ID]; existed {
			delete(ai.executors, rule.ID)
			logger.Infof("Import rule %d (%s) has no active routine, executor removed", rule.ID, rule.Type)
		} else {
			logger.Debugf("Import rule %d (%s) has no active routine", rule.ID, rule.Type)
		}
		return
	}

	routine, err := ai.aiMgrClient.GetRoutine(*rule.ActiveRoutine)
	if err != nil {
		logger.Errorf("Failed to fetch active routine %d for import rule %d (%s): %v",
			*rule.ActiveRoutine, rule.ID, rule.Type, err)
		return
	}

	if routine.Status != "passed" {
		logger.Warnf("Active routine %d for import rule %d has status '%s', removing executor",
			routine.ID, rule.ID, routine.Status)
		delete(ai.executors, rule.ID)
		return
	}

	// Run only the code that was generated and validated: a missing or wrong
	// checksum means the stored code is not that (aicode.VerifyChecksum).
	if err := aicode.VerifyChecksum(routine.Code, routine.SHA256); err != nil {
		logger.Errorf("Refusing routine %d for import rule %d (%s): %v", routine.ID, rule.ID, rule.Type, err)
		delete(ai.executors, rule.ID)
		return
	}

	executor := ai.newExecutor()
	if err := executor.LoadFromString(routine.Code); err != nil {
		logger.Errorf("Failed to load routine %d code for import rule %d (%s): %v",
			routine.ID, rule.ID, rule.Type, err)
		return
	}

	ai.executors[rule.ID] = executor
	logger.Infof("Loaded routine %d for import rule %d (%s)", routine.ID, rule.ID, rule.Type)
}

// FindMatchingRule returns the import rule matching the given source type, or nil.
func (ai *AIImporter) FindMatchingRule(sourceType string) *aimanager.ImportRule {
	ai.mu.RLock()
	defer ai.mu.RUnlock()
	return ai.typeToRule[sourceType]
}

// HasExecutor returns true if JS code has been generated and loaded for the given rule ID.
func (ai *AIImporter) HasExecutor(ruleID int64) bool {
	ai.mu.RLock()
	defer ai.mu.RUnlock()
	_, exists := ai.executors[ruleID]
	return exists
}

// Rules returns a copy of the rules map for iteration.
func (ai *AIImporter) Rules() map[int64]*aimanager.ImportRule {
	ai.mu.RLock()
	defer ai.mu.RUnlock()

	result := make(map[int64]*aimanager.ImportRule, len(ai.rules))
	for k, v := range ai.rules {
		result[k] = v
	}
	return result
}

// GenerateForRule runs the AI code generation pipeline for a single import rule:
// generate JS, validate syntax and runtime, save to AIManager. Returns the
// stored routine when it passed.
//
// It never puts the new routine to work itself: which routine runs is the
// rule's active one (SI-GEN-15). A generation asked to activate it does so
// through AIManager, whose update loads it here, and one that was not leaves
// the active routine in use. Generation happens only when an administrator
// asks for it (SI-GEN-01); the startup generation, which ran a routine nobody
// had activated, is gone (decided 2026-11-30, GEN question 1).
func (ai *AIImporter) GenerateForRule(rule *aimanager.ImportRule) (*aimanager.Routine, error) {
	logger.Infof("Generating JS code for import rule %d (%s v%s)...", rule.ID, rule.Type, rule.Version)

	// Which AI, asked of AIManager now rather than remembered from startup:
	// the rule's own, or the module's current default. Named in every error
	// below, so a refused request says which account refused it.
	choice, err := ai.pickAI(rule.AI)
	if err != nil {
		logger.Warnf("Cannot generate routine for import rule %d: %v", rule.ID, err)
		return nil, fmt.Errorf("cannot generate the routine for rule %d: %w", rule.ID, err)
	}
	ruleModel := choice.Entry.Model
	logger.Infof("Generating the routine for import rule %d with %s", rule.ID, choice.Describe())

	// The records a routine returns are described by AssetManager's own
	// document: the system prompt must ask for that description
	// ({{OUTPUT_SCHEMA}}). A prompt without the placeholder predates it and
	// describes the records itself, by hand — it is refused before the AI is
	// asked. An empty prompt is left to codegen's own refusal.
	schemas := ai.outputSchemas.Current()
	systemPrompt := choice.SystemPrompt
	if strings.TrimSpace(systemPrompt) != "" {
		if !strings.Contains(systemPrompt, outputschema.Placeholder) {
			logger.Errorf("Not generating the routine for import rule %d: the system prompt predates AssetManager's record schemas — it has no %s. Replace it with prompts/sourceimporter.txt (Settings → SourceImporter → System Prompt).", rule.ID, outputschema.Placeholder)
			return nil, fmt.Errorf("cannot generate the routine for rule %d: the system prompt predates AssetManager's record schemas (it has no %s); replace it with the current SourceImporter prompt", rule.ID, outputschema.Placeholder)
		}
		if schemas == nil {
			logger.Errorf("Holding back the generation of the routine for import rule %d: the system prompt asks for %s, and AssetManager's document has not been loaded from the platform API catalogue yet", rule.ID, outputschema.Placeholder)
			return nil, fmt.Errorf("cannot generate the routine for rule %d: the system prompt asks for the record schemas (%s), and AssetManager's API document has not been loaded from the platform API catalogue", rule.ID, outputschema.Placeholder)
		}
		systemPrompt = strings.ReplaceAll(systemPrompt, outputschema.Placeholder, schemas.Render())
	}

	codeGen := codegen.New(choice.Client, ruleModel, systemPrompt)

	// Convert to codegen.ImportRule
	codegenRule := codegen.ImportRule{
		ID:          rule.ID,
		Type:        rule.Type,
		Version:     rule.Version,
		Description: rule.Description,
		RulePrompt:  rule.RulePrompt,
	}

	// Generate JS code
	code, err := codeGen.Generate(codegenRule)
	if err != nil {
		return nil, fmt.Errorf("code generation failed for rule %d with %s: %w", rule.ID, choice.Describe(), err)
	}

	sha256Hex := aicode.Checksum(code)

	version := fmt.Sprintf("v%s", time.Now().Format("20060102_150405"))

	// Validate syntax by loading into a JS runtime
	tempExecutor := ai.newExecutor()
	if err := tempExecutor.LoadFromString(code); err != nil {
		// Store as failed routine in AIManager
		ai.storeRoutine(code, rule.ID, version, ruleModel, sha256Hex, "failed", fmt.Sprintf("Syntax validation failed: %v", err))
		return nil, fmt.Errorf("syntax validation failed for rule %d: %w", rule.ID, err)
	}

	// Validate runtime behavior with mock contexts, and the records the
	// routine returns against AssetManager's document.
	validationErrors := tempExecutor.ValidateWithMockCtx(recordCheck(schemas))
	if len(validationErrors) > 0 {
		combinedErr := fmt.Errorf("runtime validation failed with %d errors", len(validationErrors))
		var logMsg string
		for i, e := range validationErrors {
			logger.Errorf("  Validation error %d for rule %d: %v", i+1, rule.ID, e)
			logMsg += fmt.Sprintf("Validation error %d: %v\n", i+1, e)
		}
		ai.storeRoutine(code, rule.ID, version, ruleModel, sha256Hex, "failed", logMsg)
		return nil, combinedErr
	}

	// Store as passed routine in AIManager
	routine, err := ai.storeRoutine(code, rule.ID, version, ruleModel, sha256Hex, "passed", "")
	if err != nil {
		return nil, fmt.Errorf("failed to store routine for rule %d: %w", rule.ID, err)
	}

	logger.Infof("Successfully generated and saved JS for import rule %d (%s v%s), routine ID %d", rule.ID, rule.Type, rule.Version, routine.ID)
	return routine, nil
}

// recordCheck checks a routine's records against the schemas, for
// validation: each kind's violations are one error. nil without schemas.
func recordCheck(schemas *outputschema.Schemas) jsruntime.RecordCheck {
	if schemas == nil {
		return nil
	}
	return func(result *jsruntime.ImportResult) []error {
		var errs []error
		for _, v := range schemas.Check(result.Records) {
			errs = append(errs, errors.New(v.String()))
		}
		return errs
	}
}

// storeRoutine creates a routine in AIManager with the given parameters.
func (ai *AIImporter) storeRoutine(code string, ruleID int64, version, model, sha256Hex, status, log string) (*aimanager.Routine, error) {
	routine, err := ai.aiMgrClient.CreateRoutine(aimanager.CreateRoutineRequest{
		Code:        code,
		Rule:        ruleID,
		Type:        "SourceImporter",
		Version:     version,
		Model:       model,
		SHA256:      sha256Hex,
		GeneratedAt: time.Now().Format(time.RFC3339),
		Status:      status,
		Log:         log,
	})
	if err != nil {
		logger.Errorf("Failed to store routine in AIManager: %v", err)
		return nil, err
	}
	return routine, nil
}

// ImportSource executes the AI-generated import for a source.
// Returns import notes string on success.
func (ai *AIImporter) ImportSource(source *rscmanager.Source) (string, error) {
	// Every record is created for the source's owner, and AssetManager
	// refuses a record without one (AM-SEC-13). Said once here rather than
	// in one refusal per record.
	if source.UserID <= 0 {
		return "", fmt.Errorf("the source has no owner (user id %d), so its records would belong to no one", source.UserID)
	}

	// Find matching rule
	rule := ai.FindMatchingRule(source.SourceType)
	if rule == nil {
		return "", fmt.Errorf("no matching import rule for source type: %s", source.SourceType)
	}

	// Get executor
	ai.mu.RLock()
	executor, exists := ai.executors[rule.ID]
	ai.mu.RUnlock()

	if !exists {
		return "", fmt.Errorf("no JS executor for rule %d (%s)", rule.ID, rule.Type)
	}

	// Download source file
	data, filename, err := ai.rscManagerAPI.DownloadSourceFile(source.ID)
	if err != nil {
		return "", fmt.Errorf("failed to download source file: %w", err)
	}

	// Convert to the text routines operate on (extracted text for PDFs, raw
	// bytes otherwise) plus the detected media type.
	fileContent, mimeType := textextract.Analyze(data)

	// Build import context
	sourceRef := fmt.Sprintf("%s (ID: %d)", source.Filename, source.ID)
	ctx := jsruntime.ImportContext{
		FileContent: fileContent,
		FileName:    filename,
		SourceType:  source.SourceType,
		SourceRef:   sourceRef,
		MimeType:    mimeType,
		FileDate:    fileDate(source),
	}

	// Execute JS import function
	result, err := executor.Execute(ctx)
	if err != nil {
		return "", fmt.Errorf("JS import execution failed: %w", err)
	}

	// Records that do not fit AssetManager's document are logged, not
	// refused: they are imported as before, and AssetManager decides on
	// each. A routine that passed validation before the check existed may
	// return them, and refusing now would lose what imports today.
	if schemas := ai.outputSchemas.Current(); schemas != nil {
		for _, v := range schemas.Check(result.Records) {
			logger.Warnf("Import of source %d with rule %d (%s): %s", source.ID, rule.ID, rule.Type, v)
		}
	}

	// Process results: create assets, vulnerabilities, detections via AssetManager API
	// The first failure of each kind is kept for the import notes, where the
	// user sees it; the rest are counted. The log still has every one.
	var assetFails, vulnFails, detFails failureLog
	assetSuccess := 0
	assetFail := 0
	for _, asset := range result.Assets {
		if _, err := ai.assetManagerAPI.CreateAsset(asset.Name, asset.Type, source.ID, source.Filename, source.UserID, asset.LastSeen,
			assetmanager.ScanCoverage{VerifiedAt: asset.ScanCoverageVerifiedAt, IntervalDays: asset.ScanCoverageIntervalDays}); err != nil {
			logger.Errorf("Failed to create asset %s: %v", asset.Name, err)
			assetFails.add(asset.Name, err)
			assetFail++
		} else {
			assetSuccess++
		}
	}

	vulnSuccess := 0
	vulnFail := 0
	for _, vuln := range result.Vulnerabilities {
		if _, err := ai.assetManagerAPI.CreateVulnerability(vuln.Name, vuln.Host, vuln.Port, vuln.Severity, source.ID, source.Filename, source.UserID, vuln.LastSeen); err != nil {
			logger.Errorf("Failed to create vulnerability %s on %s:%s: %v", vuln.Name, vuln.Host, vuln.Port, err)
			vulnFails.add(fmt.Sprintf("%s on %s:%s", vuln.Name, vuln.Host, vuln.Port), err)
			vulnFail++
		} else {
			vulnSuccess++
		}
	}

	detSuccess := 0
	detFail := 0
	for _, det := range result.Detections {
		if _, err := ai.assetManagerAPI.CreateDetection(det.Name, det.Host, det.Port, source.ID, source.Filename, source.UserID, det.LastSeen); err != nil {
			logger.Errorf("Failed to create detection %s on %s:%s: %v", det.Name, det.Host, det.Port, err)
			detFails.add(fmt.Sprintf("%s on %s:%s", det.Name, det.Host, det.Port), err)
			detFail++
		} else {
			detSuccess++
		}
	}

	logger.Infof("AI import results: %d assets (%d failed), %d vulns (%d failed), %d detections (%d failed)",
		assetSuccess, assetFail, vulnSuccess, vulnFail, detSuccess, detFail)

	coverageNote, coverageFailure := ai.applyScanCoverage(source, result.ScanCoverage)

	if assetSuccess == 0 && len(result.Assets) > 0 {
		return "", fmt.Errorf("0 of %d assets imported. First error: %s", len(result.Assets), assetFails.summary())
	}
	// A table that was all the file held leaves nothing stored when it fails.
	if coverageFailure != "" && assetSuccess+vulnSuccess+detSuccess == 0 {
		return "", &ScanCoverageError{Failure: coverageFailure}
	}

	importNotes := fmt.Sprintf("Imported %d assets, %d vulnerabilities, %d detections%s (AI Importer, rule: %s v%s)",
		assetSuccess, vulnSuccess, detSuccess, coverageNote, rule.Type, rule.Version)
	// A partial import is still an import, but what was left out is said.
	for _, f := range []struct {
		kind string
		log  failureLog
	}{{"assets", assetFails}, {"vulnerabilities", vulnFails}, {"detections", detFails}} {
		if f.log.n > 0 {
			importNotes += fmt.Sprintf(". %d %s failed, first: %s", f.log.n, f.kind, f.log.summary())
		}
	}
	if coverageFailure != "" {
		importNotes += ". " + coverageFailure
		return importNotes, &ScanCoverageError{Failure: coverageFailure}
	}

	return importNotes, nil
}

// ScanCoverageError says the scan coverage table could not be applied. When
// ImportSource returns it with notes, the records were created and the notes
// say so, with the failure: a first import is then Imported (SI-IMP-13). A
// re-import is not, because its clean-up would remove the coverage of the last
// good import, which this run could not touch (SI-IMP-14). Without notes,
// the table was all there was, and nothing was stored.
type ScanCoverageError struct {
	Failure string
}

func (e *ScanCoverageError) Error() string { return e.Failure }

// ImportedWithoutScanCoverage reports whether an ImportSource outcome is an
// import whose records were created but whose scan coverage was not applied.
func ImportedWithoutScanCoverage(notes string, err error) bool {
	var coverage *ScanCoverageError
	return notes != "" && errors.As(err, &coverage)
}

// applyScanCoverage sends a routine's scan coverage table to AssetManager as a
// whole: a network in it covers whichever host assets fall inside, which only
// AssetManager knows. It returns the note on what the coverage did, or, when
// the request fails, the failure for the import notes. A failed table does not
// fail the import: the records are created already and stay, so the source is
// imported, and the notes say the coverage is missing (SI-IMP-13).
func (ai *AIImporter) applyScanCoverage(source *rscmanager.Source, rows []jsruntime.ScanCoverageResult) (note, failure string) {
	if len(rows) == 0 {
		return "", ""
	}
	entries := make([]assetmanager.ScanCoverageEntry, len(rows))
	for i, c := range rows {
		entries[i] = assetmanager.ScanCoverageEntry{Target: c.Target, IntervalDays: c.ScanCoverageIntervalDays, VerifiedAt: c.ScanCoverageVerifiedAt}
	}
	out, err := ai.assetManagerAPI.ApplyScanCoverage(source.ID, source.Filename, source.UserID, entries)
	if err != nil {
		logger.Warnf("AI import of source %d: the scan coverage of %d targets could not be applied: %v", source.ID, len(entries), err)
		return "", fmt.Sprintf("The scan coverage of %d targets could not be applied: %v", len(entries), err)
	}
	logger.Infof("AI import scan coverage: %d targets, %d assets covered, %d created, %d hostnames skipped, %d ranges without a known host, %d invalid, %d refused by the limit",
		len(entries), len(out.Covered), len(out.Created), out.Hostnames, out.Unmatched, out.Invalid, out.Refused)
	note = fmt.Sprintf("; scan coverage of %d targets applied to %d assets (%d created", len(entries), len(out.Covered), len(out.Created))
	for _, part := range []struct {
		n    int
		what string
	}{{out.Hostnames, "hostnames skipped"}, {out.Unmatched, "ranges without a known host"}, {out.Invalid, "invalid"}, {out.Refused, "not created: host asset limit"}} {
		if part.n > 0 {
			note += fmt.Sprintf(", %d %s", part.n, part.what)
		}
	}
	return note + ")", ""
}

// failureLog keeps the first failure of a kind and counts the rest.
type failureLog struct {
	first string
	n     int
}

func (f *failureLog) add(what string, err error) {
	if f.n == 0 {
		f.first = fmt.Sprintf("%s: %v", what, err)
	}
	f.n++
}

// summary is the first failure, with how many more there were.
func (f failureLog) summary() string {
	if f.n <= 1 {
		return f.first
	}
	return fmt.Sprintf("%s (and %d more)", f.first, f.n-1)
}

// ImportTestSummary is the dry-run result of a single import routine: how many
// assets/vulnerabilities/detections it would produce, plus an asset-type
// breakdown. JSON tags match the shape the WebUI import-test panel renders.
type ImportTestSummary struct {
	Assets          int            `json:"assets"`
	Vulnerabilities int            `json:"vulnerabilities"`
	Detections      int            `json:"detections"`
	AssetTypes      map[string]int `json:"assetTypes"`
	// ScanCoverage is how many scan coverage rows it would apply.
	ScanCoverage int `json:"scanCoverage"`
	// Violations are the records that do not fit AssetManager's document,
	// per kind: how many, and the first few with record and field. Left out
	// when every record fits, or the document has not been loaded.
	Violations []string `json:"violations,omitempty"`

	// records are the routine's records by kind, as it returned them, for a
	// test that returns them (Records).
	records map[string][]interface{}
}

// Records are the records the tested routine returned, by kind ("assets",
// "vulnerabilities", "detections", "scanCoverage"), each kind present.
func (s *ImportTestSummary) Records() map[string][]interface{} {
	out := make(map[string][]interface{}, 4)
	for _, k := range outputschema.Kinds() {
		out[k] = s.records[k]
		if out[k] == nil {
			out[k] = []interface{}{}
		}
	}
	return out
}

// RunImportTest dry-runs a single import routine (by ID, bypassing rule
// matching) against a source's file and returns the counts it WOULD produce. It
// never writes to AssetManager — this backs the WebUI's import-routine test,
// letting a specific (possibly draft) routine be exercised against a real file,
// including PDF text extraction.
func (ai *AIImporter) RunImportTest(source *rscmanager.Source, routineID int64) (*ImportTestSummary, error) {
	routine, err := ai.aiMgrClient.GetRoutine(routineID)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch test routine %d: %w", routineID, err)
	}
	if err := aicode.VerifyChecksum(routine.Code, routine.SHA256); err != nil {
		return nil, fmt.Errorf("test routine %d is refused: %w", routineID, err)
	}

	executor := ai.newExecutor()
	if err := executor.LoadFromString(routine.Code); err != nil {
		return nil, fmt.Errorf("failed to load test routine %d code: %w", routineID, err)
	}

	data, filename, err := ai.rscManagerAPI.DownloadSourceFile(source.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to download test file: %w", err)
	}
	fileContent, mimeType := textextract.Analyze(data)

	ctx := jsruntime.ImportContext{
		FileContent: fileContent,
		FileName:    filename,
		SourceType:  source.SourceType,
		SourceRef:   fmt.Sprintf("%s (test)", source.Filename),
		MimeType:    mimeType,
		FileDate:    fileDate(source),
	}

	result, err := executor.Execute(ctx)
	if err != nil {
		return nil, fmt.Errorf("import routine execution failed: %w", err)
	}

	assetTypes := make(map[string]int)
	for idx := range result.Assets {
		t := result.Assets[idx].Type
		if t == "" {
			t = "unknown"
		}
		assetTypes[t]++
	}

	summary := &ImportTestSummary{
		Assets:          len(result.Assets),
		Vulnerabilities: len(result.Vulnerabilities),
		Detections:      len(result.Detections),
		AssetTypes:      assetTypes,
		ScanCoverage:    len(result.ScanCoverage),
		records:         result.Records,
	}
	if schemas := ai.outputSchemas.Current(); schemas != nil {
		for _, v := range schemas.Check(result.Records) {
			summary.Violations = append(summary.Violations, v.String())
		}
	} else {
		logger.Warnf("Import test of routine %d: the records are not checked, AssetManager's document has not been loaded from the platform API catalogue", routineID)
	}
	return summary, nil
}

// HandleRuleChange is called by the import rule watcher when a rule changes.
// It reports whether the change can matter to imports: false for a temporary
// rule (SI-IMP-23), whose change must not revisit any resource.
func (ai *AIImporter) HandleRuleChange(event importrulewatcher.RuleChangeEvent) bool {
	switch event.Type {
	case "created", "updated":
		// Fetch the specific rule by ID from AIManager
		targetRule, err := ai.aiMgrClient.GetImportRuleByID(event.RuleID)
		if err != nil {
			logger.Errorf("Failed to fetch import rule %d after %s event: %v", event.RuleID, event.Type, err)
			return true
		}

		// Update maps and sync the executor to the rule's active routine, so
		// activating (or switching) a routine takes effect immediately without
		// a daemon restart. A temporary rule stays out of them: it is only
		// generated here, and run by its job's test, by routine id.
		ai.mu.Lock()
		if targetRule.Temporary {
			ai.temporary[targetRule.ID] = true
		} else {
			// A rule kept from a job is no longer temporary.
			delete(ai.temporary, targetRule.ID)
			ai.rules[targetRule.ID] = targetRule
			ai.typeToRule[targetRule.Type] = targetRule
			ai.loadExecutorForRuleLocked(targetRule)
		}
		ai.mu.Unlock()

		// Only regenerate when explicitly requested via the generate_requested_at flag
		if targetRule.GenerateRequestedAt != nil {
			logger.Infof("Routine generation requested for import rule %d (%s), generating...", event.RuleID, targetRule.Type)
			// The rule prompt is OPTIONAL: it advises on variable
			// substitution for rules that use variables, and a rule without
			// one is perfectly legitimate. Code generation is given the whole
			// rule and never required this field — refusing on it meant the
			// button appeared to do nothing, with only a log line to say why.
			if strings.TrimSpace(targetRule.RulePrompt) == "" {
				logger.Infof("Import rule %d (%s) has no rule prompt; generating from the rule alone", event.RuleID, targetRule.Type)
			}
			// What to report back. Empty means it worked.
			var failure string
			// The new routine becomes the active one only when the request
			// asked for it and the routine passed; a failed one never
			// replaces what is active.
			var activate int64
			routine, err := ai.GenerateForRule(targetRule)
			if err != nil {
				logger.Errorf("Failed to generate routine for import rule %d: %v", event.RuleID, err)
				failure = err.Error()
			} else if targetRule.GenerateActivate && routine != nil {
				activate = routine.ID
				logger.Infof("Making routine %d the active routine of import rule %d, as requested", routine.ID, event.RuleID)
			}
			// Clear the flag regardless of success/failure to avoid retry
			// loops, and record the reason so the UI can show it rather than
			// leaving it in this log.
			if err := ai.aiMgrClient.ClearGenerateRequest(event.RuleID, failure, activate); err != nil {
				logger.Errorf("Failed to clear generate request flag for import rule %d: %v", event.RuleID, err)
			}
		} else if !targetRule.Temporary {
			logger.Infof("Import rule %d (%s) updated, executor synced to active routine", event.RuleID, targetRule.Type)
		}
		return !targetRule.Temporary

	case "deleted":
		ai.mu.Lock()
		wasTemporary := ai.temporary[event.RuleID]
		delete(ai.temporary, event.RuleID)
		if rule, exists := ai.rules[event.RuleID]; exists {
			delete(ai.typeToRule, rule.Type)
		}
		delete(ai.rules, event.RuleID)
		delete(ai.executors, event.RuleID)
		ai.mu.Unlock()

		if wasTemporary {
			logger.Infof("Temporary import rule %d deleted", event.RuleID)
			return false
		}
		logger.Infof("Removed import rule %d from AI importer", event.RuleID)
	}
	return true
}

// SetChatClient swaps the AI chat client used for code generation.
func (ai *AIImporter) SetChatClient(client codegen.ChatClient) {
	ai.mu.Lock()
	defer ai.mu.Unlock()
	ai.chatClient = client
}

// SetChatClientFactory sets the factory used to create per-rule AI chat clients.
func (ai *AIImporter) SetChatClientFactory(factory ChatClientFactory) {
	ai.mu.Lock()
	defer ai.mu.Unlock()
	ai.chatClientFactory = factory
}

// pickAI chooses the AI that generates a rule's routine, asking AIManager at
// the moment of generation; see tachyonik/lib/aipick. The AI this module
// loaded last is the fallback for when AIManager cannot be asked.
func (ai *AIImporter) pickAI(ruleAI *int64) (aipick.Choice, error) {
	ai.mu.RLock()
	loaded := aipick.Choice{
		SystemPrompt: ai.cfg.AI.SystemPrompt,
		Entry:        aipick.Entry{Name: ai.cfg.AI.AIName, Model: ai.cfg.AI.Model},
	}
	if ai.chatClient != nil {
		loaded.Client = ai.chatClient
	}
	factory := ai.chatClientFactory
	ai.mu.RUnlock()

	lookup := aipick.Lookup{
		ByID: func(id int64) (*aipick.Entry, error) {
			if ai.aiMgrClient == nil {
				return nil, errNoAIManager
			}
			e, err := ai.aiMgrClient.GetAIByID(id)
			if err != nil {
				return nil, err
			}
			return pickEntry(e), nil
		},
		ModuleSetting: func() (*aipick.ModuleSetting, error) {
			if ai.aiMgrClient == nil {
				return nil, errNoAIManager
			}
			s, err := ai.aiMgrClient.GetModuleAISetting("sourceimporter")
			if err != nil {
				return nil, err
			}
			out := &aipick.ModuleSetting{SystemPrompt: s.SystemPrompt}
			if s.AI != nil {
				out.AI = pickEntry(s.AI)
			}
			return out, nil
		},
		Build: func(e aipick.Entry) aiclient.ChatClient {
			if factory == nil {
				return aiclient.ForProvider(e.Provider, e.URL, e.APIKey, 0)
			}
			if c := factory(&aimanager.AIEntry{ID: e.ID, Name: e.Name, Provider: e.Provider, Model: e.Model, URL: e.URL, APIKey: e.APIKey}); c != nil {
				return c
			}
			return nil
		},
	}
	return lookup.Pick(ruleAI, loaded)
}

// errNoAIManager is what a lookup reports when this module has no AIManager
// client to ask.
var errNoAIManager = errors.New("no AIManager client configured")

// pickEntry converts AIManager's record into aipick's.
func pickEntry(e *aimanager.AIEntry) *aipick.Entry {
	return &aipick.Entry{ID: e.ID, Name: e.Name, Provider: e.Provider, Model: e.Model, URL: e.URL, APIKey: e.APIKey}
}

// GetImporterVersion returns the AI importer version string for a given rule.
func (ai *AIImporter) GetImporterVersion(rule *aimanager.ImportRule) string {
	return fmt.Sprintf("AI-%s-v%s", rule.Type, rule.Version)
}

// fileDate is when a source's file was received, as a routine sees it in
// ctx.fileDate: RFC 3339 in UTC, "" when the source does not say.
func fileDate(source *rscmanager.Source) string {
	if source.CreatedAt.IsZero() {
		return ""
	}
	return source.CreatedAt.UTC().Format(time.RFC3339)
}

// interruptedRequestReason is what a generation request still standing at
// startup is cleared with.
const interruptedRequestReason = "SourceImporter was restarted before it could handle this generation request; request it again"

// ClearStandingRequests clears the generation requests made before startedAt
// (when this process started) that are still standing. A request is
// handled when its rule's change is announced, so one made before the start
// was either cut off by a stop — an AI call is not waited for — or asked
// for while SourceImporter was not running. No announcement will come for it any
// more, and the rule dialog would say "generating" for good. Call it after
// the first successful LoadRules: at startup, or later when AIManager could
// not be reached then. A request made after the start is left alone, since it
// may be being handled right now.
func (ai *AIImporter) ClearStandingRequests(startedAt time.Time) {
	ai.mu.RLock()
	var standing []*aimanager.ImportRule
	for _, rule := range ai.rules {
		if aicode.RequestedBefore(rule.GenerateRequestedAt, startedAt) {
			standing = append(standing, rule)
		}
	}
	ai.mu.RUnlock()
	for _, rule := range standing {
		logger.Warnf("Clearing the generation request of import rule %d (%s): %s", rule.ID, rule.Type, interruptedRequestReason)
		if err := ai.aiMgrClient.ClearGenerateRequest(rule.ID, interruptedRequestReason, 0); err != nil {
			logger.Errorf("Failed to clear the generation request of import rule %d: %v", rule.ID, err)
		}
	}
}

// newExecutor is an executor bounded by the configured execution budget
// (SI-OPS-15); the default one without a configuration.
func (ai *AIImporter) newExecutor() *jsruntime.JSImportExecutor {
	if ai.cfg == nil {
		return jsruntime.New()
	}
	return jsruntime.NewWithBudget(time.Duration(ai.cfg.Importer.JSExecTimeoutSeconds) * time.Second)
}
