// SourceImporter
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests that a stop finishes the source a pass is on and starts no further
// one (SI-OPS-09).

package importer

import (
	"testing"

	"tachyonik/sourceimporter/internal/rscmanager"
)

// SI-OPS-09: a stop during a pass finishes the source being imported and
// leaves the rest for the next start.
func TestStopFinishesOnlyTheCurrentSource(t *testing.T) {
	imp := &Importer{}
	sources := []rscmanager.Source{{ID: 1}, {ID: 2}, {ID: 3}}
	var done []int64
	left := imp.eachSource(sources, func(s *rscmanager.Source) {
		if s.ID == 1 {
			imp.Stop() // the signal arrives while source 1 is imported
		}
		done = append(done, s.ID)
	})
	if len(done) != 1 || done[0] != 1 {
		t.Errorf("imported %v, want only source 1, finished", done)
	}
	if left != 2 {
		t.Errorf("left = %d, want 2", left)
	}
}

// SI-OPS-09: after a stop, a pass starts no source at all.
func TestStoppedPassStartsNothing(t *testing.T) {
	imp := &Importer{}
	imp.Stop()
	called := false
	if left := imp.eachSource([]rscmanager.Source{{ID: 1}}, func(*rscmanager.Source) { called = true }); called || left != 1 {
		t.Errorf("called = %v, left = %d; want false, 1", called, left)
	}
}
