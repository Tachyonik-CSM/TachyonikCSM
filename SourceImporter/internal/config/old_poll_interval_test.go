// SourceImporter
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests that poll_interval, from before sources were imported when
// ResourceManager announces them, is accepted for one release, its value
// ignored, with a warning naming the sweep interval in effect (SI-OPS-17).

package config

import (
	"strings"
	"testing"
)

func TestTheOldPollIntervalIsIgnoredWithAWarning(t *testing.T) {
	withConfig(t, "importer:\n  poll_interval: 5\n")
	cfg := mustLoad(t)
	if cfg.Importer.SweepIntervalSeconds != 300 {
		t.Errorf("sweep interval = %d, want the default 300", cfg.Importer.SweepIntervalSeconds)
	}
	wantWarnings(t, cfg, "importer.poll_interval is ignored")
	if w := cfg.Warnings[0]; !strings.Contains(w, "(now 300 s)") {
		t.Errorf("warning %q does not name the sweep interval in effect", w)
	}
}

func TestTheOldPollIntervalVariableIsIgnoredWithAWarning(t *testing.T) {
	withConfig(t, "")
	t.Setenv("SOURCEIMPORTER_POLL_INTERVAL", "5")
	t.Setenv("SOURCEIMPORTER_SWEEP_INTERVAL_SECONDS", "120")
	cfg := mustLoad(t)
	if cfg.Importer.SweepIntervalSeconds != 120 {
		t.Errorf("sweep interval = %d, want 120", cfg.Importer.SweepIntervalSeconds)
	}
	wantWarnings(t, cfg, "SOURCEIMPORTER_POLL_INTERVAL is ignored")
	if w := cfg.Warnings[0]; !strings.Contains(w, "(now 120 s)") {
		t.Errorf("warning %q does not name the sweep interval in effect", w)
	}
}
