// ActionExecutor
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Loading the platform API catalogue the routines run on
// (docs/specs/01-platform-api-catalogue.md), and loading it again until it
// can be read (AE-OPS-08).
//
// AIManager announces a changed catalogue only when a manager registers a
// document that differs from the one it holds. A daemon that could not read
// the catalogue at startup — AIManager not up yet — would therefore stay
// without one, and routines do not run, until a manager happened to register a changed
// document. So the catalogue is loaded together with the execution rules: by the
// loader that tries again every 30 s until it succeeds, and again on every
// reconnect to AIManager, which may have missed a catalogue change too.

package main

import (
	"fmt"

	"tachyonik/actionexecutor/internal/aimanager"
	"tachyonik/lib/apiholder"
	"tachyonik/lib/logger"
)

// catalogueSource is where the catalogue is read from: AIManager.
type catalogueSource interface {
	GetAPICatalogue() (*aimanager.APICatalogue, error)
}

// loadAPICatalogue reads the catalogue and loads it into holder, which
// rebuilds the bridge. It fails only when the catalogue cannot be read: a
// document in it that cannot be bridged is logged and the others are loaded,
// since reading it again would not change it.
func loadAPICatalogue(src catalogueSource, holder *apiholder.Holder) error {
	cat, err := src.GetAPICatalogue()
	if err != nil {
		logger.Warnf("The platform API catalogue cannot be read yet, routines do not run until it can: %v", err)
		return fmt.Errorf("the platform API catalogue: %w", err)
	}
	docs := make([]apiholder.Document, len(cat.Documents))
	for i, d := range cat.Documents {
		docs[i] = apiholder.Document{Module: d.Module, Document: d.Document}
	}
	if err := holder.Load(cat.Fingerprint, docs); err != nil {
		logger.Warnf("API catalogue: %v", err)
	}
	logger.Infof("API catalogue loaded: %d documents, fingerprint %.12s", len(cat.Documents), cat.Fingerprint)
	for _, gap := range holder.Gaps() {
		logger.Warnf("API catalogue: %s", gap)
	}
	return nil
}

// catalogueThenRules is the rule loader's load (AE-OPS-08): the catalogue
// first, since the rules' routines are checked against it as they load, then
// the rules. A catalogue that cannot be read fails the load, so the loader
// tries both again.
func catalogueThenRules(loadCatalogue, loadRules func() error) func() error {
	return func() error {
		if err := loadCatalogue(); err != nil {
			return err
		}
		return loadRules()
	}
}
