// TachyonikLib
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests that the guarded client refuses an internal address, where the plain
// one connects (docs/plans/resource-import-with-ai.md: AIManager calls a
// user's own AI through it).

package claude

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTheGuardedClientRefusesALoopbackEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"hello"}]}`))
	}))
	defer srv.Close()

	if got, err := NewClientWithTimeout(srv.URL, "", 5*time.Second).Chat("m", "s", "u"); err != nil || got != "hello" {
		t.Fatalf("plain client: %q, %v; want hello", got, err)
	}
	_, err := NewGuardedClientWithTimeout(srv.URL, "", 5*time.Second).Chat("m", "s", "u")
	if err == nil || !strings.Contains(err.Error(), "internal address") {
		t.Errorf("guarded client: %v, want a refusal of the internal address", err)
	}
}
