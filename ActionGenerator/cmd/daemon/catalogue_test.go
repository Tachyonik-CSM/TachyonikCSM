// ActionGenerator
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests that a catalogue which cannot be read fails the rule loader's load,
// so the loader tries the catalogue and the rules again, and that one which
// can be read is loaded before the rules (AG-OPS-08).

package main

import (
	"errors"
	"testing"

	"tachyonik/actiongenerator/internal/aimanager"
	"tachyonik/lib/apibridge"
	"tachyonik/lib/apiholder"
)

// fakeCatalogue answers like AIManager: down, then up.
type fakeCatalogue struct{ down bool }

func (f *fakeCatalogue) GetAPICatalogue() (*aimanager.APICatalogue, error) {
	if f.down {
		return nil, errors.New("connection refused")
	}
	return &aimanager.APICatalogue{Fingerprint: "f1"}, nil
}

func TestACatalogueThatCannotBeReadFailsTheLoadUntilItCan(t *testing.T) {
	src := &fakeCatalogue{down: true}
	holder := apiholder.New(nil, apibridge.ReadOnly, apibridge.Options{})
	rulesLoaded := 0
	load := catalogueThenRules(
		func() error { return loadAPICatalogue(src, holder) },
		func() error { rulesLoaded++; return nil })

	if err := load(); err == nil {
		t.Fatal("the load succeeded without a catalogue: the loader would not try again")
	}
	if holder.Loaded() || rulesLoaded != 0 {
		t.Fatalf("loaded %t, rules loaded %d times; want neither while the catalogue cannot be read", holder.Loaded(), rulesLoaded)
	}

	src.down = false // AIManager is back
	if err := load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	if _, fp := holder.Bridge(); !holder.Loaded() || fp != "f1" {
		t.Errorf("catalogue loaded %t with fingerprint %q, want f1", holder.Loaded(), fp)
	}
	if rulesLoaded != 1 {
		t.Errorf("rules loaded %d times, want once, after the catalogue", rulesLoaded)
	}
}

func TestTheCatalogueIsLoadedBeforeTheRules(t *testing.T) {
	var order []string
	load := catalogueThenRules(
		func() error { order = append(order, "catalogue"); return nil },
		func() error { order = append(order, "rules"); return nil })
	if err := load(); err != nil || len(order) != 2 || order[0] != "catalogue" {
		t.Errorf("order %v (err %v), want the catalogue, then the rules", order, err)
	}
}

func TestAFailedRuleLoadFailsTheLoad(t *testing.T) {
	load := catalogueThenRules(func() error { return nil }, func() error { return errors.New("down") })
	if load() == nil {
		t.Error("a failed rule load was not reported, so the loader would not try again")
	}
}
