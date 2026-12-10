// SourceImporter
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests the service settings in AssetManager's layout — resourcemanager:,
// aimanager: and SOURCEIMPORTER_<SERVICE>_URL / _INTERNAL_SERVICE_KEY — and
// the names before 2026-12-10, read for one release with a warning: the
// rscmanager: and ai_manager: sections and the unprefixed variables
// (SI-OPS-06, SI-OPS-16).

package config

import (
	"strings"
	"testing"
)

const newLayout = `resourcemanager:
  url: http://rm:8080
  internal_service_key: rm-key
assetmanager:
  url: http://am:8081
  internal_service_key: am-key
systemmanager:
  url: http://sm:8083
  internal_service_key: sm-key
aimanager:
  url: http://aim:8085
  internal_service_key: aim-key
`

type svc struct{ url, key string }

func wantServices(t *testing.T, cfg *Config, rm, am, sm, aim svc) {
	t.Helper()
	got := []svc{
		{cfg.ResourceManager.URL, cfg.ResourceManager.InternalServiceKey},
		{cfg.AssetManager.URL, cfg.AssetManager.InternalServiceKey},
		{cfg.SystemManager.URL, cfg.SystemManager.InternalServiceKey},
		{cfg.AIManager.URL, cfg.AIManager.InternalServiceKey},
	}
	want := []svc{rm, am, sm, aim}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("services = %+v,\nwant %+v", got, want)
			return
		}
	}
}

func wantWarnings(t *testing.T, cfg *Config, parts ...string) {
	t.Helper()
	if len(cfg.Warnings) != len(parts) {
		t.Fatalf("warnings = %q, want %d", cfg.Warnings, len(parts))
	}
	for i, p := range parts {
		if !strings.Contains(cfg.Warnings[i], p) {
			t.Errorf("warning %d = %q, want %q", i, cfg.Warnings[i], p)
		}
	}
}

// SI-OPS-06
func TestTheNewLayoutFromTheFile(t *testing.T) {
	withConfig(t, newLayout)
	cfg := mustLoad(t)
	wantServices(t, cfg, svc{"http://rm:8080", "rm-key"}, svc{"http://am:8081", "am-key"}, svc{"http://sm:8083", "sm-key"}, svc{"http://aim:8085", "aim-key"})
	wantWarnings(t, cfg)
}

// SI-OPS-06
func TestTheNewLayoutFromTheEnvironment(t *testing.T) {
	withConfig(t, newLayout)
	for name, value := range map[string]string{
		"SOURCEIMPORTER_RESOURCEMANAGER_URL":                  "http://rm2",
		"SOURCEIMPORTER_RESOURCEMANAGER_INTERNAL_SERVICE_KEY": "rm2",
		"SOURCEIMPORTER_ASSETMANAGER_URL":                     "http://am2",
		"SOURCEIMPORTER_ASSETMANAGER_INTERNAL_SERVICE_KEY":    "am2",
		"SOURCEIMPORTER_SYSTEMMANAGER_URL":                    "http://sm2",
		"SOURCEIMPORTER_SYSTEMMANAGER_INTERNAL_SERVICE_KEY":   "sm2",
		"SOURCEIMPORTER_AIMANAGER_URL":                        "http://aim2",
		"SOURCEIMPORTER_AIMANAGER_INTERNAL_SERVICE_KEY":       "aim2",
	} {
		t.Setenv(name, value)
	}
	cfg := mustLoad(t)
	wantServices(t, cfg, svc{"http://rm2", "rm2"}, svc{"http://am2", "am2"}, svc{"http://sm2", "sm2"}, svc{"http://aim2", "aim2"})
	wantWarnings(t, cfg)
}

// SI-OPS-16
func TestTheOldSectionsAreReadWithAWarning(t *testing.T) {
	withConfig(t, "rscmanager:\n  url: http://rm-old\n  internal_service_key: rm-old\nai_manager:\n  url: http://aim-old\n  internal_service_key: aim-old\n")
	cfg := mustLoad(t)
	wantServices(t, cfg, svc{"http://rm-old", "rm-old"}, svc{"http://localhost:8081", ""}, svc{"http://localhost:8083", ""}, svc{"http://aim-old", "aim-old"})
	wantWarnings(t, cfg,
		"rscmanager is deprecated: rename it to resourcemanager",
		"ai_manager is deprecated: rename it to aimanager",
	)

	withConfig(t, "ai_manager:\n  url: http://old:8085\naimanager:\n  url: http://new:8085\n")
	cfg = mustLoad(t)
	if cfg.AIManager.URL != "http://new:8085" {
		t.Errorf("AIManager URL = %q, want the new section's", cfg.AIManager.URL)
	}
	wantWarnings(t, cfg, "ai_manager is ignored, as aimanager is set")
}

// SI-OPS-16
func TestTheOldVariablesAreReadWithAWarning(t *testing.T) {
	withConfig(t, "")
	for name, value := range map[string]string{
		"RESOURCEMANAGER_URL":                  "http://rm-old",
		"RESOURCEMANAGER_INTERNAL_SERVICE_KEY": "rm-old",
		"ASSETMANAGER_URL":                     "http://am-old",
		"ASSETMANAGER_INTERNAL_SERVICE_KEY":    "am-old",
		"SYSTEMMANAGER_URL":                    "http://sm-old",
		"SYSTEMMANAGER_INTERNAL_SERVICE_KEY":   "sm-old",
		"SOURCEIMPORTER_AI_MANAGER_URL":        "http://aim-old",
		"AIMANAGER_INTERNAL_SERVICE_KEY":       "aim-old",
	} {
		t.Setenv(name, value)
	}
	cfg := mustLoad(t)
	wantServices(t, cfg, svc{"http://rm-old", "rm-old"}, svc{"http://am-old", "am-old"}, svc{"http://sm-old", "sm-old"}, svc{"http://aim-old", "aim-old"})
	wantWarnings(t, cfg,
		"RESOURCEMANAGER_URL is deprecated: set SOURCEIMPORTER_RESOURCEMANAGER_URL",
		"RESOURCEMANAGER_INTERNAL_SERVICE_KEY is deprecated",
		"ASSETMANAGER_URL is deprecated: set SOURCEIMPORTER_ASSETMANAGER_URL",
		"ASSETMANAGER_INTERNAL_SERVICE_KEY is deprecated",
		"SYSTEMMANAGER_URL is deprecated",
		"SYSTEMMANAGER_INTERNAL_SERVICE_KEY is deprecated",
		"SOURCEIMPORTER_AI_MANAGER_URL is deprecated: set SOURCEIMPORTER_AIMANAGER_URL",
		"AIMANAGER_INTERNAL_SERVICE_KEY is deprecated",
	)
	for _, w := range cfg.Warnings {
		if strings.Contains(w, "-old") {
			t.Errorf("warning %q shows a value; it must name the variable only (SI-SEC-02)", w)
		}
	}
}

// SI-OPS-16
func TestANewVariableWinsOverAnOldOne(t *testing.T) {
	withConfig(t, newLayout)
	t.Setenv("SOURCEIMPORTER_AIMANAGER_URL", "http://new")
	t.Setenv("SOURCEIMPORTER_AI_MANAGER_URL", "http://old")
	cfg := mustLoad(t)
	if cfg.AIManager.URL != "http://new" {
		t.Errorf("AIManager URL = %q, want the new variable's", cfg.AIManager.URL)
	}
	wantWarnings(t, cfg, "SOURCEIMPORTER_AI_MANAGER_URL is ignored, as SOURCEIMPORTER_AIMANAGER_URL is set")
}

// The Compose template is in the new layout.
func TestTheDockerTemplateLoadsWithoutAWarning(t *testing.T) {
	t.Setenv("SOURCEIMPORTER_CONFIG", "../../../deployment/docker/config-templates/sourceimporter.yaml")
	wantWarnings(t, mustLoad(t))
}
