// ActionExecutor
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests how the startup log shows a run limit (AE-OPS-15): the number, or that
// the environment switched it off.

package main

import "testing"

func TestTheStartupLogShowsARunLimit(t *testing.T) {
	for perHour, want := range map[int]string{3: "3", 6: "6", 0: "no limit"} {
		if got := runLimitText(perHour); got != want {
			t.Errorf("runLimitText(%d) = %q, want %q", perHour, got, want)
		}
	}
}
