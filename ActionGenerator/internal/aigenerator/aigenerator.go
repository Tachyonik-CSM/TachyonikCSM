// ActionGenerator
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package aigenerator owns the action rules and the JavaScript routines
// generated from them. It loads the rules from AIManager, keeps one executor per
// rule, and asks the configured AI to write a routine for a rule when an
// administrator requests one — storing the result back in AIManager with its version, model and checksum.
//
// A generated routine is not trusted on arrival: it must be a bridge routine
// (`var routineContract = 2;`), name exactly the rule it was generated for, and
// pass evaluation against the API documents' mock answers before being marked
// usable. A context routine — written for the rule context earlier versions
// built — is neither generated nor loaded any more. Nor is it trusted on the way back in — the stored
// checksum is verified when a routine is loaded, so code that changed in the
// database since it was validated is refused rather than run. The rule watcher calls in here when a rule changes, so a
// running daemon picks up new and edited rules live.
package aigenerator

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"tachyonik/actiongenerator/internal/actionrulewatcher"
	"tachyonik/actiongenerator/internal/aimanager"
	"tachyonik/actiongenerator/internal/codegen"
	"tachyonik/actiongenerator/internal/config"
	"tachyonik/actiongenerator/internal/jsruntime"
	"tachyonik/lib/aiclient"
	"tachyonik/lib/aicode"
	"tachyonik/lib/aipick"
	"tachyonik/lib/apibridge"
	"tachyonik/lib/apiholder"
	"tachyonik/lib/logger"
)

// ChatClientFactory creates a ChatClient from an AIEntry. Returns nil if the
// entry cannot be used (e.g. unreachable provider).
type ChatClientFactory func(entry *aimanager.AIEntry) codegen.ChatClient

// AIActionGenerator orchestrates AI-powered action rule code generation.
// It manages action rules, generates JS code via AI per rule, and maintains
// per-rule JS executors for independent lifecycle management.
type AIActionGenerator struct {
	aiMgrClient       *aimanager.Client
	chatClient        codegen.ChatClient
	chatClientFactory ChatClientFactory
	cfg               *config.Config
	rules             map[int64]*aimanager.ActionRule     // by ID
	executors         map[int64]*jsruntime.JSRuleExecutor // by rule ID
	mu                sync.RWMutex
	// catalogue is the platform API catalogue routines are generated
	// against, validated against and checked against; nil: none can be
	// generated or validated.
	catalogue *apiholder.Holder
}

// APICataloguePlaceholder is where the system prompt wants the catalogue's
// operations: replaced, at generation, with what the routine may call
// (PA-RT-05). A system prompt without it predates the platform API — it asks
// for context routines — and is refused before the AI is called.
const APICataloguePlaceholder = "{{API_CATALOGUE}}"

// errPromptPredatesAPI is why a generation with such a prompt fails.
var errPromptPredatesAPI = fmt.Errorf("the ActionGenerator system prompt predates the platform API (it has no %s): replace it with prompts/actiongenerator.txt in AIManager (AI → ActionGenerator)", APICataloguePlaceholder)

// SetCatalogue gives the generator the platform API catalogue.
func (ag *AIActionGenerator) SetCatalogue(c *apiholder.Holder) {
	ag.mu.Lock()
	defer ag.mu.Unlock()
	ag.catalogue = c
}

// Triggers are the WebSocket message types after which an active routine's
// answers may differ: the x-invalidated-by of every operation it
// calls (PA-RT-07).
func (ag *AIActionGenerator) Triggers() map[string]bool {
	ag.mu.RLock()
	defer ag.mu.RUnlock()
	set := map[string]bool{}
	if ag.catalogue == nil {
		return set
	}
	for _, e := range ag.executors {
		if e.IsBridge() {
			ag.catalogue.InvalidatedBy(e.Operations(), set)
		}
	}
	return set
}

// New creates a new AIActionGenerator.
func New(aiMgrClient *aimanager.Client, chatClient codegen.ChatClient, cfg *config.Config) *AIActionGenerator {
	return &AIActionGenerator{
		aiMgrClient: aiMgrClient,
		chatClient:  chatClient,
		cfg:         cfg,
		rules:       make(map[int64]*aimanager.ActionRule),
		executors:   make(map[int64]*jsruntime.JSRuleExecutor),
	}
}

// newExecutor builds a rule executor with this installation's JS execution
// budget. Routine code is AI-generated, so every execution is bounded; the
// budget lives in config precisely so an operator can raise it for a slow
// installation without a rebuild.
func (ag *AIActionGenerator) newExecutor() *jsruntime.JSRuleExecutor {
	return jsruntime.New(time.Duration(ag.cfg.AI.JSExecTimeoutSeconds) * time.Second)
}

// loadActiveRoutine fetches and loads the active routine for a rule into ag.executors.
// Caller must hold ag.mu lock.
func (ag *AIActionGenerator) loadActiveRoutine(rule *aimanager.ActionRule) {
	if rule.ActiveRoutine == nil {
		// Remove any previously loaded executor for this rule
		delete(ag.executors, rule.ID)
		logger.Debugf("Action rule %d (%s) has no active routine", rule.ID, rule.Title)
		return
	}

	routine, err := ag.aiMgrClient.GetRoutine(*rule.ActiveRoutine)
	if err != nil {
		logger.Errorf("Failed to fetch active routine %d for action rule %d (%s): %v",
			*rule.ActiveRoutine, rule.ID, rule.Title, err)
		return
	}

	if routine.Status != "passed" {
		logger.Warnf("Active routine %d for action rule %d has status '%s', skipping",
			routine.ID, rule.ID, routine.Status)
		return
	}

	// The stored hash is what says this is the code that was generated and
	// validated. Nothing else on the path checks it: AIManager hands back
	// whatever its routines table holds, and this daemon executes it. Anyone
	// able to write that row already has the database, so this is depth rather
	// than a boundary — but the hash is computed and stored at generation time
	// and was never read, which made it decoration.
	if err := aicode.VerifyChecksum(routine.Code, routine.SHA256); err != nil {
		logger.Errorf("Refusing routine %d for action rule %d (%s): %v",
			routine.ID, rule.ID, rule.Title, err)
		return
	}

	executor := ag.newExecutor()
	if err := executor.LoadFromString(routine.Code); err != nil {
		logger.Errorf("Failed to load routine %d code for action rule %d (%s): %v",
			routine.ID, rule.ID, rule.Title, err)
		return
	}

	// A context routine — no routineContract — was written for the rule
	// context, which this version no longer builds. It is held back: not
	// evaluated, so its rule's actions are neither created nor withdrawn
	// (AG-EVAL-24), as for an unknown outcome (PA-RT-03).
	if !executor.IsBridge() {
		logger.Warnf("action rule %d: routine %d is a context routine, which this version no longer runs — generate the rule anew",
			rule.ID, routine.ID)
		delete(ag.executors, rule.ID)
		return
	}

	// A routine runs only while the catalogue still offers what it calls
	// (PA-RT-06): one that lost an operation would fail on every evaluation;
	// it is held back and said so instead.
	ops := routine.Operations()
	executor.SetOperations(ops)
	if ag.catalogue != nil && ag.catalogue.Loaded() {
		if missing := ag.catalogue.Missing(ops); len(missing) > 0 {
			logger.Errorf("Holding back routine %d of action rule %d (%s): it calls %s, which the API catalogue does not offer — it runs again once their module registers its API document with AIManager, or the routine is regenerated",
				routine.ID, rule.ID, rule.Title, strings.Join(missing, ", "))
			delete(ag.executors, rule.ID)
			return
		}
		if dep := ag.catalogue.Deprecated(ops); len(dep) > 0 {
			logger.Warnf("Routine %d of action rule %d (%s) calls deprecated operations %s — regenerate it before they go",
				routine.ID, rule.ID, rule.Title, strings.Join(dep, ", "))
		}
	}

	ag.executors[rule.ID] = executor
	logger.Infof("Loaded routine %d for action rule %d (%s)", routine.ID, rule.ID, rule.Title)
	logger.Debugf("Routine %d source for rule %d:\n%s", routine.ID, rule.ID, routine.Code)
}

// LoadRules fetches all action rules from AIManager, builds lookup maps,
// and loads the active routine for each rule that has one.
func (ag *AIActionGenerator) LoadRules() error {
	rules, err := ag.aiMgrClient.GetActionRules()
	if err != nil {
		return fmt.Errorf("failed to fetch action rules: %w", err)
	}

	ag.mu.Lock()
	defer ag.mu.Unlock()

	ag.rules = make(map[int64]*aimanager.ActionRule, len(rules))
	ag.executors = make(map[int64]*jsruntime.JSRuleExecutor)

	for i := range rules {
		rule := &rules[i]
		ag.rules[rule.ID] = rule
		ag.loadActiveRoutine(rule)
	}

	logger.Infof("Loaded %d action rules (%d with active routines)", len(rules), len(ag.executors))
	return nil
}

// Executors returns a snapshot copy of the executor map for the generator to evaluate.
// OnDemandRules returns the ids of the rules that fire only when something asks
// for them by name — those with no trigger prompt.
//
// An empty trigger is not an omission, it is the statement that the rule has no
// condition of its own: the system prompt has the model write `check()` as a
// plain `return false` for it, and the only way such a rule ever produces an
// action is a forced evaluation, which is what an action option of type "Action"
// requests.
//
// Two things have to know this, and neither can work it out from the routine.
// The generator must not withdraw the actions of such a rule when an unforced
// evaluation finds no match — for these rules that is every evaluation, so the
// action would be swept within seconds of being asked for. And validation must
// not reject `return false` as a condition that could never fire, which for an
// ordinary rule is a real fault and here is the specification.
func (ag *AIActionGenerator) OnDemandRules() map[int64]bool {
	ag.mu.RLock()
	defer ag.mu.RUnlock()

	result := make(map[int64]bool, len(ag.rules))
	for id, rule := range ag.rules {
		if strings.TrimSpace(rule.TriggerPrompt) == "" {
			result[id] = true
		}
	}
	return result
}

// RuleOrder returns the ids of the loaded rules from the highest action
// priority to the lowest, equal priorities by ascending id: the order a pass
// evaluates them in for each owner (AG-EVAL-28). The rule's priority, not what
// its routine returns, because it is known before anything is evaluated; the
// routines return it as it is.
func (ag *AIActionGenerator) RuleOrder() []int64 {
	ag.mu.RLock()
	defer ag.mu.RUnlock()

	ids := make([]int64, 0, len(ag.rules))
	for id := range ag.rules {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		pi, pj := ag.rules[ids[i]].ActionPriority, ag.rules[ids[j]].ActionPriority
		if pi != pj {
			return pi > pj
		}
		return ids[i] < ids[j]
	})
	return ids
}

func (ag *AIActionGenerator) Executors() map[int64]*jsruntime.JSRuleExecutor {
	ag.mu.RLock()
	defer ag.mu.RUnlock()

	result := make(map[int64]*jsruntime.JSRuleExecutor, len(ag.executors))
	for k, v := range ag.executors {
		result[k] = v
	}
	return result
}

// optionsForPrompt reduces AIManager's options to what the code generator needs:
// the id to key the generated function by, the title so the model can tell the
// options apart, and this rule's condition for it.
//
// Only options that carry a condition FOR THIS RULE are included. One without is
// always shown, and asking the model to write a function returning true for it
// would be a function that can only be wrong.
func optionsForPrompt(ruleID int64, options []aimanager.ActionOption) []aimanager.ActionRuleOption {
	var out []aimanager.ActionRuleOption
	for _, opt := range options {
		for _, link := range opt.Links {
			if link.ActionRuleID != ruleID || strings.TrimSpace(link.VisibilityPrompt) == "" {
				continue
			}
			out = append(out, aimanager.ActionRuleOption{
				ID:               opt.ID,
				Title:            opt.Title,
				VisibilityPrompt: link.VisibilityPrompt,
			})
		}
	}
	return out
}

// GenerateForRule runs the AI code generation pipeline for a single action rule:
// generate JS, validate syntax and runtime, save to AIManager, set active routine.
// Returns the stored routine when it passed. It is not put to work here:
// which routine runs is the rule's active one, which this routine becomes
// only when the request asked for it (see the rule change handler).
func (ag *AIActionGenerator) GenerateForRule(rule *aimanager.ActionRule) (*aimanager.Routine, error) {
	logger.Infof("Generating JS code for action rule %d (%s)...", rule.ID, rule.Title)

	// Which AI, asked of AIManager now rather than remembered from startup:
	// the rule's own, or the module's current default. Named in every error
	// below, so a refused request says which account refused it.
	choice, err := ag.pickAI(rule.AI)
	if err != nil {
		logger.Warnf("Cannot generate routine for action rule %d: %v", rule.ID, err)
		return nil, fmt.Errorf("cannot generate the routine for rule %d: %w", rule.ID, err)
	}
	ruleModel := choice.Entry.Model
	logger.Infof("Generating the routine for action rule %d with %s", rule.ID, choice.Describe())

	// The system prompt gets the catalogue: the operations a routine may
	// call, rendered from the managers' documents. A prompt without the
	// placeholder was written for context routines, and the AI is not asked
	// to write one; an empty prompt is codegen's to refuse.
	systemPrompt := choice.SystemPrompt
	if strings.TrimSpace(systemPrompt) != "" {
		if !strings.Contains(systemPrompt, APICataloguePlaceholder) {
			logger.Errorf("Cannot generate the routine for action rule %d: %v (the operator applies it)", rule.ID, errPromptPredatesAPI)
			return nil, fmt.Errorf("cannot generate the routine for rule %d: %w", rule.ID, errPromptPredatesAPI)
		}
		ag.mu.RLock()
		cat := ag.catalogue
		ag.mu.RUnlock()
		if cat == nil || !cat.Loaded() {
			return nil, fmt.Errorf("cannot generate the routine for rule %d: the system prompt asks for the platform API catalogue, which is not loaded", rule.ID)
		}
		systemPrompt = strings.ReplaceAll(systemPrompt, APICataloguePlaceholder, cat.Render())
	}
	codeGen := codegen.New(choice.Client, ruleModel, systemPrompt)

	// The options this rule offers, with the condition each is offered under.
	// They go into the prompt so the generated routine can decide per option
	// whether it applies — the conditions are plain language, and this is the
	// only point at which they are turned into code.
	//
	// Best-effort: a rule whose options cannot be read still generates, and
	// every option then applies, which is the behaviour without conditions.
	ruleWithOptions := aimanager.RuleForGeneration{ActionRule: *rule}
	if options, oerr := ag.aiMgrClient.GetActionOptionsByRuleID(rule.ID); oerr != nil {
		logger.Warnf("Could not read the options of action rule %d, generating without conditions: %v", rule.ID, oerr)
	} else {
		ruleWithOptions.Options = optionsForPrompt(rule.ID, options)
	}

	// Generate JS code
	code, err := codeGen.Generate(ruleWithOptions)
	if err != nil {
		return nil, fmt.Errorf("code generation failed for rule %d with %s: %w", rule.ID, choice.Describe(), err)
	}

	sha256Hex := aicode.Checksum(code)

	version := fmt.Sprintf("v%s", time.Now().Format("20060102_150405"))

	// Validate syntax by loading into a JS runtime
	tempExecutor := ag.newExecutor()
	if err := tempExecutor.LoadFromString(code); err != nil {
		ag.storeRoutine(code, rule.ID, version, ruleModel, sha256Hex, "failed", fmt.Sprintf("Syntax validation failed: %v", err))
		return nil, fmt.Errorf("syntax validation failed for rule %d: %w", rule.ID, err)
	}

	// Only a bridge routine runs (AG-GEN-11): a model that wrote a context
	// routine all the same has written one that would never be evaluated.
	if !tempExecutor.IsBridge() {
		ag.storeRoutine(code, rule.ID, version, ruleModel, sha256Hex, "failed", fmt.Sprintf("Validation failed: %v", jsruntime.ErrContextRoutine))
		return nil, fmt.Errorf("validation failed for rule %d: %w", rule.ID, jsruntime.ErrContextRoutine)
	}

	// Validate rule ID matches
	if err := codegen.ValidateRuleID(tempExecutor.RuleIDs(), rule.ID); err != nil {
		ag.storeRoutine(code, rule.ID, version, ruleModel, sha256Hex, "failed", fmt.Sprintf("Rule ID validation failed: %v", err))
		return nil, fmt.Errorf("rule ID validation failed for rule %d: %w", rule.ID, err)
	}

	// A rule with no trigger of its own is judged differently: its check() is
	// meant to return false everywhere, and validation would otherwise refuse
	// the only routine such a rule can have.
	tempExecutor.SetOnDemand(strings.TrimSpace(rule.TriggerPrompt) == "")

	// Validate runtime behaviour against the API documents' mock answers. The
	// report's log goes into the routine either way: for a failure it says
	// why, and for a pass it records what each scenario decided and what was
	// read, so a routine that never fires can be understood without re-running
	// anything.
	var b *apibridge.Bridge
	var fingerprint string
	ag.mu.RLock()
	cat := ag.catalogue
	ag.mu.RUnlock()
	if cat != nil {
		b, fingerprint = cat.Bridge()
	}
	report := tempExecutor.ValidateBridge(b)
	for _, note := range report.Notes {
		logger.Infof("  Validation note for rule %d: %s", rule.ID, note)
	}
	if len(report.Errors) > 0 {
		combinedErr := fmt.Errorf("runtime validation failed with %d errors", len(report.Errors))
		for i, e := range report.Errors {
			logger.Errorf("  Validation error %d for rule %d: %v", i+1, rule.ID, e)
		}
		ag.storeRoutineAPI(code, rule.ID, version, ruleModel, sha256Hex, "failed", report.Log(), fingerprint, report.Operations)
		return nil, combinedErr
	}

	// Store as passed routine in AIManager
	routine, err := ag.storeRoutineAPI(code, rule.ID, version, ruleModel, sha256Hex, "passed", report.Log(), fingerprint, report.Operations)
	if err != nil {
		return nil, fmt.Errorf("failed to store routine for rule %d: %w", rule.ID, err)
	}

	logger.Infof("Successfully generated and saved JS for action rule %d (%s), routine ID %d", rule.ID, rule.Title, routine.ID)
	return routine, nil
}

// storeRoutine creates a routine in AIManager with the given parameters.
func (ag *AIActionGenerator) storeRoutine(code string, ruleID int64, version, model, sha256Hex, status, log string) (*aimanager.Routine, error) {
	return ag.storeRoutineAPI(code, ruleID, version, model, sha256Hex, status, log, "", nil)
}

// storeRoutineAPI stores a routine with what a bridge routine was generated
// against: the catalogue fingerprint and the operations it calls (PA-RT-04).
func (ag *AIActionGenerator) storeRoutineAPI(code string, ruleID int64, version, model, sha256Hex, status, log, fingerprint string, operations []string) (*aimanager.Routine, error) {
	routine, err := ag.aiMgrClient.CreateRoutine(aimanager.CreateRoutineRequest{
		APIFingerprint: fingerprint,
		APIOperations:  operations,
		Code:           code,
		Rule:           ruleID,
		Type:           "ActionGenerator",
		Version:        version,
		Model:          model,
		SHA256:         sha256Hex,
		GeneratedAt:    time.Now().Format(time.RFC3339),
		Status:         status,
		Log:            log,
	})
	if err != nil {
		logger.Errorf("Failed to store routine in AIManager: %v", err)
		return nil, err
	}
	return routine, nil
}

// HandleRuleChange is called by the action rule watcher when a rule changes.
func (ag *AIActionGenerator) HandleRuleChange(event actionrulewatcher.RuleChangeEvent) {
	switch event.Type {
	case "created", "updated":
		// Fetch latest rules from AIManager
		rules, err := ag.aiMgrClient.GetActionRules()
		if err != nil {
			logger.Errorf("Failed to fetch action rules after change event: %v", err)
			return
		}

		// Find the specific rule
		var targetRule *aimanager.ActionRule
		for i := range rules {
			if rules[i].ID == event.RuleID {
				targetRule = &rules[i]
				break
			}
		}

		if targetRule == nil {
			logger.Warnf("Action rule %d not found after %s event", event.RuleID, event.Type)
			return
		}

		// Update rules map and reload active routines for all rules
		ag.mu.Lock()
		for i := range rules {
			rule := &rules[i]
			ag.rules[rule.ID] = rule
			ag.loadActiveRoutine(rule)
		}
		ag.mu.Unlock()

		// Check if routine generation was explicitly requested via the generate_requested_at flag
		if targetRule.GenerateRequestedAt != nil {
			logger.Infof("Routine generation requested for rule %d (%s), generating...", event.RuleID, targetRule.Title)
			// GenerateForRule guards against a missing AI client internally
			// (including the per-rule AI case), so we only pre-check the
			// rule prompt here.
			// The rule prompt is OPTIONAL: it advises on variable
			// substitution for rules that use variables, and a rule without
			// one is perfectly legitimate. Code generation is given the whole
			// rule and never required this field — refusing on it meant the
			// button appeared to do nothing, with only a log line to say why.
			if strings.TrimSpace(targetRule.RulePrompt) == "" {
				logger.Infof("Rule %d (%s) has no rule prompt; generating from the rule alone", event.RuleID, targetRule.Title)
			}
			// What to report back. Empty means it worked.
			var failure string
			// The new routine becomes the active one only when the request
			// asked for it and the routine passed; a failed one never
			// replaces what is active. Activating goes through AIManager,
			// whose update reloads the active routines here.
			var activate int64
			routine, err := ag.GenerateForRule(targetRule)
			if err != nil {
				logger.Errorf("Failed to generate routine for rule %d: %v", event.RuleID, err)
				failure = err.Error()
			} else if targetRule.GenerateActivate && routine != nil {
				activate = routine.ID
				logger.Infof("Making routine %d the active routine of action rule %d, as requested", routine.ID, event.RuleID)
			}
			// Clear the flag regardless of success/failure to avoid retry
			// loops, and record the reason so the UI can show it rather than
			// leaving it in this log.
			if err := ag.aiMgrClient.ClearGenerateRequest(event.RuleID, failure, activate); err != nil {
				logger.Errorf("Failed to clear generate request flag for rule %d: %v", event.RuleID, err)
			}
		} else {
			logger.Infof("Action rule %d (%s) updated, reloaded active routines", event.RuleID, targetRule.Title)
		}

	case "deleted":
		ag.mu.Lock()
		delete(ag.rules, event.RuleID)
		delete(ag.executors, event.RuleID)
		ag.mu.Unlock()

		logger.Infof("Removed action rule %d from AI action generator", event.RuleID)
	}
}

// SetChatClient swaps the AI chat client used for code generation.
func (ag *AIActionGenerator) SetChatClient(client codegen.ChatClient) {
	ag.mu.Lock()
	defer ag.mu.Unlock()
	ag.chatClient = client
}

// SetChatClientFactory sets the factory used to create per-rule AI chat clients.
func (ag *AIActionGenerator) SetChatClientFactory(factory ChatClientFactory) {
	ag.mu.Lock()
	defer ag.mu.Unlock()
	ag.chatClientFactory = factory
}

// pickAI chooses the AI that generates a rule's routine, asking AIManager at
// the moment of generation; see tachyonik/lib/aipick. The AI this module
// loaded last is the fallback for when AIManager cannot be asked.
func (ag *AIActionGenerator) pickAI(ruleAI *int64) (aipick.Choice, error) {
	ag.mu.RLock()
	loaded := aipick.Choice{
		SystemPrompt: ag.cfg.AI.SystemPrompt,
		Entry:        aipick.Entry{Name: ag.cfg.AI.AIName, Model: ag.cfg.AI.Model},
	}
	if ag.chatClient != nil {
		loaded.Client = ag.chatClient
	}
	factory := ag.chatClientFactory
	ag.mu.RUnlock()

	lookup := aipick.Lookup{
		ByID: func(id int64) (*aipick.Entry, error) {
			if ag.aiMgrClient == nil {
				return nil, errNoAIManager
			}
			e, err := ag.aiMgrClient.GetAIByID(id)
			if err != nil {
				return nil, err
			}
			return pickEntry(e), nil
		},
		ModuleSetting: func() (*aipick.ModuleSetting, error) {
			if ag.aiMgrClient == nil {
				return nil, errNoAIManager
			}
			s, err := ag.aiMgrClient.GetModuleAISetting("actiongenerator")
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

// interruptedRequestReason is what a generation request still standing at
// startup is cleared with.
const interruptedRequestReason = "ActionGenerator was restarted before it could handle this generation request; request it again"

// ClearStandingRequests clears the generation requests made before startedAt
// (when this process started) that are still standing (AG-GEN-02). A request is
// handled when its rule's change is announced, so one made before the start
// was either cut off by a stop — an AI call is not waited for (AG-OPS-09) — or asked
// for while ActionGenerator was not running. No announcement will come for it any
// more, and the rule dialog would say "generating" for good. Call it after
// the first successful LoadRules: at startup, or later when AIManager could
// not be reached then. A request made after the start is left alone, since it
// may be being handled right now.
func (ag *AIActionGenerator) ClearStandingRequests(startedAt time.Time) {
	ag.mu.Lock()
	var standing []*aimanager.ActionRule
	for _, rule := range ag.rules {
		if aicode.RequestedBefore(rule.GenerateRequestedAt, startedAt) {
			standing = append(standing, rule)
		}
	}
	ag.mu.Unlock()
	for _, rule := range standing {
		logger.Warnf("Clearing the generation request of action rule %d (%s): %s", rule.ID, rule.Title, interruptedRequestReason)
		if err := ag.aiMgrClient.ClearGenerateRequest(rule.ID, interruptedRequestReason, 0); err != nil {
			logger.Errorf("Failed to clear the generation request of action rule %d: %v", rule.ID, err)
		}
	}
}
