// ActionExecutor
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package autoexecute runs an action the moment it is created, without waiting
// for the user to press anything.
//
// When the action watcher reports a new action, this decides whether it
// qualifies: its action rule has exactly one option, of type Execution, and the
// user has set that execution rule to Automatic. If so it hands the run to
// package run — which reports the outcome to AIManager and audits it either
// way — and, when the run succeeded, has ActionManager mark the action Done as
// handled automatically, so the user never sees a task they had already chosen
// to have handled for them. It is marked rather than deleted so that it holds
// its rule back while the situation lasts (AG-EVAL-26): a run that did not
// resolve it is not raised and run again, but reopened for the user by
// ActionGenerator (AG-EVAL-30). A qualifying action
// whose rule's routine was held back — it predates the platform API, say — is
// refused the same way a failed run is reported, and stays for the user. So
// does one beyond the limit of automatic runs per user and rule in an hour
// (internal/runlimit), which keeps a run that does not resolve its action from looping.
// The run is made for the action's owner with the owner's role, read from
// SystemManager when it starts; an action whose owner's role cannot be read
// is not run.
package autoexecute

import (
	"fmt"
	"strconv"

	"tachyonik/actionexecutor/internal/actionwatcher"
	"tachyonik/actionexecutor/internal/aiexecutor"
	"tachyonik/actionexecutor/internal/aimanager"
	"tachyonik/actionexecutor/internal/config"
	"tachyonik/actionexecutor/internal/run"
	"tachyonik/actionexecutor/internal/runaudit"
	"tachyonik/actionexecutor/internal/runlimit"
	"tachyonik/actionexecutor/internal/servicecall"
	"tachyonik/lib/drain"
	"tachyonik/lib/logger"
)

// Handler decides whether a newly created action should be auto-executed
// and runs it and marks the action handled when conditions are met.
type Handler struct {
	aiMgrClient *aimanager.Client
	executor    *aiexecutor.AIActionExecutor
	runner      *run.Runner
	// calls carries the handler's own requests (the automation setting, the
	// owner's role, marking the action handled), with the service key.
	calls *servicecall.Client
	cfg   *config.Config
	// gate lets a stop wait for a run in progress (SetGate); nil: none.
	gate *drain.Gate
	// limit counts the automatic runs per user and rule over the last hour.
	limit *runlimit.Limiter
}

// SetGate makes every automatic run a unit of the daemon's stop gate: one
// asked for after the stop is not started, and one cut off is recorded.
func (h *Handler) SetGate(g *drain.Gate) { h.gate = g }

// New creates a new auto-execute handler.
func New(
	aiMgrClient *aimanager.Client,
	executor *aiexecutor.AIActionExecutor,
	runner *run.Runner,
	cfg *config.Config,
) *Handler {
	return &Handler{
		aiMgrClient: aiMgrClient,
		executor:    executor,
		runner:      runner,
		calls:       servicecall.New(),
		cfg:         cfg,
		limit:       runlimit.New(cfg.Execution.AutoRunLimitPerHour),
	}
}

// OnActionCreated is called when an ACTION_CREATED event is received.
// It checks if the action qualifies for auto-execution and runs it if so.
// All errors are logged and cause early return — the action persists for manual handling.
func (h *Handler) OnActionCreated(action actionwatcher.Action) {
	if action.ActionRuleID == nil {
		return
	}

	ruleID := *action.ActionRuleID

	// Fetch action options for this rule from AIManager
	options, err := h.aiMgrClient.GetActionOptionsByRuleID(ruleID)
	if err != nil {
		logger.Errorf("autoexecute: failed to fetch action options for rule %d: %v", ruleID, err)
		return
	}

	// Must have exactly 1 option of type "Execution"
	if len(options) != 1 || options[0].Type != "Execution" {
		return
	}

	// Parse ExecutionRule ID from TypeContext
	executionRuleID, err := strconv.ParseInt(options[0].TypeContext, 10, 64)
	if err != nil {
		logger.Errorf("autoexecute: invalid typeContext %q for option %d: %v",
			options[0].TypeContext, options[0].ID, err)
		return
	}

	// Check user's automation setting from SystemManager
	isAutomatic, err := h.checkAutomationStatus(action.UserID, executionRuleID)
	if err != nil {
		logger.Errorf("autoexecute: failed to check automation status for user %d, rule %d: %v",
			action.UserID, executionRuleID, err)
		return
	}
	if !isAutomatic {
		return
	}

	// Get rule and runtime from executor
	rule := h.executor.GetRule(executionRuleID)
	if rule == nil {
		logger.Warnf("autoexecute: execution rule %d not loaded in executor", executionRuleID)
		return
	}

	subject := runaudit.AutoSubject(action.Title, action.ID, executionRuleID)
	runtime := h.executor.GetRuntime(executionRuleID)
	if runtime == nil {
		if why := h.executor.HeldBack(executionRuleID); why != "" {
			logger.Errorf("autoexecute: action %d not executed: %s", action.ID, why)
			h.runner.Refuse(executionRuleID, action.UserID, subject, why)
			return
		}
		logger.Warnf("autoexecute: execution rule %d has no loaded runtime", executionRuleID)
		return
	}

	// The run is made with the owner's role, as a manual run is with the
	// role of whoever asked (AE-RUN-13). Without it the action is not run.
	role, err := h.ownerRole(action.UserID)
	if err != nil {
		logger.Errorf("autoexecute: action %d not executed: the role of user %d cannot be read: %v",
			action.ID, action.UserID, err)
		return
	}

	// At most so many automatic runs of this rule for this user an hour: one
	// beyond is not started, and the action stays for the user.
	if ok, ran := h.limit.Take(action.UserID, executionRuleID); !ok {
		why := fmt.Sprintf("held back: it ran automatically %d times in the last hour for this user, "+
			"the limit (execution.auto_run_limit_per_hour); the action is left to handle by hand", ran)
		logger.Warnf("autoexecute: action %d not executed: execution rule %d %s", action.ID, executionRuleID, why)
		h.runner.RecordNotRun(action.UserID, subject, why)
		return
	}

	auth := run.AuthContext{UserID: action.UserID, UserRole: role}

	// The run and what follows it — marking the action it carried out handled —
	// are one unit a stop lets finish.
	if h.gate != nil {
		unit := h.gate.Enter(fmt.Sprintf("the automatic run of execution rule %d for action %d", executionRuleID, action.ID),
			func() { h.runner.RecordCutOff(executionRuleID, action.UserID, subject) })
		if unit == nil {
			logger.Warnf("autoexecute: action %d not executed: ActionExecutor is stopping", action.ID)
			return
		}
		defer unit.Leave()
	}

	logger.Infof("autoexecute: auto-executing rule %d for action %d (user %d)",
		executionRuleID, action.ID, action.UserID)

	result, err := h.runner.Execute(executionRuleID, runtime, auth, subject)
	if err != nil {
		logger.Errorf("autoexecute: execution failed for rule %d, action %d: %v",
			executionRuleID, action.ID, err)
		return
	}

	if result.Status == "error" {
		logger.Warnf("autoexecute: execution returned error for rule %d, action %d: %s",
			executionRuleID, action.ID, result.Message)
		return
	}

	if err := h.markHandled(action.ID, action.UserID); err != nil {
		logger.Errorf("autoexecute: failed to mark action %d handled after execution: %v",
			action.ID, err)
		return
	}

	logger.Infof("autoexecute: successfully auto-executed rule %d and marked action %d handled",
		executionRuleID, action.ID)
}

// userExecutionRuleSetting mirrors SystemManager's model for JSON decoding.
type userExecutionRuleSetting struct {
	ExecutionRuleID int64  `json:"executionRuleId"`
	Status          string `json:"status"`
}

// userExecutionRuleSettings is SystemManager's answer listing a user's
// automation settings.
type userExecutionRuleSettings struct {
	Settings []userExecutionRuleSetting `json:"settings"`
}

// checkAutomationStatus queries SystemManager for the user's automation setting
// for a specific execution rule. Returns true if status is "automatic".
// Missing rows default to "manual" per SystemManager convention.
func (h *Handler) checkAutomationStatus(userID, executionRuleID int64) (bool, error) {
	var result userExecutionRuleSettings
	if err := h.calls.Call("GET", h.cfg.SystemManager.URL, "/api/user-execution-rule-settings",
		h.cfg.SystemManager.InternalServiceKey, userID, nil, &result); err != nil {
		return false, err
	}
	for _, s := range result.Settings {
		if s.ExecutionRuleID == executionRuleID {
			return s.Status == "automatic", nil
		}
	}
	// No setting found — defaults to "manual"
	return false, nil
}

// ownerUser is the part of SystemManager's user an automatic run needs.
type ownerUser struct {
	Role string `json:"role"`
}

// ownerRole reads the role of the action's owner from SystemManager, as it is
// when the run starts (AE-RUN-13). A user without a role counts as one whose
// role cannot be read: running with none leaves each manager to guess.
func (h *Handler) ownerRole(userID int64) (string, error) {
	var u ownerUser
	if err := h.calls.Call("GET", h.cfg.SystemManager.URL, fmt.Sprintf("/api/internal/users/%d", userID),
		h.cfg.SystemManager.InternalServiceKey, 0, nil, &u); err != nil {
		return "", err
	}
	if u.Role == "" {
		return "", fmt.Errorf("SystemManager names no role for user %d", userID)
	}
	return u.Role, nil
}

// markHandled has ActionManager mark the action Done as handled by an
// automatic run (POST /api/internal/actions/{id}/handled-automatically). The
// action is kept, not deleted: it holds its rule back while the situation
// lasts, and its user is not shown it.
func (h *Handler) markHandled(actionID, userID int64) error {
	return h.calls.Call("POST", h.cfg.ActionManager.URL,
		fmt.Sprintf("/api/internal/actions/%d/handled-automatically", actionID),
		h.cfg.ActionManager.InternalServiceKey, userID, nil, nil)
}
