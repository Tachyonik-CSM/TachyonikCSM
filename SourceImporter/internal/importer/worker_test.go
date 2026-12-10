// SourceImporter
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests the queue and the worker against a stand-in ResourceManager: each
// source queued once (SI-IMP-22), read again and skipped when gone or moved
// on, a sweep queuing what the selection picks with its status (SI-IMP-21), a
// rule change asking for a sweep at once, and a stop finishing the current
// source only (SI-OPS-09).

package importer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"tachyonik/sourceimporter/internal/rscmanager"
)

// standIn is a ResourceManager holding sources; it records the statuses
// written. onGet runs when a source is read.
type standIn struct {
	mu      sync.Mutex
	sources map[int64]rscmanager.Source
	patched []string // "<id>:<status>"
	onGet   func(id int64)
}

func newStandIn(t *testing.T, sources ...rscmanager.Source) (*standIn, *Importer) {
	t.Helper()
	s := &standIn{sources: map[int64]rscmanager.Source{}}
	for _, src := range sources {
		s.sources[src.ID] = src
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/sources" {
			s.mu.Lock()
			var list []rscmanager.Source
			for _, src := range s.sources {
				list = append(list, src)
			}
			s.mu.Unlock()
			_ = json.NewEncoder(w).Encode(rscmanager.ListSourcesResponse{Sources: list, Total: len(list)})
			return
		}
		id, err := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/sources/"), 10, 64)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		s.mu.Lock()
		src, ok := s.sources[id]
		onGet := s.onGet
		s.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			if onGet != nil {
				onGet(id)
			}
			_ = json.NewEncoder(w).Encode(src)
		case http.MethodPatch:
			var body rscmanager.UpdateSourceRequest
			_ = json.NewDecoder(r.Body).Decode(&body)
			s.mu.Lock()
			src.Status = body.Status
			s.sources[id] = src
			s.patched = append(s.patched, strconv.FormatInt(id, 10)+":"+body.Status)
			s.mu.Unlock()
			_ = json.NewEncoder(w).Encode(src)
		}
	}))
	t.Cleanup(srv.Close)
	// No AI importer: an import parks the source in "No import routine",
	// which is enough to see that it was worked on.
	imp := New(nil, rscmanager.NewClient(srv.URL, "key"), nil)
	imp.SetRevisit(&Revisit{})
	return s, imp
}

func (s *standIn) written() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.patched...)
}

func drain(imp *Importer) {
	for {
		id, status, ok := imp.next()
		if !ok {
			return
		}
		imp.processQueued(id, status)
	}
}

// SI-IMP-22: a source announced twice is worked on once.
func TestASourceIsQueuedOnce(t *testing.T) {
	s, imp := newStandIn(t, rscmanager.Source{ID: 1, Status: "Analysed", SourceType: "X", UserID: 3})
	imp.Enqueue(1)
	imp.Enqueue(1)
	drain(imp)
	if got := s.written(); len(got) != 1 || got[0] != "1:No import routine" {
		t.Errorf("written %v, want [1:No import routine]", got)
	}
}

// SI-IMP-22: a source gone, or moved on since it was queued, is left alone.
func TestTheReReadDecides(t *testing.T) {
	s, imp := newStandIn(t,
		rscmanager.Source{ID: 1, Status: "Imported", SourceType: "X", UserID: 3},
	)
	imp.Enqueue(1) // announced as Analysed, imported since
	imp.Enqueue(2) // deleted since
	drain(imp)
	if got := s.written(); len(got) != 0 {
		t.Errorf("written %v, want nothing", got)
	}
}

// SI-IMP-21: a sweep queues what the selection picks, with its status; an
// ordinary sweep leaves the terminal statuses alone.
func TestASweepQueuesTheSelection(t *testing.T) {
	s, imp := newStandIn(t,
		rscmanager.Source{ID: 1, Status: "Analysed", SourceType: "X", UserID: 3},
		rscmanager.Source{ID: 2, Status: "No import routine", SourceType: "X", UserID: 3},
		rscmanager.Source{ID: 3, Status: "Import failed", SourceType: "X", UserID: 3},
	)
	if err := imp.Sweep(); err != nil {
		t.Fatal(err)
	}
	drain(imp)
	if got := s.written(); len(got) != 1 || got[0] != "1:No import routine" {
		t.Errorf("written %v, want only source 1 worked on", got)
	}
}

// SI-IMP-21: a rule change asks for a sweep at once, and that sweep revisits.
func TestARuleChangeSweepsAtOnce(t *testing.T) {
	_, imp := newStandIn(t, rscmanager.Source{ID: 2, Status: "No import routine", SourceType: "X", UserID: 3})
	imp.revisit.RuleChanged("X")
	select {
	case <-imp.sweepCh:
	default:
		t.Fatal("a rule change asked for no sweep")
	}
	if err := imp.Sweep(); err != nil {
		t.Fatal(err)
	}
	if id, status, ok := imp.next(); !ok || id != 2 || status != "No import routine" {
		t.Errorf("queued %d %q %v, want source 2 in No import routine", id, status, ok)
	}
}

// SI-OPS-09: a stop while a source is worked on finishes it and takes no
// further one.
func TestAStopFinishesOnlyTheCurrentSource(t *testing.T) {
	s, imp := newStandIn(t,
		rscmanager.Source{ID: 1, Status: "Analysed", SourceType: "X", UserID: 3},
		rscmanager.Source{ID: 2, Status: "Analysed", SourceType: "X", UserID: 3},
	)
	ctx, cancel := context.WithCancel(context.Background())
	var once sync.Once
	s.onGet = func(int64) { once.Do(cancel) } // the signal arrives during the first
	imp.Enqueue(1)
	imp.Enqueue(2)
	done := make(chan struct{})
	go func() { imp.Run(ctx, time.Hour); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker did not stop")
	}
	if got := s.written(); len(got) != 1 {
		t.Errorf("written %v, want exactly one source finished", got)
	}
	if imp.queued() != 1 {
		t.Errorf("queued = %d, want the other source left", imp.queued())
	}
}
