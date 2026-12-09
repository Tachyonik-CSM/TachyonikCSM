// ActionExecutor
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// The limit on automatic runs (docs/plans/automation-loop-limit.md).
//
// A routine that succeeds without resolving the situation its action stands
// for lets the action rule raise the action again as soon as the data changes,
// and the run changes data itself — a loop. So one user's execution rule runs
// automatically at most a set number of times in any hour; an action beyond
// that is left for the user. The runs are counted in memory: a restart of
// ActionExecutor starts the count anew.

package autoexecute

import (
	"sync"
	"time"
)

// runWindow is the span the limit counts runs over.
const runWindow = time.Hour

type runKey struct{ userID, ruleID int64 }

// runLimiter counts the automatic runs started per user and execution rule
// over the last hour.
type runLimiter struct {
	mu      sync.Mutex
	perHour int // 0: no limit
	now     func() time.Time
	starts  map[runKey][]time.Time
}

func newRunLimiter(perHour int) *runLimiter {
	return &runLimiter{perHour: perHour, now: time.Now, starts: map[runKey][]time.Time{}}
}

// take reserves a run of ruleID for userID, and says whether it may start.
// When it may not, it answers how many runs the last hour holds. Checking and
// counting are one step, so two actions arriving at once cannot both pass the
// last free run.
func (l *runLimiter) take(userID, ruleID int64) (ok bool, ran int) {
	if l == nil || l.perHour <= 0 {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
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
