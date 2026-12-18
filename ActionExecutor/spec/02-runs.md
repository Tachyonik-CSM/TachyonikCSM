# ActionExecutor — 2. Runs

Status: **Accepted** · Area code: `RUN`

When ActionExecutor runs a routine, for whom, and what it records of the run.
What a routine is given and returns is in [4. Interfaces](04-interfaces.md).
Which routine of a rule runs is in
[3. Routine generation and validation](03-generation-and-validation.md#4-storing-and-loading).

## 1. Run requests

A user's *Execute* — in the Automation section, in an action's dialog, or
asked for by the chat AI — is a request to AIManager
(`POST /api/execution-rules/{id}/run`). AIManager checks the user and the
rule, stores the request with the user and their role, and announces it
(`EXECUTION_REQUESTED`). A request nobody claims within 10 minutes expires,
and one whose answer never arrives is marked failed after an hour; both are
AIManager's.

**AE-RUN-01** ActionExecutor MUST claim a request in AIManager before it runs
it, and MUST NOT run one it could not claim. A request that is no longer
pending MUST be skipped without a word to the user.
*Reason: a request may be announced twice — once as it is made, again when
pending requests are picked up after a reconnect — and two instances may hear
it. Only one claim succeeds, so a request runs once.*

**AE-RUN-02** An announced request MUST be handled at once, without holding
up the reading of further messages. After every (re)connect to AIManager,
once the rules are loaded, ActionExecutor MUST fetch the pending requests and
handle each.
*Reason: a run takes minutes; while one runs, rule changes and other
requests must still be read. A request made while the daemon was down or
disconnected is otherwise never run, and the user's dialog waits for nothing.
A run needs its rule's routine, so they are picked up after the rules
(AE-OPS-08).*

**AE-RUN-03** A request MUST be run for the user and with the role AIManager
stored with it.
*Reason: AIManager checked the user's login when they asked (AE-PUR-10).
ActionExecutor holds no login of the user, and must not choose whom it acts
for (AE-SEC-03).*

**AE-RUN-04** Every claimed request MUST be answered in AIManager:
- *done* when the routine produced a result, whatever status it reported,
  with `success` true unless the status is `error`, the status, the message
  and the changes, and the message as `error` when the status is `error`;
- *not done* when there was nothing to run, the run was refused, or the run
  itself failed (AE-RUN-05, AE-RUN-18), with `success` false, status `error`
  and the reason as `error`.

*Reason: the user's dialog shows the answer. A run whose routine reported an
error has happened — it may have changed something — which a run that never
started has not.*

**AE-RUN-05** A request that cannot be run MUST be answered with why, and
audited as failed (AE-RUN-15):
- its rule is not loaded: "execution rule N not found";
- its rule has no active routine: "execution rule N (title) has no active
  routine";
- its rule's active routine is held back: the reason kept when it was held
  back (AE-GEN-14, -18). This one MUST also be reported as the rule's last
  execution (AE-RUN-14).

*Reason: a request that comes to nothing must say why where the user asked,
and be on record. A held-back routine is the rule failing, which the rule
list must show; a rule without a routine is not offered to users in the
first place (AIManager lists only rules with an active routine to them).*

**AE-RUN-06** A manual run MUST be named in its audit entry by what it was
started from:
- the rule: `Execution rule "title" (id N) run manually`;
- an action's dialog: `Action "title" (id M) executed manually by execution
  rule "title" (id N)`, with the action's id and title as the request carries
  them;
- the chat AI (origin `chat`): `Execution rule "title" (id N) run from the
  chat`;
- a rule that is not loaded: `Execution rule N run manually`.

*Reason: the audit trail must say what the user did. The action of an
Execute in its dialog is deleted the moment the run is requested, so its id
and title travel with the request.*

**AE-RUN-07** Runs the chat AI asks for MUST be limited per user and
execution rule to `execution.chat_run_limit_per_hour` (6 by default) within
the last hour. A request beyond the limit MUST NOT be run; it MUST be
answered as not done, saying that the chat has run the rule so many times in
the last hour and that the user should run it in Automation, and audited as
failed. A user's own Execute MUST NOT be limited.
*Reason: an AI that calls the same rule again and again would start tools
on the user's network again and again. The user's own press is a deliberate
act (docs/plans/execution-rules-as-chat-tools.md, D6, decided 2026-12-09).*

## 2. Automatic runs

There is no schedule. An automatic run follows a new action.

**AE-RUN-08** ActionExecutor MUST run an execution rule automatically for an
action when, and only when, all of these hold:
1. ActionManager announces the action as created (`ACTION_CREATED`);
2. the action was raised by an action rule;
3. that action rule has exactly one action option, counting all options
   linked to it — also those its visibility conditions hide for this user —
   and it is of type `Execution`;
4. the action's owner has set the execution rule that option names to
   *Automatic*. A rule without a setting is *Manual*.

*Reason: with more than one option the user has a choice to make, and
running one of them would make it for them. The user chose *Automatic* for
this rule; nothing else may run unasked. A hidden option still counts,
since whether it is hidden can change after the run. The WebUI offers the
*Automatic* checkbox only where these conditions can hold.*

**AE-RUN-09** When a condition of AE-RUN-08 cannot be checked — the options
or the automation setting cannot be read, or the option does not name an
execution rule — the action MUST NOT be run, and the failure MUST be logged.
The action stays for the user.
*Reason: running something the user may not have chosen is worse than
leaving a step to them.*

**AE-RUN-10** An action that qualifies but whose execution rule's active
routine is held back MUST NOT be run: the run MUST be reported as the rule's
last execution and audited as failed, with the reason (AE-RUN-05). One whose
rule is not loaded or has no active routine MUST NOT be run, and is logged
only. Either way the action stays for the user.
*Reason: a held-back routine is a rule the user relies on that has stopped
working, which they must learn of. A rule without a routine was never
offered to them for automation.*

**AE-RUN-11** Automatic runs MUST be limited per user and execution rule to
`execution.auto_run_limit_per_hour` (3 by default) within the last hour. An
action beyond the limit MUST NOT be run; it stays for the user, and the
audit trail MUST have a Warning saying the run was held back, how many times
it ran in the last hour, and that the action is left to handle by hand.
Checking and counting MUST be one step.
*Reason: a run that succeeds without resolving its action's situation lets
the action rule raise the action again as soon as the run changes data, and
the two would take turns without end. Two actions arriving at once must not
both pass the last free run (docs/plans/automation-loop-limit.md, decided
2026-12-09).*

**AE-RUN-12** When an automatic run succeeds — the routine returns a result
whose status is not `error` — ActionExecutor MUST have ActionManager mark the
action `Done` as handled automatically. The action MUST NOT be deleted. When
the run fails, the action MUST be left as it is.
*Reason: the user is not shown a task they chose to have handled. Kept as
`Done`, it holds its rule back while the situation lasts (AG-EVAL-26), so a
run that did not resolve the situation is reopened for the user
(AG-EVAL-30) instead of being raised and run again. A failed run leaves the
step to the user.*

**AE-RUN-13** An automatic run MUST be made for the action's owner, with the
owner's role as SystemManager holds it when the run starts. When the role
cannot be read, the action MUST NOT be run, as in AE-RUN-09.
*Reason: the action is the owner's advice, raised from their data. In a
shared workspace the owner is its primary owner, or a SaaS workspace's admin
(AG-EVAL-07), whose data is the workspace's. A routine must behave the same
whether the user pressed Execute (AE-RUN-03) or had it run automatically;
without a role each manager decided on its own what an unnamed role may do
(decided 2026-12-18, formerly RUN question 1).*

Only a created action is run: an action ActionGenerator reopens (AG-EVAL-30)
or updates is not, so a run that did not resolve its situation runs once per
occurrence.

## 3. Every run

**AE-RUN-14** The outcome of every run, and of every run refused because its
routine is held back or the catalogue is not loaded, MUST be reported to
AIManager as the rule's last execution for the user the run was for: the
user, status, message and changes. A reporting failure MUST be logged and
MUST NOT change the run's outcome.
*Reason: the rule list shows the last execution, so an administrator sees a
rule that fails without searching the audit trail. It names the user because
a user may see only their own (AE-SEC-08). The run has happened whether or
not AIManager hears of it.*

**AE-RUN-15** Every run, and every run asked for that could not happen, MUST
write one entry to the audit trail of the user it was for, in SystemManager,
with the module `ActionExecutor`:
- `Info` for a success: the subject (AE-RUN-06, or for an automatic run
  `Action "title" (id M) executed automatically by execution rule N`), the
  status and, when the routine gave one, its message;
- `Warning` for a failure — the routine threw, overran its time, reported
  status `error`, or the run could not start — with the reason;
- the tools the run started (AE-RUN-16).

The reason and the message MUST be one line, at most 500 characters, cut at
a character, not a byte. An audit failure MUST be logged and MUST NOT change
the run's outcome. No entry is written without a user.
*Reason: the audit trail is where a user sees what was done to their data
and their network. A run that ended with status `error` once showed only
"(status error)", recording that it happened and never why. A success's
message is what the run achieved, which the entry is there to document.*

**AE-RUN-16** The audit entry MUST list every `toolCalls.execute` call of the
run, in order, as `tool @ proxy (ok)` or `tool @ proxy (failed: reason)`,
with the reason at most 120 characters: failed when the call failed, was
refused, the tool reported an error, or its output could not be stored. A call
that never got an answer naming the tool MUST be listed by the tool record's
id it asked for. At most 10 MUST be listed, the rest counted (`and 3 more`).
*Reason: a run that starts a scan on the user's network must say which tool
ran where. Tools started by hand are audited by ToolManager.*

**AE-RUN-17** A run MUST be interrupted when it overruns
`execution.timeout_seconds` (280 by default), its top-level code included, and
then count as failed with "routine exceeded its time limit of …". A bridge
call under way MUST be cancelled at the limit.
*Reason: a run that never ends would hold its request and its user's dialog
for good. One call may take up to the limit, as a tool run does
(PA-BR-10).*

**AE-RUN-18** While the platform API catalogue is not loaded, no routine MUST
run: a run asked for MUST be refused with "the platform API catalogue is not
loaded, so the routine cannot run", reported and audited as failed.
*Reason: the routine reaches the platform only through the bridge, which is
built from the catalogue (AE-IF-09).*

**AE-RUN-19** Runs of the same rule MUST NOT wait for one another; each runs
in a JavaScript engine of its own (AE-SEC-12).
*Reason: two users' runs of one rule are independent, and a run can take
minutes.*

## 4. Stopping during a run

**AE-RUN-20** When ActionExecutor is stopped (AE-OPS-09):
- no run MUST start: a run request announced from then on MUST be left
  pending, to be run at the next start, and an action created from then on
  MUST NOT be run automatically — it stays for the user;
- a run in progress, manual or automatic, MUST be allowed to finish, be
  reported and audited, up to 60 seconds;
- a run still going then MUST be reported as the rule's last execution and
  audited as failed with "cut off by a stop of ActionExecutor before it
  finished; what it had already done is not known", its request MUST be
  answered with that, and it MUST be named in a warning in the log.

*Reason: a run and the report of its outcome belong together. A run can take
longer than a container is given to stop (`execution.timeout_seconds`, 280 s
by default), so one that cannot finish must at least be on record rather than
disappear, with its request otherwise waiting an hour to be failed.*

## 5. Known deviations

None known.

## 6. Open questions

None open.
