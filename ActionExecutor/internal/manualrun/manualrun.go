// ActionExecutor
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package manualrun carries out a user's request to run an execution rule now.
//
// The user presses Execute in the WebUI; AIManager checks them, stores the
// request and announces it. This package claims it — only one claim succeeds,
// so a request runs once even if it is announced twice or two instances hear
// it — runs the rule's routine on behalf of the user and role AIManager
// recorded, and reports the outcome back to the request, from where it reaches
// the user who asked. The run itself, and its last-execution report and audit
// entry, are package run's, exactly as for an automatic run.
//
// It replaced POST /api/execute, so that ActionExecutor receives its work as
// every other daemon does and serves no HTTP.
package manualrun

import (
	"errors"
	"fmt"
	"sync/atomic"

	"tachyonik/actionexecutor/internal/aimanager"
	"tachyonik/actionexecutor/internal/executionrulewatcher"
	"tachyonik/actionexecutor/internal/jsruntime"
	"tachyonik/actionexecutor/internal/run"
	"tachyonik/actionexecutor/internal/runaudit"
	"tachyonik/actionexecutor/internal/runlimit"
	"tachyonik/lib/drain"
	"tachyonik/lib/logger"
)

// Requests is AIManager's side of a request: list, claim, report.
type Requests interface {
	ListPendingExecutionRequests() ([]aimanager.ExecutionRequest, error)
	ClaimExecutionRequest(id int64) (*aimanager.ExecutionRequest, error)
	ReportExecutionRequest(id int64, done bool, outcome aimanager.ExecutionOutcome) error
}

// Runner runs one routine for one user and records it (package run).
type Runner interface {
	Execute(ruleID int64, rt *jsruntime.JSExecutorRuntime, auth run.AuthContext, subject string) (*jsruntime.ExecResult, error)
	RecordNotRun(userID int64, subject, why string)
	Refuse(ruleID, userID int64, subject, why string)
	RecordCutOff(ruleID, userID int64, subject string)
}

// Rules are the loaded execution rules and their routines (package aiexecutor).
type Rules interface {
	GetRule(ruleID int64) *aimanager.ExecutionRule
	GetRuntime(ruleID int64) *jsruntime.JSExecutorRuntime
	// HeldBack is why the rule's active routine is not loaded — it predates
	// the platform API, say — or "".
	HeldBack(ruleID int64) string
}

// Handler carries out run requests.
type Handler struct {
	requests Requests
	rules    Rules
	runner   Runner
	// gate lets a stop wait for a run in progress (SetGate); nil: none.
	gate *drain.Gate
	// chatLimit counts the runs the chat AI asked for (SetChatLimit); nil:
	// no limit.
	chatLimit *runlimit.Limiter
}

// SetChatLimit limits the runs the chat AI asks for per user and rule in an
// hour (docs/plans/execution-rules-as-chat-tools.md, D6).
func (h *Handler) SetChatLimit(l *runlimit.Limiter) { h.chatLimit = l }

// SetGate makes every manual run a unit of the daemon's stop gate. A request
// arriving after the stop is left pending — it is picked up at the next
// start — and one cut off is reported failed and audited, instead of waiting
// for AIManager to give up on it.
func (h *Handler) SetGate(g *drain.Gate) { h.gate = g }

// New creates a Handler.
func New(requests Requests, rules Rules, runner Runner) *Handler {
	return &Handler{requests: requests, rules: rules, runner: runner}
}

// OnRequested handles one announced request.
func (h *Handler) OnRequested(req executionrulewatcher.RunRequest) {
	h.handle(req.ID)
}

// PickUpPending runs every request still waiting — those made while this
// daemon was down or disconnected. Called on each (re)connect.
func (h *Handler) PickUpPending() {
	pending, err := h.requests.ListPendingExecutionRequests()
	if err != nil {
		logger.Warnf("manualrun: failed to list pending execution requests: %v", err)
		return
	}
	if len(pending) > 0 {
		logger.Infof("manualrun: %d execution request(s) waiting", len(pending))
	}
	for _, req := range pending {
		h.handle(req.ID)
	}
}

func (h *Handler) handle(id int64) {
	// What a cut-off must report, set once the request is claimed and its
	// run about to start; read by the stop's goroutine, hence atomic.
	var running atomic.Pointer[cutOff]
	if h.gate != nil {
		unit := h.gate.Enter(fmt.Sprintf("the run of execution request %d", id), func() {
			if c := running.Load(); c != nil {
				h.runner.RecordCutOff(c.ruleID, c.userID, c.subject)
				if err := h.requests.ReportExecutionRequest(id, false, failure(run.CutOffReason)); err != nil {
					logger.Errorf("manualrun: failed to report request %d as cut off: %v", id, err)
				}
			}
		})
		if unit == nil {
			logger.Infof("manualrun: request %d left pending: ActionExecutor is stopping", id)
			return
		}
		defer unit.Leave()
	}
	req, err := h.requests.ClaimExecutionRequest(id)
	if errors.Is(err, aimanager.ErrNotClaimable) {
		logger.Debugf("manualrun: request %d is no longer pending; skipped", id)
		return
	}
	if err != nil {
		logger.Errorf("manualrun: failed to claim execution request %d: %v", id, err)
		return
	}

	done, outcome := h.run(req, &running)
	if err := h.requests.ReportExecutionRequest(req.ID, done, outcome); err != nil {
		logger.Errorf("manualrun: failed to report the outcome of request %d: %v", req.ID, err)
	}
}

// run carries out a claimed request and words its outcome: done when the
// routine produced a result — whatever status it reported — and not done when
// there was nothing to run or the run itself failed.
func (h *Handler) run(req *aimanager.ExecutionRequest, running *atomic.Pointer[cutOff]) (bool, aimanager.ExecutionOutcome) {
	rule := h.rules.GetRule(req.ExecutionRuleID)
	if rule == nil {
		why := fmt.Sprintf("execution rule %d not found", req.ExecutionRuleID)
		h.runner.RecordNotRun(req.UserID, runaudit.UnknownRuleSubject(req.ExecutionRuleID), why)
		return false, failure(why)
	}
	subject := runaudit.ManualSubject(rule.Title, rule.ID)
	if req.ActionID != nil {
		subject = runaudit.ManualActionSubject(req.ActionTitle, *req.ActionID, rule.Title, rule.ID)
	}
	if req.Origin == aimanager.OriginChat {
		subject = runaudit.ChatSubject(rule.Title, rule.ID)
		if ok, ran := h.chatLimit.Take(req.UserID, rule.ID); !ok {
			why := fmt.Sprintf("the chat has run this rule %d times in the last hour, the limit "+
				"(execution.chat_run_limit_per_hour); ask the user to run it in Automation", ran)
			h.runner.RecordNotRun(req.UserID, subject, why)
			return false, failure(why)
		}
	}
	rt := h.rules.GetRuntime(req.ExecutionRuleID)
	if rt == nil {
		if why := h.rules.HeldBack(req.ExecutionRuleID); why != "" {
			logger.Errorf("manualrun: request %d refused: %s", req.ID, why)
			h.runner.Refuse(rule.ID, req.UserID, subject, why)
			return false, failure(why)
		}
		why := fmt.Sprintf("execution rule %d (%s) has no active routine", rule.ID, rule.Title)
		h.runner.RecordNotRun(req.UserID, subject, why)
		return false, failure(why)
	}

	running.Store(&cutOff{ruleID: rule.ID, userID: req.UserID, subject: subject})
	logger.Infof("manualrun: running rule %d for user %d (request %d)", rule.ID, req.UserID, req.ID)
	auth := run.AuthContext{UserID: req.UserID, UserRole: req.UserRole}
	result, err := h.runner.Execute(rule.ID, rt, auth, subject)
	if err != nil {
		logger.Errorf("manualrun: rule %d for user %d failed: %v", rule.ID, req.UserID, err)
		return false, failure(err.Error())
	}

	outcome := aimanager.ExecutionOutcome{
		Success: result.Status != "error",
		Status:  result.Status,
		Message: result.Message,
		Changes: result.Changes,
	}
	if result.Status == "error" {
		outcome.Error = result.Message
		logger.Warnf("manualrun: rule %d for user %d returned status=error: %s", rule.ID, req.UserID, result.Message)
	}
	return true, outcome
}

// cutOff is what a stop that cuts the run off reports: the run's rule, user
// and audit subject.
type cutOff struct {
	ruleID, userID int64
	subject        string
}

func failure(reason string) aimanager.ExecutionOutcome {
	return aimanager.ExecutionOutcome{Success: false, Status: "error", Error: reason}
}
