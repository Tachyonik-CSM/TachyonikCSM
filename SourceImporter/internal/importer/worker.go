// SourceImporter
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// The worker: sources are queued — by id, when ResourceManager announces one
// as "Analysed" (Enqueue), and by the sweep, which goes through the whole
// source list at startup, on every (re)connect to ResourceManager, at once
// after the rules have changed, and every sweep_interval_seconds (SI-IMP-21).
// The sweep selects as the polling passes before 2026-12-10 did (selectSources for imports,
// then selectReImports for re-imports) and queues what it selected with the
// status it was selected in.
//
// One worker (Run) takes the queue one source after the other (SI-IMP-05). It
// reads each source again first, and works on it only while it is still in
// the status it was queued in (SI-IMP-22): a message and a sweep may bring the
// same source, and the source may have been deleted or imported since. A stop
// is noticed between two sources, so the one being imported is finished
// (SI-OPS-09); the queue is not kept, and the next start's sweep finds what is
// left.

package importer

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"tachyonik/lib/logger"
	"tachyonik/sourceimporter/internal/rscmanager"
)

// queue holds the ids waiting for the worker, each once, with the status it
// was queued in. An id is taken off before it is worked on, so a message
// about it arriving meanwhile queues it again, and the re-read decides.
type queue struct {
	mu     sync.Mutex
	order  []int64
	status map[int64]string
	wake   chan struct{} // something was queued
}

func newQueue() queue {
	return queue{status: map[int64]string{}, wake: make(chan struct{}, 1)}
}

// Enqueue queues a source ResourceManager announced as waiting (SI-IMP-01):
// in "Analysed". Safe to call from any goroutine; it does not block.
func (i *Importer) Enqueue(id int64) {
	i.enqueue(id, "Analysed")
}

// enqueue queues id in status, unless it is queued already; a source queued
// again keeps its place and takes the newer status.
func (i *Importer) enqueue(id int64, status string) {
	q := &i.queue
	q.mu.Lock()
	if _, queued := q.status[id]; !queued {
		q.order = append(q.order, id)
	}
	q.status[id] = status
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// next takes the first queued id off the queue.
func (i *Importer) next() (int64, string, bool) {
	q := &i.queue
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.order) == 0 {
		return 0, "", false
	}
	id := q.order[0]
	q.order = q.order[1:]
	status := q.status[id]
	delete(q.status, id)
	return id, status, true
}

// queued reports how many sources wait.
func (i *Importer) queued() int {
	i.queue.mu.Lock()
	defer i.queue.mu.Unlock()
	return len(i.queue.order)
}

// RequestSweep asks the worker to go through the whole source list. Requests
// made while one is pending are one sweep. Safe to call from any goroutine.
func (i *Importer) RequestSweep() {
	select {
	case i.sweepCh <- struct{}{}:
	default:
	}
}

// Run is the worker: it sweeps once, then works through what is queued and
// sweeps when asked and every sweepInterval, until ctx ends. A stop is
// noticed between two sources, so the source being imported is finished
// first (SI-OPS-09).
func (i *Importer) Run(ctx context.Context, sweepInterval time.Duration) {
	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()
	i.RequestSweep()
	for {
		// A stop and a sweep come before the next source.
		select {
		case <-ctx.Done():
			i.stopped()
			return
		case <-i.sweepCh:
			i.sweep()
			continue
		case <-ticker.C:
			i.sweep()
			continue
		default:
		}
		if id, status, ok := i.next(); ok {
			i.processQueued(id, status)
			continue
		}
		select {
		case <-ctx.Done():
			i.stopped()
			return
		case <-i.sweepCh:
			i.sweep()
		case <-ticker.C:
			i.sweep()
		case <-i.queue.wake:
		}
	}
}

func (i *Importer) stopped() {
	if n := i.queued(); n > 0 {
		logger.Infof("Stopping: %d queued sources left for the next start", n)
	}
}

func (i *Importer) sweep() {
	if err := i.Sweep(); err != nil {
		logger.Errorf("Error going through the sources: %v", err)
	}
}

// Sweep goes through every source and queues those that need work
// (SI-IMP-21): the imports first — waiting, due for a revisit, left half way
// — then the re-imports, so that a new file is not kept waiting behind the
// files of a rule that just changed. The revisit requests are taken only once
// the list was read, so a sweep that cannot read it leaves them for the next.
func (i *Importer) Sweep() error {
	allSources, err := i.rscManagerAPI.ListAllSources()
	if err != nil {
		return fmt.Errorf("failed to get sources: %w", err)
	}
	imports := selectSources(allSources, i.revisit.take())
	reImports := selectReImports(allSources, i.revisit.takeReImports(), i.getImporterVersion)
	if len(imports)+len(reImports) == 0 {
		return nil
	}
	logger.Infof("Queueing %d sources to import and %d to re-import", len(imports), len(reImports))
	for _, s := range imports {
		logger.Infof("  Source %d: %s (type: %s, user: %d, %s)", s.ID, s.Filename, s.SourceType, s.UserID, s.Status)
		i.enqueue(s.ID, s.Status)
	}
	for _, s := range reImports {
		logger.Infof("  Source %d: %s (type: %s, user: %d, %s, re-import)", s.ID, s.Filename, s.SourceType, s.UserID, s.Status)
		i.enqueue(s.ID, s.Status)
	}
	return nil
}

// anyReason is the selection's every reason at once: what processQueued asks
// of a source read again is that it is still in the status it was queued in
// and still selectable for some reason, which the sweep or message that
// queued it decided.
var anyReason = revisitPlan{parked: true, allFailed: true, interrupted: true}

// processQueued reads a queued source again and works on it while it is still
// in the status it was queued in (SI-IMP-22): one deleted, moved on since, or
// another module's test source is skipped. An import status is imported, a
// re-import status re-imported.
func (i *Importer) processQueued(id int64, status string) {
	source, err := i.rscManagerAPI.GetSource(id)
	if errors.Is(err, rscmanager.ErrNotFound) {
		logger.Debugf("Source %d is gone; not imported", id)
		return
	}
	if err != nil {
		logger.Errorf("Failed to read source %d, leaving it for the next sweep: %v", id, err)
		return
	}
	if source.Status != status {
		logger.Debugf("Source %d is %q now, not %q; left alone", id, source.Status, status)
		return
	}
	one := []rscmanager.Source{*source}
	switch {
	case len(selectSources(one, anyReason)) == 1:
		if err := i.processSource(source); err != nil {
			logger.Errorf("Error processing source %d: %v", source.ID, err)
		}
	case len(selectReImports(one, anyReason, i.getImporterVersion)) == 1:
		if err := i.reImportSource(source); err != nil {
			logger.Errorf("Error re-importing source %d: %v", source.ID, err)
		}
	default:
		logger.Debugf("Source %d needs nothing now; left alone", id)
	}
}
