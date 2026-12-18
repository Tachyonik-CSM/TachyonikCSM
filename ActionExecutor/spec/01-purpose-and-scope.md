# ActionExecutor — 1. Purpose and scope

Status: **Accepted** · Area code: `PUR`

## 1. Purpose

ActionExecutor carries out **execution rules**: the "do it for me" half of an
action. Where ActionGenerator tells a user what to do next, an execution rule
does it — retrieves the host assets a scanner knows, adjusts the
organisation's host count, runs a security tool.

What an execution rule does is not written into ActionExecutor. An
administrator describes it in plain language; an AI turns the description into
a small JavaScript **routine**; ActionExecutor runs that routine for a user,
when the user asks for it or when the user has chosen to have it run
automatically, with that user's data and permissions. A new kind of help is a
new rule, not a change to this module.

## 2. Terms

Used in this sense throughout the ActionExecutor specifications. They move to
the shared glossary once it exists.

| Term | Meaning |
|---|---|
| **Execution rule** | An administrator's description, in plain language, of something to be done for a user: a title, a rule prompt, the AI to generate with. Held by AIManager. |
| **Routine** | The JavaScript generated from an execution rule. Held by AIManager with its version, model, checksum, status (`passed` or `failed`), validation log, the operations it calls and the catalogue fingerprint. |
| **Active routine** | The routine of a rule that runs. A rule has at most one. |
| **Held back** | An active routine that ActionExecutor does not load, with the reason it keeps: not passed, its checksum missing or wrong, not loadable, predating the platform API, or calling operations the catalogue no longer has (AE-GEN-14, -18). |
| **API bridge** (`api`) | What a routine reads and writes through: one function per `read` and `write` operation the managers' API documents offer, called for the run's user (PA-BR-08, -09). See [PA: Platform API catalogue](../../docs/specs/01-platform-api-catalogue.md). |
| **Run** | One execution of a rule's active routine for one user. |
| **Run request** | A user's request to run a rule now, stored and announced by AIManager, and claimed and answered by ActionExecutor. Made with *Execute* in the Automation section or an action's dialog, or by the chat AI (origin `chat`). |
| **Manual run** | A run of a run request. |
| **Automatic run** | A run ActionExecutor starts on its own when a new action qualifies for it (AE-RUN-08). |
| **Automation setting** | Whether a user has set an execution rule to *Automatic* or *Manual*. Held by SystemManager; a rule without a setting is *Manual*. |
| **Last execution** | The status, message, changes and time of a rule's latest run, held on the rule by AIManager and shown in the WebUI. |
| **Mock scenario** | One of the platform's fixed, named situations (`docs/specs/mock-scenarios.md`), in which every API operation has a mock answer. A newly generated routine is run in each before it may be used. |

## 3. Responsibilities

**AE-PUR-01** ActionExecutor MUST run a rule's active routine for a user when
the user asks for it through a run request, and report the outcome to the
request.
*Reason: this is the "do it for me" a user presses Execute for, and the
answer is what the dialog that asked shows.*

**AE-PUR-02** ActionExecutor MUST run a rule's active routine on its own when
a new action qualifies for it (AE-RUN-08), and have the action marked as
handled when the run succeeds.
*Reason: a user who chose to have a step done automatically should not be
shown it as a task.*

**AE-PUR-03** ActionExecutor MUST record every run, and every run asked for
that could not happen: as the rule's last execution in AIManager and as an
entry in the user's audit trail (AE-RUN-14, -15).
*Reason: a run changes the user's data and may start tools on their
network. What was done, where and how it ended must be on record where the
user and an administrator look.*

**AE-PUR-04** ActionExecutor MUST generate a routine for a rule when an
administrator asks for it, with the AI AIManager assigns, validate the
result, and store it in AIManager with its outcome.
*Reason: turning plain language into a procedure is the step that needs an
AI. Everything after it is plain code.*

**AE-PUR-05** ActionExecutor MUST NOT run a routine that has not passed
validation, or whose stored code differs from the code that was validated.
*Reason: routine code is written by a model and changes a user's data. The
validation and the checksum are what make it trustworthy enough to run (see
3. and 5.).*

**AE-PUR-06** ActionExecutor MUST keep running the active routines when no AI
is configured or the AI cannot be reached.
*Reason: the AI is needed only to generate a routine. Running one is plain
JavaScript, and an AI outage must not stop what a user has automated.*

## 4. Non-goals

**AE-PUR-07** ActionExecutor MUST NOT serve an HTTP API.
*Reason: it is an event-driven daemon. A user's Execute is stored as a
request by AIManager, which has an API, and announced to the daemon over a
WebSocket; the outcome goes back the same way (project rule, see CLAUDE.md).
It replaced the earlier `POST /api/execute`.*

**AE-PUR-08** ActionExecutor MUST NOT store anything itself: no database, no
files other than its log. The counts of the run limits (AE-RUN-11, -07) are
kept in memory only.
*Reason: the rules, routines, requests and last executions belong to
AIManager, the actions to ActionManager, the automation settings and the
audit trail to SystemManager. A copy would be a second truth that drifts.*

**AE-PUR-09** ActionExecutor MUST NOT change a user's data other than through
a routine's calls on the API bridge, with two exceptions: marking an action it
ran automatically as handled (AE-RUN-12), and the records of AE-PUR-03.
*Reason: what a run does is the rule's, authored by an administrator and
checked against the catalogue (AE-GEN-10). Anything the daemon did besides
would be advice written into code (compare AG-PUR-12).*

**AE-PUR-10** ActionExecutor MUST NOT decide whether a user may run a rule:
that is AIManager's when it accepts a run request, and the user's automation
setting for an automatic run.
*Reason: AIManager checks the user's login and the rule when the request is
made; ActionExecutor sees only the stored request (AE-SEC-03).*

**AE-PUR-11** ActionExecutor MUST NOT raise, withdraw or reopen actions.
*Reason: that is ActionGenerator's (AG-PUR-01, -02, AG-EVAL-30).
ActionExecutor carries out what was raised.*

**AE-PUR-12** ActionExecutor MUST NOT manage execution rules, AI assignments
or system prompts. It reads them, and writes back only generated routines, the
outcome of a generation request, and last executions.
*Reason: they are authored in the WebUI and held by AIManager.*

**AE-PUR-13** ActionExecutor MUST NOT send any user's data to an AI.
*Reason: generation needs only the rule. What a run reads and writes stays
inside the platform. See AE-SEC-09.*

## 5. Place among the services

ActionExecutor is called by nobody: it has no API. It learns of work from
WebSocket messages and acts by calling the managers.

### What wakes ActionExecutor

| Service | Messages | For |
|---|---|---|
| **AIManager** | execution rule created, changed or deleted; a run requested; a feed imported; the module's AI setting changed; the API catalogue changed; every (re)connect | the rules, routines, generation requests, run requests, the AI to generate with, the bridge |
| **ActionManager** | an action created | automatic runs |

### Whom ActionExecutor calls

| Service | For | Direction |
|---|---|---|
| **AIManager** | execution rules, routines, action options, the module's AI setting and system prompt, AI entries, the API catalogue, pending run requests | reads |
| | generated routines; the outcome of a generation request; claiming and answering run requests; last executions | writes |
| **SystemManager** | a user's automation settings | reads |
| | audit entries; liveness heartbeat | sends |
| **ActionManager** | marking an action handled automatically | writes |
| **AssetManager**, **SystemManager**, **ResourceManager**, **ActionManager**, **AIManager**, **ToolManager** | what a routine reads and writes, through the API bridge: the `read` and `write` operations of their API documents | reads and writes |
| **The assigned AI** | the routine for a rule | sends the rule, receives code |

ActionExecutor contacts nothing else. The tools a routine runs are reached
through ToolManager and the proxies it manages, never directly.

## 6. Where the details are

| Topic | Specification |
|---|---|
| Run requests, automatic runs, the run limits, what a run reports and audits, stopping during a run | [2. Runs](02-runs.md) |
| Generation requests, choosing the AI, what the AI is given, validation, storing and loading routines | [3. Routine generation and validation](03-generation-and-validation.md) |
| The routine contract, the result, the API bridge, messages consumed, calls made | [4. Interfaces](04-interfaces.md) |
| Service keys, whose data a run touches, containment of generated code, what reaches the AI and the log | [5. Security and containment](05-security-and-containment.md) |
| Configuration, startup, shutdown, version, liveness, logging | [6. Operation](06-operation.md) |

## 7. Open questions

None open.
