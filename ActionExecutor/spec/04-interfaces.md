# ActionExecutor — 4. Interfaces

Status: **Accepted** · Area code: `IF`

ActionExecutor has no API of its own (AE-PUR-07). Its contracts are:
1. the **routine** it expects from the AI, and the **result** a routine
   returns;
2. the **API bridge** it hands to routines (§3, and
   [PA: Platform API catalogue](../../docs/specs/01-platform-api-catalogue.md));
3. the **messages** it reacts to and the **calls** it makes, run requests
   among them.

The first two are a contract with generated code. What a routine may read and
change is what the managers' API documents offer, and the AI is given those
documents at generation (PA-RT-05, AE-GEN-16) — so there is no second
description of the platform to keep in step.

Earlier versions handed routines a hand-written `api` object instead. A
routine written for it does not declare `var routineContract = 2;` and is no
longer run (AE-GEN-17, PA-BR-09).

## 1. The routine

**AE-IF-01** A routine MUST be ES5.1 JavaScript that declares
`var routineContract = 2;` at top level (PA-RT-01) and defines a global
`executors`: a non-empty array of objects, each with
- `name`: a string;
- `ruleId`: the id of the execution rule it implements;
- `run(api)`: the function that does the work and returns the result
  (AE-IF-03).

A routine that does not have this shape MUST fail to load, naming what is
wrong. The first executor is the one that runs.
*Reason: the engine (goja) runs ES5.1. The shape is the one the system
prompt asks for; a routine of one rule has one executor (AE-GEN-09).*

**AE-IF-02** A routine MAY define helper functions and variables at top
level. They MUST NOT carry anything from one run to the next (AE-SEC-12).
*Reason: helpers keep a procedure readable. Each run gets a fresh engine, so
a global cannot hold state.*

## 2. The result

**AE-IF-03** `run(api)` returns an object with
- `status`: a string; a missing or empty status MUST become `success`, and
  `error` means the run failed;
- `message`: what the run did, or why it failed, for the user;
- `changes`: optionally an array of objects describing what was changed;
  entries that are not objects MUST be ignored.

Other members MUST be ignored.
*Reason: the Execute dialog and the rule list show these three. A routine
that reports `error` has a reason to give, which a thrown exception often
lacks.*

**AE-IF-04** A routine that throws, returns nothing, or returns something
other than an object MUST count as a failed run, with a reason that says so
(for a throw, the exception).
*Reason: a run without a usable result has not done what it was asked, as
far as anyone can tell. AE-RUN-15 records the reason.*

## 3. The API bridge

**AE-IF-05** The `api` object MUST be the read-write API bridge
(TachyonikLib `apibridge`, PA-BR-08, -09) built from the catalogue AIManager
serves, with each manager reached at the URL and with the key of this
module's configuration: AssetManager, SystemManager, ResourceManager,
ActionManager, AIManager and ToolManager. A manager without a URL MUST be left
out of the bridge, with a warning each time the catalogue is loaded
(PA-RT-09).
*Reason: one bridge, documented once, for every module that runs routines.
ToolManager is reached for running tools (`toolCalls.execute`).*

**AE-IF-06** Every call a routine makes through the bridge MUST be made for
the run's user and with their role (AE-RUN-03, -13): the bridge
sets the bound parameters and fields, and refuses ones the routine passes
(PA-BR-03).
*Reason: a routine must not be able to act for anyone else (AE-SEC-03).*

**AE-IF-07** A bridge call MUST end at the latest when the run's time limit
(AE-RUN-17) passes, and MUST have an HTTP timeout of its own, no longer than
that limit (PA-BR-10).
*Reason: a slow manager must not hold a run past its limit. A call may take
the whole limit, as a tool run does.*

**AE-IF-08** Every bridge pass MUST record the calls made in it, so that the
run's tool calls can be listed in its audit entry (AE-RUN-16), and so that
validation can name the operations a routine called (AE-GEN-10).
*Reason: what a run did to the platform must be known without asking the
routine.*

**AE-IF-09** While no catalogue is loaded, there is no bridge, and no routine
runs or is validated (AE-RUN-18, AE-GEN-10).
*Reason: an `api` built from nothing would fail every call; a routine run
against it might fail halfway through what it changes.*

## 4. Messages ActionExecutor reacts to

Over the `/ws` endpoint each manager offers internal services, authenticated
with the internal service key (AE-SEC-01).

**AE-IF-10** From **AIManager**:

| Message | Payload | ActionExecutor |
|---|---|---|
| `EXECUTION_RULE_CREATED`, `EXECUTION_RULE_UPDATED` | `{"id"}` | reloads that rule and its active routine, handles a pending generation request (AE-GEN-01) |
| `EXECUTION_RULE_DELETED` | `{"id"}` | stops running the rule |
| `EXECUTION_REQUESTED` | `{"id", "executionRuleId", "userId", "userRole"}` | claims and runs the request (AE-RUN-01, -02) |
| `FEED_IMPORTED` | none | reloads the module's AI setting, then every rule and routine, then picks up pending requests |
| `MODULE_AI_SETTING_UPDATED` for `actionexecutor` | | re-reads the AI and system prompt |
| `API_CATALOGUE_UPDATED` | `{"module", "sha256"}` | reloads the catalogue and the bridge, re-checks the active routines (AE-GEN-18) |
| every (re)connect | | reloads every rule, then picks up pending requests (AE-GEN-15, AE-RUN-02) |

Rule changes MUST be debounced per rule, 5 seconds after the last message
for that rule. Run requests, feed imports and catalogue changes MUST NOT be
debounced, and MUST NOT hold up the reading of further messages.
*Reason: saving a rule several times in a row must lead to one reload and at
most one generation. Every Execute is its own request; collapsing two would
drop one the user asked for. A rule's last execution is announced as
`EXECUTION_RULE_LAST_EXECUTION_UPDATED`, which is not a rule change
(AE-GEN-01).*

**AE-IF-11** From **ActionManager**: `ACTION_CREATED`, with the action's
`id`, `userId`, `title`, `type`, `status` and `actionRuleId` — checks it for
an automatic run (AE-RUN-08), without holding up the reading of further
messages.
*Reason: a new action is the only moment an automatic run is considered.*

**AE-IF-12** A message of any other type, or one whose payload cannot be read,
MUST be ignored.
*Reason: managers broadcast many types to all internal listeners; a new one
must not disturb this daemon.*

## 5. Calls ActionExecutor makes

All with the internal service key (AE-SEC-01).

| Service | Call | For |
|---|---|---|
| AIManager | `GET /api/internal/execution-rules`, `/routines/{id}`, `/module-ai-settings/actionexecutor`, `/ais/{id}`, `/ais/by-name/{name}`, `/action-options?actionRuleId=`, `/api-catalogue` | rules and routines, AI, the options of an action's rule (AE-RUN-08), the catalogue the bridge is built from |
| | `POST /api/internal/routines`; `PATCH /api/internal/execution-rules/{id}` | store a routine; clear a generation request, naming the routine to activate (AE-GEN-02, -13) |
| | `PATCH /api/internal/execution-rules/{id}/last-execution` | the rule's last execution for the run's user (AE-RUN-14, AE-SEC-08) |
| | `GET /api/internal/execution-requests`; `POST …/{id}/claim`; `POST …/{id}/result` | pending run requests; claim; answer (AE-RUN-01, -04) |
| SystemManager | `GET /api/user-execution-rule-settings`, for the action's owner | the owner's automation settings (AE-RUN-08) |
| | `GET /api/internal/users/{id}` | the owner's role for an automatic run (AE-RUN-13) |
| | `POST` audit event | the run's audit entry (AE-RUN-15) |
| | heartbeat (TachyonikLib `heartbeat`) | liveness (AE-OPS-10) |
| ActionManager | `POST /api/internal/actions/{id}/handled-automatically`, for the action's owner | mark an action handled by an automatic run (AE-RUN-12) |
| every manager of AE-IF-05 | the `read` and `write` operations of its API document, through the bridge | what a routine reads and changes, for the run's user (PA-BR-03) |

**AE-IF-13** ActionExecutor's own calls for a user — the automation setting
and marking an action handled — MUST name the user (`X-User-ID`), MUST NOT
follow a redirect, MUST read an answer only up to 32 MiB, and MUST time out
after 30 seconds.
*Reason: the service applies that user's permissions. Go forwards custom
headers on a redirect, so following one would hand the service key to
whatever address a `Location` names. A bound on the answer and the time
keeps a faulty service from holding the daemon.*

## 6. Earlier interfaces (withdrawn)

`POST /api/execute`, the HTTP endpoint through which the WebUI once asked for
a run, was replaced by run requests (AE-PUR-07). The hand-written `api` object
of earlier routines was replaced by the bridge (PA-BR-09).

## 7. Known deviations

None known.

## 8. Open questions

None open.
