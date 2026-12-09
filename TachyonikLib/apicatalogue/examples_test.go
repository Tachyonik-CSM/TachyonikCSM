// TachyonikLib
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Pins ReplaceExamples on ToolManager's real document: the operation's
// examples are the given ones, still fit for the catalogue, and every other
// operation is unchanged.

package apicatalogue

import (
	"os"
	"reflect"
	"testing"
)

func TestReplaceExamplesKeepsTheRestOfTheDocument(t *testing.T) {
	data, err := os.ReadFile("../../ToolManager/spec/openapi.yaml")
	if err != nil {
		t.Skip("ToolManager's document is not beside this module:", err)
	}
	before, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	examples := map[string]Example{}
	for _, sc := range Scenarios {
		examples[sc] = Example{Summary: "live", Value: map[string]interface{}{
			"managed": []string{"Firewall"}, "available": []string{}, "missing": []string{},
			"automated": []string{"Firewall"}, "manual": []string{},
			"capabilities": []map[string]interface{}{{"name": "Firewall", "status": "managed", "tools": []string{"OPNsense"}}},
		}}
	}
	out, err := ReplaceExamples(data, "capabilities.get", examples)
	if err != nil {
		t.Fatal(err)
	}
	after, err := Parse(out)
	if err != nil {
		t.Fatalf("the result cannot be read: %v", err)
	}
	if errs := after.Check(); len(errs) > 0 {
		t.Fatalf("the result is not fit for the catalogue: %v", errs)
	}
	if len(after.Operations) != len(before.Operations) {
		t.Fatalf("%d operations, want %d", len(after.Operations), len(before.Operations))
	}
	for i, op := range after.Operations {
		if op.ID == "capabilities.get" {
			got := op.Examples["admin-empty"].(map[string]interface{})["managed"]
			if !reflect.DeepEqual(got, []interface{}{"Firewall"}) {
				t.Errorf("admin-empty managed = %v", got)
			}
			continue
		}
		if !reflect.DeepEqual(op.Examples, before.Operations[i].Examples) {
			t.Errorf("%s: examples changed", op.ID)
		}
	}

	if _, err := ReplaceExamples(data, "no.such", examples); err == nil {
		t.Error("an unknown operation was accepted")
	}
}
