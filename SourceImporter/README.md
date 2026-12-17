<!--
SourceImporter
SPDX-FileCopyrightText: 2026 Tachyonik GmbH
SPDX-License-Identifier: AGPL-3.0-or-later
-->

# SourceImporter

SourceImporter is a daemon that imports the sources SourceAnalyser has identified: it runs the import rule's routine over each file and creates the assets, vulnerabilities, detections and scan coverage it reads in AssetManager, through the managers' APIs.

What SourceImporter must and must not do is specified in [spec/](spec/README.md),
including the routine contract and when a source is imported again. This README
covers building, configuring and running it; where the two disagree, the
specification wins.

## Table of Contents

- [Overview](#overview)
- [Building](#building)
- [Versioning](#versioning)
- [Configuration](#configuration)
- [Operation](#operation)
- [Import Process](#import-process)
- [Supported File Types](#supported-file-types)
- [Logging](#logging)

## Overview

SourceImporter automatically processes the sources with status "Analysed" that ResourceManager announces. It:

1. Queues every source ResourceManager announces with status "Analysed" over its WebSocket (`SOURCE_CREATED` / `SOURCE_UPDATED`), and what a sweep of every user's source list finds — at startup, on every reconnect to ResourceManager, at once after a rule change, and every `sweep_interval_seconds` (300) as the safety net for a message lost while the connection was down (SI-IMP-01, SI-IMP-21)
2. Reads each queued source again and imports it while it is still waiting, one after the other (SI-IMP-22)
3. Runs the import rule's routine for the source's type over the file (e.g. an OpenVAS report)
4. Creates the assets, vulnerabilities, detections and scan coverage it returns through AssetManager's API
5. Updates the source's status to "Imported" or "Import failed" (or "No import routine")

### Content handling (PDF, Word, Excel)

Import routines receive the source's analyzable text as `ctx.fileContent` and
its detected media type as `ctx.mimeType`. Text formats (XML/JSON/CSV/plain
text) are passed through as-is with the existing `ctx.xml` / `ctx.json` /
`ctx.csv` bindings; **PDFs, Word documents and Excel workbooks are converted to
plain text** first, so a routine can string-match their content the same way it
would a text file (and branch on `ctx.mimeType`). A Word document is one line per
paragraph and one tab-separated line per table row; a workbook is one CSV block
per sheet, each after a `=== Sheet n: name ===` line, with dates as ISO 8601.
The full form is a contract kept import rules rely on, described in
TachyonikLib's README ("Word and Excel as text"). For a workbook `ctx.csv` is
not useful (its first row is the marker line); a routine splits
`ctx.fileContent` at the markers. Encrypted / scanned / malformed documents yield
empty text and are skipped gracefully.

`ctx.fileDate` is when the source file was received (the source's creation
time, RFC 3339 in UTC), for a routine that dates something by the file itself.

### Scan coverage tables

Besides `assets`, `vulnerabilities` and `detections`, a routine may return
`scanCoverage`: rows of `{target, scanCoverageIntervalDays,
scanCoverageVerifiedAt}` for a file that lists which targets a scanner scans on
a schedule, such as TachyonikProxy's `target|scan-interval` table. A target is
an address, a CIDR network, a range or a hostname, as the file states it. The
rows are sent to AssetManager in one request (`POST /api/assets/scan-coverage`),
which matches them against the user's host assets: a routine cannot see those,
and a network covers whichever hosts fall inside it. None of it counts as a
sighting of a host. The import notes say how many assets were covered and
created, and how many rows were skipped (hostnames, ranges without a known host,
invalid rows, the host asset limit). When AssetManager does not take the table,
the import is still "Imported", because its assets, vulnerabilities and
detections are created and stay, and the notes say the coverage could not be
applied. It is "Import failed" only when the table was all the file held. A
re-import whose table fails is "Re-import failed" and removes nothing, so the
last good import's coverage stays.

## Building

### Prerequisites

- Go 1.24 or later
- A checkout of the full TachyonikCSM repository — this module resolves
  `tachyonik/lib` through `replace tachyonik/lib => ../TachyonikLib`, so it
  cannot be built from a standalone copy of this directory.

### Build Command

```bash
cd TachyonikCSM/SourceImporter
make build          # embeds the version — see Versioning below
```

This creates the `tachyonik-sourceimporter` binary in the current directory.

A plain `go build -o tachyonik-sourceimporter ./cmd/daemon` also works, but the
binary then reports `0.0.0-dev` because nothing injected a version.

### Dependencies

Dependencies are managed via `go.mod`:
- `github.com/antchfx/xmlquery` - XML parsing for import routines
- `github.com/dop251/goja` - JavaScript runtime the routines execute in
- `github.com/gorilla/websocket` - Import-rule watcher connection to AIManager
- `gopkg.in/yaml.v3` - YAML configuration

## Versioning

SourceImporter carries **its own version**, resolved from its own namespaced git
tag. It is deliberately independent of the TachyonikCSM application version
(which lives in `WebUI/package.json`) and of every other module's.

```bash
git tag sourceimporter/1.0.1     # cut a release
make version                     # what this tree would build as
./tachyonik-sourceimporter version
```

The version is derived with `git describe --tags --match 'sourceimporter/*'`,
stripped to a numeric `x.y.z`, and injected at build time:

```
-ldflags "-X tachyonik/sourceimporter/internal/version.Version=<version>"
```

`--match` is what keeps it independent — every other tag in the monorepo is
ignored. Off-tag or dirty builds get a descriptive suffix (`1.0.1-3-gabc123`,
`1.0.1-dirty`); a tree with no matching tag falls back to `0.0.0-dev`. The first line of every start names it — `Starting Tachyonik SourceImporter <version> (<go version>, <os>/<arch>)` — so a support log shows exactly what ran.

Three build paths inject it, and all three must, or a build silently ships the
fallback:

| Path | How |
|---|---|
| `make build` in this directory | derives it from git |
| `make go-build` at the repo root | `SOURCEIMPORTER_VERSION`, derived from git |
| The container image | `VERSION` build arg, passed by `compose.yaml` — the build stage has no git |

### Two different "importer versions"

This build version identifies the running binary and **decides nothing**.

What decides whether a source is imported again is the **import rule's**
version: `aiimporter.GetImporterVersion` composes `AI-<type>-v<rule version>`,
that string is stamped into ResourceManager's `sources.importer_version`, and
`internal/importer` compares it against the rule currently loaded. Those
versions arrive from AIManager with the rules and move when a rule moves.

Keeping them separate is deliberate: tying re-import to the build version would
re-import every source on each release. It also means this tag can be bumped
freely — unlike SourceAnalyser's, where the version *is* the data driving
re-analysis.

## Configuration

**An unusable configuration stops the service.** A configuration file that
exists but cannot be read or parsed, or that contains a key SourceImporter does not
know (a misspelling, which would otherwise leave its setting at the default
without a word), stops it at startup with `SourceImporter cannot start: <reason>`
on standard error and exit code 1 — visible in `journalctl` and `docker
logs`. Without a configuration file it runs on the defaults and the
environment, and logs that no file was found.

### Configuration File

Default configuration file: `./config.yaml`

See `config.yaml.example` for a copy-ready file with every option and its
default. In outline:

```yaml
resourcemanager:                       # sources are read from here
  url: http://localhost:8080
  internal_service_key: ""

assetmanager:                          # assets are written here
  url: http://localhost:8081
  internal_service_key: ""

systemmanager:                         # logs and the liveness heartbeat
  url: http://localhost:8083
  internal_service_key: ""

aimanager:                             # AI provider + system prompt, read at runtime
  url: http://localhost:8085
  internal_service_key: ""

importer:
  sweep_interval_seconds: 300          # seconds between sweeps of the whole source list
  js_exec_timeout_seconds: 30          # seconds one call into a routine may run

heartbeat:
  interval_seconds: 10

log:
  file_path: /home/tachyon/log/tachyonik-sourceimporter.log
  to_console: false
  to_file: true
  level: INFO  # One of DEBUG, INFO, WARN, ERROR
```

The four `internal_service_key` values are the only ones without a usable
default: the daemon cannot authenticate to the other services without them.

### Environment Variables

Environment variables override configuration file values:

| Variable | Description | Default |
|----------|-------------|---------|
| `SOURCEIMPORTER_CONFIG` | Path to config file | `./config.yaml` |
| `SOURCEIMPORTER_RESOURCEMANAGER_URL` | ResourceManager base URL | `http://localhost:8080` |
| `SOURCEIMPORTER_RESOURCEMANAGER_INTERNAL_SERVICE_KEY` | ResourceManager service key | — |
| `SOURCEIMPORTER_ASSETMANAGER_URL` | AssetManager base URL | `http://localhost:8081` |
| `SOURCEIMPORTER_ASSETMANAGER_INTERNAL_SERVICE_KEY` | AssetManager service key | — |
| `SOURCEIMPORTER_SYSTEMMANAGER_URL` | SystemManager base URL | `http://localhost:8083` |
| `SOURCEIMPORTER_SYSTEMMANAGER_INTERNAL_SERVICE_KEY` | SystemManager service key | — |
| `SOURCEIMPORTER_AIMANAGER_URL` | AIManager base URL | `http://localhost:8085` |
| `SOURCEIMPORTER_AIMANAGER_INTERNAL_SERVICE_KEY` | AIManager service key | — |
| `SOURCEIMPORTER_SWEEP_INTERVAL_SECONDS` | Seconds between sweeps of the whole source list, a whole number above 0 | `300` |
| `SOURCEIMPORTER_JS_EXEC_TIMEOUT_SECONDS` | Seconds one call into an import routine may run before it is interrupted and that source fails, a whole number above 0; `0` switches the budget off (only here: in the file a `0` means the default) | `30` |
| `SOURCEIMPORTER_HEARTBEAT_INTERVAL_SECONDS` | Liveness heartbeat interval, in whole seconds above 0 | `10` |
| `SOURCEIMPORTER_LOG_FILE` | Log file path | `./sourceimporter.log` |
| `SOURCEIMPORTER_LOG_TO_CONSOLE` | Log to console (`true`, `false`, `1` or `0`, any case) | `true` |
| `SOURCEIMPORTER_LOG_TO_FILE` | Log to file (`true`, `false`, `1` or `0`, any case) | `true` |
| `SOURCEIMPORTER_LOG_LEVEL` | Log level (DEBUG, INFO, WARN, ERROR, any case) | `INFO` |

A number, true/false or log-level value SourceImporter cannot use stops it at
startup with exit code 1, whether it comes from a variable above or from the
file, and the error lists every such setting with what it takes. An empty
variable counts as unset; in the file a `0` counts as an absent key, and a
negative interval is refused. Before 2026-11-18 such values were dropped
without a word — `SOURCEIMPORTER_LOG_TO_FILE=yes` even switched the file log
off, and `SOURCEIMPORTER_POLL_INTERVAL=5s` read as 5 — so check a deployment's
variables when upgrading.

#### Names before 2026-12-10

`importer.poll_interval` and `SOURCEIMPORTER_POLL_INTERVAL` are ignored since
2026-12-10, with a warning at startup naming `sweep_interval_seconds` and the
interval in effect: sources are imported when ResourceManager announces them.
Remove them; the next release refuses the key (SI-OPS-17).

The services' settings follow AssetManager's layout since 2026-12-10
(SI-OPS-06). For this release the old names are still read, each with a
warning at startup naming its replacement; when the old and the new name are
both set, the new one is used and the old one is ignored with a warning. The
next release refuses the old sections as unknown keys and no longer reads the
old variables, so rename them when upgrading:

| Before | Now |
|--------|-----|
| section `rscmanager:` | `resourcemanager:` |
| section `ai_manager:` | `aimanager:` |
| `RESOURCEMANAGER_URL`, `RESOURCEMANAGER_INTERNAL_SERVICE_KEY` | `SOURCEIMPORTER_RESOURCEMANAGER_URL`, `…_INTERNAL_SERVICE_KEY` |
| `ASSETMANAGER_URL`, `ASSETMANAGER_INTERNAL_SERVICE_KEY` | `SOURCEIMPORTER_ASSETMANAGER_URL`, `…_INTERNAL_SERVICE_KEY` |
| `SYSTEMMANAGER_URL`, `SYSTEMMANAGER_INTERNAL_SERVICE_KEY` | `SOURCEIMPORTER_SYSTEMMANAGER_URL`, `…_INTERNAL_SERVICE_KEY` |
| `SOURCEIMPORTER_AI_MANAGER_URL`, `AIMANAGER_INTERNAL_SERVICE_KEY` | `SOURCEIMPORTER_AIMANAGER_URL`, `…_INTERNAL_SERVICE_KEY` |

`RESOURCEMANAGER_DB_PATH` and `ASSETMANAGER_DB_PATH` no longer exist. They are
left over in some older configs, from before the daemon reached both services
over HTTP; setting them has no effect and they are simply ignored.

### Configuration Priority

1. Environment variables (highest priority)
2. Configuration file
3. Default values (lowest priority)

## Operation

### Starting the Daemon

```bash
./tachyonik-sourceimporter
```

The daemon will:
1. Load configuration from `config.yaml` and environment variables
2. Initialize logging
3. Connect to both ResourceManager and AssetManager databases
4. Process existing sources with status "Analysed"
5. Wait for database changes and process new sources

### Stopping the Daemon

Send `SIGINT` (Ctrl+C) or `SIGTERM` to shut down gracefully (SI-OPS-09):
- The source being imported or re-imported is finished, so its records and
  its status are written together
- No further source is started; the queue is dropped, and the next start's
  sweep picks up what is left
- A source left in "Importing" or "Re-importing" — after a crash, say — is
  imported or re-imported again by the first sweep after the next start
  (SI-IMP-20)
- A routine generation in progress is not waited for; its request is cleared
  at the next start
- Log files are flushed and closed

### Running as a Background Service

```bash
# Start in background
nohup ./tachyonik-sourceimporter > /dev/null 2>&1 &

# Save PID for later
echo $! > sourceimporter.pid

# Stop the daemon
kill $(cat sourceimporter.pid)
```

### Running with Custom Configuration

```bash
# Using custom config file
SOURCEIMPORTER_CONFIG=/path/to/custom-config.yaml ./tachyonik-sourceimporter

# Using environment variables
SOURCEIMPORTER_LOG_LEVEL=DEBUG ./tachyonik-sourceimporter
```

## Import Process

### Status Flow

```
Analysed → Importing → Imported (success)
                    └→ Import failed (error)
```

### Processing Steps

1. **Query**: Fetch every user's sources from ResourceManager's API and pick those with status "Analysed"
2. **Filter**: Check if source type is supported. Transient routine-test sources
   (those with a `testRoutineId`) are **not imported**: those for another module
   (e.g. a SourceAnalyser test) are skipped entirely, and the daemon's own import
   tests (`testModule` = "SourceImporter") take the dry-run path below instead.
3. **Update Status**: Set status to "Importing"
4. **Get File**: Get the file from ResourceManager
5. **Parse**: Parse the file based on source type
6. **Extract**: Extract asset information from parsed data
7. **Create Records**: Create the assets, vulnerabilities and detections through AssetManager's API
   - AssetManager decides on each record; an asset already on record is linked to this source as well
   - Scan coverage rows, if the routine returned any, go to AssetManager as one
     table (see [Scan coverage tables](#scan-coverage-tables))
8. **Update Status**: Set status to "Imported" or "Import failed"

### Single-routine import test (dry-run)

The WebUI's import-routine test panel creates a transient "test source" tagged
with a `testRoutineId` and `testModule` = "SourceImporter" (status "Analysed").
The daemon runs **only** that routine — fetched fresh from AIManager, bypassing
source-type rule matching — against the real file (including PDF, Word and
Excel text extraction), counts the assets/vulnerabilities/detections (and scan coverage
rows) it *would* produce, and
writes that summary as JSON into the source's import notes with status "Tested"
(or an error message with status "Test failed"). It **never writes to
AssetManager** and emits no audit events, so testing a routine has no side
effects. The WebUI reads the summary and deletes the test source. When
AssetManager's API document is loaded (see
[What a routine returns](#what-a-routine-returns)), the summary also has
`violations`: per record kind, how many records do not fit the document and the
first three with record index and field, e.g.
`1 of the assets do not fit AssetManager's document: assets[0]: type: server is not one of [Host]`.

A test source cloned with `testResult: "records"` also gets the routine's
records — every kind present — stored at ResourceManager as its result file
(`PUT /api/internal/sources/{id}/test-result`) before it is marked "Tested".
More than 50,000 records make the test "Test failed" rather than cut the
result. AIManager uses this for "Import this resource with AI"
(docs/plans/resource-import-with-ai.md, SI-IMP-16).

### Temporary import rules

For "Import this resource with AI", AIManager creates a **temporary** import
rule for one file. Its routine is generated and validated like any rule's, and
run by that job's test; the rule is never matched for an import, and creating,
changing or deleting it revisits no resource (SI-IMP-23). AIManager leaves
temporary rules out of the rule list; a rule an administrator keeps ("Keep as
import rule") is no longer temporary and works like any other.

### What a routine returns

An import routine returns `{assets, vulnerabilities, detections, scanCoverage?}`.
What each record may contain is described in one place: **AssetManager's API
document** (`AssetManager/spec/openapi.yaml`), as the daemon loads it from the
platform API catalogue in AIManager — at startup, on `API_CATALOGUE_UPDATED`,
and on every reconnect of the AIManager WebSocket. A record's schema is the
request body of the AssetManager operation the importer creates it with
(`POST /api/assets`, `/api/vulnerabilities`, `/api/detections`; for scan
coverage one entry of `POST /api/assets/scan-coverage`), less the fields the
importer sets itself (`sourceId`, `sourceLabel`, `userId` — declared in
TachyonikLib `outputschema`) and the deprecated ones.

- **System prompt.** Where the system prompt contains `{{OUTPUT_SCHEMA}}`, it is
  replaced with the return object and, per kind, each field with its type,
  required or optional, and AssetManager's description. A prompt without the
  placeholder predates AssetManager's record schemas and is refused before the
  AI is asked: the generation fails, and the log says to replace the prompt with
  `prompts/sourceimporter.txt` (an empty prompt is refused as before). While
  AssetManager's document is not loaded, generation is held back with an error
  naming the placeholder; imports do not wait for the document.
- **Validation.** A generated routine's records from the mock contexts are
  checked against the schemas (types, required fields, enums); one that does not
  fit is stored as failed, with the first three violations per kind in its log.
- **Imports.** Records of a real import that do not fit are **logged** (a
  warning per kind, counted, with three examples) and imported as before:
  AssetManager decides on each record, as it did. Refusing them here would stop
  imports of routines that passed before the check existed.

### Which routine runs

Each import rule runs its *active* routine, and only when its code matches the
SHA-256 recorded with it at generation: a routine without one, or whose code
changed after it was validated, is refused and the rule runs no routine. The
single-routine import test refuses it too. A routine becomes active when an
administrator picks it, or — when the generation request asked for it ("Make
new routine the active routine" in the Edit Import Rule dialog) — when it
passed: SourceImporter then names it the rule's active routine as it clears the
request, and loads it from AIManager's update like any other change. A routine
that was not asked to become active is stored and waits to be picked; the
active one stays in use. A routine is generated only when an administrator
asks for it; SourceImporter no longer generates one at start-up for every rule
without a routine (spec SI-GEN-01, decided 2026-11-30). The rules are loaded again on
every reconnect to AIManager. If AIManager can't be reached at start-up,
SourceImporter starts without rules and tries again every 30 seconds and on every
connect. Once the rules are loaded for the first time, a generation request
made before the start and still standing — cut off by a stop, or made while
SourceImporter was not running — gets no announcement any more, so it is cleared
then with that reason, which the rule dialog shows; request it again. A request
made after the start is left alone.

A new active routine applies to the next imports. Sources already imported are
imported again only when the rule's **version** changes (see [Two different "importer versions"](#two-different-importer-versions)).

### Routine execution limits

**Which AI generates a routine is decided at generation time.** Before each
generation, the module asks AIManager for its current setting. It uses the AI
set on the rule if there is one, otherwise the module's current default, and
generates with the module's current system prompt. It doesn't rely on the AI it
loaded at startup and the change notification that should follow a switch. A
missed notification therefore can't leave the module on an AI that is no longer
configured. If AIManager can't be asked, the AI loaded last is used. Every
generation error, and the log line before each generation, names the AI, e.g.
`AI "claude opus 5" (id 6, anthropic, model claude-opus-5; module default)`.
The reason is `set on this rule`, `module default`, or that it is the AI loaded
last and may be out of date. The choice is implemented in `tachyonik/lib/aipick`.

Import routines are AI-generated JavaScript run over files somebody uploaded, so
the daemon bounds them rather than trusting them. Two limits apply, and both
surface as an ordinary "Import failed" — no operator action is needed to recover:

- **A VM per file, recursion bounded.** Each import runs the routine in a VM of
  its own, so nothing one file's import leaves behind reaches the next (another
  user's included), and the call stack is capped so runaway recursion fails that
  import instead of ending the process.
- **30 seconds per routine, by default** (`importer.js_exec_timeout_seconds`,
  SI-OPS-15). goja cannot be preempted and this daemon imports on a
  single worker goroutine, so a routine that never returns would silently stop every
  import until the process was restarted. The budget covers loading the routine,
  the call itself, and reading the result back (a property getter is routine code
  too). A routine that hits it fails that one source and the daemon moves on.
- **16 MiB per source file.** About three times the largest upload tier
  ResourceManager grants (5 MB registered, 3 MB anonymous), so it rejects nothing
  legitimate and leaves room for a per-user plan to raise its own limit. It is
  sized against what *parsing* a file costs rather than the file itself: building
  a DOM amplifies — measurably ~48x for XML and ~20x for JSON — and that happens
  in Go before any routine runs, so the execution budget does not cover it. The read
  cap is the only thing between an uploaded file and the heap it becomes.

Each execution also gets a **fresh JavaScript VM**. Nothing a routine leaves in a
global survives to the next file, which matters because one rule's routine runs
over every user's uploads of that type.

## Supported File Types

SourceImporter has no built-in parser for any format. A file type is an
**import rule** in AIManager (Settings → Import Rules): the source type
SourceAnalyser identifies the file as, and a prompt saying what to extract.
The rule's active routine — JavaScript the AI generated from that prompt —
parses the file and returns the records; the importer creates them in
AssetManager with the source and owner added (see [What a routine
returns](#what-a-routine-returns)). Which records a routine may return, and
every field of them, is AssetManager's own API document, not this module.

The owner is the source's owner. A source without one (user id 0) is not
imported: the import fails with "the source has no owner", since AssetManager
refuses every record a service creates without an existing owner (AM-SEC-13).

### Adding a file type

1. Make sure SourceAnalyser recognises the format: its analysis rule assigns the
   source type (SourceAnalyser README).
2. Create an import rule for that source type in AIManager, with a prompt
   describing where the hosts, findings and dates are in the file.
3. Generate its routine (the rule dialog, or automatically on save). It is
   validated against the mock contexts and AssetManager's record schemas, and
   stored as passed or failed with the reason in its log.
4. Try it on a real file with the import routine test (WebUI, the routine's
   Test tab) before making it the rule's active routine.

No code in this module changes for a new file type.

## Logging

### Log Levels

The daemon supports four log levels:

1. **DEBUG**: Detailed information (unsupported types, detailed processing steps)
2. **INFO**: General informational messages (processing started, assets created)
3. **WARN**: Warning messages (failed to create individual assets)
4. **ERROR**: Error messages (import failures, database errors)

### Log Configuration

Configure logging via `config.yaml` or environment variables:

```yaml
log:
  file_path: /home/tachyon/log/tachyonik-sourceimporter.log
  to_console: false
  to_file: true
  level: INFO
```

### Log Output Examples

```
2026/01/07 11:23:45 cmd/daemon/main.go:62: [INFO] Starting Tachyonik SourceImporter 1.2.0 (go1.24.4, linux/arm64)
2026/01/07 11:23:45 cmd/daemon/main.go:78: [INFO] Database connections established
2026/01/07 11:23:45 cmd/daemon/main.go:85: [INFO] Processing existing sources...
2026/01/07 11:23:45 internal/importer/importer.go:36: [INFO] Processing 1 sources for import...
2026/01/07 11:23:45 internal/importer/importer.go:56: [INFO] Starting import for source 15 (OpenVAS Report)
2026/01/07 11:23:45 internal/importer/openvas.go:55: [INFO] Extracted 1 unique IP addresses from OpenVAS report
2026/01/07 11:23:45 internal/importer/importer.go:117: [INFO] Created asset: 192.168.222.131 (type: host)
2026/01/07 11:23:45 internal/importer/importer.go:121: [INFO] Imported 1 hosts from OpenVAS report
2026/01/07 11:23:45 internal/importer/importer.go:79: [INFO] Import successful for source 15
2026/01/07 11:23:50 cmd/daemon/main.go:115: [INFO] Database change detected, processing sources...
```

### Monitoring Logs

```bash
# Follow log file in real-time
tail -f /home/tachyon/log/tachyonik-sourceimporter.log

# Search for errors
grep ERROR /home/tachyon/log/tachyonik-sourceimporter.log

# Count successful imports
grep "Import successful" /home/tachyon/log/tachyonik-sourceimporter.log | wc -l
```

## Error Handling

### Duplicate Assets

If an asset already exists (same name, type, and source), it is skipped:

```
2026/01/07 11:25:00 internal/importer/importer.go:114: [WARN] Failed to create asset for host 192.168.1.1: asset already exists
```

This is normal behavior and prevents duplicate assets.

### Import Failures

When import fails, the source status is set to "Import failed", and the
reason is written to the source's **import notes**, which the Resources list
shows. If no asset could be created, the notes give the first error and how
many more there were, e.g. `0 of 21 assets imported. First error:
192.168.178.1: unexpected status code: 403 (and 20 more)`. A partial import is
recorded as imported, and its notes say what was left out.

```
2026/01/07 11:25:00 internal/importer/importer.go:72: [ERROR] Import failed for source 20: failed to parse XML: ...
```

**A failed import is retried when its type's rule changes.** When an import
rule is created, changed or gets a new routine, the next sweep — at once —
retries every
"Import failed" source of that rule's type once. It also revisits sources in
"No import routine". After a full reload (a feed import, or the daemon
reconnecting to AIManager), every failed import is retried once. Retries happen
only on such changes, never on every sweep, so a file that can't be imported
isn't attempted in a loop.

A **failed re-import** ("Re-import failed") is revisited the same way, on its
type's rule change or a full reload, and re-imported rather than imported:
the records of its last good import stay until a re-import succeeds
(SI-IMP-03). Re-imports send the same audit events as imports: *Info* with
the notes when one succeeded, *Warning* with the reason when it failed
(SI-IMP-19).

**To retry by hand,** select the resource in the Resources list and use the
**Re-import** button. It calls ResourceManager's
`POST /api/sources/{id}/reimport`, which puts the source back in "Analysed" and
clears the failed attempt's notes. ResourceManager announces it, and the daemon
imports it at once.

**An asset that already exists counts as imported.** AssetManager answers a
create with 201 for a new asset and 200 for one it already had and has now
linked to this source. Both are success.

## Database Schema

SourceImporter has no database and reads or writes none (spec SI-PUR-09). It
reads sources from ResourceManager's API and creates records through
AssetManager's API; what a record may contain is AssetManager's API document
(`AssetManager/spec/openapi.yaml`).

## Troubleshooting

### Daemon not processing sources

1. Check that sources have reached status "Analysed" — the daemon is told of
   them over ResourceManager's WebSocket, and sweeps the list every
   `sweep_interval_seconds`; the log says whether the connection is up:
   ```bash
   curl -H "X-Internal-Service-Key: $KEY" http://localhost:8080/api/sources
   ```

2. Check log file for errors:
   ```bash
   tail -f /home/tachyon/log/tachyonik-sourceimporter.log
   ```

### Assets not appearing in AssetManager

1. Verify `assetmanager.url` and its `internal_service_key` are correct — the
   daemon writes assets over HTTP, never to the database directly
2. Check the log for `Created asset` lines, or ask AssetManager:
   ```bash
   curl -H "X-Internal-Service-Key: $KEY" http://localhost:8081/api/assets
   ```

3. Ensure the AssetManager service is running and reachable

## Performance

### Processing Speed

- Each source is processed sequentially
- Asset creation checks for duplicates before inserting

### Resource Usage

- Memory: Minimal in normal use — one file at a time, capped at 16 MiB on the
  way in. Parsing amplifies (see [Routine execution
  limits](#routine-execution-limits)), so the Docker deployment caps the
  container at **512 MiB** (`mem_limit` in `deployment/docker/compose.yaml`) —
  roughly twice the realistic peak, and low enough that a deliberately
  pathological file kills this container instead of exhausting host memory and
  letting the kernel choose an OOM victim elsewhere in the stack.

  A restart after such a kill retries the file: a source's status is set to
  "Importing" before its file is fetched, and the first sweep after a start
  imports a source left in "Importing" again (SI-IMP-20). A file that kills
  the container every time therefore restarts it in a loop until the source is
  deleted.
- CPU: Low (event-driven, mostly idle)

## Architecture

- **Source Watcher**: WebSocket connection to ResourceManager for the sources
  announced as "Analysed"; a reconnect asks for a sweep
- **Worker**: the queue (each source once, read again before it is worked on)
  and the sweep, one source after the other
- **Rule Watcher**: WebSocket connection to AIManager for import-rule changes
- **AIManager Watcher**: module AI settings and the platform API catalogue
  (AssetManager's document, for the records a routine returns)
- **Debouncing**: 500ms timer with mutex to prevent concurrent processing
- **Service APIs**: Reads sources from ResourceManager and writes assets to
  AssetManager, both over HTTP with the internal service key — the daemon opens
  no database of its own
- **Status Management**: Atomic status updates for source tracking
- **Logging**: Custom logger with configurable levels and multi-writer support
- **XML Parsing**: Encoding/xml for OpenVAS report parsing
- **Routine Sandbox**: One goja VM per execution, discarded afterwards, under a
  30s interrupt budget — see [Routine execution limits](#routine-execution-limits)
