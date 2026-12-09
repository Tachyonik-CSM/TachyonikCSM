// ActionGenerator
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Pins AG-EVAL-30 against the fake ActionManager of placement_test.go: an
// action an automatic run handled holds its rule back within the grace and
// has the rule looked at again when it ends; after it, a rule that still
// matches reopens the action for the user, up to date and without raising a
// new one; a rule that stopped matching clears it.

package generator

import (
	"testing"
	"time"
)

// handledAt marks the fake's action as handled automatically at t.
func (f *fakeActionManager) handledAt(id int64, t time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.actions {
		if a.ID == id {
			s := t.UTC().Format(time.RFC3339)
			a.Status, a.Handled = "Done", &s
		}
	}
}

func TestWithinTheGraceAHandledActionWaitsForItsOutcome(t *testing.T) {
	g, f := newPlacementFixture(t)
	t.Cleanup(g.stopRechecks)
	run := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	g.now = func() time.Time { return run.Add(5 * time.Minute) }
	id := f.add(1, 7, "New", "Stop the service")
	f.handledAt(id, run)

	if created, err := g.placeAction(1, 7, titled("Stop the service"), false); err != nil || created {
		t.Fatalf("created=%v err=%v, want nothing raised within the grace", created, err)
	}
	if a := f.get(id); a.Status != "Done" || a.Unresolved != nil {
		t.Errorf("action = %+v, want it still Done and not reopened", a)
	}
	if n := g.pendingRechecks(); n != 1 {
		t.Errorf("%d re-evaluations set, want one at the end of the grace", n)
	}
	// Another evaluation within the grace sets no second timer.
	g.placeAction(1, 7, titled("Stop the service"), false)
	if n := g.pendingRechecks(); n != 1 {
		t.Errorf("%d re-evaluations set after a second evaluation, want still one", n)
	}
}

func TestAfterTheGraceAnUnresolvedActionIsReopened(t *testing.T) {
	g, f := newPlacementFixture(t)
	t.Cleanup(g.stopRechecks)
	run := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	g.now = func() time.Time { return run.Add(16 * time.Minute) }
	id := f.add(1, 7, "New", "Stop the service")
	f.handledAt(id, run)

	if created, err := g.placeAction(1, 7, titled("Stop 2 services"), false); err != nil || created {
		t.Fatalf("created=%v err=%v, want the action reopened, not a new one", created, err)
	}
	a := f.get(id)
	if a.Status != "New" || a.Unresolved == nil || a.Title != "Stop 2 services" {
		t.Errorf("action = %+v, want it reopened as New, marked unresolved and up to date", a)
	}
	if f.creates != 0 {
		t.Errorf("%d actions created; a reopened action is not run again, a new one would be", f.creates)
	}
	// The next evaluation finds an open action and only updates it.
	if created, _ := g.placeAction(1, 7, titled("Stop 2 services"), false); created {
		t.Error("an action was raised beside the reopened one")
	}
}

func TestAResolvedSituationClearsTheHandledAction(t *testing.T) {
	g, f := newPlacementFixture(t)
	t.Cleanup(g.stopRechecks)
	run := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	g.now = func() time.Time { return run.Add(16 * time.Minute) }
	id := f.add(1, 7, "New", "Stop the service")
	f.handledAt(id, run)

	g.withdraw(1, 7)
	if a := f.get(id); a.Cleared == nil {
		t.Fatalf("action = %+v, want it cleared once the rule stopped matching", a)
	}
	// The situation comes back: a new action, which may run automatically.
	if created, err := g.placeAction(1, 7, titled("Stop the service"), false); err != nil || !created {
		t.Errorf("created=%v err=%v, want a new action for the new occurrence", created, err)
	}
}

func TestACreatedActionIsLookedAtAgainAfterTheGrace(t *testing.T) {
	g, _ := newPlacementFixture(t)
	t.Cleanup(g.stopRechecks)
	if created, err := g.placeAction(1, 7, titled("Stop the service"), false); err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	if n := g.pendingRechecks(); n != 1 {
		t.Errorf("%d re-evaluations set after creating, want one", n)
	}
	g.stopRechecks()
	if n := g.pendingRechecks(); n != 0 {
		t.Errorf("%d re-evaluations left after a stop", n)
	}
}

func TestTheRecheckIsAskedForWhenItsTimeComes(t *testing.T) {
	g, _ := newPlacementFixture(t)
	t.Cleanup(g.stopRechecks)
	asked := make(chan [2]int64, 1)
	g.SetRecheck(func(rule, owner int64) { asked <- [2]int64{rule, owner} })
	g.scheduleRecheck(7, 1, time.Now()) // waits the minimum of a second
	select {
	case got := <-asked:
		if got != [2]int64{7, 1} {
			t.Errorf("asked for %v, want rule 7 for user 1", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the re-evaluation was not asked for")
	}
	if n := g.pendingRechecks(); n != 0 {
		t.Errorf("%d timers left after firing", n)
	}
}
