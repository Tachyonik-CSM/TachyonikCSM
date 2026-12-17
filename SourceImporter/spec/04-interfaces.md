# SourceImporter — 4. Interfaces

Status: **Accepted** · Area code: `IF`

What a routine must look like, what it is given and what it returns, where
the schemas of its records come from, which messages SourceImporter reacts
to, and which calls it makes.

## 1. Where the routine contract is written down

The contract below is what the module's system prompt (Settings →
SourceImporter → System Prompt, extracted to `prompts/sourceimporter.txt`)
describes to the AI; the records' fields are filled in from AssetManager's
document (SI-GEN-07). A change to the contract is made here, in the code and
in the system prompt together; applying the prompt is the operator's step.

## 2. The routine

**SI-IF-01** A routine MUST be ES5.1 JavaScript that defines a global function
`importFunction(ctx)`, which returns the result (SI-IF-05) for the source it is
given. A routine whose top-level code throws or overruns its budget, that
defines no `importFunction`, or whose `importFunction` is not a function, MUST
fail to load, naming what is wrong.
*Reason: the engine (goja) runs ES5.1. A routine of another shape would load
and import nothing, without a word.*

**SI-IF-02** A routine MAY define helper functions and variables at top
level. They MUST NOT carry anything from one source to the next (SI-SEC-10).
*Reason: helpers keep a routine readable. Each source gets a fresh engine, so
a global cannot hold state.*

## 3. The import context

**SI-IF-03** `importFunction()` MUST be given one object with:

| Member | Meaning |
|---|---|
| `fileContent` | the source's text (SI-IMP-10): the whole file, the extracted text of a PDF, Word or Excel file (SI-IMP-10), empty for one without readable text |
| `fileName` | the file's original name as ResourceManager sends it with the file, or `source_<id>` when it sends none |
| `sourceType` | the source's type |
| `sourceRef` | the source's name and id, `<name> (ID: <id>)`; for a test source `<name> (test)` |
| `mimeType` | the detected media type, e.g. `application/pdf`, `text/xml; charset=utf-8` |
| `fileDate` | when the file was received (the source's creation time), RFC 3339 in UTC, or empty when ResourceManager does not say |
| `xml`, `json`, `csv` | a parsed view of the content (SI-IF-04); the other two are `null` |

Nothing else.
*Reason: this is what reading a file needs. The owner and every other field of
the source stay out, so a routine cannot decide by whose file it is
(SI-SEC-04). `fileDate` dates what the file states no date for, such as a
scan coverage table's verification.*

**SI-IF-04** Exactly one of `ctx.xml`, `ctx.json`, `ctx.csv` MUST be set, chosen
by the content, never by the file name, in this order:
- `xml`, when the content is well-formed XML: the document, with `find(xpath)`,
  `findOne(xpath)`, `children()`, `attr(name)`, `text()`, `innerText()`,
  `name` and `localName`; `//x` searches the whole document;
- `json`, when it is JSON: the parsed value;
- `csv` otherwise, when there is any content: `rows`, the `delimiter`
  detected (`,`, tab or `;`), and `asRecords()`, the rows after the first as
  objects keyed by the first.

Content that looks like XML or JSON but cannot be parsed leaves all three
`null`.
*Reason: parsing in Go is faster and safer than a parser written by a model,
and an XPath query reads a report in one line. Extensions lie, so the content
decides. A routine can always fall back to `ctx.fileContent`.*

## 4. The result

**SI-IF-05** `importFunction()` returns an object with:

| Member | Records |
|---|---|
| `assets` | the hosts the file names: `name`, `type`, `lastSeen`, and optionally `scanCoverageVerifiedAt` and `scanCoverageIntervalDays` |
| `vulnerabilities` | the vulnerabilities found: `name`, `host`, `port`, `severity`, `lastSeen` |
| `detections` | what was detected on a host: `name`, `host`, `port`, `lastSeen` |
| `scanCoverage` (optional) | the rows of a scan coverage table (SI-IF-07) |

A member that is missing, `null` or not an array MUST be read as none. An
entry that is not an object MUST be skipped. A field that is missing MUST be
read as empty (`0` for a number), and a number given as a string MUST be read
as the number.
*Reason: the routine returns what the file says; the source, the owner and
the source label are added by SourceImporter (SI-IMP-11), and what a record
means is AssetManager's to decide (SI-PUR-11). Reading leniently keeps an
import of a routine that passed before the schemas existed (SI-IMP-12); the
schemas, not the reading, say what is wrong.*

**SI-IF-06** What each record may contain MUST be taken from AssetManager's API
document as the platform API catalogue in AIManager holds it, not written in
this module: a record's schema is the request body of the AssetManager
operation it is created with (`POST /api/assets`, `/api/vulnerabilities`,
`/api/detections`; for a scan coverage row one entry of
`POST /api/assets/scan-coverage`), less the fields SourceImporter sets itself
(`sourceId`, `sourceLabel`, `userId`) and the deprecated ones. The document
MUST be read at startup, on `API_CATALOGUE_UPDATED`, and on every reconnect to
AIManager. When it cannot be read, the schemas read before MUST stay in use.
*Reason: a field AssetManager adds or renames must reach the routines without
a change here. The schemas are used for the system prompt (SI-GEN-07), the
validation (SI-GEN-12), the import log (SI-IMP-12) and the test summary
(SI-IMP-16).*

**SI-IF-07** A scan coverage row is `{target, scanCoverageIntervalDays,
scanCoverageVerifiedAt}`: a target as the file states it — an address, a CIDR
network, an address range or a hostname — scanned on a schedule every so many
days, verified at the given time. The rows MUST be sent to AssetManager as one
table (SI-IMP-11), which matches them against the owner's host assets.
*Reason: a routine cannot see the owner's assets, and a network covers
whichever of them fall inside it. None of it is a sighting of a host.*

## 5. Mock contexts

**SI-IF-08** SourceImporter MUST validate a routine against at least these
mock contexts (SI-GEN-11):
1. an XML report with three results on two hosts, with ports, names,
   severities and dates;
2. an empty file;
3. a pipe-separated scan coverage table (`target|scan-interval`) with an
   address, a network, a range and a hostname.

Each carries a file name, the type `Test Report`, a source reference and a
file date.
*Reason: a routine is written for one format but will be run on files that
are not quite it. These cover the common report shape, a file with nothing in
it, and a table, which is what a routine meets most often besides its own
format.*

## 6. The importer version

**SI-IF-09** The importer version stamped on a source MUST be
`AI-<rule type>-v<rule version>`, from the rule that imported it.
*Reason: it is what SI-IMP-04 compares to decide on a re-import. It names the
rule's version, not the routine's or the build's (SI-OPS-12).*

## 7. Messages SourceImporter reacts to

Over the `/ws` endpoint AIManager offers internal services, authenticated
with the internal service key (SI-SEC-01). The connections are TachyonikLib's
`aimwatcher` and SourceImporter's own rule watcher.

**SI-IF-10** From **AIManager**:

| Message | Payload | SourceImporter |
|---|---|---|
| `IMPORT_RULE_CREATED`, `IMPORT_RULE_UPDATED` | `{"id"}` | reloads that rule and its active routine, handles a pending generation request (SI-GEN-01), revisits as SI-IMP-03 |
| `IMPORT_RULE_DELETED` | `{"id"}` | stops running the rule, revisits sources in `No import routine` |
| `FEED_IMPORTED` | none | reloads all rules, routines and the AI setting, revisits as SI-IMP-03 |
| `MODULE_AI_SETTING_UPDATED` for `sourceimporter` | `{"moduleName"}` | reads the AI and system prompt again |
| `API_CATALOGUE_UPDATED` | none | reads AssetManager's document again (SI-IF-06) |

A rule's messages MUST be debounced per rule (5 seconds), so that a burst of
saves is handled once.
*Reason: the rule dialog saves a rule in several steps; each would otherwise
reload it, and with a pending request generate it more than once. As
SA-IF-07.*

**SI-IF-11** A (re)connect to AIManager MUST be handled as a feed import and a
catalogue update together.
*Reason: SI-GEN-17, SI-IF-06: the connection may have missed any change.*

**SI-IF-13** From **ResourceManager**:

| Message | Payload | SourceImporter |
|---|---|---|
| `SOURCE_CREATED`, `SOURCE_UPDATED` with `status` `Analysed` | the source | queues it (SI-IMP-22) |
| `SOURCE_CREATED`, `SOURCE_UPDATED` with any other status | the source | nothing |

A (re)connect MUST start a sweep (SI-IMP-21).
*Reason: `Analysed` is what a source waiting for SourceImporter has, whoever
set it: SourceAnalyser's result, the Re-import button, a routine test source
for SourceImporter. Its own statuses and outcomes come back as
`SOURCE_UPDATED` with another status, so writing them causes no loop. As
SA-IF-10.*

**SI-IF-12** A message of any other type, or one whose payload cannot be read,
MUST be ignored.
*Reason: the managers broadcast many types to all internal listeners; a new
one must not disturb this daemon.*

## 8. Calls SourceImporter makes

All with the internal service key of the service called (SI-SEC-01).

| Service | Call | For |
|---|---|---|
| ResourceManager | `GET /api/sources`, naming no user | every user's sources, test sources included: the sweep (SI-IMP-21) |
| | `/ws` | sources announced as waiting (SI-IF-13) |
| | `GET /api/sources/{id}` | a queued source read again (SI-IMP-22) |
| | `GET /api/sources/{id}/file` | the file, with its original name in `X-Original-Filename` (SI-IMP-09) |
| | `PATCH /api/sources/{id}` with `sourceType` (unchanged), `status`, and `importNotes` and `importerVersion` where SI-IMP says | the status and outcome (SI-IMP-07, -13, -14, -16, -17) |
| | `PUT /api/internal/sources/{id}/test-result` | the records of a test that asks for them (SI-IMP-16) |
| AssetManager | `POST /api/assets`, `/api/vulnerabilities`, `/api/detections` with `sourceId`, `sourceLabel` and `userId` | the records (SI-IMP-11) |
| | `POST /api/assets/scan-coverage` | a scan coverage table (SI-IF-07) |
| | `DELETE /api/assets/stale`, `/api/vulnerabilities/stale`, `/api/detections/stale` with `source` (`<name> (ID: <id>)`, matched by the id, AM-API-06) and `modifiedBefore` | what a re-import left stale (SI-IMP-14) |
| AIManager | `GET /api/internal/import-rules` (without temporary rules), `/import-rules/{id}` (with `temporary`, SI-IMP-23), `/routines/{id}`, `/module-ai-settings/sourceimporter`, `/ais/{id}`, `/ais/by-name/{name}`, `/api-catalogue` | rules, routines, the AI and system prompt, the record schemas |
| | `POST /api/internal/routines` | store a routine (SI-GEN-14) |
| | `PATCH /api/internal/import-rules/{id}` with `clearGenerateRequest`, `generateError` and, to activate, `activeRoutine` | clear a generation request (SI-GEN-02, SI-GEN-15) |
| SystemManager | `POST /api/internal/audit-events` | audit events (SI-IMP-19) |
| | heartbeat (TachyonikLib `heartbeat`) | liveness (SI-OPS-10) |
| The assigned AI | its chat call (TachyonikLib `aiclient`) | a routine (SI-GEN-08) |

## 9. Known deviations

None known.

## 10. Open questions

None open.
