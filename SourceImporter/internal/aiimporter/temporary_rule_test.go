// SourceImporter
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests a temporary import rule (SI-IMP-23, Import with AI,
// docs/plans/resource-import-with-ai.md): its routine is generated as for any
// rule, but the rule is never matched for an import and its changes revisit
// nothing; kept (no longer temporary), it becomes an ordinary rule.

package aiimporter

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"tachyonik/lib/outputschema"
	"tachyonik/sourceimporter/internal/aimanager"
	"tachyonik/sourceimporter/internal/config"
	"tachyonik/sourceimporter/internal/importrulewatcher"
)

func TestATemporaryRuleIsGeneratedButNeverImportedWith(t *testing.T) {
	var mu sync.Mutex
	temporary := true
	generated := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/internal/import-rules/4":
			rule := map[string]any{"id": 4, "type": "ai-extraction-12", "version": "1", "rulePrompt": "rows", "temporary": temporary}
			if temporary {
				rule["generateRequestedAt"] = "2026-12-17T10:00:00Z"
			} else {
				rule["type"] = "Vendor X export"
			}
			_ = json.NewEncoder(w).Encode(rule)
		case r.Method == "POST" && r.URL.Path == "/api/internal/routines":
			generated = true
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id": 90, "rule": 4, "type": "SourceImporter", "status": "passed"}`))
		case r.Method == "PATCH" && r.URL.Path == "/api/internal/import-rules/4":
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	ai := New(nil, aimanager.NewClient(srv.URL, "k"), nil, fakeChat{}, &config.Config{AI: config.AIConfig{SystemPrompt: "p\n" + outputschema.Placeholder, Model: "m"}})
	loadedSchemas(t, ai)

	if ai.HandleRuleChange(importrulewatcher.RuleChangeEvent{Type: "created", RuleID: 4}) {
		t.Error("a temporary rule's change was reported as mattering to imports")
	}
	mu.Lock()
	if !generated {
		t.Error("the temporary rule's routine was not generated")
	}
	mu.Unlock()
	if ai.FindMatchingRule("ai-extraction-12") != nil || len(ai.Rules()) != 0 {
		t.Error("a temporary rule is matched for imports")
	}
	if ai.HandleRuleChange(importrulewatcher.RuleChangeEvent{Type: "deleted", RuleID: 4}) {
		t.Error("deleting a temporary rule was reported as mattering to imports")
	}

	// Kept: the same rule, no longer temporary, under its format's name.
	mu.Lock()
	temporary = false
	mu.Unlock()
	if !ai.HandleRuleChange(importrulewatcher.RuleChangeEvent{Type: "updated", RuleID: 4}) {
		t.Error("a kept rule's change was not reported as mattering to imports")
	}
	if ai.FindMatchingRule("Vendor X export") == nil {
		t.Error("the kept rule is not matched for imports")
	}
}
