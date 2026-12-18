// ActionExecutor
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package run carries out one run of an execution routine for one user, the
// same way whoever asked for it.
//
// A run is asked for manually (a request from AIManager, when a user presses
// Execute) or automatically (when a new action qualifies). Both used to do the same
// steps in their own copy — build the api object, run within the time limit,
// report the result to AIManager, write the audit entry — and a change to what
// surrounds a run had to be made twice. Now each caller keeps
// only what is its own: reporting to the request, or marking the action handled.
//
// The api object is the platform API bridge in its read-write profile, for the
// run's user and role (docs/specs/01-platform-api-catalogue.md, PA-BR-09). A
// run that cannot start — no catalogue, or a rule whose routine was held back
// when it was loaded — is reported and audited as failed like one that ran
// and failed, so whoever asked for it learns why.
package run

import (
	"context"
	"errors"
	"github.com/dop251/goja"

	"tachyonik/actionexecutor/internal/aimanager"
	"tachyonik/actionexecutor/internal/config"
	"tachyonik/actionexecutor/internal/jsruntime"
	"tachyonik/actionexecutor/internal/runaudit"
	libbridge "tachyonik/lib/apibridge"
	"tachyonik/lib/apiholder"
	"tachyonik/lib/logger"
)

// Reporter receives each run's result, which the WebUI shows as the rule's
// last execution. AIManager's client is one.
type Reporter interface {
	ReportLastExecution(ruleID int64, payload aimanager.ReportLastExecutionRequest) error
}

// AuditEmitter writes the audit-trail entry of a run. SystemManager's client
// is one.
type AuditEmitter interface {
	CreateAuditEvent(userID int64, level, module, message string) error
}

// AuthContext is who a run acts for: the user, and their role. The bridge
// sets every bound parameter to them (PA-BR-03). There is no user token: a
// manual run arrives from AIManager, which checked the user's login when they
// asked and stored their role, and an automatic run has nobody pressing
// anything — it takes the owner's role from SystemManager (AE-RUN-13).
type AuthContext struct {
	UserID   int64
	UserRole string
}

// Runner holds what every run needs. One is created at startup and shared.
type Runner struct {
	cfg      *config.Config
	reporter Reporter
	audit    AuditEmitter
	// catalogue is the platform API bridge routines run on; nil or not
	// loaded: no routine can run.
	catalogue *apiholder.Holder
}

// SetCatalogue gives the runner the platform API bridge.
func (r *Runner) SetCatalogue(c *apiholder.Holder) { r.catalogue = c }

// New creates a Runner. reporter and audit may be nil: the run still happens,
// only that part of its bookkeeping is skipped.
func New(cfg *config.Config, reporter *aimanager.Client, audit AuditEmitter) *Runner {
	r := &Runner{cfg: cfg, audit: audit}
	// A nil *Client in the interface would not compare equal to nil.
	if reporter != nil {
		r.reporter = reporter
	}
	return r
}

// Execute runs rt for the user auth names, under the configured time limit,
// and records the outcome: the result goes to AIManager and one audit entry
// names subject (see runaudit.ManualSubject / AutoSubject).
//
// The error is the run's own failure (Run could not produce a result); a
// routine that reports status "error" returns that result and no error.
func (r *Runner) Execute(ruleID int64, rt *jsruntime.JSExecutorRuntime, auth AuthContext, subject string) (*jsruntime.ExecResult, error) {
	// The routine runs on the platform API bridge, read-write, for the run's
	// user and role (PA-BR-09). Its calls, and the pass cache, end with the
	// run; the tool runs among them go into the audit entry.
	var b *libbridge.Bridge
	if r.catalogue != nil {
		b, _ = r.catalogue.Bridge()
	}
	if b == nil {
		err := errors.New("the platform API catalogue is not loaded, so the routine cannot run")
		r.Refuse(ruleID, auth.UserID, subject, err.Error())
		return nil, err
	}
	pass := b.NewPass()
	if limit := r.cfg.ExecutionTimeout(); limit > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		pass.SetContext(ctx)
	}
	buildAPI := func(vm *goja.Runtime) goja.Value {
		return pass.ObjectFor(vm, libbridge.Identity{UserID: auth.UserID, Role: auth.UserRole})
	}

	result, err := rt.Run(buildAPI, r.cfg.ExecutionTimeout())
	tools := runaudit.ToolCallsOf(pass.Calls())
	if err != nil {
		r.report(ruleID, auth.UserID, "error", err.Error(), nil)
		r.record(auth.UserID, subject, err, "", "", tools)
		return nil, err
	}
	r.report(ruleID, auth.UserID, result.Status, result.Message, result.Changes)
	r.record(auth.UserID, subject, nil, result.Status, result.Message, tools)
	return result, nil
}

// Refuse records a run of a rule that was asked for and cannot happen — its
// routine was held back when it was loaded, say, because it predates the
// platform API: reported to AIManager as the rule's last execution, failed
// with why, and audited as failed, as a run that failed would be.
func (r *Runner) Refuse(ruleID, userID int64, subject, why string) {
	r.report(ruleID, userID, "error", why, nil)
	r.record(userID, subject, errors.New(why), "", "", nil)
}

// CutOffReason is what a run cut off by a stop is reported and audited with.
const CutOffReason = "cut off by a stop of ActionExecutor before it finished; what it had already done is not known"

// RecordCutOff reports and audits a run a stop cut off before it finished,
// so it is on record although its result never came (drain.Unit OnCutOff).
func (r *Runner) RecordCutOff(ruleID, userID int64, subject string) {
	r.Refuse(ruleID, userID, subject, CutOffReason)
}

// RecordNotRun audits a run that could not start — no such rule, no active
// routine — so a request that came to nothing is on record too.
func (r *Runner) RecordNotRun(userID int64, subject, why string) {
	r.record(userID, subject, errors.New(why), "", "", nil)
}

// report is best-effort: the run has happened whether or not AIManager hears
// of it. It names the user the run was for, whose last execution of the rule
// it is (AE-RUN-14, AE-SEC-08).
func (r *Runner) report(ruleID, userID int64, status, message string, changes []map[string]interface{}) {
	if r.reporter == nil {
		return
	}
	if err := r.reporter.ReportLastExecution(ruleID, aimanager.ReportLastExecutionRequest{
		UserID: userID, Status: status, Message: message, Changes: changes,
	}); err != nil {
		logger.Warnf("Failed to report the execution of rule %d to AIManager: %v", ruleID, err)
	}
}

func (r *Runner) record(userID int64, subject string, runErr error, status, message string, tools []runaudit.ToolCall) {
	if r.audit == nil || userID == 0 {
		return
	}
	level, text := runaudit.Entry(subject, runErr, status, message, tools)
	if err := r.audit.CreateAuditEvent(userID, level, "ActionExecutor", text); err != nil {
		logger.Warnf("audit event emit failed: %v", err)
	}
}
