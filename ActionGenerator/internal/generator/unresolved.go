// ActionGenerator
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Reopening an action whose automatic run did not resolve it (AG-EVAL-30).
//
// ActionExecutor runs a new action automatically when its user set the rule's
// execution to Automatic, and has ActionManager mark it Done as handled
// automatically. Like any Done action it holds its rule back while the
// situation lasts (AG-EVAL-26), so a run that does not resolve the situation
// is not raised and run again and again. Whether it resolved it shows a while
// later: if the rule still matches once the grace
// (evaluation.auto_unresolved_grace_minutes) has passed since the run, the
// action is reopened as New for the user, with a note; it is not run again,
// as only a created action is. If the rule stops matching, the action is
// cleared and removed, and the next occurrence raises a new action.
//
// Evaluations are event-driven, with no periodic pass (AG-EVAL-01), so the
// rule is evaluated again for its owner by a timer: one grace after an action
// is created, and at the end of the grace when an evaluation finds a handled
// action whose grace has not yet passed. A restart loses the timers; the
// full pass at startup finds the handled actions and sets them again.

package generator

import (
	"sync"
	"time"

	"tachyonik/actiongenerator/internal/actionmanager"
	"tachyonik/lib/logger"
)

// DefaultAutoUnresolvedGrace is the grace when none is set.
const DefaultAutoUnresolvedGrace = 15 * time.Minute

// recheckKey is one rule for one owner.
type recheckKey struct{ ruleID, owner int64 }

// rechecks holds the timers that evaluate a rule again for an owner.
type rechecks struct {
	mu      sync.Mutex
	timers  map[recheckKey]*time.Timer
	stopped bool
}

// SetAutoUnresolvedGrace sets how long after an automatic run its rule may
// still match before the action is reopened (AG-EVAL-30).
func (g *Generator) SetAutoUnresolvedGrace(d time.Duration) { g.grace = d }

// SetRecheck sets how a timed re-evaluation is asked for: the daemon queues
// it with the evaluation requests, so it runs in turn with them. Without it,
// the rule is evaluated directly.
func (g *Generator) SetRecheck(ask func(ruleID, owner int64)) { g.recheckAsk = ask }

func (g *Generator) autoUnresolvedGrace() time.Duration {
	if g.grace <= 0 {
		return DefaultAutoUnresolvedGrace
	}
	return g.grace
}

func (g *Generator) clock() time.Time {
	if g.now != nil {
		return g.now()
	}
	return time.Now()
}

// scheduleRecheck evaluates ruleID for owner again at at. A timer already
// set for them stays: the evaluation it runs sets the next one if needed.
func (g *Generator) scheduleRecheck(ruleID, owner int64, at time.Time) {
	if g.isOnDemand(ruleID) {
		return // evaluated only when asked; a timer would find nothing
	}
	r := &g.rechecks
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return
	}
	key := recheckKey{ruleID, owner}
	if _, set := r.timers[key]; set {
		return
	}
	if r.timers == nil {
		r.timers = make(map[recheckKey]*time.Timer)
	}
	wait := at.Sub(g.clock())
	if wait < time.Second {
		wait = time.Second
	}
	r.timers[key] = time.AfterFunc(wait, func() {
		r.mu.Lock()
		delete(r.timers, key)
		stopped := r.stopped
		r.mu.Unlock()
		if stopped {
			return
		}
		logger.Debugf("Evaluating rule %d for user %d again: an automatic run's outcome is due", ruleID, owner)
		if g.recheckAsk != nil {
			g.recheckAsk(ruleID, owner)
			return
		}
		if _, err := g.ProcessRuleForUser(ruleID, owner, false); err != nil && err != ErrStopping {
			logger.Warnf("Could not evaluate rule %d for user %d again: %v", ruleID, owner, err)
		}
	})
}

// stopRechecks cancels the timers; none is set after it.
func (g *Generator) stopRechecks() {
	r := &g.rechecks
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
	for key, t := range r.timers {
		t.Stop()
		delete(r.timers, key)
	}
}

// pendingRechecks reports how many timers are set (for tests).
func (g *Generator) pendingRechecks() int {
	g.rechecks.mu.Lock()
	defer g.rechecks.mu.Unlock()
	return len(g.rechecks.timers)
}

// placeAutoHandled handles a matching rule whose action an automatic run
// handled and whose resolution is still to be seen: within the grace it
// holds the rule back and evaluates it again when the grace ends; after it
// the run did not resolve the situation, and the action is reopened for the
// user, brought up to date with this evaluation.
func (g *Generator) placeAutoHandled(owner, ruleID int64, handled actionmanager.Action, req actionmanager.CreateActionRequest) {
	due := g.clock()
	if handledAt, err := time.Parse(time.RFC3339Nano, *handled.AutoHandledAt); err == nil {
		due = handledAt.Add(g.autoUnresolvedGrace())
	} else {
		logger.Warnf("Action %d: cannot read when it was handled automatically (%q); taking the grace as passed", handled.ID, *handled.AutoHandledAt)
	}
	if g.clock().Before(due) {
		logger.Debugf("Rule %d still matches for user %d after the automatic run of action %d; looking again at %s", ruleID, owner, handled.ID, due.Format(time.RFC3339))
		g.scheduleRecheck(ruleID, owner, due)
		return
	}
	if err := g.actionMgr.ReopenUnresolved(handled.ID); err != nil {
		logger.Warnf("Could not reopen action %d of rule %d for user %d, which its automatic run did not resolve: %v", handled.ID, ruleID, owner, err)
		return
	}
	logger.Infof("Reopened action %d of rule %d for user %d: the rule still matches %s after its automatic run, which did not resolve it", handled.ID, ruleID, owner, g.autoUnresolvedGrace())
	if _, err := g.actionMgr.RefreshAction(handled.ID, req); err != nil {
		logger.Warnf("Could not update the reopened action %d: %v", handled.ID, err)
	}
}
