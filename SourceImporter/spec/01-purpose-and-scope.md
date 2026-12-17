# SourceImporter — 1. Purpose and scope

Status: **Accepted** · Area code: `PUR`

## 1. Purpose

SourceImporter reads **what a source says**: the hosts, vulnerabilities,
detections and scan coverage in a file whose format SourceAnalyser has
identified, and creates them as records in AssetManager for the source's
owner.

Which formats can be read is not written into SourceImporter. An
administrator describes, as an **import rule**, what to take from a source
type in plain language. An AI turns that description into a small JavaScript
**routine**, and SourceImporter runs the routine over each source of that type
and hands what it returns to AssetManager. Supporting a new format means
writing a new rule, not changing this module.

## 2. Terms

Used in this sense throughout the SourceImporter specifications. They move to
the shared glossary once it exists.

| Term | Meaning |
|---|---|
| **Source** | A resource held by ResourceManager: an uploaded file, a URL's content or a tool's result, with its owner, type, status, import notes and importer version. |
| **Source type** | The format SourceAnalyser recognised a source as (`OpenVAS Report`, `Nessus XML`). It decides which import rule reads the source. |
| **Import rule** | An administrator's description of how to read one source type: the type, a version, a description, an optional rule prompt and optionally the AI to generate with. Held by AIManager. |
| **Rule prompt** | Optional advice to the AI on how to write the routine for a rule. |
| **Routine** | The JavaScript generated from a rule. Held by AIManager with its version, model, checksum, status (`passed` or `failed`) and validation log. |
| **Active routine** | The routine of a rule that runs. A rule has at most one. |
| **Import context** (`ctx`) | What a routine is given about one source: its text, file name, type, reference, media type, file date and a parsed view of the content (SI-IF-03). |
| **Record** | One asset, vulnerability, detection or scan coverage row a routine returns. What each may contain is AssetManager's API document. |
| **Record schemas** | The schemas of the records, read from AssetManager's document in the platform API catalogue (SI-IF-06). |
| **Importer version** | The version of the import rule a source was imported with, as `AI-<type>-v<rule version>`, stamped on the source. Not the version of the SourceImporter build (SI-OPS-12). |
| **Re-import** | Importing a source again because its rule's version changed, and removing what the new run no longer produces. |
| **Revisit** | Trying again, after the rules changed, the sources left `No import routine` or `Import failed`. |
| **Test source** | A transient source the WebUI creates to try one routine against a real file. It names the routine (`testRoutineId`) and the module that runs it (`testModule`). |
| **Mock context** | One of SourceImporter's fixed import contexts, against which a newly generated routine is tried before it may be used. |

## 3. Responsibilities

**SI-PUR-01** SourceImporter MUST import every source SourceAnalyser has
identified (status `Analysed`), of every user, with the active routine of the
import rule for its type, and write the outcome back to ResourceManager.
*Reason: a recognised file whose content never reaches AssetManager is a file
the user uploaded for nothing.*

**SI-PUR-02** SourceImporter MUST import a source again when the version of
its import rule has changed since it was imported, and remove the records of
the source that the new run no longer produces.
*Reason: a rule is changed to read its format better. The files already
imported must show what the better routine reads, and nothing of what the old
one read wrongly.*

**SI-PUR-03** SourceImporter MUST try again, after the rules changed, the
sources it could not import: those without a routine for their type, and the
failed imports of a type whose rule changed.
*Reason: a rule or a routine that exists now may read them, without the user
uploading them again.*

**SI-PUR-04** SourceImporter MUST run a single routine against a test source
when asked to, and report what it would create, without creating anything.
*Reason: an administrator must be able to try a routine — also one that is not
active yet — against a real file, document text extraction included, before it reads
every user's files.*

**SI-PUR-05** SourceImporter MUST generate a routine for a rule when an
administrator asks for it, with the AI AIManager assigns, validate the result,
and store it in AIManager with its outcome.
*Reason: turning a description into code is the step that needs an AI.
Everything after it is plain code.*

**SI-PUR-06** SourceImporter MUST NOT run a routine that has not passed
validation, or whose stored code differs from the code that was validated.
The one exception is the routine a test source names (SI-IMP-15).
*Reason: routine code is written by a model, and its records end up in every
user's asset list. The validation and the checksum are what make it
trustworthy enough. A test runs on purpose, against one file, with nothing
created.*

**SI-PUR-07** SourceImporter MUST keep importing with the active routines
when no AI is configured or the AI cannot be reached.
*Reason: the AI is needed only to generate a routine. Running one is plain
JavaScript, and an AI outage must not stop uploads from being imported.*

## 4. Non-goals

**SI-PUR-08** SourceImporter MUST NOT serve an HTTP API.
*Reason: it is an event-driven daemon. Work a user asks for synchronously goes
through a manager that has an API (project rule, see CLAUDE.md). A routine
test is asked for through ResourceManager, as a test source.*

**SI-PUR-09** SourceImporter MUST NOT store anything itself: no database, no
files other than its log.
*Reason: the sources belong to ResourceManager, the rules and routines to
AIManager, the records to AssetManager. Holding a copy would be a second truth
that drifts.*

**SI-PUR-10** SourceImporter MUST NOT decide what a source is. It MUST NOT
change a source's type, only its status, import notes and importer version.
*Reason: identifying a source is SourceAnalyser's job (SA-PUR-01). The file,
its name and its owner are the user's.*

**SI-PUR-11** SourceImporter MUST NOT decide what a record means, whether two
records are the same thing, or which records a user may have. It creates them
through AssetManager's API, and AssetManager decides on each.
*Reason: deduplication, owners, limits and what a finding is are AssetManager's
model (AM-PUR, AM-DATA). A second set of rules here would disagree with it.*

**SI-PUR-12** SourceImporter MUST NOT read a format outside the routines: no
format, field or file layout is written in its code. The parsed views of
XML, JSON and CSV (SI-IF-04) are handed to the routines, not used to decide.
*Reason: formats are authored as rules so that an administrator can add one
without a release.*

**SI-PUR-13** SourceImporter MUST NOT manage rules, AI assignments or system
prompts. It reads them, and writes back only generated routines, the outcome
of a generation request, and — when the request asked for it — the rule's
active routine.
*Reason: they are authored in the WebUI and held by AIManager.*

**SI-PUR-14** SourceImporter MUST NOT send a source's content, or anything
from it, to an AI.
*Reason: generation needs only the rule. A source describes an organisation's
systems and weaknesses, and the AI may be an external provider. See
SI-SEC-06.*

## 5. Place among the services

```
Upload / URL / tool result → ResourceManager → SourceAnalyser → SourceImporter → AssetManager
                                                 (identifies)     (imports)
```

SourceImporter is called by nobody: it has no API. It goes through the source
list every few seconds, learns of rule changes from AIManager's WebSocket, and
acts by calling the managers.

### What wakes SourceImporter

| Service | How | For |
|---|---|---|
| **ResourceManager** | WebSocket: a source created or updated with status `Analysed` (SI-IF-13); and a sweep of the whole list at startup, on every reconnect, after a rule change and every `sweep_interval_seconds` (SI-IMP-21) | the sources to import, re-import and test |
| **AIManager** | WebSocket: import rule created, changed or deleted; a feed imported; the module's AI setting changed; the API catalogue updated | the rules, routines, generation requests, the AI to generate with, the record schemas |

### Whom SourceImporter calls

| Service | For | Direction |
|---|---|---|
| **ResourceManager** | the sources of every user, and a source's file | reads |
| | a source's status, import notes and importer version | writes |
| **AssetManager** | assets, vulnerabilities, detections, scan coverage of a source; removing what a re-import left stale | writes |
| **AIManager** | import rules, routines, the module's AI setting and system prompt, AI entries, the platform API catalogue | reads |
| | generated routines; the outcome of a generation request and the routine to activate | writes |
| **SystemManager** | audit events about imported sources; liveness heartbeat | sends |
| **The assigned AI** | the routine for a rule | sends the rule, receives code |

SourceImporter contacts nothing else.

## 6. Where the details are

| Topic | Specification |
|---|---|
| Which sources are imported, running the routine, creating the records, what is written back, re-imports, revisits, test sources, audit events | [2. Importing sources](02-importing.md) |
| Generation requests, choosing the AI, what the AI is given, validation, storing and activating routines | [3. Routine generation and validation](03-generation-and-validation.md) |
| The routine contract, the import context, the result and its schemas, messages consumed, calls made | [4. Interfaces](04-interfaces.md) |
| Service keys, whose data a routine sees and whose records it creates, containment of generated code, what reaches the AI and the log | [5. Security and containment](05-security-and-containment.md) |
| Configuration, startup, shutdown, version, liveness, logging | [6. Operation](06-operation.md) |

## 7. Open questions

None open.
