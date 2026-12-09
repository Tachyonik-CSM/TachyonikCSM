// ActionExecutor
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests the limit on automatic runs: per user and execution rule at most the
// set number in any hour, a run counted from when it started, other users and
// rules counted apart, and no limit when it is 0.

package autoexecute

import (
	"testing"
	"time"
)

func TestAutomaticRunsAreLimitedPerUserAndRuleAndHour(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	l := newRunLimiter(3)
	l.now = func() time.Time { return now }

	for i := 1; i <= 3; i++ {
		if ok, ran := l.take(52, 4); !ok || ran != i {
			t.Fatalf("run %d: ok %v, ran %d", i, ok, ran)
		}
		now = now.Add(10 * time.Minute)
	}
	// 12:30: three runs since 12:00, so the fourth waits.
	if ok, ran := l.take(52, 4); ok || ran != 3 {
		t.Errorf("fourth run within the hour: ok %v, ran %d; want refused with 3", ok, ran)
	}
	// Another user and another rule are counted apart.
	if ok, _ := l.take(53, 4); !ok {
		t.Error("another user's run was refused")
	}
	if ok, _ := l.take(52, 5); !ok {
		t.Error("another rule's run was refused")
	}
	// 13:00: the 12:00 run is an hour old and no longer counts.
	now = time.Date(2026, 12, 9, 13, 0, 0, 0, time.UTC)
	if ok, ran := l.take(52, 4); !ok || ran != 3 {
		t.Errorf("after the first run left the hour: ok %v, ran %d; want allowed as the third", ok, ran)
	}
}

func TestNoLimitWhenItIsZero(t *testing.T) {
	l := newRunLimiter(0)
	for i := 0; i < 100; i++ {
		if ok, _ := l.take(52, 4); !ok {
			t.Fatalf("run %d refused without a limit", i+1)
		}
	}
}
