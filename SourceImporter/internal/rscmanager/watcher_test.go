// SourceImporter
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests which of ResourceManager's messages hand a source on: only a source
// created or updated with status "Analysed" — so SourceImporter's own
// outcomes, written back as SOURCE_UPDATED, cause no loop (SI-IMP-01,
// SI-IF-13).

package rscmanager

import (
	"encoding/json"
	"testing"

	"tachyonik/lib/wswatcher"
)

func TestOnlyAWaitingSourceIsHandedOn(t *testing.T) {
	for _, c := range []struct {
		typ, payload string
		want         int64
	}{
		{"SOURCE_UPDATED", `{"id":5,"status":"Analysed","sourceType":"Nmap XML Report"}`, 5},
		{"SOURCE_CREATED", `{"id":7,"status":"Analysed","testModule":"SourceImporter"}`, 7},
		{"SOURCE_CREATED", `{"id":6,"status":"Analysing"}`, 0},
		{"SOURCE_UPDATED", `{"id":6,"status":"Importing"}`, 0},
		{"SOURCE_UPDATED", `{"id":6,"status":"Imported"}`, 0},
		{"SOURCE_UPDATED", `{"id":6,"status":"Import failed"}`, 0},
		{"SOURCE_DELETED", `{"id":5}`, 0},
		{"TOOL_UPDATED", `{"id":5,"status":"Analysed"}`, 0},
		{"SOURCE_CREATED", `not json`, 0},
		{"SOURCE_CREATED", `{"status":"Analysed"}`, 0},
	} {
		id, ok := waitingSource(wswatcher.Message{Type: c.typ, Payload: json.RawMessage(c.payload)})
		if (c.want != 0) != ok || id != c.want {
			t.Errorf("%s %s: %d, %v; want %d", c.typ, c.payload, id, ok, c.want)
		}
	}
}
