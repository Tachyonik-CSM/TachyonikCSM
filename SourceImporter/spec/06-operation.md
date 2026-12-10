# SourceImporter — 6. Operation

Status: **Accepted** · Area code: `OPS`

What an operator relies on: the configuration, startup and shutdown, the
heartbeat, the version and the log.

## 1. Configuration

**SI-OPS-01** Every setting MUST have a default that runs a local development
installation, except the internal service keys, which have none: the service
URLs on `localhost` with their usual ports, `sweep_interval_seconds` 300,
`heartbeat.interval_seconds` 10, and logging at INFO to the console and to
`./sourceimporter.log`.
*Reason: a developer starts the daemon without writing a file first. A key
cannot have a default that is not a known secret.*

**SI-OPS-02** `config.yaml.example` MUST list every setting, with its default,
what it does and the variable that overrides it. Environment variables MUST
take precedence over the file, and the file over the defaults.
*Reason: the example is what an operator copies; a setting missing from it
does not exist for them (project rule, see CLAUDE.md).*

**SI-OPS-03** A configuration file that exists MUST be used in full or not at
all: one that cannot be read or parsed, or that has a key SourceImporter does
not know, MUST stop it at startup with the reason on standard error. Without a
file, it MUST run on the defaults and the environment. `SOURCEIMPORTER_CONFIG`
names the file, `./config.yaml` by default.
*Reason: a misspelt key would otherwise be dropped without a word, and the
daemon would run on a default nobody chose. As SA-OPS-04.*

**SI-OPS-04** A setting whose value SourceImporter cannot use MUST stop the
daemon at startup, with exit code 1 and an error listing every such setting
and what it takes, whether it comes from the file or a variable:
- `sweep_interval_seconds`, the heartbeat interval and `js_exec_timeout_seconds`: a
  whole number of seconds above 0 (the last one `0` too, from the environment
  only, SI-OPS-15);
- `log.to_console`, `log.to_file`: `true`, `false`, `1` or `0`, in any case;
- `log.level`: DEBUG, INFO, WARN or ERROR, in any case.

An empty variable counts as not set. In the file a `0` counts as an absent key;
a negative number is refused.
*Reason: a value dropped without a word runs the daemon on a setting nobody
chose; before 2026-11-18 `SOURCEIMPORTER_LOG_TO_FILE=yes` switched the file log
off, and `SOURCEIMPORTER_POLL_INTERVAL=5s` read as 5. As SA-OPS-15.*

**SI-OPS-15** The execution budget of a routine call (SI-SEC-08) MUST be a
setting, `importer.js_exec_timeout_seconds`, 30 seconds by default. Only the
environment MAY switch it off, with `SOURCEIMPORTER_JS_EXEC_TIMEOUT_SECONDS=0`.
*Reason: an operator must be able to raise it for a slow installation or a
large import without a rebuild (decided 2026-12-07, OPS question 3). In the
file a `0` cannot be told from an absent key, so the file cannot switch off a
guard that protects the daemon. As SA-OPS-03.*

**SI-OPS-05** SourceImporter MUST NOT start without a ResourceManager URL and
internal service key and an AssetManager URL and internal service key, and the
error MUST name the setting.
*Reason: without ResourceManager there is nothing to import, and without
AssetManager nowhere to put it; every call would be refused.*

**SI-OPS-06** The services' settings MUST follow AssetManager's layout: a file
section per service — `resourcemanager:`, `assetmanager:`, `systemmanager:`,
`aimanager:` — with `url` and `internal_service_key`, and the variables
`SOURCEIMPORTER_<SERVICE>_URL` and `SOURCEIMPORTER_<SERVICE>_INTERNAL_SERVICE_KEY`
(`<SERVICE>` one of `RESOURCEMANAGER`, `ASSETMANAGER`, `SYSTEMMANAGER`,
`AIMANAGER`). `RESOURCEMANAGER_DB_PATH` and `ASSETMANAGER_DB_PATH` MUST be
ignored.
*Reason: one layout across the modules, so an operator configuring one knows
the others. A variable without the module's prefix (`RESOURCEMANAGER_URL`)
says nothing about who reads it, and on a host running several modules from
one environment it reaches all of them (decided 2026-12-10, OPS question 1;
as SA-OPS-19). The database paths are left over from before SourceImporter
reached the managers over HTTP.*

**SI-OPS-16** For one release the names before SI-OPS-06 MUST still be read,
each with a warning at startup naming its replacement: the sections
`rscmanager:` and `ai_manager:`, and the variables `RESOURCEMANAGER_URL`,
`RESOURCEMANAGER_INTERNAL_SERVICE_KEY`, `ASSETMANAGER_URL`,
`ASSETMANAGER_INTERNAL_SERVICE_KEY`, `SYSTEMMANAGER_URL`,
`SYSTEMMANAGER_INTERNAL_SERVICE_KEY`, `SOURCEIMPORTER_AI_MANAGER_URL` and
`AIMANAGER_INTERNAL_SERVICE_KEY`. When an old and a new name are both set, the
new one MUST be used and the warning MUST say the old one is ignored. A
warning MUST name the setting, never its value (SI-SEC-02). The release
after, the old sections MUST be refused as unknown (SI-OPS-03) and the old
variables MUST NOT be read.
*Reason: every installed configuration file has `rscmanager:` and
`ai_manager:`, and strict configuration would otherwise stop every
installation at the upgrade. As SA-OPS-20.*

**SI-OPS-17** `importer.poll_interval` and `SOURCEIMPORTER_POLL_INTERVAL` MUST
be accepted for one release, their value ignored, with a warning at startup
naming `sweep_interval_seconds` and the interval in effect. The release after,
the key MUST be refused as unknown (SI-OPS-03) and the variable MUST NOT be
read.
*Reason: every installed configuration carries `poll_interval: 5` from the
template. Refusing it would stop every installation at the upgrade; reading it
as the sweep interval would keep the five-second listing this change removes
(decided 2026-12-10, IMP question 1; as SA-OPS-18).*

**SI-OPS-07** Which AI generates routines, and with which system prompt, MUST
NOT be configuration of this module: they are read from AIManager (SI-GEN-04).
*Reason: they are set by an administrator in the WebUI and change at run time.
As SA-OPS-05.*

**SI-OPS-08** At startup, SourceImporter MUST log its version and the
effective settings: the URLs of the services it uses, the sweep interval and
the logging, and the warnings about settings read under an old name
(SI-OPS-16) or no longer used (SI-OPS-17). Secrets MUST NOT be logged (SI-SEC-02).
*Reason: a wrong URL is the usual fault, and the log is where an operator
looks first.*

## 2. Startup and shutdown

**SI-OPS-09** At startup, SourceImporter MUST, in this order:
1. read the configuration and set up logging;
2. read the module's AI setting and system prompt from AIManager;
3. load the rules and their active routines (SI-GEN-17), and clear the
   generation requests an earlier run left standing (SI-GEN-02);
4. read the record schemas (SI-IF-06);
5. connect to AIManager for setting, catalogue and rule changes;
6. start the heartbeat (SI-OPS-10);
7. connect to ResourceManager for the sources announced as waiting
   (SI-IF-13), and start the worker with its first sweep (SI-IMP-21).

A service that cannot be reached MUST NOT stop the daemon: it MUST be logged,
and its connection retried until it succeeds. On SIGINT or SIGTERM,
SourceImporter MUST finish the source it is importing or re-importing, close
its connections and exit. A further source, and a sweep, MUST NOT start after
the signal; the queue is dropped (SI-IMP-22), and the sources left are
selected again by the next start's sweep. A generation in
progress is not waited for; its request is cleared at the next start
(SI-GEN-02).
*Reason: the platform's services start in any order, and restart
independently. A daemon that gives up because AIManager was a second late
must be restarted by hand. The source being imported is finished, so a stop
leaves none half way (a crash still can; the next start takes it up,
SI-IMP-20); but a queue of many sources, at up to 30 seconds of routine
each (SI-SEC-08), takes longer than a container is given to stop (decided
2026-12-10, OPS question 2). An AI call takes minutes. As SA-OPS-07 and
SA-OPS-09.*

## 3. Liveness

**SI-OPS-10** SourceImporter MUST send a heartbeat to SystemManager under the
name `SourceImporter`, every `heartbeat.interval_seconds` (10 by default).
*Reason: it has no HTTP endpoint for `/health` (SI-PUR-08). The heartbeat is
how the platform's system status knows it runs. As SA-OPS-10.*

## 4. Version

**SI-OPS-11** The version of a SourceImporter binary MUST come from the git
tag `sourceimporter/X.Y.Z` it was built from, in all three build paths (the
module's `make build`, the repository's `make go-build`, the container image).
It MUST be shown by `sourceimporter version` (also `--version`, `-v`) without
reading the configuration, and logged at startup. A build from an untagged or
changed tree MUST say so in its version; one with no tag at all reports
`0.0.0-dev`.
*Reason: an operator reporting a fault must be able to name exactly what runs,
also on a host where the configuration or the log path is not usable. As
SA-OPS-11.*

**SI-OPS-12** Unlike SourceAnalyser's (SA-OPS-12), the build version MUST
decide nothing: what decides a re-import is the import rule's version
(SI-IF-09, SI-IMP-04).
*Reason: tying re-imports to the build would import every source again with
each release. The tag can therefore be raised freely.*

## 5. Logging

**SI-OPS-13** The log MUST support the levels DEBUG, INFO, WARN and ERROR, to
the console, to a file, or both. It MUST record every failed call to a
service, every routine that failed to load or run (with the rule), every
source imported or re-imported with its outcome and the rule, every record
AssetManager refused, and the records that do not fit the schemas
(SI-IMP-12).
*Reason: "why did this file import nothing, or not everything" is diagnosed
from the log.*

**SI-OPS-14** `log.to_console` and `log.to_file` MUST be taken from the file as
written, `false` included.
*Reason: YAML cannot tell an absent boolean from `false`. Taking it as written
lets the file switch a sink off; the example states both explicitly. As
SA-OPS-14.*

## 6. Known deviations

None known.

## 7. Open questions

None open.
