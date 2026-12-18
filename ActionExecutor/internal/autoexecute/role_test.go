// ActionExecutor
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Pins that an automatic run is made with the role of the action's owner, read
// from SystemManager when it starts, as a manual run is with the role of
// whoever asked (AE-RUN-13), and that an action whose owner's role cannot be
// read is not run: nothing is reported, audited or marked, and the action
// stays for the user.

package autoexecute

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"tachyonik/actionexecutor/internal/actionwatcher"
	"tachyonik/actionexecutor/internal/aiexecutor"
	"tachyonik/actionexecutor/internal/aimanager"
	"tachyonik/actionexecutor/internal/config"
	"tachyonik/actionexecutor/internal/run"
	"tachyonik/lib/aicode"
	libbridge "tachyonik/lib/apibridge"
	"tachyonik/lib/apiholder"
)

// noteDocument has one write operation that takes the user and the role.
const noteDocument = `openapi: 3.1.0
info: { title: Notes, version: "1" }
paths:
  /api/notes:
    post:
      operationId: notes.create
      x-bridge: write
      parameters:
        - { name: X-User-ID, in: header, x-bridge-bound: user, schema: { type: integer } }
        - { name: X-User-Role, in: header, x-bridge-bound: role, schema: { type: string } }
      requestBody:
        content:
          application/json:
            schema: { type: object, properties: { text: { type: string } } }
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema: { type: object, properties: { id: { type: integer } } }
`

// roleWorld serves AIManager, SystemManager, ActionManager and the notes
// manager. userAnswer is SystemManager's answer for user 52, "" for none.
type roleWorld struct {
	mu                     sync.Mutex
	noteUser, noteRole     string
	reported, marked, read bool
}

func newRoleWorld(t *testing.T, userAnswer string) (*Handler, *roleWorld, *audits) {
	t.Helper()
	routineID := int64(242)
	code := "var routineContract = 2;\nvar executors = [{ name: \"x\", ruleId: 4, run: function (api) { api.notes.create({body: {text: \"hi\"}}); return { status: \"success\", message: \"noted\" }; } }];"
	world := &roleWorld{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		world.mu.Lock()
		defer world.mu.Unlock()
		switch {
		case r.URL.Path == "/api/internal/execution-rules":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"executionRules": []aimanager.ExecutionRule{
				{ID: 4, Title: "note", ActiveRoutine: &routineID},
			}})
		case r.URL.Path == "/api/internal/routines/242":
			_ = json.NewEncoder(w).Encode(aimanager.Routine{ID: 242, Status: "passed", Code: code, SHA256: aicode.Checksum(code)})
		case r.URL.Path == "/api/internal/action-options":
			_, _ = w.Write([]byte(`{"actionOptions":[{"id":1,"actionRuleId":8,"type":"Execution","typeContext":"4"}]}`))
		case r.URL.Path == "/api/user-execution-rule-settings":
			_, _ = w.Write([]byte(`{"settings":[{"executionRuleId":4,"status":"automatic"}]}`))
		case r.URL.Path == "/api/internal/users/52":
			world.read = true
			if userAnswer == "" {
				http.Error(w, `{"error":"down"}`, http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(userAnswer))
		case r.URL.Path == "/api/notes":
			world.noteUser, world.noteRole = r.Header.Get("X-User-ID"), r.Header.Get("X-User-Role")
			_, _ = w.Write([]byte(`{"id":1}`))
		case strings.HasSuffix(r.URL.Path, "/last-execution"):
			world.reported = true
			_, _ = w.Write([]byte(`{}`))
		case strings.HasSuffix(r.URL.Path, "/handled-automatically"):
			world.marked = true
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	cfg := &config.Config{}
	cfg.SystemManager.URL, cfg.ActionManager.URL = srv.URL, srv.URL
	ai := aimanager.NewClient(srv.URL, "k")
	cat := apiholder.New(map[string]apiholder.Endpoint{"notes": {BaseURL: srv.URL, ServiceKey: "k"}}, libbridge.ReadWrite, libbridge.Options{})
	if err := cat.Load("fp", []apiholder.Document{{Module: "notes", Document: noteDocument}}); err != nil {
		t.Fatal(err)
	}
	exec := aiexecutor.New(ai, nil, cfg)
	if err := exec.LoadRules(); err != nil {
		t.Fatal(err)
	}
	trail := &audits{}
	runner := run.New(cfg, ai, trail)
	runner.SetCatalogue(cat)
	return New(ai, exec, runner, cfg), world, trail
}

func TestAnAutomaticRunIsMadeWithTheOwnersRole(t *testing.T) {
	h, world, trail := newRoleWorld(t, `{"id":52,"role":"admin"}`)
	ruleID := int64(8)
	h.OnActionCreated(actionwatcher.Action{ID: 814, UserID: 52, Title: "Note", ActionRuleID: &ruleID})

	world.mu.Lock()
	defer world.mu.Unlock()
	if world.noteUser != "52" || world.noteRole != "admin" {
		t.Errorf("the routine's call was made as user %q, role %q; want 52, admin", world.noteUser, world.noteRole)
	}
	if !world.marked {
		t.Error("the action was not marked handled after a successful run")
	}
	trail.mu.Lock()
	defer trail.mu.Unlock()
	if len(trail.text) != 1 || !strings.HasPrefix(trail.text[0], "Info: ") {
		t.Errorf("audited %v", trail.text)
	}
}

func TestAnActionWhoseOwnersRoleCannotBeReadIsNotRun(t *testing.T) {
	for name, answer := range map[string]string{
		"SystemManager fails": "",
		"no role":             `{"id":52}`,
	} {
		t.Run(name, func(t *testing.T) {
			h, world, trail := newRoleWorld(t, answer)
			ruleID := int64(8)
			h.OnActionCreated(actionwatcher.Action{ID: 815, UserID: 52, Title: "Note", ActionRuleID: &ruleID})

			world.mu.Lock()
			defer world.mu.Unlock()
			if !world.read {
				t.Fatal("the owner's role was not asked for")
			}
			if world.noteUser != "" || world.reported || world.marked {
				t.Errorf("ran %v, reported %v, marked %v; want none of them", world.noteUser != "", world.reported, world.marked)
			}
			trail.mu.Lock()
			defer trail.mu.Unlock()
			if len(trail.text) != 0 {
				t.Errorf("audited %v; want nothing", trail.text)
			}
			if ok, _ := h.limit.Take(52, 4); !ok {
				t.Error("a run that never started used up the hour's limit")
			}
		})
	}
}
