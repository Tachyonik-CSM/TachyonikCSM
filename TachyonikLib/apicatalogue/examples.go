// TachyonikLib
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Replacing an operation's mock answers in an API document before it is
// registered (docs/specs/01-platform-api-catalogue.md, PA-CAT-08): a manager
// whose answer names entries of a catalogue that administrators maintain
// fills that operation's examples from the live catalogue, so routines are
// validated against the names that exist (docs/plans/live-capability-mocks.md).
// The written examples stay in the file as the template and the fallback.

package apicatalogue

import (
	"bytes"
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Example is one named example of an answer: a short summary and the value.
type Example struct {
	Summary string
	Value   interface{}
}

// ReplaceExamples returns document with the examples of operationID's first
// 2xx JSON answer replaced by examples, keyed by scenario name — the answer
// the parser reads them from. The rest of the document is unchanged in
// content (not in layout: it is written out again). The caller checks the
// result with Parse and Check.
func ReplaceExamples(document []byte, operationID string, examples map[string]Example) ([]byte, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(document, &root); err != nil {
		return nil, fmt.Errorf("not YAML: %w", err)
	}
	if root.Kind != yaml.DocumentNode || len(root.Content) == 0 {
		return nil, fmt.Errorf("empty document")
	}
	media, err := answerMedia(root.Content[0], operationID)
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(examples))
	for name := range examples {
		names = append(names, name)
	}
	// The scenarios in their order, anything else after them by name.
	rank := func(name string) int {
		for i, sc := range Scenarios {
			if sc == name {
				return i
			}
		}
		return len(Scenarios)
	}
	sort.Slice(names, func(i, j int) bool {
		if ri, rj := rank(names[i]), rank(names[j]); ri != rj {
			return ri < rj
		}
		return names[i] < names[j]
	})

	exs := &yaml.Node{Kind: yaml.MappingNode}
	for _, name := range names {
		ex := examples[name]
		var value yaml.Node
		if err := value.Encode(ex.Value); err != nil {
			return nil, fmt.Errorf("example %q: %w", name, err)
		}
		entry := &yaml.Node{Kind: yaml.MappingNode}
		if ex.Summary != "" {
			entry.Content = append(entry.Content, scalar("summary"), scalar(ex.Summary))
		}
		entry.Content = append(entry.Content, scalar("value"), &value)
		exs.Content = append(exs.Content, scalar(name), entry)
	}
	setKey(media, "examples", exs)

	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&root); err != nil {
		return nil, fmt.Errorf("the document cannot be written: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("the document cannot be written: %w", err)
	}
	return out.Bytes(), nil
}

// answerMedia finds the application/json node of operationID's first 2xx
// answer, as Parse picks it (the codes in sorted order). It must be written
// in place, not as a $ref: the examples are replaced there.
func answerMedia(doc *yaml.Node, operationID string) (*yaml.Node, error) {
	paths := get(doc, "paths")
	if paths == nil || paths.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("the document has no paths")
	}
	for i := 1; i < len(paths.Content); i += 2 {
		item := paths.Content[i]
		if item.Kind != yaml.MappingNode {
			continue
		}
		for k := 1; k < len(item.Content); k += 2 {
			op := item.Content[k]
			if id := get(op, "operationId"); id == nil || id.Value != operationID {
				continue
			}
			responses := get(op, "responses")
			if responses == nil || responses.Kind != yaml.MappingNode {
				return nil, fmt.Errorf("operation %s has no answers", operationID)
			}
			var codes []string
			for c := 0; c < len(responses.Content); c += 2 {
				codes = append(codes, responses.Content[c].Value)
			}
			sort.Strings(codes)
			for _, code := range codes {
				if !strings.HasPrefix(code, "2") {
					continue
				}
				media := get(get(get(responses, code), "content"), "application/json")
				if media == nil {
					continue
				}
				if media.Kind != yaml.MappingNode || get(media, "$ref") != nil {
					return nil, fmt.Errorf("operation %s: the %s answer is not written in place", operationID, code)
				}
				return media, nil
			}
			return nil, fmt.Errorf("operation %s has no JSON 2xx answer", operationID)
		}
	}
	return nil, fmt.Errorf("no operation %s", operationID)
}

// get is the value of key in a mapping node, or nil.
func get(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// setKey sets key in a mapping node, adding it when absent.
func setKey(n *yaml.Node, key string, value *yaml.Node) {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			n.Content[i+1] = value
			return
		}
	}
	n.Content = append(n.Content, scalar(key), value)
}

func scalar(s string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
}
