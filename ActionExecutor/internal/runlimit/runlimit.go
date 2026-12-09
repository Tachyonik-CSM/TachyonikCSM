// ActionExecutor
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package runlimit counts the runs of one user's execution rule over the last
// hour and refuses one beyond a limit.
//
// Two kinds of run are limited so, each by its own Limiter: automatic runs
// (docs/plans/automation-loop-limit.md), where a routine that succeeds
// without resolving its action's situation would otherwise loop, and runs
// the chat AI asked for (docs/plans/execution-rules-as-chat-tools.md, D6),
// where an AI calling the same rule again and again would. A user's own
// Execute is never limited. The runs are counted in memory: a restart of
// ActionExecutor starts the count anew.
package runlimit

import (
	"sync"
	"time"
)

// runWindow is the span the limit counts runs over.
const runWindow = time.Hour

type runKey struct{ userID, ruleID int64 }

// Limiter counts the runs started per user and execution rule over the last
// hour.
type Limiter struct {
	mu      sync.Mutex
	perHour int // 0: no limit
	// Now is the clock; time.Now unless a test sets it.
	Now    func() time.Time
	starts map[runKey][]time.Time
}

// New creates a Limiter of perHour runs; 0 is no limit.
func New(perHour int) *Limiter {
	return &Limiter{perHour: perHour, Now: time.Now, starts: map[runKey][]time.Time{}}
}

// Take reserves a run of ruleID for userID, and says whether it may start.
// When it may not, it answers how many runs the last hour holds. Checking and
// counting are one step, so two requests arriving at once cannot both pass the
// last free run.
func (l *Limiter) Take(userID, ruleID int64) (ok bool, ran int) {
	if l == nil || l.perHour <= 0 {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.Now()
	k := runKey{userID, ruleID}
	recent := l.starts[k][:0]
	for _, t := range l.starts[k] {
		if now.Sub(t) < runWindow {
			recent = append(recent, t)
		}
	}
	if len(recent) >= l.perHour {
		l.starts[k] = recent
		return false, len(recent)
	}
	l.starts[k] = append(recent, now)
	return true, len(recent) + 1
}
