# SourceImporter — 3. Routine generation and validation

Status: **Accepted** · Area code: `GEN`

How an import rule becomes a routine: when one is generated, with which AI
and what it is given, how the result is validated, and how it is stored and
made the one that runs. The contract a routine must meet is in
[4. Interfaces](04-interfaces.md#2-the-routine).

## 1. When a routine is generated

**SI-GEN-01** SourceImporter MUST generate a routine for a rule when AIManager
announces a change to a rule that carries a pending generation request.
SourceImporter MUST NOT generate a routine otherwise — in particular not at
startup for a rule without one (decided 2026-11-30, GEN question 1).
*Reason: a generation costs an AI call and replaces nothing on its own
(SI-GEN-15). It is an administrator's decision, made in the rule dialog — not
a side effect of saving a rule. As SA-GEN-01 and AG-GEN-01. A feed brings rules
with their routines; a rule without one is shown so in the rule dialog, and a
request generates it. The startup generation it replaces used a routine the
administrator had not been asked about, which AIManager did not name as
active, called the AI for a rule at every restart while its generation kept
failing, and held back the heartbeat and the first import pass meanwhile (as
SA-GEN-02, withdrawn).*

**SI-GEN-02** Once a generation request has been handled, whatever its
outcome, SourceImporter MUST clear it in AIManager, with the reason when it
failed. When SourceImporter first loads its rules, a request made before it
started that is still standing MUST be cleared with the reason that
SourceImporter was restarted before it could handle it. A request made after
the start MUST NOT be cleared this way.
*Reason: a request left standing would be generated again on every change to
the rule, in a loop, and the rule dialog would show "generating" for good. The
reason belongs in the rule dialog, not only in this module's log. A request
made before the start was cut off by a stop — an AI call is not waited for
(SI-OPS-09) — or made while the daemon was not running, and no announcement
will come for it any more. As SA-GEN-03.*

**SI-GEN-03** A rule without a rule prompt MUST be generated from the rule
alone.
*Reason: the rule prompt is optional advice. Refusing without it made the
Generate button appear to do nothing. As SA-GEN-04.*

## 2. The AI and what it is given

**SI-GEN-04** The AI MUST be chosen when the generation starts, by asking
AIManager: the AI set on the rule if there is one, otherwise the module's
current default; and the module's current system prompt. Only when AIManager
cannot be asked MAY the AI and system prompt loaded last be used.
*Reason: a missed change notification must not leave the module generating
with an AI that is no longer configured. Implemented in TachyonikLib's
`aipick`. As SA-GEN-05.*

**SI-GEN-05** Every log line about a generation, and every generation error,
MUST name the AI it used and why that one: set on the rule, module default,
or loaded last.
*Reason: a refused request must say which account refused it. As SA-GEN-06.*

**SI-GEN-06** Generation MUST be refused, with a message saying where to set
it (Settings → SourceImporter → System Prompt), when the system prompt is
empty.
*Reason: the system prompt documents the routine contract and the import
context. Code generated without it would be written against nothing. As
SA-GEN-07.*

**SI-GEN-07** The system prompt MUST contain the placeholder
`{{OUTPUT_SCHEMA}}`, and it MUST be replaced with the record schemas
(SI-IF-06) before the AI is asked: the return object, and per kind each field
with its type, whether it is required, and AssetManager's description. A
prompt without the placeholder MUST be refused before the AI is asked, with
a message saying to replace it with the current SourceImporter prompt. While
the record schemas are not loaded, a generation MUST be refused with a
message naming the placeholder.
*Reason: what a record may contain is AssetManager's document, written once
(SI-IF-05). A prompt without the placeholder predates it and describes the
records by hand, which drifts from AssetManager. Generating without the
schemas would write a routine against a description that is not there.
Imports do not wait for the schemas (SI-IMP-12).*

**SI-GEN-08** The AI MUST be given the system prompt and the rule's type,
version, description and rule prompt. Nothing else — in particular no source
and no content.
*Reason: this is all a routine needs to be written. No user data goes to the
AI (SI-SEC-06).*

**SI-GEN-09** The answer MUST be cleaned before it is checked: a Markdown code
fence around it removed, typographic quotation marks replaced by ASCII ones.
A header naming the rule's id, type, version and description MUST be put in
front.
*Reason: models wrap code in fences and reach for smart quotes; both are
syntax errors to the engine. The header tells a reader of the stored routine
what it is for. The cleaning is TachyonikLib's `aicode`. As SA-GEN-09.*

## 3. Validation

A generated routine is checked in this order. The first check that fails ends
the generation, and the routine is stored as `failed` (SI-GEN-14).

**SI-GEN-10** The routine MUST load and define `importFunction` as a function
(SI-IF-01).
*Reason: a routine that does not load imports nothing, wherever it runs.*

**SI-GEN-11** `importFunction` MUST be run against every mock context
(SI-IF-08), and the routine MUST fail when, for any of them, it throws,
overruns its budget, returns nothing or something other than an object, or
returns an object without `assets`, `vulnerabilities` and `detections`. Each
failure MUST be named with the mock context.
*Reason: a routine that throws on a file it was not written for — an empty
one, a table — would fail the imports of every such file. The three arrays
are what an import reads; a routine that leaves one out has misread the
contract.*

**SI-GEN-12** When the record schemas are loaded, the records a routine
returns for each mock context MUST fit them (types, required fields, allowed
values), and each kind that does not MUST be one failure, naming how many
records do not fit and the first three with record index and field.
*Reason: a routine whose records AssetManager would refuse imports nothing,
and the validation log is where the administrator sees why. Checked here, not
at import (SI-IMP-12), because a new routine has no imports to lose.*

**SI-GEN-13** Each mock context MUST be run in a fresh JavaScript engine, as
the import of a source is (SI-SEC-10).
*Reason: a global set in one context would otherwise colour the next, and the
validation would be judging that.*

## 4. Storing and activating

**SI-GEN-14** Every generated routine MUST be stored in AIManager, passed or
failed, with: the code, the rule's id, the module (`SourceImporter`), a
version from the time of generation, the model, the SHA-256 of the code, the
time, the status, and a log holding the validation errors.
*Reason: a failed routine must be inspectable in the rule dialog. As
SA-GEN-13.*

**SI-GEN-15** A routine MUST become the rule's active routine only when it
passed and the request asked for it, or when an administrator picks it. A
failed routine MUST NOT replace the active one. A passed routine that was not
asked to become active MUST be stored and MUST NOT run until it is picked;
the active one stays in use.
*Reason: an administrator may want to test a new routine (SI-IMP-15) before it
reads every user's files. A failed one would replace a working import with
none.* SourceImporter makes a passed routine active by naming it when it
clears the request (SI-GEN-02); AIManager then announces the rule change, and
the routine is loaded from there (SI-GEN-17). A new active routine applies to
the next imports; the sources already imported are imported again only when
the rule's version changes (SI-IMP-04).

**SI-GEN-16** SourceImporter MUST run a rule's active routine only if AIManager
holds it with status `passed` and a checksum, and the code matches that
checksum. Otherwise the rule MUST run no routine, and this MUST be logged.
*Reason: SI-PUR-06. The checksum is depth, not a boundary — whoever can write
the routine row has the database — but a checksum that is recorded and never
read is decoration. As SA-GEN-15.*

**SI-GEN-17** The rules and their active routines MUST be loaded at startup,
the changed rule reloaded on every rule change, and all of them reloaded
after a feed import and after every reconnect to AIManager, together with the
module's AI setting. A load that fails MUST be tried again every 30 seconds
until one succeeds. A deleted rule MUST stop running when its deletion is
announced.
*Reason: a running daemon must pick up new and changed rules without a
restart. A feed import can replace any number of rules and routines in one
go, and a connection that was down has missed the changes announced
meanwhile. As SA-GEN-16.*

## 5. Known deviations

None known.

## 6. Open questions

None open.
