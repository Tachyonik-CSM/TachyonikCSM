# ActionExecutor — 6. Operation

Status: **Accepted** · Area code: `OPS`

What an operator can rely on when running ActionExecutor: how it is
configured, what it does at startup and shutdown, how its version is
managed, and how it reports that it is alive. How to build, configure and run
it step by step is in the [module README](../README.md).

## 1. Configuration

**AE-OPS-01** Every setting MUST have a default that runs a local development
setup. A setting MUST be taken from the environment before the configuration
file, and from the file before the default. The file is `./config.yaml`, or
the one `ACTIONEXECUTOR_CONFIG` names.
*Reason: a container sets what differs per deployment in its environment,
without a file of its own.*

**AE-OPS-02** `config.yaml.example` MUST list every setting, with its default,
its environment variable and what it does.
*Reason: an operator learns the settings from it. A setting missing there is
one nobody sets. (Project rule, see CLAUDE.md.)*

**AE-OPS-03** The time limit of a run (AE-RUN-17) MUST be a setting, 280
seconds by default, above 0. The limits of automatic runs (AE-RUN-11, 3 by
default) and of runs from the chat (AE-RUN-07, 6 by default) MUST be settings
above 0; only the environment MAY switch either off, with `0`.
*Reason: an operator must be able to adjust them for an installation without a
rebuild. A run without a time limit would hold its request for good, so it
cannot be switched off. In the file a `0` cannot be told from an absent key,
so the file cannot switch off a guard against loops.*

**AE-OPS-04** A configuration file that exists MUST be used in full or not at
all: one that cannot be read, cannot be parsed, or contains a setting
ActionExecutor does not know MUST stop the daemon at startup, with an error
on standard error naming the file and the fault, and exit code 1. A missing
file MUST NOT: the defaults and the environment then apply (AE-OPS-01).
*Reason: running on defaults it was not meant to use — a developer's service
URLs, an empty service key — is worse than not starting, and a misspelt
setting silently keeps its default.* Values: AE-OPS-05.

**AE-OPS-05** A setting whose value ActionExecutor cannot use MUST stop the
daemon at startup, whether it comes from the environment or the file, every
such setting listed in one error on standard error with exit code 1, naming
the setting, where it came from and the values it accepts. A secret's value
MUST NOT be shown. Usable values are:
- the AI timeout, the run time limit and the heartbeat interval: a whole
  number of seconds above 0;
- the run limits: a whole number above 0, where `0` switches the limit off in
  the environment only (AE-OPS-03);
- the log switches: `true`, `false`, `1` or `0`, in any case;
- the log level: DEBUG, INFO, WARN or ERROR, in any case.

An empty variable counts as not set. In the file a `0` counts as an absent
key; a negative number is refused.
*Reason: the environment is where a container configures the daemon
(AE-OPS-01), so a typo there is as likely as one in the file. A value dropped
without a word runs the daemon on a setting nobody chose; before 2026-11-18
`ACTIONEXECUTOR_LOG_TO_FILE=yes` switched the file log off. This is the same
rule as AG-OPS-15.*

**AE-OPS-06** Which AI generates routines, and with which system prompt, MUST
NOT be configuration of this module: they are read from AIManager (AE-GEN-04).
*Reason: they are set by an administrator in the WebUI and change at run
time.*

**AE-OPS-15** At startup, ActionExecutor MUST log the effective settings: the
URLs of the services it uses, the AI timeout, the run time limit, the run
limits, and the logging. Secrets MUST NOT be logged (AE-SEC-02).
*Reason: a wrong URL or a limit is the usual fault, and the log is where an
operator looks first.*

## 2. Startup and shutdown

**AE-OPS-07** At startup, ActionExecutor MUST, in this order:
1. read the configuration and set up logging;
2. read the module's AI setting and system prompt from AIManager;
3. read the platform API catalogue and build the bridge (AE-IF-05);
4. load the rules and their active routines (AE-GEN-15), and clear the
   generation requests left standing (AE-GEN-02);
5. connect to AIManager for setting changes, and for rule changes, run
   requests, feed imports and catalogue changes — picking up the pending run
   requests once connected (AE-RUN-02);
6. connect to ActionManager for new actions;
7. start the heartbeat (AE-OPS-10).

A service that cannot be reached MUST NOT stop the daemon: it MUST be logged,
and its connection retried until it succeeds.
*Reason: the platform's services start in any order, and restart
independently. A daemon that gives up because AIManager was a second late
must be restarted by hand.*

**AE-OPS-08** When the catalogue or the rules cannot be read at startup,
ActionExecutor MUST read them as soon as AIManager can be reached, and then
pick up the pending run requests. It MUST also read the catalogue and load the
rules again after every reconnect to AIManager.
*Reason: otherwise no routine runs until someone happens to change a rule,
import a feed or register a changed API document, and every Execute meanwhile
fails. AIManager announces a catalogue change only when a manager registers a
document that differs from the one it holds, so nothing else would bring a
missed catalogue. A connection that was down has missed the rule and catalogue
changes announced meanwhile. ActionExecutor tries again every 30 s and on
every reconnect.*

**AE-OPS-09** On SIGINT or SIGTERM, ActionExecutor MUST stop reacting to
messages, let the runs in progress finish and be recorded (AE-RUN-20) for at
most 60 seconds, then stop the heartbeat and exit. A generation in progress
is not waited for; its request is cleared at the next start (AE-GEN-02).
*Reason: a run and the report of its outcome belong together, but a run may
take longer than a container is given to stop. An AI call takes minutes.
The deployment gives the daemon 75 seconds (`stop_grace_period`), of which
the wait takes at most 60.*

## 3. Liveness

**AE-OPS-10** ActionExecutor MUST send a heartbeat to SystemManager under the
name `ActionExecutor`, every `heartbeat.interval_seconds` (10 by default).
*Reason: it has no HTTP endpoint for `/health` (AE-PUR-07). The heartbeat is
how the platform's system status knows it runs.*

## 4. Version

**AE-OPS-11** The version of an ActionExecutor binary MUST come from the git
tag `actionexecutor/X.Y.Z` it was built from. It MUST be shown by
`actionexecutor version` (also `--version`, `-v`) without reading the
configuration, as `help` is, and logged as the first line at startup with
the Go version and platform. A build from an untagged or changed tree MUST say
so in its version; one with no tag at all reports `0.0.0-dev`.
*Reason: an operator reporting a fault must be able to name exactly what runs,
also on a host where the configuration or the log path is not usable. Every
build path — `make build`, `make go-build`, the container image — must inject
it, or a build silently ships the fallback.*

**AE-OPS-12** The module version MUST NOT change behaviour: nothing compares
it and nothing is stamped with it — not the results reported to AIManager,
not the audit entries.
*Reason: it answers "which build is running". Routines carry versions of
their own (AE-GEN-12).*

## 5. Logging

**AE-OPS-13** The log MUST support the levels DEBUG, INFO, WARN and ERROR, to
the console, to a file, or both. It MUST record every failed call to a
service, every routine held back (with the rule and the reason), every run
started with its rule and user, every run that failed or was refused, every
generation with the AI it used, and every action marked handled.
*Reason: "why did this run, or not, and what came of it" is diagnosed from
the log.*

**AE-OPS-14** `log.to_console` and `log.to_file` MUST be taken from the file as
written, `false` included.
*Reason: YAML cannot tell an absent boolean from `false`. Taking it as written
lets the file switch a sink off; the example states both explicitly.*

## 6. Known deviations

None known.

## 7. Open questions

None open.
