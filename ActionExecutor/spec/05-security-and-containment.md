# ActionExecutor — 5. Security and containment

Status: **Accepted** · Area code: `SEC`

ActionExecutor holds no data of its own and serves nobody, but unlike
ActionGenerator it changes users' data and starts tools on their networks.
Its security questions are therefore four: how it proves itself to the
services it calls, for whom a run acts, where what a run reads and reports
goes, and how it keeps the code it runs — written by a model — within bounds.

## 1. Authentication

**AE-SEC-01** Every call ActionExecutor makes to a platform service, and every
WebSocket connection it opens, MUST carry that service's internal service key.
*Reason: the internal endpoints serve and change any user's data for whoever
holds the key. They are refused without it.*

**AE-SEC-02** The service keys and the AI's API keys MUST NOT be logged, nor
be put into a routine, an answer a routine reads, a run's result, a request's
answer or an audit entry.
*Reason: the log is read in support cases and shipped to log collectors; a key
in it is a key handed out. What a routine sees it can write into its result,
which users read.*

## 2. For whom a run acts

**AE-SEC-03** A run MUST act for exactly one user: for a manual run the user
AIManager stored with the request, for an automatic run the action's owner. A
routine MUST NOT be able to name another: the bridge sets the user and refuses
one the routine passes (PA-BR-03), and ActionExecutor's own calls name the
user it runs for (AE-IF-13).
*Reason: a run changes data. A routine that could choose whom it acts for
could change another user's assets, or start a tool on another user's proxy.*

**AE-SEC-04** In a SaaS installation, a run MUST read and change only its
user's data. What a workspace user may read and change is the managers' to
decide (PA-BR-07); ActionExecutor MUST NOT combine or widen it.
*Reason: users' data is private to them. The managers already decide what a
workspace user sees.*

**AE-SEC-05** What a routine reads MUST NOT contain secrets: no credential,
password, key or certificate. The bridge passes on only the fields an
operation's schema documents (PA-BR-04). A tool a routine starts runs with the
credential ToolManager links to it, which the routine never sees.
*Reason: a routine needs to start a tool, never to know how it logs in. What
a routine reads, it can put into its message.*

## 3. Where results go

**AE-SEC-06** ActionExecutor MUST NOT send what a routine read or returned, or
anything from it, outside the platform.
*Reason: it describes an organisation's network and weaknesses. A tool the
routine starts reaches the network through ToolManager and its proxies,
which is the platform's own way out.*

**AE-SEC-07** A run's result and reason MUST be treated as plain text: not
interpreted, and nothing added that a reader would take as markup.
*Reason: the message is written by a routine from data — a host's name, a
tool's output — and shown in the Execute dialog, the rule list and the audit
trail. Rendering it as text is the WebUI's part.*

**AE-SEC-08** A run's outcome MUST go only to the request that asked for it,
to the rule's last execution in AIManager for the user the run was for
(AE-RUN-14), and to that user's audit trail. AIManager keeps the last
execution per user and rule: a user sees only their own, and an administrator
sees the latest of anyone's, with whom it was for.
*Reason: these are the places a user or an administrator looks for it. A
run's message names the user's network — "Retrieved 25 asset records (23
distinct hosts) from 192.168.178.162" — and one last execution per rule,
shown to every user, let one SaaS customer read another's. An administrator
still needs to see a rule that fails for anyone without searching every
audit trail (decided 2026-12-18, formerly SEC question 1).*

## 4. What reaches the AI

**AE-SEC-09** What ActionExecutor sends to an AI MUST be limited to the system
prompt with the API catalogue (AE-GEN-16) and the rule (AE-GEN-07). No answer
of an API operation, no run's result, no user, organisation, asset or other
record of any user MUST be sent.
*Reason: the AI may be an external provider. A rule is an administrator's
text about what to do in general, and the catalogue describes the platform's
operations; an answer is one organisation's data.*

## 5. Containing generated code

Routine code is written by a model from a prompt, and an administrator's
wording can steer it. It is treated as untrusted on every path, and more so
than ActionGenerator's: an execution routine may change data.

**AE-SEC-10** Every run MUST be interrupted when it overruns its time limit
(AE-RUN-17), and loading a routine — its top-level code, run once to check
what it defines — MUST be interrupted after 5 seconds. The interruption MUST
fail that run or load only, and MUST NOT stop the daemon.
*Reason: the engine cannot be preempted. A routine that never terminates
would hang its goroutine for the life of the process.*

**AE-SEC-11** The call stack of a routine MUST be bounded (2048 calls), so that
runaway recursion fails as an error.
*Reason: the time limit stops a loop; recursion exhausts the stack faster
than the timer fires, and a Go stack overflow cannot be recovered — it once
took the whole daemon down.*

**AE-SEC-12** Every run of a routine, and every mock scenario of its
validation, MUST run in a fresh JavaScript engine.
*Reason: a global a routine sets while working on one user's data must not
reach the next run, another user's included. The routine once lived in one
engine shared by every run of its rule.*

**AE-SEC-13** A routine MUST be given nothing but the read-write API bridge
(PA-BR-08, -09): no access to the network, files, processes, or functions of
the daemon, and to the services only through the operations the catalogue
documents (PA-BR-02).
*Reason: whatever is not handed in cannot be misused. The bridge carries the
service key, so the routine must not choose the request; and what it may
change is what the managers chose to document as `write`.*

**AE-SEC-14** Stored routine code MUST match its recorded checksum before it
runs, and the routine MUST have passed validation (AE-GEN-14). In validation,
writes MUST change nothing (AE-GEN-10).
*Reason: code changed in the database after it was validated must not run.
Validation runs code nobody has reviewed, so it must not reach real data.*

## 6. Known deviations

None known.

## 7. Open questions

None open.
