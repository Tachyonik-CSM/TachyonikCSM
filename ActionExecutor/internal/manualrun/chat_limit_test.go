// ActionExecutor
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Tests the runs the chat AI asks for (docs/plans/execution-rules-as-chat-tools.md,
// D6): audited as from the chat, limited per user and rule in an hour with a
// reason the AI is given, while the user's own runs are never limited.

package manualrun

import (
	"strings"
	"testing"

	"tachyonik/actionexecutor/internal/aimanager"
	"tachyonik/actionexecutor/internal/executionrulewatcher"
	"tachyonik/actionexecutor/internal/jsruntime"
	"tachyonik/actionexecutor/internal/runlimit"
)

func TestChatRunsAreLimitedAndOwnRunsAreNot(t *testing.T) {
	var reqs []aimanager.ExecutionRequest
	for id := int64(1); id <= 3; id++ {
		reqs = append(reqs, aimanager.ExecutionRequest{ID: id, ExecutionRuleID: 4, UserID: 52, UserRole: "user", Origin: aimanager.OriginChat})
	}
	reqs = append(reqs, aimanager.ExecutionRequest{ID: 4, ExecutionRuleID: 4, UserID: 52, UserRole: "user"})
	fake := newFakeRequests(reqs...)
	runner := &fakeRunner{out: &jsruntime.ExecResult{Status: "noop"}}
	h := New(fake, ruleFour(), runner)
	h.SetChatLimit(runlimit.New(2))

	for id := int64(1); id <= 4; id++ {
		h.OnRequested(executionrulewatcher.RunRequest{ID: id, ExecutionRuleID: 4, UserID: 52})
	}

	if len(runner.runs) != 3 {
		t.Fatalf("%d runs, want the two chat runs within the limit and the user's own", len(runner.runs))
	}
	if !strings.Contains(runner.subjects[0], "run from the chat") {
		t.Errorf("subject %q does not name the chat", runner.subjects[0])
	}
	refused := fake.reported[3]
	if refused.Success || !strings.Contains(refused.Error, "chat_run_limit_per_hour") {
		t.Errorf("the third chat run was answered %+v, want refused by the limit", refused)
	}
	if len(runner.notRun) != 1 || !strings.Contains(runner.notRun[0], "run from the chat") {
		t.Errorf("audited %v, want the refused chat run", runner.notRun)
	}
	if !fake.reported[4].Success {
		t.Errorf("the user's own run was answered %+v", fake.reported[4])
	}
}
