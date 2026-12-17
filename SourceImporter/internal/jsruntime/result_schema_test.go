// SourceImporter
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests that the routine's Go result types name the fields of the record
// schemas (TachyonikLib's outputschema, built from AssetManager's document).
// Kept here, not with the schemas, because the result types are this
// module's.

package jsruntime

import (
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	"tachyonik/lib/apicatalogue"
	"tachyonik/lib/apicontract"
	"tachyonik/lib/outputschema"
)

// recordSchemas reads AssetManager/spec/openapi.yaml; the test is skipped when
// the module is built without its siblings.
func recordSchemas(t *testing.T) *outputschema.Schemas {
	t.Helper()
	path := apicontract.DocumentPath("AssetManager")
	if path == "" {
		t.Skip("AssetManager/spec/openapi.yaml not found: the module is built without its siblings")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := apicatalogue.Parse(data)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	s, err := outputschema.FromDocument(doc)
	if err != nil {
		t.Fatalf("the record schemas cannot be read from AssetManager's document: %v", err)
	}
	return s
}

// The routine's Go result types and the record schemas name the same
// fields: a record field the Go type lacked would be dropped silently on
// the way to AssetManager, and a Go field the schema lacks is sent unread.
func TestTheResultTypesMatchTheRecordSchemas(t *testing.T) {
	s := recordSchemas(t)
	for kind, v := range map[string]interface{}{
		outputschema.Assets:          AssetResult{},
		outputschema.Vulnerabilities: VulnerabilityResult{},
		outputschema.Detections:      DetectionResult{},
		outputschema.ScanCoverage:    ScanCoverageResult{},
	} {
		goFields := jsonFields(reflect.TypeOf(v))
		var schemaFields []string
		for name := range s.Record(kind).Properties {
			schemaFields = append(schemaFields, name)
		}
		sort.Strings(schemaFields)
		if !reflect.DeepEqual(goFields, schemaFields) {
			t.Errorf("%s: the Go type has %v, the record schema %v", kind, goFields, schemaFields)
		}
	}
	// And the return object has no further array a routine could fill.
	if got := jsonFieldsOfResult(); !reflect.DeepEqual(got, outputschema.Kinds()) {
		t.Errorf("ImportResult has %v, the kinds are %v", got, outputschema.Kinds())
	}
}

func jsonFields(t reflect.Type) []string {
	var out []string
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if name != "" && name != "-" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// jsonFieldsOfResult are the record arrays ImportResult converts, by the
// names extractResult reads them under.
func jsonFieldsOfResult() []string {
	var out []string
	t := reflect.TypeOf(ImportResult{})
	for i := 0; i < t.NumField(); i++ {
		if t.Field(i).Type.Kind() == reflect.Slice {
			n := t.Field(i).Name
			out = append(out, strings.ToLower(n[:1])+n[1:])
		}
	}
	return out
}
