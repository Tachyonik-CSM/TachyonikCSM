// SourceImporter
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Checks the calls this client makes against ResourceManager's API document
// (TachyonikLib apicontract): every path exists, and every field the client
// sends or decodes is documented.

package rscmanager

import (
	"testing"

	"tachyonik/lib/apicontract"
)

var calls = []apicontract.Call{
	{Method: "GET", Path: "/api/sources", Answer: ListSourcesResponse{}},
	{Method: "GET", Path: "/api/sources/{id}", Answer: Source{}},
	{Method: "PATCH", Path: "/api/sources/{id}", Request: UpdateSourceRequest{}, Answer: Source{}},
	{Method: "GET", Path: "/api/sources/{id}/file"},
	{Method: "PUT", Path: "/api/internal/sources/{id}/test-result"},
}

func TestTheClientMatchesResourceManagersDocument(t *testing.T) {
	apicontract.Test(t, "ResourceManager", calls)
	apicontract.TestDeclared(t, ".", calls)
}
