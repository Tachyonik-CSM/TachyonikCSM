<!--
SourceAnalyser
SPDX-FileCopyrightText: 2026 Tachyonik GmbH
SPDX-License-Identifier: AGPL-3.0-or-later
-->

# SourceAnalyser

SourceAnalyser is a daemon that identifies the format of sources uploaded to
ResourceManager, so SourceImporter knows how to read them.

Classification is not hard-coded. An administrator describes a format in plain
language as an **analysis rule** in AIManager; an AI turns that description into
a small JavaScript routine; SourceAnalyser runs those routines against each
uploaded file. Adding support for a new format means writing a rule, not
changing this code.

What SourceAnalyser must and must not do is specified in [spec/](spec/README.md),
including the routine contract and when a source is analysed again. This README
covers building, configuring and running it; where the two disagree, the
specification wins.

## Table of Contents

- [Overview](#overview)
- [Building](#building)
- [Versioning](#versioning)
- [Configuration](#configuration)
- [Operation](#operation)
- [Analysis rules and AI](#analysis-rules-and-ai)
- [Analysis Process](#analysis-process)
- [Status Values](#status-values)
- [Log Messages](#log-messages)
- [Troubleshooting](#troubleshooting)
- [Performance](#performance)
- [Architecture](#architecture)
- [Integration](#integration)
- [Example Usage](#example-usage)

## Overview

SourceAnalyser analyses a source as soon as ResourceManager announces it as waiting
(status `Analysing`, over ResourceManager's WebSocket). For each one it:

1. Downloads a bounded window of the file
2. Converts it to matchable text (PDF, Word and Excel are extracted; text formats pass through)
3. Runs the loaded analysis routines against it, in rule order
4. Writes the resulting source type and status back to ResourceManager
5. Emits an audit event to SystemManager

A source is picked up when its status is `Analysing`, or when it qualifies for
re-analysis — see [Re-analysis triggers](#re-analysis-triggers). As a safety net,
SourceAnalyser also goes through the whole source list — a **sweep** — at
startup, on every reconnect to ResourceManager, at once after the analysis rules
change, and every `sweep_interval_seconds` (5 minutes by default). That catches a
message lost while a connection was down and every re-analysis no message
announces. See [Sources reach the analyser](#sources-reach-the-analyser).

## Building

### Prerequisites

- Go 1.24 or later
- A checkout of the full TachyonikCSM repository — this module resolves
  `tachyonik/lib` through `replace tachyonik/lib => ../TachyonikLib`, so it
  cannot be built from a standalone copy of this directory.

### Build Command

```bash
cd TachyonikCSM/SourceAnalyser
make build          # embeds the version — see Versioning below
```

This creates the `tachyonik-sourceanalyser` binary in the current directory.

A plain `go build -o tachyonik-sourceanalyser ./cmd/daemon` also works, but the
binary then reports `0.0.0-dev` because nothing injected a version.

From the repository root, `make go-build` builds every service binary, and
`make lib-check` builds, vets and tests this module together with TachyonikLib
and every other consumer.

### Dependencies

Managed via `go.mod`:

| Dependency | Purpose |
|------------|---------|
| `tachyonik/lib` | Shared logger, heartbeat, AIManager watcher, SystemManager client, PDF, Word and Excel text extraction (local `replace`) |
| `github.com/dop251/goja` | Embedded ES5.1 JavaScript runtime that executes analysis routines |
| `gopkg.in/yaml.v3` | YAML configuration |

Pulled in indirectly: `github.com/ledongthuc/pdf` (PDF text extraction, via
TachyonikLib) and `github.com/gorilla/websocket` (AIManager watcher).

## Versioning

SourceAnalyser carries **its own version**, resolved from its own namespaced git
tag. It is deliberately independent of the TachyonikCSM application version
(which lives in `WebUI/package.json`) and of every other module's: the module is
released when its analysis behaviour changes, which is not the same rhythm.

```bash
git tag sourceanalyser/1.1.2     # cut a release
make version                     # what this tree would build as
./tachyonik-sourceanalyser version
```

The version is derived with `git describe --tags --match 'sourceanalyser/*'`,
stripped to a numeric `x.y.z`, and injected at build time:

```
-ldflags "-X tachyonik/sourceanalyser/internal/version.Version=<version>"
```

`--match` is what keeps it independent — every other tag in the monorepo is
ignored. Off-tag or dirty builds get a descriptive suffix (`1.1.2-3-gabc123`,
`1.1.2-dirty`); a tree with no matching tag falls back to `0.0.0-dev`. The first line of every start names it — `Starting Tachyonik SourceAnalyser <version> (<go version>, <os>/<arch>)` — so a support log shows exactly what ran.

Three build paths inject it, and all three must, or a build silently ships the
fallback:

| Path | How |
|---|---|
| `make build` in this directory | derives it from git |
| `make go-build` at the repo root | `SOURCEANALYSER_VERSION`, derived from git |
| The container image | `VERSION` build arg, passed by `compose.yaml` — the build stage has no git |

### Why the version matters beyond identity

Unlike a pure release banner, this value is **data**. It is written into
ResourceManager's `sources.analyser_version` for every source the daemon
analyses, and `version.NeedsReanalysis` compares a source's stored value against
the running build: a source left as *Unsupported* by an older analyser is picked
up again by a newer one.

That is why the `0.0.0-dev` fallback is chosen rather than something arbitrary.
`IsOlderThan` parses it as `0.0.0`, which gives the right behaviour in both
directions: a development build never re-analyses sources left by a real
release, and a later release does re-analyse anything a development build
touched — a development build's verdict being provisional.

**Bump the tag whenever analysis behaviour changes**, not only when something
user-visible does. A change that would make the analyser reach a different
verdict on a source it previously called *Unsupported* needs a new version, or
those sources are never revisited.

## Configuration

**An unusable configuration stops the service.** A configuration file that
exists but cannot be read or parsed, or that contains a key SourceAnalyser does not
know (a misspelling, which would otherwise leave its setting at the default
without a word), stops it at startup with `SourceAnalyser cannot start: <reason>`
on standard error and exit code 1 — visible in `journalctl` and `docker
logs`. Without a configuration file it runs on the defaults and the
environment, and logs that no file was found.

### Configuration File

Default configuration file: `./config.yaml` (override the path with `SOURCEANALYSER_CONFIG`).
See `config.yaml.example` for a fully commented template.

```yaml
# Sources are read from ResourceManager (and announced over its WebSocket), and their type and status written back.
resourcemanager:
  url: http://localhost:8080
  internal_service_key: "CHANGE-THIS-INTERNAL-SERVICE-KEY"

# Log/heartbeat information is sent to SystemManager. No data is retrieved.
systemmanager:
  url: http://localhost:8083
  internal_service_key: "CHANGE-THIS-INTERNAL-SERVICE-KEY"  # empty: ResourceManager's, with a warning (required next release)

# AI configuration (model, name, system prompt) is retrieved from AIManager at runtime.
aimanager:
  url: http://localhost:8085
  internal_service_key: "CHANGE-THIS-INTERNAL-SERVICE-KEY"

analyzer:
  sweep_interval_seconds: 300  # seconds between sweeps of the whole source list
  js_exec_timeout_seconds: 5  # max seconds one JS analysis routine may run (above 0)
  max_content_bytes: 65536  # bytes downloaded/matched for a text source
  max_pdf_bytes: 33554432  # max bytes of a PDF, Word or Excel file fetched for text extraction (32 MiB)

# Liveness signal sent to SystemManager.
heartbeat:
  interval_seconds: 10

log:
  file_path: /home/tachyon/log/tachyonik-sourceanalyser.log
  to_console: false
  to_file: true
  level: INFO  # One of DEBUG, INFO, WARN, ERROR
```

The AI model, name, and system prompt are not set here — they are resolved from AIManager
at runtime via the `aimanager` connection.

### Environment Variables

Environment variables override configuration file values:

| Variable | Description | Default |
|----------|-------------|---------|
| `SOURCEANALYSER_CONFIG` | Path to config file | `./config.yaml` |
| `SOURCEANALYSER_RESOURCEMANAGER_URL` | ResourceManager API URL | `http://localhost:8080` |
| `SOURCEANALYSER_RESOURCEMANAGER_INTERNAL_SERVICE_KEY` | Internal service key for ResourceManager (required) | _(empty)_ |
| `SOURCEANALYSER_SYSTEMMANAGER_URL` | SystemManager API URL | `http://localhost:8083` |
| `SOURCEANALYSER_SYSTEMMANAGER_INTERNAL_SERVICE_KEY` | Internal service key for SystemManager; empty: ResourceManager's, with a warning (required next release) | _(empty)_ |
| `SOURCEANALYSER_AIMANAGER_URL` | AIManager API URL | `http://localhost:8085` |
| `SOURCEANALYSER_AIMANAGER_INTERNAL_SERVICE_KEY` | Internal service key for AIManager | _(empty)_ |
| `SOURCEANALYSER_SWEEP_INTERVAL_SECONDS` | Seconds between sweeps of the whole source list, the safety net behind ResourceManager's messages; whole seconds above 0 | `300` |
| `SOURCEANALYSER_POLL_INTERVAL` | **Ignored** since 2026-11-20, with a warning at startup; remove it | — |
| `SOURCEANALYSER_JS_EXEC_TIMEOUT_SECONDS` | Max seconds a single JS analysis routine may run before being interrupted (guards against infinite loops / catastrophic regex in AI/feed-sourced routines), in whole seconds above 0; `0` switches the guard off | `5` |
| `SOURCEANALYSER_MAX_CONTENT_BYTES` | Bytes downloaded and matched for a text source (also the type-sniff read), a whole number above 0 | `65536` |
| `SOURCEANALYSER_MAX_PDF_BYTES` | Max bytes of a PDF, Word or Excel file fetched for text extraction, a whole number above 0 | `33554432` |
| `SOURCEANALYSER_HEARTBEAT_INTERVAL_SECONDS` | Heartbeat interval, in whole seconds above 0 | `10` |
| `SOURCEANALYSER_LOG_FILE` | Log file path | `./sourceanalyser.log` |
| `SOURCEANALYSER_LOG_TO_CONSOLE` | Write logs to console (`true`, `false`, `1` or `0`, any case) | `true` |
| `SOURCEANALYSER_LOG_TO_FILE` | Write logs to file (`true`, `false`, `1` or `0`, any case) | `true` |
| `SOURCEANALYSER_LOG_LEVEL` | Log verbosity (DEBUG, INFO, WARN, ERROR, any case) | `INFO` |

A number, true/false or log-level value SourceAnalyser cannot use stops it at
startup with exit code 1, whether it comes from a variable above or from the
file, and the error lists every such setting with what it takes. An empty
variable counts as unset; in the file a `0` counts as an absent key, so the JS
guard can be switched off only with `SOURCEANALYSER_JS_EXEC_TIMEOUT_SECONDS=0`.
File values are checked too: intervals, the JS budget and byte limits must be
above 0. Before 2026-11-18 such values were dropped without a word —
`SOURCEANALYSER_LOG_TO_FILE=yes` even switched the file log off, and a negative
`js_exec_timeout_seconds` in the file switched the guard off — so check a
deployment's variables and file when upgrading.

### Names before 2026-11-20

The services' settings follow AssetManager's layout since 2026-11-20 (spec
SA-OPS-19). For one release the old names are still read, each with a warning at
startup naming its replacement; when both are set, the new one is used:

| Old | New |
|---|---|
| section `ai_manager:` | `aimanager:` |
| `RESOURCEMANAGER_URL`, `RESOURCEMANAGER_API_BASE_URL` | `SOURCEANALYSER_RESOURCEMANAGER_URL` |
| `RESOURCEMANAGER_INTERNAL_SERVICE_KEY` | `SOURCEANALYSER_RESOURCEMANAGER_INTERNAL_SERVICE_KEY` |
| `SYSTEMMANAGER_URL` | `SOURCEANALYSER_SYSTEMMANAGER_URL` |
| `SYSTEMMANAGER_INTERNAL_SERVICE_KEY` | `SOURCEANALYSER_SYSTEMMANAGER_INTERNAL_SERVICE_KEY` |
| `SOURCEANALYSER_AI_MANAGER_URL` | `SOURCEANALYSER_AIMANAGER_URL` |
| `AIMANAGER_INTERNAL_SERVICE_KEY` | `SOURCEANALYSER_AIMANAGER_INTERNAL_SERVICE_KEY` |

The next release refuses `ai_manager:` and no longer reads the old variables, and
requires SystemManager's own key. Rename them within this release: in Docker,
`config/sourceanalyser.yaml` only needs `ai_manager:` renamed and
`systemmanager.internal_service_key` set.

### Configuration Priority

1. Environment variables (highest priority)
2. Configuration file
3. Default values (lowest priority)

## Operation

### Commands

```bash
./tachyonik-sourceanalyser         # start the daemon (default)
./tachyonik-sourceanalyser help    # show usage and exit
```

### Starting the Daemon

On start the daemon loads its configuration, connects to AIManager to fetch this
module's AI settings and the analysis rules, loads a JavaScript routine for every
rule that has an active one, opens the AIManager WebSocket for live updates,
starts the SystemManager heartbeat, connects to ResourceManager's WebSocket and
starts the analysis worker with a first sweep.

### Stopping the Daemon

Send `SIGINT` (Ctrl+C) or `SIGTERM` to shut down gracefully — the source being
analysed completes first; the sources still queued stay `Analysing`, and the
next start's sweep picks them up.

### Running as a Background Service

```bash
# Start in background
nohup ./tachyonik-sourceanalyser > /dev/null 2>&1 &

# Save PID for later
echo $! > sourceanalyser.pid

# Stop the daemon
kill $(cat sourceanalyser.pid)
```

### Running with Custom Configuration

```bash
# Using custom config file
SOURCEANALYSER_CONFIG=/path/to/custom-config.yaml ./tachyonik-sourceanalyser

# Using environment variables
SOURCEANALYSER_SWEEP_INTERVAL_SECONDS=600 ./tachyonik-sourceanalyser
```

### Sources reach the analyser

- **Announced sources.** ResourceManager sends `SOURCE_CREATED` and
  `SOURCE_UPDATED` with the whole source. A source with status `Analysing` — a
  new upload, URL or tool result, a routine test, a source set back to be
  analysed — is queued at once. Every other message is ignored, SourceAnalyser's
  own results included.
- **The queue.** One worker analyses the queued sources one after the other. Each
  source is queued once, and read again from ResourceManager before it is
  analysed: one that was deleted or analysed meanwhile is skipped.
- **The sweep** goes through the whole list (as the poll did before 2026-11-20)
  and queues what it finds: at startup, on every reconnect to ResourceManager, at
  once after a rule change, and every `sweep_interval_seconds`. Lowering the
  interval only shortens how long a lost message goes unnoticed; new uploads do
  not wait for it.
- **The old `poll_interval`.** Every configuration file installed before carries
  `poll_interval: 5` from the template. It is accepted for one release, ignored,
  and named in a startup warning; remove it. The release after, it is refused as
  an unknown key.

## Analysis rules and AI

### How a format gets recognised

An **analysis rule** in AIManager describes one file format in plain language.
For each rule, SourceAnalyser asks the configured AI to generate a JavaScript
routine implementing it, then validates and stores the routine back in AIManager:

1. **Generate** — the rule is sent to the AI together with the SourceAnalyser
   system prompt (Settings → SourceAnalyser → System Prompt)
2. **Validate syntax** — the generated code is loaded into a goja VM
3. **Validate behaviour** — every rule must declare the analysis rule's id as
   `ruleId` and no other, and its `analyze()` is run against a set of mock
   source contexts: it fails when it throws or overruns its budget, or when a
   rule recognises every one of them, the unsupported file included
   (spec SA-GEN-10, SA-GEN-11)
4. **Store** — the routine is saved in AIManager as `passed` or `failed`, with the
   model, a SHA-256 of the code, and any validation log

Only a routine stored as `passed` and marked *active* is ever loaded for real
analysis, and only when its code matches the SHA-256 recorded with it: a
routine without one, or whose code changed after it was validated, is refused
and the rule runs no routine. The WebUI's routine test refuses it too. A routine becomes active when an administrator picks it, or — when the
generation request asked for it ("Make new routine the active routine" in the
Edit Analysis Rule dialog) — when it passed: SourceAnalyser then names it the
rule's active routine as it clears the request, and loads it from AIManager's
update like any other change. A routine that was not asked to become active is
stored and waits to be picked; the active one stays in use. A routine is
generated only when asked for: a rule without one recognises nothing until an
administrator requests a generation, and nothing is generated at start-up
(spec SA-GEN-02, withdrawn). The rules are loaded again on
every reconnect to AIManager. If AIManager can't be reached at start-up,
SourceAnalyser starts without rules and tries again every 30 seconds and on every
connect. Once the rules are loaded for the first time, a generation request
made before the start and still standing — cut off by a stop, or made while
SourceAnalyser was not running — gets no announcement any more, so it is cleared
then with that reason, which the rule dialog shows; request it again. A request
made after the start is left alone.

### A routine

A routine defines a `rules` array; each entry has a `name`, a `ruleId`, and an
`analyze(ctx)` function returning `{sourceType}` on a match or `null`
otherwise. SourceAnalyser writes the status `Analysed` itself; a `status` the
routine returns (older routines return `"Analysed"`) is ignored (SA-IF-04,
SA-IF-05):

```js
var rules = [{
  name: "OpenVAS XML Report",
  ruleId: 1,
  analyze: function (ctx) {
    if (ctx.content.indexOf("<report id=") >= 0) {
      return { sourceType: "OpenVAS Report" };
    }
    return null;
  }
}];
```

`ctx` carries `filename`, `content`, `fileSize` and `mimeType`.

### Running without AI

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

**An AI is required only to generate routines, never to run them.** With no AI
configured, already-generated routines keep loading and classifying sources
normally; only generation is disabled until an AI is assigned. The same applies
when the system prompt is empty — generation is refused with an explicit error
rather than run against an empty prompt.

### Live updates

SourceAnalyser holds one WebSocket connection to AIManager and reacts to:

- **Analysis rule created/updated/deleted** — regenerate or reload that rule's
  routine (debounced), and schedule a revisit of `Unsupported` sources
- **Module AI setting updated** — re-resolve the AI client and system prompt
- **Feed imported** — a bulk import replaces rules and routines wholesale, so the
  full rule set and module settings are reloaded

The connection re-syncs on every (re)connect, so state written while the daemon
was disconnected is picked up rather than missed.

### Containment

Routines are machine-generated and unreviewed, so they run under two constraints:

- **Execution budget** — `js_exec_timeout_seconds` bounds every operation that can
  run routine code (loading, rule extraction, and each `analyze()` call). An
  overrun is reported as an error and the routine is rejected, rather than hanging
  the daemon.
- **Bare VM** — goja is embedded with no `require`, no filesystem and no network,
  so a routine's reach ends at the values handed to it.
- **A VM per file** — the routine is instantiated afresh for every analysis, so
  nothing a rule keeps in a global while reading one user's file can reach the
  next file, another user's included.
- **Bounded recursion** — the call stack is capped, so runaway recursion is an
  error in that rule instead of a stack overflow that would end the process.

## Analysis Process

### Content extraction (PDF, Word, Excel)

Before a source is evaluated, its bytes are turned into the text that rules match
against. Text formats (XML, JSON, CSV, plain text) are used as-is; **PDFs, Word
documents (DOCX) and Excel workbooks (XLSX) are converted to plain text** (their
text otherwise lives in compressed streams or ZIP parts and would be invisible to
string matching). A Word document becomes one line per paragraph and one
tab-separated line per table row; a workbook becomes one CSV block per sheet,
each after a `=== Sheet n: name ===` line — the full form is in TachyonikLib's
README, "Word and Excel as text". The extracted text is exposed to rules
as `ctx.content`, and the detected media type as `ctx.mimeType` (e.g.
`application/pdf`), so a rule can assert the file's type independently of its
text — for example:

```js
if (ctx.mimeType === "application/pdf"
    && ctx.content.indexOf("OpenVAS Vulnerability Report") >= 0
    && ctx.content.indexOf("This document reports on the results of an automatic security scan.") >= 0) {
  return { sourceType: "OpenVAS PDF Report" };
}
```

Extraction is best-effort: encrypted, scanned/image-only (no text layer), or
malformed documents yield no text and fall through to **Unsupported** — they never
crash the daemon. Extraction is pure-Go (no external tools) and bounded by
`max_pdf_bytes`. A Word or Excel file has the media type
`application/vnd.openxmlformats-officedocument.wordprocessingml.document` or
`…spreadsheetml.sheet`; any other ZIP file stays `application/zip` with its bytes.

### Processing Steps

1. **List** — fetch all sources from ResourceManager
2. **Select** — keep those with status `Analysing`, plus any qualifying for
   re-analysis (below); selected sources are moved to `Analysing`
3. **Download** — fetch up to `max_content_bytes`. If the sniff shows a PDF or a
   ZIP (possibly Word or Excel) that filled the window, re-fetch the whole file up
   to `max_pdf_bytes`
4. **Extract** — convert to matchable text and detect the media type
5. **Classify** — run each loaded routine in rule order; the first match wins
6. **Update** — write `{sourceType, status}` back to ResourceManager and emit an
   audit event to SystemManager

No rule matching leaves the source `Unsupported / Analysed`.

### Re-analysis triggers

A source is re-analysed without being re-uploaded when either applies:

- **The analyser advanced** — a source typed `Unsupported` and stamped with an
  older `analyserVersion` than the running build is a candidate for another pass
- **The rules changed** — after a rule create/update/delete or a feed import,
  sources still typed `Unsupported` are revisited once, since a rule that now
  exists may identify them. This covers sources resting in either terminal
  status: `Analysed`, or `No import routine` (where SourceImporter parks them)

### Status Flow

```
Analysing → OpenVAS Report (Analysed)     [a rule matched]
         └→ Unsupported (Analysed)         [no rule matched]
         └→ Error (File Not Found)         [ResourceManager has no file for it (404)]
```

### Single-routine test sources

When a source carries a `testRoutineId` (a transient "test source" created by the
WebUI's routine-test panel), SourceAnalyser classifies it with **only** that
routine — fetched fresh from AIManager — instead of the active-routine set. This
lets a specific, possibly draft (not-yet-active), routine be exercised against a
real file, including full PDF text extraction, and the result (`{sourceType,
status}`) is written back exactly as for a normal source. No audit events are
emitted for test runs, and SourceImporter skips these sources so no data is
imported. The WebUI deletes the test source once it reads the result.

A test source carrying another module's `testModule` (e.g. `SourceImporter`) is
left untouched.

### Adding support for a new format

No code change is required. In the WebUI:

1. Create an analysis rule under AIManager describing the format
2. Let SourceAnalyser generate a routine for it (or request generation explicitly)
3. Review the generated routine and its validation log; test it against a real
   file using the routine-test panel
4. Mark the routine active

The daemon picks the change up over its AIManager WebSocket and revisits sources
previously left `Unsupported`.

## Status Values

- `Analysing` — source is queued for, or currently under, analysis
- `Analysed` — analysis completed (both for recognised types and `Unsupported`)
- `File Not Found` — ResourceManager answered that the file does not exist (404). Any other failure to fetch it (timeout, 5xx, ResourceManager unreachable) leaves the source `Analysing` for the next sweep (SA-ANA-13)
- `Test failed` — a single-routine test could not be run (test sources only)

`sourceType` is whatever the matching rule returns (e.g. `OpenVAS Report`), or
`Unsupported` when nothing matched, or `Error` when the file could not be fetched.

## Log Messages

The shared logger prefixes each line with a level.

### Startup
```
2026/01/07 10:00:00 [INFO] Starting Tachyonik SourceAnalyser 1.3.0 (go1.24.4, linux/arm64)
2026/01/07 10:00:00 [INFO] Version: 1.1.1
2026/01/07 10:00:00 [INFO] Module AI settings loaded: AI=local-ollama, SystemPrompt=1832 chars
2026/01/07 10:00:00 [INFO] Loaded 4 analysis rules (3 with active routines)
2026/01/07 10:00:00 [INFO] AIManager watcher started
2026/01/07 10:00:00 [INFO] ResourceManager watcher started
```

### Analysis
```
2026/01/07 10:00:05 [INFO] Queueing 1 sources for analysis
2026/01/07 10:00:05 [INFO] Rule 'OpenVAS XML Report' matched source 15 (openvas-report.xml): type=OpenVAS Report, status=Analysed
```

### No match
```
2026/01/07 10:00:07 [INFO] No rule matched for source: notes.txt (ID: 16), marking as Unsupported
```

### Errors
```
2026/01/07 10:00:15 [ERROR] Failed to download file for source 25: unexpected status code: 404
2026/01/07 10:00:20 [ERROR] JS rule 'Draft Rule' analyze error: JS execution aborted: JS execution budget exceeded
```

## Troubleshooting

### Daemon not processing sources

1. Check that sources in ResourceManager have status `Analysing`
2. Check the logs for connection errors to ResourceManager or AIManager, and for
   `ResourceManager watcher started`
3. A source whose status was changed directly in the database is announced by
   no message; the next sweep (at most `sweep_interval_seconds`) picks it up

### Everything is marked "Unsupported"

Usually means no routines are loaded. Check the startup line
`Loaded N analysis rules (M with active routines)`:

- **M is 0** — no rule has an *active* routine. Generate one and mark it active.
- **N is 0** — no analysis rules exist in AIManager, or the connection failed.
- Otherwise the loaded routines genuinely do not match the file; test the rule
  against it with the routine-test panel.

Note that an AI is **not** needed for this — missing routines are a generation
problem, but existing ones run regardless.

### Routines are not being generated

- No AI assigned to SourceAnalyser (Settings → SourceAnalyser), or the assigned
  AI is unreachable or uses an unsupported provider
- The system prompt is empty — generation is refused, and the log says so
- Check the routine's stored validation log in AIManager: a `failed` routine
  records why it was rejected

### A routine keeps timing out

`JS execution budget exceeded` means a routine exceeded `js_exec_timeout_seconds`.
Usually a runaway loop or a catastrophic regular expression in generated code —
regenerate the routine, or raise the budget if the rule is legitimately heavy.

### High CPU usage

- Increase `sweep_interval_seconds` on an installation with very many sources
- Look for routines doing expensive matching over the full content window

## Performance

- **Event-driven** — a source announced as waiting is analysed at once; the
  whole list is listed only by the sweep (every `sweep_interval_seconds`, and on
  reconnects and rule changes)
- **Sequential** — processes one source at a time
- **Bounded I/O** — at most `max_content_bytes` per source (64 KiB by default);
  a PDF or ZIP that fills that window is re-fetched up to `max_pdf_bytes` (32 MiB)
- **Bounded execution** — every routine runs under `js_exec_timeout_seconds`

Memory tracks the largest file being handled plus the goja VMs holding the loaded
routines, so a deployment analysing large documents should size against `max_pdf_bytes`
rather than assume a fixed footprint.

### Scaling Considerations

- Keep the rule set tight: every routine runs against every unmatched source
- The sweep's cost grows with the number of sources; its interval can be raised

## Architecture

- **Events and sweeps** — ResourceManager's WebSocket queues waiting sources; a
  sweep of the whole list is the safety net; one worker analyses the queue
- **Rule execution** — AI-generated JavaScript in an embedded goja (ES5.1) VM,
  under an execution budget
- **Rule source** — analysis rules and routines live in AIManager; live changes
  arrive over its WebSocket connection
- **Content extraction** — pure-Go PDF text extraction via TachyonikLib
- **Signal handling** — graceful shutdown on SIGINT/SIGTERM
- **State** — each source is read fresh before it is analysed; the queue, the
  loaded rules, their compiled routines, and a one-shot "revisit Unsupported"
  flag are held in memory. The rules are rebuilt from AIManager on (re)connect;
  the queue is not kept across a restart

## Integration

### Pipeline Position

```
User Upload → ResourceManager → SourceAnalyser → SourceImporter → AssetManager
                             ↑                ↑
                        (determines         (creates
                         file type)         assets)
```

AIManager supplies the analysis rules and routines; SystemManager receives audit
events and the liveness heartbeat.

### Workflow

1. **ResourceManager** receives an uploaded file, creates a source with status `Analysing`
2. **SourceAnalyser** receives `SOURCE_CREATED`, queues the source, downloads and extracts its text
3. **SourceAnalyser** runs the loaded routines and writes back the source type with the status `Analysed`
4. **SourceImporter** detects the `Analysed` source and processes it
5. **SourceImporter** creates assets in AssetManager

## Example Usage

### Analyzing Uploaded Files

1. Upload a file through ResourceManager (status set to "Analysing")
2. SourceAnalyser processes it as soon as ResourceManager announces it
3. Check the updated status:
   ```bash
   sqlite3 /home/tachyon/data/ResourceManager.db "SELECT id, filename, source_type, status FROM sources WHERE id=15;"
   ```

### Manual Reanalysis

To reanalyze a source:

```bash
# Reset status to trigger reanalysis
sqlite3 /home/tachyon/data/ResourceManager.db "UPDATE sources SET status='Analysing' WHERE id=15;"

# A change in the database is announced by no message: the daemon
# processes it on its next sweep (at most sweep_interval_seconds).
# Setting the status through ResourceManager's API is picked up at once.
```
