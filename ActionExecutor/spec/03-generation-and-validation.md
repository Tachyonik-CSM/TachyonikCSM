# ActionExecutor — 3. Routine generation and validation

Status: **Accepted** · Area code: `GEN`

How an execution rule becomes a routine that may run: when ActionExecutor
generates one, which AI it uses and what it gives it, how the result is
checked, and how it is stored and loaded. What a routine must look like is in
[4. Interfaces](04-interfaces.md#2-the-routine). What protects the daemon and
the user's data from the code is in
[5. Security and containment](05-security-and-containment.md).

## 1. When a routine is generated

**AE-GEN-01** ActionExecutor MUST generate a routine for a rule when, and
only when, AIManager announces a change to a rule that carries a pending
generation request.
*Reason: a generation costs an AI call and replaces nothing on its own
(AE-GEN-13). It is an administrator's decision, made with *Generate* in the
Execution Rule dialog — not a side effect of saving a rule or of a rule having
no routine. The rule's last execution is announced as a message of its own,
so reporting a run does not regenerate the rule.*

**AE-GEN-02** Once a generation request has been handled, whatever its
outcome, ActionExecutor MUST clear it in AIManager, with the reason when it
failed. When ActionExecutor first loads its rules, a request made before it
started that is still standing MUST be cleared with the reason that
ActionExecutor was restarted before it could handle it. A request made after
the start MUST NOT be cleared this way.
*Reason: a request left standing would be generated again on every change to
the rule, in a loop. The reason belongs in the rule dialog, not only in this
module's log. A request made before the start was cut off by a stop — an AI
call is not waited for (AE-OPS-09) — or made while the daemon was not
running, and no announcement will come for it any more. The first load is
later than the start when AIManager could not be reached then (AE-OPS-08); by
that time a new request may be being handled.*

**AE-GEN-03** A rule without a rule prompt MUST be generated from the rule
alone.
*Reason: the rule prompt is optional advice, for rules that use variables.
Refusing without it made the Generate button appear to do nothing.*

## 2. The AI and what it is given

**AE-GEN-04** The AI MUST be chosen when the generation starts, by asking
AIManager: the AI set on the rule if there is one, otherwise the module's
current default; and the module's current system prompt. Only when AIManager
cannot be asked MAY the AI and system prompt loaded last be used.
*Reason: a missed change notification must not leave the module generating
with an AI that is no longer configured. Implemented in TachyonikLib's
`aipick`, shared with the other generating modules.*

**AE-GEN-05** Every log line about a generation, and every generation error,
MUST name the AI it used and why that one: set on the rule, module default,
or loaded last.
*Reason: a refused request must say which account refused it.*

**AE-GEN-06** Generation MUST be refused, with a message saying where to set
it, when the system prompt is empty.
*Reason: the system prompt documents the routine contract and where the API
catalogue goes (AE-GEN-16). Code generated without it would be written
against nothing. It is checked before the placeholder (AE-GEN-19), so that the
message names the fault there is.*

**AE-GEN-07** The AI MUST be given the system prompt with the catalogue
(AE-GEN-16), and the rule as AIManager holds it: its id, title and rule
prompt, with its bookkeeping (assigned AI, active routine, request and change
times). Nothing about any user.
*Reason: this is all a routine needs to be written. No user data goes to the
AI (AE-SEC-09).*

**AE-GEN-08** The answer MUST be cleaned before it is checked: a Markdown code
fence around it removed, typographic quotation marks replaced by ASCII ones.
A header naming the rule's id and title MUST be put in front.
*Reason: models wrap code in fences and reach for smart quotes; both are
syntax errors to the engine. The header tells a reader of the stored routine
what it is for. The cleaning is TachyonikLib's `aicode`.*

## 3. Validation

A generated routine is checked in this order. The first check that fails ends
the generation, and the routine is stored as `failed` (AE-GEN-12).

**AE-GEN-09** The routine MUST compile and load within the load budget
(AE-SEC-10), MUST declare `var routineContract = 2;` — failing otherwise with
"the routine must begin with var routineContract = 2;" — MUST have the shape
of AE-IF-01, and MUST declare the rule's id and no other.
*Reason: a routine without the declaration would never be run (AE-GEN-17),
so storing it as passed would be storing a rule that does nothing. A model
that invents or renumbers rules would otherwise have its output stored
against the wrong rule.*

**AE-GEN-10** The routine MUST be run once in every mock scenario (PA-VAL-01),
in a fresh JavaScript engine each time, with the bridge answering from the
mock answers of the catalogue's API documents for a registered user, and
with what it calls recorded (PA-VAL-02). Writes MUST change nothing. The
routine MUST fail when, in any scenario, it calls an operation it may not,
passes an argument the operation does not have, reads a field the answer's
schema does not have, or reads a name `api` does not have (PA-BR-11) — each
of which MUST be named. A routine that fails while no catalogue is loaded
MUST fail with that reason.
*Reason: a call or field the documents do not have is a typo or an
invention, which would fail the first real run after it changed something.
Each scenario in a fresh engine, so that a global one run sets does not
colour the next.*

**AE-GEN-11** What the routine returns, and whether it throws, in a scenario
MUST be recorded in the log, and MUST NOT fail the routine.
*Reason: an execution routine is a procedure, not a condition. Against mock
answers it may well end in an error — a tool that is not there, a host list
that is empty — which says nothing about whether it is right for the real
data. What the scenarios can check is that it uses the platform API as
documented.*

## 4. Storing and loading

**AE-GEN-12** Every generated routine that reached validation MUST be stored
in AIManager, passed or failed, with: the code, the rule's id, the type
`ActionExecutor`, a version from the time of generation, the model, the
SHA-256 of the code, the time, the status and a log. One that was run against
the mock scenarios MUST also be stored with the catalogue fingerprint and the
operations it called (PA-RT-04). The log MUST hold the validation errors, what
each scenario returned, and the operations called.
*Reason: a failed routine must be inspectable in the rule dialog, and a
passed one must say what it does to the platform without being run.*

**AE-GEN-13** A routine MUST become the rule's active routine only when it
passed and the request asked for it (the dialog's "Make new routine the
active routine", checked by default), or when an administrator picks it. A
failed routine MUST NOT replace the active one.
*Reason: an administrator may want to look at a new routine before it runs
on users' data. A failed one would replace working help with none.*
ActionExecutor makes a passed routine active by naming it when it clears the
request (AE-GEN-02); AIManager then announces the rule change, and the
routine is loaded from there (AE-GEN-14).

**AE-GEN-14** ActionExecutor MUST run a rule's active routine only if
AIManager holds it with status `passed` and a checksum, the code matches that
checksum, and it loads. Otherwise the rule MUST run no routine — not the one
it ran before — and the routine MUST be held back with the reason, which is
logged and given to every run asked of the rule (AE-RUN-05, -10).
*Reason: AE-PUR-05. What runs must be what AIManager names as active:
keeping the previous routine when the newly activated one would not load
meant an older routine went on running under a rule that no longer named
it. The checksum is depth, not a boundary — whoever can write the routine row
has the database — but a checksum that is recorded and never read is
decoration.*

**AE-GEN-15** The rules and their active routines MUST be loaded at startup,
again after every reconnect to AIManager, after a feed import together with
the module's AI setting, and after a catalogue change. A changed rule MUST
reload that rule only. A deleted rule MUST stop running when its deletion is
announced.
*Reason: a running daemon must pick up new and changed rules without a
restart. A connection that was down has missed the changes announced
meanwhile, and a feed import can replace any number of rules and routines in
one go. Reloading every rule on each single edit fetched every active routine
again.*

### The platform API

**AE-GEN-16** ActionExecutor MUST replace `{{API_CATALOGUE}}` in the module's
system prompt, at generation, with the read and write operations of the
current API catalogue (PA-RT-05), and MUST refuse to generate while no
catalogue is loaded.
*Reason: the catalogue is the description of the data and of what may be
changed, kept by its owners. A routine needs the write operations to do
anything.*

**AE-GEN-17** An active routine that does not declare
`var routineContract = 2;` predates the platform API and MUST NOT run:
wherever it is loaded (startup, a rule change, a feed import, a catalogue
change) it MUST be held back with "execution rule N: routine M predates the
platform API, which this version no longer runs — generate the rule anew".
*Reason: it was written for the hand-written `api` object this module no
longer has (PA-BR-09, PA-MIG-02). Run against the bridge it would throw at
its first call, or, worse, after it had already changed something.*

**AE-GEN-18** An active routine that calls an operation the catalogue does
not offer MUST be held back, logged and its runs refused, naming the
operations; it MUST run again once the catalogue offers them. One that calls a
deprecated operation MUST run and be logged.
*Reason: PA-RT-06 — a routine must fail visibly when its foundation goes,
not halfway through a run.*

**AE-GEN-19** A system prompt that is not empty but does not contain
`{{API_CATALOGUE}}` predates the platform API: generation MUST be refused
before the AI is asked, logged as an error saying that the system prompt
must be replaced with `prompts/actionexecutor.txt`, and the request cleared
with that reason (AE-GEN-02). Nothing is stored.
*Reason: such a prompt asks for routines on an `api` object that no longer
exists, which would fail validation (AE-GEN-09) after an AI call was spent on
them. Applying the new prompt is the operator's step.*

## 5. Known deviations

None known.

## 6. Open questions

None open.
