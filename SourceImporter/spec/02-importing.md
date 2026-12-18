# SourceImporter — 2. Importing sources

Status: **Accepted** · Area code: `IMP`

Which sources SourceImporter imports and when, how a source's file becomes the
records in AssetManager, what is written back, how a source is imported again,
and how a test source is handled. What a routine is given and must return is
in [4. Interfaces](04-interfaces.md#2-the-routine).

## 1. Which sources, and when

**SI-IMP-01** SourceImporter MUST import a source when ResourceManager
announces it with status `Analysed` (`SOURCE_CREATED`, `SOURCE_UPDATED`,
SI-IF-13), and the sources a sweep finds (SI-IMP-21): those waiting
(SI-IMP-02), those due for a revisit (SI-IMP-03), those left half way
(SI-IMP-20), and those due for a re-import (SI-IMP-04).
*Reason: a new file must be imported when SourceAnalyser has identified it,
not on the next round; and listing every user's sources every few seconds,
twice, costs with all sources, not with new ones (decided 2026-12-10, IMP
question 1; as SA-ANA-01). The sweep is the safety net for what no message
brings.*

**SI-IMP-02** A source whose status is `Analysed` MUST be imported.
*Reason: `Analysed` is the status SourceAnalyser leaves an identified source
in (SA-ANA-14). A source of type `Unsupported` is selected too, and ends in
`No import routine` (SI-IMP-06), which is where SourceAnalyser looks for it
again after its rules change (SA-ANA-04).*

**SI-IMP-03** After an import rule was created, changed or deleted, the next
sweep MUST import again, once, every source in `No import routine`, and every
source in `Import failed` of the changed rule's type, and MUST re-import
again (SI-IMP-14), once, every source in `Re-import failed` of that type.
After the rules were loaded again in full — at a reconnect to AIManager,
after a feed import, or when a load that failed is retried (SI-GEN-17) — the
next sweep MUST import again, once, every source in `No import routine` and
every source in `Import failed`, and re-import again every source in
`Re-import failed`. A source in `Re-import failed` whose type has no active
routine loaded is left as it is.
*Reason: SI-PUR-03. A rule that now exists may match a source that had none,
and a routine generated or fixed since may import what failed. A failed import
of another type would fail the same way, so only its own rule's change
revisits it — unless every rule may have changed. Once: an ordinary sweep must
not import every terminal source again. A failed re-import is re-imported,
not imported: its records of the last good import are still there, and only a
successful re-import may remove what it no longer produces (decided
2026-12-10, IMP question 3; before, `Re-import failed` was final).*

**SI-IMP-04** A source in `Imported` MUST be imported again (SI-IMP-14) when
the import rule of its type has an active routine loaded and its importer
version (SI-IF-09) differs from the one stamped on the source, or the source
carries none.
*Reason: SI-PUR-02. The rule's version, not the routine's, decides: an
administrator raises it when the change is worth importing every file again;
a new routine for the same rule version applies to the next files only
(SI-GEN-15).*

**SI-IMP-20** At startup, the first sweep MUST import again, once, every
source in `Importing`, and MUST re-import again (SI-IMP-14), once, every
source in `Re-importing` — also when its type has no active routine loaded,
which then fails it with the reason. Test sources are excluded (SI-IMP-18).
*Reason: a source in either status when the daemon stopped or crashed is
selected by no other rule, so it would stay there for good. Only an earlier
run can have left it there: this run sets a source to either status only
while it imports it. Doing it again is safe, as AssetManager deduplicates
records, and a re-import removes only what a successful run did not touch
(decided 2026-12-10, IMP question 2).*

**SI-IMP-21** SourceImporter MUST go through the whole source list — a
*sweep*, selecting as in SI-IMP-02, SI-IMP-03, SI-IMP-04 and SI-IMP-20 — at
startup, on every (re)connect to ResourceManager, at once after the rules
have changed or were loaded again (SI-IMP-03), and every
`sweep_interval_seconds` (300 by default). A sweep queues the imports before
the re-imports.
*Reason: a message sent while the connection is down is lost, and a revisit
or a re-import because a rule changed is announced by no message about the
source. Five minutes bounds how long a lost message can go unnoticed; the
events that lose messages sweep at once anyway. Imports first, so that a new
file is not kept waiting behind the files of a rule that just changed. As
SA-ANA-19.*

**SI-IMP-22** Sources to import or re-import MUST be queued, each source
once, with the status it was selected in. Before working on one,
SourceImporter MUST read it again from ResourceManager, and work on it only
while it is still in that status and still selected (SI-IMP-02 to SI-IMP-04,
SI-IMP-20); a source that is gone, or a test source of another module, MUST
be skipped. A source being worked on MUST be queued again when it is
announced again meanwhile. The queue MUST NOT be kept across a restart.
*Reason: a message and a sweep can bring the same source; it must be imported
once. The message may be older than the source: it may have been deleted or
imported since. What is left at a stop is still in its status, and the
startup sweep finds it. As SA-ANA-20.*

**SI-IMP-05** Sources MUST be imported one after the other. A source that
fails MUST NOT stop the others.
*Reason: one source at a time bounds the memory to the largest file
(SI-SEC-12). A broken file is that file's problem.*

## 2. Finding the routine

**SI-IMP-06** The import rule of a source MUST be the rule whose type is the
source's type, exactly. When there is none, or it has no active routine loaded
(SI-GEN-16), the source MUST become `No import routine`, its type kept. A
source already in `No import routine` that still finds none MUST be left as it
is, with no update.
*Reason: the type is the only link between SourceAnalyser's verdict and the
rule that reads it. A type names at most one import rule, because AIManager
refuses a second rule for a type that has one (decided 2026-12-07, IMP
question 6), when a rule is created or changed and in a Feed; otherwise which
rule reads a source would depend on the order AIManager lists them in. Rules
that already shared a type before AIManager checked it stay so until an
administrator changes one. Writing the same status again on every revisit would
announce a change that is none.*

**SI-IMP-23** A rule AIManager marks as `temporary` MUST NOT be used to import
or re-import any source: it MUST NOT be matched by type (SI-IMP-06), and
creating, changing or deleting it MUST NOT revisit any source (SI-IMP-03,
SI-IMP-05). Its routine MUST be generated and validated as any rule's
(SI-GEN), and MAY be run by a test source naming it (SI-IMP-15). Once
AIManager reports it no longer temporary, it is an ordinary rule.
*Reason: "Import this resource with AI" (docs/plans/resource-import-with-ai.md)
creates a rule for one file, tests its routine on that file and deletes the
rule afterwards. Imported with, or revisiting parked sources on every such job,
it would act on other users' sources. Kept by an administrator ("Keep as import
rule"), it becomes a rule like any other.*

## 3. Importing a source

**SI-IMP-07** Before the routine runs, the source MUST be set to `Importing`,
with the importer version of its rule.
*Reason: the status tells the user that the source is being read. The version
is stamped before the result so that a failed import carries the version that
failed.*

**SI-IMP-08** A source without an owner (user id 0) MUST fail with the reason
"the source has no owner", before its file is read.
*Reason: every record is created for the source's owner, and AssetManager
refuses a service's record without an existing owner (AM-SEC-13). Said once,
rather than in one refusal per record.*

**SI-IMP-09** The source's file MUST be downloaded whole from ResourceManager,
up to 16 MiB. A larger file MUST fail the import, naming the limit.
*Reason: a routine reads the whole file, so a window like SourceAnalyser's
(SA-ANA-07) would cut records off. The cap is about three times the largest
upload ResourceManager grants; it bounds what parsing the file costs in memory
(SI-SEC-12).*

**SI-IMP-10** The file MUST be turned into the text the routine reads: the
extracted text of a PDF, of a Word document (DOCX) and of an Excel workbook
(XLSX), and the bytes unchanged for every other format. Its media type MUST be
detected from the bytes and handed to the routine with it. A document whose
text cannot be read MUST be handed over with empty text. The text of a Word or
Excel file MUST keep the form described in TachyonikLib's README ("Word and
Excel as text"); it may grow, but not change the shape of what is there.
*Reason: as SA-ANA-08 and SA-ANA-09, with TachyonikLib's `textextract`, so that
the analyser and the importer see the same text. An unreadable document gives
a routine nothing to read, not a fault. A kept import rule's routine reads
that text form, so changing it would break the rule.*

**SI-IMP-11** Every record the routine returns MUST be created in AssetManager
through its API, one request per asset, vulnerability and detection, with the
source's id, its file name as the source label, and the source's owner. Scan
coverage rows (SI-IF-07) MUST be sent in one request for the whole table.
*Reason: AssetManager decides on each record (SI-PUR-11) and links it to the
source, which is what a deletion or a re-import of the source removes later
(AM-DATA-28). A network in a scan coverage table covers whichever host assets
fall inside it, which only AssetManager knows.*

**SI-IMP-12** A record that does not fit the record schemas (SI-IF-06) MUST be
logged — per kind, how many, and the first three with record index and field
— and MUST still be sent to AssetManager.
*Reason: AssetManager decides on each record, as it did before the schemas
existed. Refusing them here would stop the imports of routines that passed
before the check.*

**SI-IMP-13** The outcome MUST be written to ResourceManager through its API,
never its database:
- `Imported`, with import notes counting the assets, vulnerabilities and
  detections created, what the scan coverage did (rows, assets covered and
  created, and rows skipped by reason), the rule's type and version, per
  kind that had failures, how many failed and the first failure, and, when
  the scan coverage request failed, that failure;
- `Import failed`, with the reason as import notes, when the file cannot be
  downloaded, the routine fails or overruns its budget, the source has no
  owner, the routine returned assets and AssetManager refused every one of
  them, or the scan coverage request failed and no asset, vulnerability or
  detection was created.

Both MUST carry the importer version.
*Reason: ResourceManager announces the change, which is how the WebUI learns
of it. The notes are what the user reads in the resource list: "Import failed"
alone leaves them reading logs. A vulnerability AssetManager refuses does not
make the file unreadable; every asset refused means the routine read nothing
that could be stored. A failed scan coverage request comes after the records,
which are created and stay: calling that import failed would contradict what
the user sees in AssetManager, so it is a partial import, as a refused finding
is. When the table was all the file held, nothing was stored (decided
2026-12-17, formerly question 5).*

## 4. Importing again

**SI-IMP-14** A re-import (SI-IMP-04) MUST:
1. set the source to `Re-importing`, with the new importer version;
2. run the routine and create its records as an import does
   (SI-IMP-08 to SI-IMP-12);
3. on success, have AssetManager remove the source's assets, vulnerabilities
   and detections that this run did not touch (AM-DATA-28), add what was
   removed to the import notes, and set the source to `Imported` with the new
   version;
4. on failure, set the source to `Re-import failed`, keep its import notes,
   and remove nothing. A failed scan coverage request is a failure here,
   unlike in an import (SI-IMP-13).

*Reason: SI-PUR-02. The touch decides what is stale, because a run creates or
touches every record it still produces. A failed run touched only some, so
removing by touch would delete what is still true; the records of the last
good import stay. A run whose scan coverage request failed touched no link of
the table, so removing by touch would drop the last good import's coverage and
the hosts known only from it.*

## 5. Test sources

**SI-IMP-15** A test source for SourceImporter — one with a `testRoutineId`
and the `testModule` `SourceImporter`, in status `Analysed` — MUST be run with
only the routine it names, fetched from AIManager at that moment, whether or
not that routine is active or passed. Its code MUST match its checksum
(SI-SEC-11). Its file is read as for an import (SI-IMP-09, SI-IMP-10).
*Reason: SI-PUR-04. The administrator tests a draft routine before activating
it; a routine whose code changed after it was stored is refused here too.*

**SI-IMP-16** The result of a test MUST be written as JSON into the test
source's import notes, with status `Tested`: how many assets,
vulnerabilities, detections and scan coverage rows the routine returned, the
assets per type, and — when the record schemas are loaded — the records that
do not fit them, per kind (SI-IMP-12). A test MUST NOT create, change or
remove anything in AssetManager, and MUST NOT send an audit event. A test
source with `testResult` `records` MUST also have the routine's records, every
kind present, stored at ResourceManager as its result file before it is marked
`Tested`; more than 50,000 records, or a result ResourceManager does not take,
MUST make the test `Test failed` with that reason.
*Reason: the WebUI's import test reads the notes and deletes the test source.
"Import this resource with AI" needs the records themselves, and looks for them
once the test is `Tested`. Cut records would be taken for the whole file.
Testing a routine must have no effect on any user's assets.*

**SI-IMP-17** When the test routine cannot be fetched, loaded or run, its
checksum does not match, or the file cannot be read, the test source MUST
become `Test failed`, with the reason as import notes.
*Reason: the WebUI waits for the source to change. A test that cannot run must
say why instead of leaving it waiting.*

**SI-IMP-18** A test source is never imported or re-imported. A test source for
another module, and one of SourceImporter's that has left `Analysed`, MUST be
left untouched.
*Reason: another module's test (SourceAnalyser's) relies on the source as it
set it. A test runs once.*

## 6. Audit events

**SI-IMP-19** SourceImporter MUST send SystemManager an audit event for the
source's owner, naming the source by name and id:
- `Info` when it was imported or re-imported, with its import notes;
- `Warning` when its import or re-import failed, with the reason, at every
  failure, also when the reason is the same as the last time;
- `Warning` when its type has no import routine, the first time only: a
  source in `No import routine` that still finds none sends none.

A test source MUST NOT send one, nor a source without an owner. A failure to
send MUST be logged and MUST NOT change the import.
*Reason: the audit log is where a user sees what became of an upload; a
re-import changes the user's records as much as an import (decided
2026-12-10, IMP question 3). A revisit
after every rule change would otherwise repeat the same warning for every
unsupported file. A failed source is revisited only after its rule changed or
the rules were loaded again (SI-IMP-03), so each failure is the outcome of a
new attempt, which the user should hear of (decided 2026-12-18, formerly IMP
question 4). A test is the administrator's experiment, not the user's
history.*

## 7. Known deviations

None known.

## 8. Open questions

None open.
