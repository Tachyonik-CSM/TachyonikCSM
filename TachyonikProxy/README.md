<!--
TachyonikProxy
SPDX-FileCopyrightText: 2026 Tachyonik GmbH
SPDX-License-Identifier: AGPL-3.0-or-later
-->

# TachyonikProxy

TachyonikProxy is a standalone, cross-platform MCP (Model Context Protocol) server that runs inside a customer network and exposes locally installed security tools (Nmap, Nikto, sqlmap, …) and upstream MCP servers to the Tachyonik platform. It is delivered as a self-contained binary plus deployment packages (`.deb`, `.rpm`, `.pkg`, `.msi`, `.tar.gz`, `.zip`) and connects to the platform's `ToolManager` over mutual TLS — either by accepting inbound connections (outbound mode) or by dialing out (inbound / reverse-connect mode).

```
┌───────────────────────┐         mTLS         ┌────────────────────────┐
│   Customer Network    │◄────────────────────►│   Tachyonik Platform   │
│                       │                      │                        │
│   TachyonikProxy      │   JSON-RPC / SSE     │   ToolManager          │
│   ├── nmap            │   JSON-RPC / WS      │   ├── ChatAI           │
│   └── nikto           │                      │   └── WebUI            │
│                       │                      │                        │
└───────────────────────┘                      └────────────────────────┘
```

## Table of Contents

- [Building](#building)
- [Deployment Packages](#deployment-packages)
- [Configuration](#configuration)
- [Operation](#operation)
- [Subcommands](#subcommands)
- [Tool Detection](#tool-detection)
- [Built-in tools](#built-in-tools)
- [Local Network Scan](#local-network-scan)
- [Tool Execution](#tool-execution)
- [Communication and Data Workflows](#communication-and-data-workflows)
- [MCP Protocol](#mcp-protocol)
- [Logging](#logging)
- [Enrollment](#enrollment)
- [Platform report](#platform-report)
- [Auto-update](#auto-update)
- [Integration](#integration)
- [Troubleshooting](#troubleshooting)
- [Architecture](#architecture)

## Building

### Prerequisites

- Go 1.24 or later
- GNU Make
- For deployment packages:
  - `nfpm` (`go install github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.43.1`) — `.deb` and `.rpm`
  - `pkgbuild` (Xcode Command Line Tools) — macOS `.pkg`
  - `go-msi` plus WiX (Windows host only) — `.msi`
  - `tar`, `zip` — portable archives

### Native build

```bash
cd TachyonikProxy
make build
```

This produces `dist/bin/tachyonikproxy` for the host platform. The version string is resolved from this module's **namespaced** git tag `tachyonikproxy/X.Y.Z` (e.g. `tachyonikproxy/1.0.0` → `1.0.0`), so it is independent of TachyonikCSM and other modules in the monorepo; with no matching tag it falls back to `0.0.0-dev`. It's embedded via `-ldflags '-X main.version=...'`. Override it deterministically with `make build VERSION=1.0.0`.

> **Packaging requires a clean release version.** The `package-*` targets refuse to run unless `VERSION` resolves to a numeric `x.y.z` — a dirty tree (`1.0.0-dirty`), an off-tag build (`1.0.0-3-gabc123`), or the `0.0.0-dev` fallback are all rejected, so a mislabeled artifact can't be published (the proxy's self-update also requires a purely numeric version). Tag the release commit `git tag tachyonikproxy/1.0.0` or pass `VERSION=1.0.0`.

### Cross-compile all platforms

```bash
make build-all
```

Produces statically linked binaries (`CGO_ENABLED=0`) for:

- `linux/amd64`, `linux/arm64`
- `darwin/amd64`, `darwin/arm64`
- `windows/amd64`

### Dependencies

Dependencies are managed via `go.mod`:

- `github.com/gorilla/websocket` — WebSocket transport for inbound mode
- `github.com/dop251/goja` — embedded JavaScript engine for tool-detection routines
- `gopkg.in/yaml.v3` — YAML configuration
- `golang.org/x/crypto/ssh` — the SSH transport for GMP (see [Built-in tools](#built-in-tools)). Pinned to v0.31.0: later releases require Go 1.26, above this module's 1.24 minimum.

## Deployment Packages

TachyonikProxy is released as a single self-contained binary plus a set of OS-native installation packages. All packaging targets read the cross-compiled, unversioned intermediate binaries from `dist/bin/` (their version is embedded via ldflags) and write the versioned packages into `dist/`.

| Target            | Output                                           | Tooling required        |
|-------------------|--------------------------------------------------|-------------------------|
| `package-deb`     | `tachyonikproxy-<ver>-<arch>.deb` (amd64, arm64) | `nfpm`                  |
| `package-rpm`     | `tachyonikproxy-<ver>-<arch>.rpm` (amd64, arm64) | `nfpm`                  |
| `package-macos`   | `tachyonikproxy-<ver>-darwin-<arch>.pkg`         | `pkgbuild`              |
| `package-windows` | `tachyonikproxy-<ver>-windows-amd64.msi`         | `go-msi` + WiX (on Win) |
| `package-archives`| `.tar.gz` (Linux, macOS) and `.zip` (Windows)    | `tar`, `zip`            |
| `package-all`     | All of the above                                 | All of the above        |

### Layout installed by native packages

| Item             | Linux (`.deb` / `.rpm`)                                   | macOS (`.pkg`)                                            | Windows (`.msi`)                                |
|------------------|-----------------------------------------------------------|-----------------------------------------------------------|-------------------------------------------------|
| Binary           | `/usr/bin/tachyonikproxy`                                 | `/usr/local/bin/tachyonikproxy`                           | `C:\Program Files\Tachyonik\TachyonikProxy\`    |
| Default config   | `/usr/share/tachyonik/tachyonikproxy/config.yaml.default` | `/etc/tachyonik/tachyonikproxy/config.yaml.default`       | bundled with installer                          |
| Active config    | `/etc/tachyonik/tachyonikproxy/config.yaml`               | `/etc/tachyonik/tachyonikproxy/config.yaml`               | `C:\ProgramData\Tachyonik\TachyonikProxy\`      |
| Service unit     | `/lib/systemd/system/tachyonikproxy.service`              | `/Library/LaunchDaemons/com.tachyonik.tachyonikproxy.plist` | Windows Service (`TachyonikTachyonikProxy`) |
| Logs             | `/var/log/tachyonik/`                                     | `/var/log/tachyonik/`                                     | per-config                                      |

`postinstall` scripts create the `tachyonikproxy` system user (Linux), set up the service unit, and install the default config if no `config.yaml` is already present.

### Service lifecycle across install, upgrade and removal

| | enabled (starts on boot) | running afterwards |
|---|---|---|
| Fresh install | yes | no — enroll first, then start once |
| Upgrade of a running proxy | yes | yes, restarted onto the new binary |
| Upgrade of a stopped proxy | yes | no — a stopped service stays stopped |
| Removal | no | no |

Two details make this less obvious than it looks. `preremove` runs on upgrades as well as removals, so it has to branch on its argument — dpkg passes a word (`remove` / `upgrade`), rpm passes a count (`0` on final erase, `1` on upgrade); and the two packagers run the scripts in opposite orders, dpkg doing old-`prerm` → new-`postinst` while rpm does new-`%post` → old-`%preun`. Getting that wrong is invisible in either script read alone, so `scripts/check-package-lifecycle.sh` (via `make check-packaging`) drives real dpkg and rpm transactions and asserts the table above.

### Install script

`install-tachyonikproxy.sh` is the unattended one-liner installer for Linux and macOS. It detects OS and architecture, downloads the matching `.deb`, `.rpm`, or `.tar.gz` from `https://tachyonik.com/download/proxy/`, installs the service unit, and offers a user-space install path when sudo is unavailable. See `INSTALL-SCRIPT-README.md` for details — keep that file in sync with the script (see CLAUDE.md).

## Configuration

### Configuration file resolution

The binary locates its config file by searching, in order:

1. `TACHYONIKPROXY_CONFIG` environment variable — explicit always wins.
2. `./config.yaml` in the current working directory, if it exists (backward compatibility with CWD-based setups).
3. `${XDG_CONFIG_HOME:-~/.config}/tachyonik/tachyonikproxy/config.yaml`, if it exists — the canonical user-space location created by `install-tachyonikproxy.sh`.
4. `/etc/tachyonik/tachyonikproxy/config.yaml`, if it exists — the system location used by the `.deb`/`.rpm` packages.

When no config file exists anywhere, the first of these becomes the write target for `tachyonikproxy enroll`: the system path when running as root, the user XDG path otherwise. So on a user-space install, both enrollment and a plain `tachyonikproxy` work from any directory without `TACHYONIKPROXY_CONFIG`.

**Relative paths inside the config** (TLS certificates, reverse-connect cert/key, `log.file_path`) resolve against the **config file's directory**, not the process working directory. A config plus its `certs/` subdirectory can therefore be moved as a unit — e.g. from a legacy CWD setup into the canonical location:

```bash
mv config.yaml certs/ ~/.config/tachyonik/tachyonikproxy/
tachyonikproxy   # now works from anywhere
```

### Configuration File

```yaml
server:
  port: 9100
  host: "0.0.0.0"

# Mutual TLS authentication — written by `enroll`, do not edit by hand
# tls:
#   ca_cert: "./certs/ca.crt"
#   server_cert: "./certs/server.crt"
#   server_key: "./certs/server.key"
#   allowed_clients:
#     - "toolmanager"

proxy:
  name: "kali-proxy"
  description: "Kali Linux security tools"

log:
  file_path: "./tachyonikproxy.log"
  to_console: true
  to_file: true
  level: INFO  # One of DEBUG, INFO, WARN, ERROR, any case; any other value stops the proxy

# Inbound (reverse-connect) mode is set automatically by `enroll --listen`
# connection_mode: "outbound"  # or "inbound"
# reverse_connect:
#   toolmanager_url: "wss://toolmanager.example.com/proxy/connect"
#   client_cert: "./certs/client.crt"
#   client_key:  "./certs/client.key"

tools:
  - name: "nmap_scan"
    description: "Run an Nmap network scan"
    command: "nmap"
    args_schema: { ... }              # JSON schema for tool arguments
    arg_template: "{{.scan_type}} {{if .ports}}-p {{.ports}}{{end}} {{.target}}"
    timeout: 300                      # seconds
    allowed_exit_codes: [0, 1]
    allowed_chars: "a-zA-Z0-9.:/\\-_, "
    max_output_bytes: 5242880
    max_cpu_seconds: 300
    output_files:
      - arg_flag: "-oX"
        extension: ".xml"
        mime_type: "application/xml"

mcp_servers: []                       # Upstream MCP servers to proxy

allow_remote_config: true             # Allow ToolManager to push tools/mcp_servers
```

### Environment Variables

Environment variables override configuration file values:

| Variable                  | Description                                      | Default            |
|---------------------------|--------------------------------------------------|--------------------|
| `TACHYONIKPROXY_CONFIG`   | Path to the config file                          | auto-detect (see above) |
| `TACHYONIKPROXY_PORT`     | Listening port (outbound) or health port (inbound) | `9100`           |
| `TACHYONIKPROXY_HOST`     | Listening host                                   | `0.0.0.0`          |
| `TACHYONIKPROXY_LOG_LEVEL`| Log level: DEBUG, INFO, WARN or ERROR, in any case | `INFO`           |

### Configuration Priority

1. Environment variables (highest priority)
2. Configuration file
3. Default values (lowest priority)

### A configuration the proxy cannot use

The proxy (and every subcommand that reads the configuration: `enroll`,
`reset-enrollment`, `scan`, `hd-scan`, `self-update`) stops with exit code 1 and
`TachyonikProxy cannot start: <reason>` on standard error — which systemd,
launchd and the Windows service manager keep — when:

- the configuration file exists but cannot be read (for example its
  permissions);
- it cannot be parsed, or a value has the wrong kind (a word where a number
  belongs), with the line;
- `connection_mode` is neither `outbound` nor `inbound` (the case does not
  matter; unset means outbound);
- the log level, from `log.level` or `TACHYONIKPROXY_LOG_LEVEL`, is not
  DEBUG, INFO, WARN or ERROR (the case does not matter; an empty variable
  counts as unset).

Every such value is listed at once. Before 2026-11-18 an unknown log level fell
back to INFO without a word, so check a deployment's `TACHYONIKPROXY_LOG_LEVEL`
when upgrading.

Running on the defaults instead would start a proxy without its certificates
and pairing. A missing file is still a fresh install: the defaults apply until
enrollment writes it.

**A key the proxy does not know is reported, not refused:** a warning
`unknown setting ignored (line N: field x not found …)` at startup and in the
proxy log, and the proxy keeps running. The proxy rewrites its own file
(enrollment, a remote configuration update), so a newer version can save a key
that an older version reads after a self-update rollback or a pinned
downgrade — and a proxy that does not start at a customer's site cannot be
fixed from TachyonikCSM.

## Operation

### Starting the Server

```bash
./tachyonikproxy
```

On startup the proxy:

1. Locates and loads its config file (see "Configuration file resolution") and applies environment overrides.
2. Initializes logging (file and/or console per config).
3. Builds the local tool registry from `tools:` and registers any upstream `mcp_servers:`.
4. Initializes the MCP JSON-RPC server.
5. Branches on `connection_mode`:
   - `outbound` (default) — starts an HTTPS+mTLS server with the MCP SSE+HTTP transport on `host:port`. **TLS is mandatory**: the proxy refuses to start unless `tls.ca_cert`, `tls.server_cert`, and `tls.server_key` are all set and readable. Enroll the proxy first (`tachyonikproxy enroll …`).
   - `inbound` — starts a `reverseconnect.Dialer` that opens a persistent WebSocket to `reverse_connect.toolmanager_url`, sends a `register` message with the proxy's name, and serves JSON-RPC requests over that single connection. A localhost-only `/health` endpoint is bound on the configured port for local diagnostics. **TLS is equally mandatory here**: `tls.ca_cert`, `reverse_connect.client_cert` and `reverse_connect.client_key` must be set and readable, checked before the dialer starts so unreadable material is diagnosed once instead of retried indefinitely.
6. Waits for `SIGINT` / `SIGTERM` to shut down gracefully (10 second timeout).

### Stopping the Server

Send `SIGINT` (Ctrl+C) or `SIGTERM`:

- Outbound mode: HTTP server is told to stop accepting connections; outstanding requests get up to 10 s to complete.
- Inbound mode: the dialer is signalled, the WebSocket is closed, and the reconnect loop exits.

### Running with Custom Configuration

```bash
# Custom config path
TACHYONIKPROXY_CONFIG=/path/to/config.yaml ./tachyonikproxy

# Verbose logging
TACHYONIKPROXY_LOG_LEVEL=DEBUG ./tachyonikproxy
```

### Running as a Service

- **Linux (systemd)**: `sudo systemctl start tachyonikproxy`
- **macOS (launchd)**: `sudo launchctl load /Library/LaunchDaemons/com.tachyonik.tachyonikproxy.plist`
- **Windows**: `net start TachyonikTachyonikProxy`

A `.deb` / `.rpm` install enables the unit, so it comes up on every boot, but deliberately does **not** start it: a freshly installed proxy is not enrolled yet, and an unenrolled proxy exits on purpose — starting it would only produce a `Restart=on-failure` loop. Enroll first, then start it once by hand.

Upgrades are different: since 1.1.2 a package upgrade restarts the proxy onto the new binary if it was running, and leaves it alone if it was not. Before 1.1.2 every upgrade stopped it (and on `.rpm`, disabled it as well — so it did not return after a reboot). If you upgrade *from* a pre-1.1.2 package, that old version's removal script still runs, so check once afterwards:

```bash
systemctl is-enabled tachyonikproxy && systemctl is-active tachyonikproxy
```

## Subcommands

The same binary handles operational subcommands. Flags may appear before or after the subcommand.

| Command                         | Purpose                                                                 |
|---------------------------------|-------------------------------------------------------------------------|
| *(none)*                        | Start the proxy server                                                  |
| `enroll <enrollment-url>`       | Online enrollment — POST to Tachyonik to fetch TLS material             |
| `enroll --listen [--san <names>]` | Reverse enrollment — wait for Tachyonik to dial in and complete the handshake |
| `reset-enrollment [--force]`    | Delete on-disk certs and clear `tls.*`, `reverse_connect.*`, `connection_mode`, `proxy.name` |
| `scan [--json]`                 | Run the local tool-detection scanner and print results                  |
| `netscan [--network <cidr>] [--ports <list>] [--json]` | Sweep the local network over HTTPS and list what answered |
| `hd-scan [--target <ip\|cidr[,...]>] [--timeout <seconds>] [--json]` | Find alive hosts with TachyonikHD; see [From the command line](#from-the-command-line) |
| `self-update`                   | Check + apply an auto-update; rolls back automatically on health failure |
| `self-update --dry-run`         | Check the auto-update manifest and report what an apply would do        |
| `self-update --status`          | Print the local `update-state.json` summary                              |
| `self-update --bootstrap-layout`| Migrate this install to the versioned-symlink layout (one-shot)         |
| `self-update --reset-rollback-record` | Clear the sticky list of rolled-back versions                     |
| `version`                       | Print version and exit                                                  |
| `help` / `--help` / `-h`        | Show usage                                                              |

Common enrollment flags: `--config <path>`, `--cert-dir <path>`, `--port <port>`, `--insecure` (online only, skip TLS verification), `--force` (skip the "already enrolled" prompt).

## Tool Detection

Tool detection is **driven from ToolManager**, not from a hard-coded list inside the proxy. Detection rules are JavaScript routines that ship from the platform and execute inside an embedded `goja` interpreter on the proxy host.

### How it works

1. **ToolManager** sends a `tools/scan` JSON-RPC request to the proxy with a list of `RoutineInput { name, code, version, sha256 }` entries.
2. **Integrity check**: for each routine the proxy computes `SHA-256(code)` and rejects any routine whose SHA does not match the declared digest, or that comes without one (an error result names it, and the routine is not run). ToolManager always sends the digest recorded when the routine was generated. This finds code changed after it was validated and makes routine versions verifiable. Before 2026-11-18 a routine without a digest was run unchecked.
3. **Sandboxed execution**: each routine runs in a fresh `goja` VM with these host helpers exposed:
   - `which(name)` — wraps `exec.LookPath`; returns the absolute path of `name` on `$PATH`, or `""`.
   - `exec(cmd, args)` — runs a command and returns `{ output, exitCode }` (combined stdout/stderr; `exitCode = -1` if the command was not found).
   - `httpGet(url, options)` — a single bounded HTTPS/HTTP GET returning `{ status, body, error }`. Options: `headers`, `timeout` (ms, capped at 30 s), `skipTLS`. Redirects are not followed.
   - `netscan` — a read-only view of the periodic local-network sweep. See [Local Network Scan](#local-network-scan).
   - `builtinTools()` — the tools shipped inside this proxy, as `[{ name, version }]`, where `version` is the proxy's own. They have no binary to find with `exec()`. A proxy too old to have the function has none of the tools that need it, so a routine checks `typeof builtinTools` first.
4. The routine declares a global `rules` array; each rule has `name`, `description`, and a `detect()` function. The proxy iterates `rules`, calls `detect()`, and collects:
   - `null` / `undefined` → not detected.
   - object `{ version, path, description, host? }` → one detection. If `host` is omitted the proxy fills it with its own primary IPv4 address.
   - **array** of those objects → multiple detections from a single rule (e.g. an HTTP probe that finds the same tool on several endpoints). One `ToolResult` is emitted per array element.
   - thrown exception → reported as an error in the result.
5. The proxy returns one `ToolResult` per detection — detected, not-detected, or errored — so ToolManager can show negative results and surface SHA-256 / JS-execution failures. Each detected result carries `host` and `toolOverviewId`: the latter is the catalogue identity copied from the originating AIManager `scan_rule.tool_overview_id` and is what ResourceManager stores as `tools.tool_id`. The `scan` CLI subcommand uses the same scanner with no input routines for offline diagnostics.
6. If netscan has networks to sweep but has not completed its first sweep since the proxy started, the answer is marked `"incomplete": true` with an `incompleteReason`. Routines that rely on the sweep see no hosts until then. A tool they do not report is therefore unseen rather than gone, and TachyonikCSM adds what the scan found but removes nothing. Once the first sweep has completed, and on a proxy with no networks selected, scans are complete.

### Inspecting the sweep from the command line

```bash
tachyonikproxy netscan                              # banner table
tachyonikproxy netscan --json                       # full records, including response bodies
tachyonikproxy netscan --network 10.0.5.0/24        # a range other than the configured one
tachyonikproxy netscan --ports 443,8443,9392        # ports other than the configured ones
tachyonikproxy netscan --network=192.168.10.0/24 --ports=443 --json
```

```
Network 192.168.178.0/24 · 3 responded · 22.4s

HOST            PORT   STATUS  TLS        SERVER  TITLE
192.168.178.1   443    200     trusted    nginx   FRITZ!Box 7590
192.168.178.42  443    200     untrusted  gsad    OPENVAS SCAN
192.168.178.77  443    200     untrusted  gsad    OPENVAS SCAN
```

This performs its **own** one-shot sweep rather than reading a running daemon's
snapshot — that snapshot lives in the daemon's memory and is deliberately never
written to disk, so a second process has nothing to read. The practical
consequences: the command works with no daemon running (useful for checking a
network before deployment), it costs a full sweep (~24 s at the defaults), and
`netscan.enabled: false` does not suppress it, since running the command is an
explicit request rather than background behaviour.

`--network` and `--ports` override `netscan.network` and `netscan.ports` for
that invocation only — nothing is written back to `config.yaml` and the running
daemon's periodic sweep is unaffected. They are per-run arguments for the same
reason the command ignores `netscan.enabled`: an operator at a shell is making
an explicit request, not changing background behaviour.

The overrides grant no extra reach. A CIDR given on the command line goes
through the same validation as a configured one, so it must still fall inside
`10/8`, `172.16/12`, `192.168/16` or `127/8` and be no wider than `/22`;
anything else is refused. `--ports` takes a comma-separated list, deduplicated
and sorted, each between 1 and 65535. There is no limit on how many — a sweep
that grows too large is bounded by `max_scan_duration_minutes` instead.

Progress goes to stderr and the table to stdout, so `netscan --json` pipes
cleanly. A range the proxy may not sweep is reported on stderr with exit
status 1, naming `--network` or `netscan.network` according to where the value
came from.

### Local `scan` subcommand

```bash
tachyonikproxy scan          # human-readable
tachyonikproxy scan --json   # machine-readable, suitable for piping
```

The CLI form is mainly a debugging aid: with no routines supplied, it shows what the proxy would return if ToolManager pushed an empty routine set — i.e. an empty list. The intended source of truth for detection is the routine library managed by ToolManager.

## Built-in tools

A tool rule normally names a command, and the proxy runs that binary. A rule
whose command is `builtin:<name>` is answered by Go code inside the proxy
instead — for a capability no binary on the host could provide. It appears in
`tools/list` and is called with `tools/call` exactly like any other tool, so
nothing above the proxy needs to know the difference.

| Command | Does |
|---|---|
| `builtin:gmp-get-hosts` | Asks an OPENVAS SCAN appliance for every host asset it holds, over GMP. Reads the appliance's inventory; scans nothing. |
| `builtin:gmp-get-results` | Asks an OPENVAS SCAN appliance for the results of each scan task's latest report, over GMP. Reads existing reports; starts no scan. |
| `builtin:gmp-get-scan-coverage` | Works out which hosts an OPENVAS SCAN appliance scans on a schedule, and how often, from its scan tasks, targets and schedules, over GMP. Returns a `target\|scan-interval` table. Reads the configuration; starts no scan. |
| `builtin:insightvm-get-assets` | Asks a Rapid7 InsightVM Security Console for every asset its account may see, over the console's REST API (v3). Reads the console's inventory; scans nothing. See [Talking to an InsightVM Security Console](#talking-to-an-insightvm-security-console). |
| `builtin:insightvm-get-results` | Asks an InsightVM Security Console for the current vulnerability findings of every asset, with the console's exceptions applied — the counterpart of `gmp-get-results`. Reads existing findings; starts no scan. |
| `builtin:insightvm-get-scan-coverage` | Works out which hosts an InsightVM Security Console scans on a schedule, and how often, from its sites and their scan schedules — the same `target\|scan-interval` table as `gmp-get-scan-coverage`. Reads the configuration; starts no scan. |
| `builtin:hd-scan` | TachyonikHD (Host Detection): finds alive hosts in a private network, for a customer with no security tool that can detect hosts. Unlike the others it sends traffic to the hosts itself. See [Finding hosts with TachyonikHD](#finding-hosts-with-tachyonikhd). |

Arguments of `gmp-get-hosts`, `gmp-get-results` and `gmp-get-scan-coverage`: `host` (required — the
appliance), `port` (default `22`), `sshUser` (default `gmp`). Arguments of `insightvm-get-assets`,
`insightvm-get-results` and `insightvm-get-scan-coverage`: `host` (required — the console), `port` (default `3780`). In the tool rule, mark `host` with
`"x-tachyonik-from": "installation.host"`. TachyonikCSM then fills it from the
selected tool installation instead of asking for it.

A built-in's arguments pass the same checks as a binary tool's before the
built-in runs: the schema's required fields and enums, the `allowed_chars`
allowlist, and the flag-injection guard. The rule for a built-in therefore
needs an `allowed_chars` that covers its arguments, e.g. `a-zA-Z0-9.:_\-` for
`gmp-get-hosts`, `gmp-get-results`, `gmp-get-scan-coverage` and the three `insightvm-…` built-ins.

**For GMP, the result is the appliance's own document, unmodified** — except
for `gmp-get-scan-coverage`, whose answer no single document of the appliance
holds (see below). (The
InsightVM document is the console's own format, trimmed; see below.) `gmp-get-hosts` returns the complete `<get_assets_response>` as an output file named
`openvas-host-assets-<appliance>-<UTC timestamp>.xml` (`application/xml`).
ToolManager stores it as a source, and the platform's analysis and import rules
turn it into assets, the same way they handle an Nmap or OpenVAS report file.
The proxy reads only the status and the asset counts. It does not interpret the
hosts, so nothing the appliance reports is lost on the way. The text result is
a one-line summary: how many hosts were fetched, from where, and as which file.

GMP pages results, by default 10 rows. The request therefore asks for all rows
(`filter="first=1 rows=-1"`). A response that holds fewer assets than the
appliance says exist is refused as a partial page rather than passed on as the
inventory. The document is capped by the rule's `max_output_bytes` (default
10 MB, roughly 3,000 hosts at about 3 KB each), checked while reading. A larger
inventory fails with a message to raise the limit.

`gmp-get-results` first asks for every scan task (`<get_tasks usage_type="scan">`,
so compliance audits are left out) and takes each task's `last_report`; a task
that has never finished a run is skipped. For each of those reports it sends
`<get_results details="1" filter="report_id=<id> apply_overrides=1 min_qod=70
first=1 rows=-1"/>` — overrides applied and a quality of detection of at least
70 %, the appliance's own default view — and returns the complete
`<get_results_response>`, unmodified, as one output file per task:
`openvas-results-<appliance>-<task id>-<UTC timestamp>.xml`. One file per task
rather than one combined file, because combining them would be a format of the
proxy's own. A partial page is refused as above. Here `max_output_bytes` caps
all files of a call together. As a guide, the appliance this was built against
answered with about 2.7 KB per result (813 results from 3 tasks, 2.2 MB).

`gmp-get-scan-coverage` asks for every scan task (`<get_tasks usage_type="scan">`,
which carries each task's target and its schedule's iCalendar text) and every
target (`<get_targets>`, the hosts and excluded hosts), both as complete lists
as above, and works out the table in `internal/gmp/scancoverage` (the GMP
reading and the iCalendar recurrence) with `internal/scancoverage` (the host
lists, exclusions and the table, shared with `insightvm-get-scan-coverage`):

- **Tasks left out:** without a schedule; whose schedule does not repeat (no
  `RRULE`) or has no run left (`UNTIL` passed, `COUNT` used up); whose schedule
  or target is in the trash. Each is logged with the reason.
- **Interval:** the longest wait between two runs, in whole days rounded up,
  at least 1 — hourly every *n* hours ⌈*n*/24⌉, daily *n*, weekly 7*n* or the
  longest gap between the chosen weekdays (Monday to Friday: 3), monthly 31*n*
  (35 with "the first Monday"), yearly 366*n*. A rule using parts the
  appliance's scheduler does not write is refused, and the task left out.
- **Targets:** a comma list becomes one row per entry, in one of four forms: an
  address, a CIDR network, a full range `first-last` (the short form
  `10.0.0.1-9` is written out), or a hostname. Excluded addresses are cut out
  of the spans, so a `/24` with one exclusion becomes two ranges; excluded
  hostnames cannot be cut out of an address span and are ignored. A target
  scanned by several tasks keeps the shortest interval.

The output file `openvas-scan-coverage-<appliance>-<UTC timestamp>.txt`
(`text/plain`) is the header line `target|scan-interval` and one
`<target>|<days>` line per target, addresses in address order, then hostnames.
A table without rows is returned too: nothing scanned on a schedule is an
answer. `max_output_bytes` caps each of the two GMP answers.

### Finding hosts with TachyonikHD

`builtin:hd-scan` (`internal/hostscan`) answers one question quickly: which
addresses in this network are alive. It reports no services and no hostnames.
It is shipped with the proxy but treated as an ordinary tool: it has a catalogue
entry with the capability "Host detection", a tool rule, and a scan rule, which
finds it through the `builtinTools()` helper ([Tool Detection](#tool-detection)).

**Argument:** `target` — an IPv4 address, a CIDR range, or a list of them
separated by commas or spaces, the same argument a rule running Nmap takes. The
rule's `allowed_chars` must cover it, e.g. `a-zA-Z0-9.:/,\- `. Refused with an
error saying why: anything outside `10/8`, `172.16/12`, `192.168/16` and `127/8`
(the same ranges as the [local network scan](#local-network-scan)), more than
65536 addresses in one run, hostnames, and IPv6. One scan runs at a time per proxy
process; the `hd-scan` subcommand runs in a process of its own, so it is not held
back by a scan the platform started.

**How it scans.** The proxy normally has no raw-socket rights, so it uses what an
unprivileged process has:

| Step | Finds | Limits |
|---|---|---|
| ICMP echo, two rounds at up to 5000 packets per second | Hosts that answer ping; these skip the TCP step | Needs an ICMP socket: unprivileged on Linux (`net.ipv4.ping_group_range`) and macOS, or raw as root or administrator. Without one the step is skipped and the result says so. |
| TCP connect to ports 443, 80, 22, 445 and 3389, 1 second, at most 1024 connections at once, stopping at the first answer | Hosts that accept or refuse a connection | Hosts that silently drop everything |
| The neighbour table (`/proc/net/arp`, Linux only), read last | Hosts on the proxy's own subnet that dropped the probes but answered ARP, and the MAC address of every host found there | Own subnet only; an entry can briefly outlive its host |

**How long it takes.** A silent address costs one 1-second connect. By calculation,
the worst case with nothing answering is a few seconds for a `/24` and about six
minutes for a `/16`. It stops at 90% of the rule's `timeout` and returns what it
found, marked incomplete, so a rule covering a `/16` wants a `timeout` of about
`600`, which is also as long as ToolManager waits for a tool.

**The result** is a one-line summary, plus an output file
`tachyonikhd-hosts-<UTC timestamp>.json` (`application/json`). ToolManager stores it
as a source, and the platform's analysis and import rules turn it into assets:

```json
{
  "tool": "TachyonikHD",
  "schemaVersion": 1,
  "target": "192.168.178.0/24",
  "startedAt": "2026-11-09T14:05:06Z",
  "durationMs": 2140,
  "addressesProbed": 254,
  "complete": true,
  "icmpUsed": true,
  "warnings": [],
  "hosts": [
    { "ip": "192.168.178.1", "detectedBy": ["icmp", "neighbour"], "mac": "aa:bb:cc:dd:ee:01" }
  ]
}
```

`warnings` also carries a caution when nearly a whole range is known only from
refused connections, since a firewall answering for absent addresses looks exactly
like that. The scan cannot tell the two apart, so such hosts may not exist.

#### From the command line

```bash
tachyonikproxy hd-scan                                  # the proxy's own network
tachyonikproxy hd-scan --target 192.168.10.0/24         # another range
tachyonikproxy hd-scan --target 10.0.0.5,10.0.1.0/28    # several, comma-separated
tachyonikproxy hd-scan --target 10.20.0.0/16 --timeout 600 --json > hosts.json
```

```
Target 192.168.178.0/24 · 3 alive among 254 address(es) · 2.1s

HOST           DETECTED BY     MAC
192.168.178.1  icmp,neighbour  aa:bb:cc:dd:ee:01
192.168.178.5  tcp,neighbour   aa:bb:cc:dd:ee:05
192.168.178.9  icmp            -
```

The subcommand scans with the same code and within the same limits as the
built-in tool. Without `--target` it scans the network the [local network
scan](#local-network-scan) uses by default: `netscan.network`, or the `/24`
around the proxy's primary address. Like `netscan` it needs no running daemon
and no platform connection, and it writes nothing to disk.

`--timeout` (default 300 seconds) ends the scan and prints what was found, as
does Ctrl-C; the result is then marked incomplete. Progress and warnings go to
stderr. `--json` prints exactly the document the tool returns, so the output can
be uploaded as a source and the platform's analysis and import rules recognise
it — useful for a network the platform cannot reach yet. A target that may not
be scanned, or a bad flag, exits with status 1; a scan that ran, complete or not,
with status 0.

It needs no root. Without the right to an ICMP socket it scans by TCP only, and
says so in a warning.

### Talking to an OPENVAS SCAN appliance

`internal/gmp` is a GMP client re-implemented in Go, so the proxy needs no
gvm-tools or Python on its host. It speaks GMP **over SSH**, which is what
current appliances offer — Greenbone's own manual calls the older TLS transport
(port 9390) deprecated, and on a Greenbone OS 25 appliance that port is simply
closed. The session is opened the way python-gvm does it: connect as the `gmp`
SSH account, start a session with an *empty* command (that account's shell is
the gvmd relay), and exchange XML over stdin and stdout.

Two things about authentication, both verified against Greenbone OS 25.0.7:

- **The SSH password does not matter.** The `gmp` account is a gateway into
  gvmd; an empty, a wrong and the right password all open the channel. The proxy
  sends an empty one.
- **The GMP user is what authenticates.** It comes from the credential linked to
  the tool installation in TachyonikCSM, and is refused cleanly by the appliance
  when wrong.

### Talking to an InsightVM Security Console

`internal/insightvm` is a client for the Security Console's REST API v3. It is
built from Rapid7's published OpenAPI document for that API
(`help.rapid7.com/insightvm/en-us/api/api-v3.json`, version 3.1.0 checked),
**not yet against a console**: field names, paging and error shapes are the
specification's. `TestLiveInsightVMFlow` (`internal/tools/builtin_insightvm_live_test.go`)
runs all three built-ins against a real console and logs what came back:

```
INSIGHTVM_LIVE_HOST=… INSIGHTVM_LIVE_USER=… INSIGHTVM_LIVE_PASSWORD=… \
  go test ./internal/tools/ -run LiveInsightVM -v -timeout 20m
```
Rapid7's cloud APIs (InsightIDR, the Insight Platform) belong to other products,
use API keys, and are not what this talks to.

- **Transport:** HTTPS to `https://<console>:3780/api/3/…`, HTTP Basic with the
  credential linked to the tool installation. Redirects are reported, never
  followed, so the `Authorization` header cannot be carried elsewhere; a proxy
  configured in the environment is not used, since the console is on the local
  network.
- **Two-factor authentication** is not supported: the API then also wants a
  time-based `Token` header, which cannot be stored with a credential. Use an
  account without 2FA; one with it is refused like a wrong password.
- **Paging:** `GET /api/3/assets?page=N&size=100&sort=id,ASC`, every page. An
  inventory that ends short of the total the console reported, that
  changes its total while it is read, or that returns an asset twice is refused
  rather than passed on as the inventory.
- **Two response shapes.** The API document contradicts itself: its prose shows
  a page as `{"resources": […], "page": {"totalResources": …}}`, its schemas as
  `{"content": […], "page": {"totalElements": …}}`. Both are read, for every
  collection; an answer with neither list is refused rather than taken for an
  empty one. The documents passed on always use `resources` / `totalResources`.
- **The console's own format, trimmed.** The pages are joined into one answer
  of the shape `GET /api/3/assets` has — `resources` and `page` — as if every
  asset had come on a single page. Nothing is added; trimming only deletes. A
  full InsightVM asset carries its software, services, files, users and scan
  history and can run to tens of kilobytes, so a few hundred hosts would exceed
  what a source may be. Each asset keeps `id`, `ip`, `addresses`, `hostName`,
  `hostNames`, `mac`, `ids`, `os`, `osCertainty`, `osFingerprint` (without its
  `configurations`), `type`, `riskScore`, `rawRiskScore`, `vulnerabilities`
  (the counts), `assessedForVulnerabilities`, `assessedForPolicies`, and
  `history` reduced to its latest assessment — the newest entry of type `SCAN`,
  `AGENT-IMPORT` or `SCAN-LOG-IMPORT`, as the console sent it; left out when
  there is none. The `links` are dropped, at page level and in each asset: they
  point at the console's pages, which no longer match. That is about 1 KB per
  asset.

The result is one output file, `insightvm-host-assets-<console>-<UTC
timestamp>.json` (`application/json`); the file name is what records the
console and the time:

```json
{
  "resources": [
    { "id": 282, "ip": "182.34.74.202", "hostName": "…",
      "history": [ { "date": "2018-04-09T06:23:49Z", "type": "SCAN", "scanId": 28, "version": 8 } ],
      "…": "…" }
  ],
  "page": { "number": 0, "size": 250, "totalPages": 1, "totalResources": 250 }
}
```

The document is capped by the rule's `max_output_bytes` while it is built.

**`insightvm-get-results` — the current findings.** InsightVM keeps no per-scan
result list in its API; it keeps each asset's current findings, the outcome of
its latest assessment, which are the counterpart of an appliance's latest
report. Read in three steps: the inventory as above; `GET
/api/3/assets/{id}/vulnerabilities` (paged) for every asset whose vulnerability
counts are not all zero; `GET /api/3/vulnerabilities/{id}` once per distinct
vulnerability found. At most 4 requests run at a time; the rule's `timeout`
bounds the whole call (900 s suggested). The console's exceptions apply, as an
appliance's overrides do: results `…-with-exception-applied` and findings whose
every instance is excepted (`invulnerable`) are left out, and so is an asset left
without findings. One output file, `insightvm-results-<console>-<UTC
timestamp>.json`, trimmed as the assets are (links dropped everywhere):

```json
{
  "resources": [
    { "id": 282, "ip": "10.0.0.5", "…": "the asset as insightvm-get-assets keeps it",
      "findings": [
        { "id": "ssl-cve-2016-2183-sweet32", "status": "vulnerable", "since": "…", "instances": 1,
          "results": [ { "port": 443, "protocol": "tcp", "status": "vulnerable-version", "since": "…", "checkId": "…" } ] } ] } ],
  "vulnerabilities": [
    { "id": "ssl-cve-2016-2183-sweet32", "title": "…", "severity": "Severe", "severityScore": 4, "riskScore": 0,
      "cvss": { "v2": { "score": 5 }, "v3": { "score": 7.5, "vector": "…" } }, "cves": ["CVE-2016-2183"],
      "categories": ["…"], "added": "…", "published": "…", "modified": "…", "exploits": 0, "malwareKits": 0,
      "denialOfService": false, "fixAvailable": true } ]
}
```

A finding keeps `id`, `status`, `since`, `instances` and its results' `port`,
`protocol`, `status`, `since`, `checkId`, `key` and `reintroduced`; the result's
`proof` (HTML, often several KB) and `exceptions` are dropped. A vulnerability
keeps what names and scores it; its `description` and `pci` are dropped — the
console keeps them. About 0.5 KB per finding; capped by `max_output_bytes`.

**`insightvm-get-scan-coverage` — the scan coverage.** The same table as
`gmp-get-scan-coverage` (`internal/scancoverage`, shared), so the platform's
analysis and import rules for it apply unchanged. Read from `GET /api/3/sites`,
and per site `scan_schedules`, `included_targets`, `excluded_targets`,
`included_asset_groups` and `excluded_asset_groups`:

- **Schedules left out:** disabled; without `repeat` (one-off); without
  `nextRuntimes` (nothing left to run); repeating in a unit not listed below.
  Each is logged with the reason.
- **Interval** in whole days, at least 1: `hour` *n* → ⌈*n*/24⌉, `day` *n* → *n*,
  `week` *n* → 7*n*, `date-of-month` *n* → 31*n*, `day-of-month` *n* ("the third
  Friday") → 35*n* — the longest wait between two runs, as for GMP.
- **Targets:** the schedule's own subset (`assets`) where it names one, else the
  site's scope. Addresses, CIDR networks, ranges (InsightVM's `a - b` becomes
  `a-b`) and hostnames as written; excluded addresses cut out of the spans. An
  asset group stands for the addresses of its current members, a dynamic site
  for those of its current assets — membership as of the call. A target scanned
  by several schedules keeps the shortest interval.

The output file is `insightvm-scan-coverage-<console>-<UTC timestamp>.txt`
(`text/plain`). A table without rows is returned too.

**Permissions.** The assets and the findings need an account that may see the
assets; the scan coverage one that may read the sites, their scan schedules
and targets (site-owner rights or "Manage Sites", depending on the console's
role setup). A missing permission is reported as such (403), naming what could
not be read.

### Credentials and host keys

A built-in receives the credential linked to the tool installation. It arrives
in the `tools/call` params **beside** `arguments`, never inside them: arguments
are checked against a character allowlist, rendered into command lines and
echoed in errors, and a password must go through none of that. A binary tool
never receives it at all. It is not logged, not written to disk, and held only
for the call; the channel it arrives over is the mutually authenticated TLS
connection to ToolManager.

**Host keys are verified, not trusted.** The appliance's SSH host key must match
the fingerprint confirmed for that installation in TachyonikCSM. With none
confirmed yet the connection is refused and the offered fingerprint is reported,
so it can be checked and confirmed — and the credential is not sent until it is,
since handing a password to an unverified host is exactly what pinning prevents.
A key that changes after being confirmed is refused with a warning that the
appliance was reinstalled or is being impersonated.

**An InsightVM console's TLS certificate is pinned the same way.** It is
self-signed on most installations, so chain verification could not succeed and
is replaced by the pin: the SHA-256 fingerprint of the certificate, in the form
`SHA256:AB:CD:…` (upper-case hex pairs, as browsers show it), kept where an SSH
host key is. The pin is checked during the TLS handshake, so with none confirmed
— or a different one presented — the connection ends before any request, and so
before the credential, is sent.

### `credential/test`

An MCP method beside `tools/call`, used by the *Test credential* button in
TachyonikCSM. Its `protocol` names the built-in family: `gmp` signs in to the
appliance and asks its version; `insightvm` reads a single asset from the
console, which tests exactly the permission the inventory needs and reports how
many assets the account can see. Neither does any work on the target. The answer
is a verdict a UI can act on: signed in, key not yet confirmed (with its
fingerprint), key changed, or credential refused. `keyKind` says whether the
fingerprint is an SSH host key (`ssh`) or a TLS certificate (`tls`).

**The tool's version, once logged in.** A successful test answers `version`,
and every successful call of a GMP or InsightVM built-in answers `toolVersion`
beside `content` (`docs/plans/tool-version-on-login.md`), which TachyonikCSM
shows in place of the version detection found without a login:

- **GMP:** `get_version` on the authenticated session. The appliance's own
  release where the answer names one (`vendor_version`), else the protocol
  version labelled `GMP 22.7` — the release line, not the appliance's release.
- **InsightVM:** `GET /api/3/administration/info` → `version.semantic`
  (`6.6.282`). An account that may not read it simply reports no version.

Read after the work is done, and never a condition: a version the tool will not
give leaves it empty without failing the test or the call. At most 64
printable characters.

### `web/certificate`

An MCP method used by the *Read certificate* button in a tool's settings in
TachyonikCSM. It takes the `url` of the tool's web interface (`https` only),
completes a TLS handshake with it and reports the certificate presented: its
`fingerprint` (`SHA256:AB:CD:…`, as a browser's certificate viewer shows it),
subject, issuer, names and validity, and whether it names the address, is
self-signed or has expired. No request is sent, nothing is logged in to, and no
credential is involved. The user confirms the fingerprint once; when they later
open the web interface from TachyonikCSM, it shows the fingerprint their
browser has to show, so a different system at the same address is recognised.
A proxy older than this method answers "Method not found", which TachyonikCSM
reports as "update the proxy".

## Local Network Scan

Some tools are recognised not by a binary on this host but by a web interface on
a neighbouring one. Probing for those from inside a detection routine does not
work: a `/24` is 254 addresses, each `exec("curl", …)` is synchronous, and a
routine has a 30-second budget. The sweep would also be repeated by every rule
that needed it.

So the proxy does the probing itself, on a schedule, and routines match against
the collected responses.

### What it does

Once at startup and then every `interval_minutes`, the proxy issues an HTTPS
`GET /` to every address in its local network on each configured port,
concurrently, and caches what came back. Certificate validation is deliberately
not required — appliances routinely ship self-signed or expired certificates,
and the goal is to find them. Whether the certificate *would* have validated is
recorded per host as `tlsTrusted`.

The sweep runs in its own goroutine. It never blocks the MCP server, and
routines only ever read the last completed snapshot.

While a sweep runs, MCP `activity/get` answers its networks, ports, start and
progress (probes done out of all), so the platform can show it on the proxy in
the dashboard's Tools chart.

TachyonikCSM can also start a sweep at once ("Scan network now", MCP
`netscan/run`); the schedule is not moved, and only one sweep runs at a time —
a scheduled one that falls due meanwhile is skipped. When a sweep finishes,
ToolManager asks for its result (MCP `netscan/get`) and TachyonikCSM keeps it as
the proxy's last network scan: every address and port that answered, with its
status, certificate, page title and `Server` header. The page bodies stay on
the proxy, for the routines.

### The range is always private

A sweep covers the proxy's **own** network, plus any **added** ones.

The own network — the default — is derived from this host's primary IPv4 as a
`/24`, or set explicitly with `netscan.network`. It is the proxy's fact about
where it was installed: TachyonikCSM can switch it off, but cannot change or
remove it. It must fall inside `10/8`, `172.16/12`, `192.168/16` or `127/8`,
and be no wider than `/22`. A proxy holding a public address logs that netscan
is disabled and carries on — it will not sweep its neighbours.

Added networks (`netscan.extra_networks`, or the Edit Proxy dialog) face the
same private-range rule and a stricter size limit: **at most a `/24`**. The own
network's size is a fact about the installation; an added one is a typed range,
where one character is the difference between 254 addresses and four thousand.
An added network that fails either rule is skipped with a warning and the rest
are still swept — one bad entry must never switch scanning off altogether.

Selecting nothing at all — the own network disabled and none added — is
allowed. The sweep then idles and reports itself **not ready**, which is how a
routine is told it has no basis to judge either way.

This is why a detection rule does **not** need to check that it is on a private
network before scanning: the platform guarantees it, however the range arrived.

### Setting the ports from TachyonikCSM

The port list can also be configured centrally, per proxy, in TachyonikCSM's
**Edit Proxy** dialog. A proxy that names no list of its own follows the
installation default set under **System → Settings → Proxy defaults** (admin
only), where the ports sit beside a free-text note for recording why each one
is there; clearing a proxy's own list returns it to that default, and revising
the default moves every proxy that has not overridden it.

Note what that means for a proxy configured by hand: once an installation
default exists, it is pushed to any proxy without its own list, overriding a
locally edited `netscan.ports`. To keep a proxy on its local configuration,
give it that same list explicitly in the Edit Proxy dialog.

A configured list rides along with the tool configuration that
ResourceManager already pushes to every enrolled proxy, as a `netScanPorts`
field on MCP `config/update`. The proxy validates it (each entry a port,
1-65535, no duplicates), applies it to the **next** sweep without restarting,
and persists it to `netscan.ports` in `config.yaml` so it survives one.

The **networks** ride along the same way, as `netScanDefaultEnabled` and
`netScanExtraNetworks`. What is never sent is the proxy's own network itself —
only whether to include it — so a proxy that moves to another subnet keeps
sweeping the right range without the platform being told. The proxy reports
that network back through MCP `config/get` when it connects, which is the only
way TachyonikCSM learns it at all.

Nothing changes for a proxy whose list is not set centrally: the field is then
absent from the push and the local `netscan.ports` stands. This matters more
than it sounds — `config/update` arrives every few minutes, so an absent field
has to mean "leave it alone" rather than "clear it".

How many ports and how many networks may be configured is TachyonikCSM's
policy (`proxy.max_netscan_ports` and `proxy.max_netscan_networks` in
ResourceManager's configuration, 32 and 8 by default), enforced when an admin
saves. The proxy imposes no second *count* limit of its own: a list an admin
was just told was acceptable must not then be refused here for a reason they
cannot see. The private-range and `/24` rules are different — those are safety
bounds on what this proxy may probe, so it enforces them whatever arrives. As always, `max_scan_duration_minutes`
remains the backstop on a sweep that grows too large.

Remote configuration requires `allow_remote_config`, which enrollment sets and
unenrolling clears. A proxy configured by hand and never enrolled keeps its
local list.

### The `netscan` JS API

```js
netscan.info()                     // { network, ready, scanning, lastScan, durationMs, hostCount }
netscan.hosts()                    // every address that responded
netscan.find(substring)            // hosts whose body contains substring
netscan.findMatching(regexString)  // hosts whose body matches the pattern
netscan.get(ip[, port])            // one host record, or null
```

Each host record:

```js
{ ip: "192.168.178.42", port: 443,
  url:      "https://192.168.178.42:443/",       // what was probed
  finalUrl: "https://192.168.178.42:443/login",  // where it ended up
  status: 200, body: "…", title: "OPENVAS SCAN",
  headers: { "server": "gsad", "location": "…" },
  tlsTrusted: false,
  certSubject: "CN=gsad", certIssuer: "CN=Greenbone",
  certDnsNames: ["openvas.local"], certNotAfter: "2027-04-01T00:00:00Z",
  error: "" }
```

`title` is the `<title>` text, extracted for you — it is the marker most web
interfaces are identified by.

**Redirects are followed, but only back to the same address.** An appliance that
answers `/` with a `302` to `/login`, or redirects `443` to a product port such
as `9392`, is followed and the real page is what gets stored; `finalUrl` shows
where it landed. A redirect that leaves the probed address is *not* followed —
that would reach a host the sweep never selected and attribute its page to this
record — so the `3xx` and its `location` header are stored instead, which is
still a usable signal. Chains are bounded at 3 hops.

**When the body is useless, use the certificate.** A service behind an
authentication wall, or one whose root serves an empty shell that fills itself
in via JavaScript, still presents a certificate. `certSubject`, `certIssuer` and
`certDnsNames` frequently name the product outright and are often the only thing
worth matching on for such a host.

**Always check `netscan.info().ready` first.** It is `false` until the first
sweep completes, and an empty host list then means "not looked yet", not "not
present" — a routine that skips this check reports every network tool absent
for the first minute after the proxy starts.

### Example

Detecting an OpenVAS/Greenbone web interface anywhere on the local network:

```js
var rules = [{
  name: "OPENVAS SCAN",
  description: "OpenVAS/Greenbone web interface on the local network",
  detect: function () {
    if (!netscan.info().ready) return null;

    var hits = netscan.find("<title>OPENVAS SCAN</title>");
    if (hits.length === 0) return null;

    var out = [];
    for (var i = 0; i < hits.length; i++) {
      out.push({
        name: "OPENVAS SCAN",
        host: hits[i].ip,
        version: "unknown",
        description: "Detected via HTTPS at " + hits[i].url
      });
    }
    return out;
  }
}];
```

Returning an array produces one `ToolResult` per discovered host, each keeping
the address it was found at.

### Configuration

| Setting | Default | Meaning |
|---|---|---|
| `enabled` | `true` | Sweep at startup and on each interval |
| `interval_minutes` | `60` | Time between sweeps |
| `network` | `""` | The proxy's own network. Explicit CIDR; empty derives the `/24` from the primary IPv4 |
| `network_enabled` | `true` | Whether to sweep that network. Absent means yes |
| `extra_networks` | `[]` | Additional CIDRs to sweep, each at most a `/24` and private. Written here when TachyonikCSM pushes a selection |
| `ports` | `[443]` | Ports probed per address; each one multiplies the sweep |
| `concurrency` | `32` | Simultaneous probes — the main tuning knob |
| `timeout_seconds` | `3` | Per-probe timeout |
| `max_body_bytes` | `65536` | Response bytes cached per host |
| `max_scan_duration_minutes` | `10` | Hard stop for one sweep |

`concurrency` and `timeout_seconds` set the wall-clock cost: a `/24` where
nothing answers takes roughly `254 / concurrency × timeout_seconds` — about 24
seconds at the defaults. Raising concurrency shortens that but uses more file
descriptors and makes the sweep more conspicuous to network monitoring; 8 is a
reasonable conservative value.

### Operational notes

- **This is active scanning.** Every address in the range is connected to on
  each cycle. On a monitored network that can raise IDS alerts — set
  `enabled: false` if that is unwanted.
- **Cached bodies live in memory only.** They are bounded, replaced on each
  sweep, never written to disk, and never sent to ToolManager wholesale; only
  what a routine returns leaves the proxy.
- Routines supplied by ToolManager can read those cached bodies. That is the
  point of the feature, but it does mean a routine sees page content from hosts
  on the local network.

## Tool Execution

For tools listed under `tools:` in `config.yaml`, the proxy is itself the executor. When a `tools/call` request arrives:

1. The named tool is looked up in the local registry.
2. Arguments are validated against `args_schema` (basic JSON-schema check, including `enum` membership) and the optional `allowed_chars` allowlist (regex character class). Any character outside the allowlist rejects the call. A flag-injection guard additionally rejects any value whose whitespace-separated fields begin with `-` (except `enum`-constrained fields), so an argument cannot smuggle extra command-line flags.
3. The shell-free argv is rendered from `arg_template` (Go `text/template`) using the supplied arguments.
4. If `output_files` are configured, the proxy creates a temp file per output, substitutes its path into the template's `arg_flag`, and reads the file back after execution.
5. The command is executed with `os/exec` under context-bound limits:
   - `timeout` (seconds, default 120). The tool runs in its own process group; on timeout the whole group is killed.
   - `max_output_bytes` (default 10 MiB; combined stdout+stderr, bounded as it streams)
   - `max_cpu_seconds`, `max_memory_mb` (POSIX `setrlimit` where supported)
   - `max_processes`, `max_file_size_mb` (optional `RLIMIT_NPROC` / `RLIMIT_FSIZE`, Linux-only; `0` = unlimited)
   - `allowed_exit_codes` — non-listed exit codes flag the result as `isError`.

   The command also runs with a sanitized environment (a small allowlist; `PATH` always present), so executed tools never inherit the proxy's secrets.
6. Output files are returned as base64 `resource` content blocks alongside the textual stdout in the MCP `tools/call` response.

For **upstream MCP servers** listed under `mcp_servers:`, the proxy advertises their tools alongside its own and forwards `tools/call` requests transparently.

## Communication and Data Workflows

TachyonikProxy supports two mutually exclusive connection modes. The mode is decided at enrollment time and recorded in `config.yaml` as `connection_mode`.

### Outbound mode (default)

```
┌──────────────┐         HTTPS + mTLS (server-side)        ┌──────────────┐
│ ToolManager  │ ─── GET /mcp/sse ───────────────────────► │              │
│              │ ◄── event: endpoint /mcp/message?...      │ TachyonikProxy │
│              │ ─── POST /mcp/message {jsonrpc} ────────► │              │
│              │ ◄── event: message {jsonrpc result} ───── │              │
└──────────────┘                                            └──────────────┘
```

- The proxy binds an HTTPS listener on `server.host:server.port` (default `0.0.0.0:9100`).
- mTLS is mandatory: `tls.ca_cert`, `tls.server_cert`, and `tls.server_key` must all be configured. The proxy will not start in outbound mode without them. Client certificates are accepted only if their CN/DNS matches `tls.allowed_clients`, which must be **non-empty** — the proxy refuses to start with an empty `allowed_clients` rather than accepting any CA-signed certificate.
- The MCP transport is **SSE+HTTP**:
  - `GET /mcp/sse` — Server-Sent Events stream (server → client). The first event is `event: endpoint` carrying the per-session URL the client must POST requests to.
  - `POST /mcp/message?sessionId=…` — JSON-RPC requests (client → server). Responses are pushed back over the SSE channel of that session.
- `GET /health` returns `{"status":"ok","mode":"outbound"}` for liveness probes.
- Suitable when ToolManager can reach the proxy host.

### Inbound mode (reverse-connect)

```
┌──────────────┐                                            ┌──────────────┐
│              │ ◄── WSS (mTLS, client-side) ────────────── │              │
│              │     {type:"register", proxyName}           │              │
│ ToolManager  │ ─── {jsonrpc request} ──────────────────► │ TachyonikProxy │
│              │ ◄── {jsonrpc response} ────────────────── │              │
│              │     ping every 30 s                        │              │
└──────────────┘                                            └──────────────┘
```

- The proxy dials `reverse_connect.toolmanager_url` (a `wss://` URL) using its client certificate and the platform CA. Handshake timeout is 30 s.
- After the WebSocket is up, the proxy sends a `register` message announcing its `proxyName` and its `ipAddress`. ToolManager attaches the connection to the named proxy and forwards the address to the platform, where it appears in the Proxies list.
  - `ipAddress` is this host's own primary IPv4 — the same address the local-network sweep derives its `/24` from, not the source address ToolManager sees (behind NAT those differ, and the LAN address is the useful one). It is reported on every reconnect, so a DHCP change shows up without re-enrolling; it is omitted when the host has no non-loopback address, and the platform then keeps the last address it knew.
- All MCP traffic is multiplexed over this single WebSocket as JSON-RPC frames. The proxy reads requests, dispatches them to the local MCP server, and writes responses back.
- The dialer pings every 30 s and reconnects with exponential backoff (5 s → 60 s) on any failure, indefinitely until `SIGINT`/`SIGTERM`.
- A localhost-only `/health` endpoint is exposed for local diagnostics (`{"status":"ok","mode":"inbound"}`); no external listener is opened.
- Suitable for strict-egress networks where inbound connections to the proxy host are not permitted.

### Data flow during a tool call

The same data flow applies in both modes; only the transport changes.

1. ChatAI decides to invoke a tool and asks ToolManager.
2. ToolManager sends `tools/call { name, arguments }` to the target proxy.
3. The proxy validates arguments, renders the argv, executes the local command (or forwards to an upstream MCP server), enforces resource limits, and reads any declared output files.
4. The proxy returns a `ToolCallResult` with stdout as a `text` content block and each output file as a base64 `resource` content block.
5. ToolManager streams the result back to ChatAI for inclusion in the conversation.

## MCP Protocol

The MCP server speaks JSON-RPC 2.0 and supports the following methods. Unknown methods return `-32601 Method not found`.

| Method                        | Direction          | Purpose                                                         |
|-------------------------------|--------------------|-----------------------------------------------------------------|
| `initialize`                  | client → server    | Capability handshake; returns proxy name and version (`serverInfo`), protocol version `2024-11-05`, and — beyond MCP, ignored by other clients — `tachyonik.platform`: where and how this proxy is installed (see [Platform report](#platform-report)) |
| `notifications/initialized`   | client → server    | Notification (no response)                                      |
| `tools/list`                  | client → server    | Lists local tools and (eventually) tools proxied from upstream MCP servers |
| `tools/call`                  | client → server    | Executes a tool; returns text + optional `resource` content     |
| `tools/scan`                  | client → server    | Runs supplied JS detection routines; returns detected tools     |
| `config/get`                  | client → server    | Returns the proxy's current `tools`, `mcpServers`, and `allowRemoteConfig` flag |
| `config/update`               | client → server    | Replaces `tools` / `mcpServers` if `allow_remote_config: true`; persists `config.yaml`. Tools below the security floor are left out and named in `rejectedTools` |
| `activity/get`                | client → server    | What the proxy is doing on its own: `networkSweep` with `scanning`, `networks`, `ports`, `startedAt` and the probes `done` out of `total` while a sweep runs, and always `lastFinishedAt`, when the last sweep finished (ToolManager syncs the proxy's tools when it changes). ToolManager asks every 15 seconds, for the dashboard's Tools chart |
| `netscan/run`                 | client → server    | Start a network sweep now: `status` `started`, or `alreadyRunning` while one runs. An error (-32000, "network sweep is disabled") on a proxy without a sweep |
| `netscan/get`                 | client → server    | The last completed sweep without page bodies: `ready`, `network`, `networks`, `ports`, `trigger` (`startup`, `schedule`, `manual`), `startedAt`, `finishedAt`, `durationMs`, and `hosts` with `ip`, `network`, `port`, `url`, `finalUrl`, `status`, `title` (the page's `<title>`), `server` (the `Server` header), `tlsTrusted`, the certificate fields and `error`. `ready` false before the first sweep finished. Same error as `netscan/run` without a sweep |
| `ping`                        | client → server    | Liveness check; returns `{}`                                    |

Transports:

- **Outbound mode**: SSE+HTTP at `/mcp/sse` (stream) and `/mcp/message` (request).
- **Inbound mode**: each WebSocket frame is a single JSON-RPC request or response.

## Logging

### Log Levels

1. **DEBUG**: Per-request method names, transport-level chatter
2. **INFO**: Startup, enrollment, ToolManager registration, tool scan results
3. **WARN**: Reconnect attempts, missing TLS, recoverable failures
4. **ERROR**: Tool execution failures, marshalling errors
5. **FATAL**: Unrecoverable startup or server failures (process exits)

### Log Configuration

```yaml
log:
  file_path: "/var/log/tachyonik/tachyonikproxy.log"
  to_console: false
  to_file: true
  level: INFO
```

### Changing Log Level at Runtime

```bash
TACHYONIKPROXY_LOG_LEVEL=DEBUG ./tachyonikproxy
TACHYONIKPROXY_LOG_LEVEL=ERROR ./tachyonikproxy
```

## Enrollment

Enrollment is the one-time process that issues TLS material to the proxy and registers it with ToolManager. There are two flows; both end with `tls.*` (and, in inbound mode, `reverse_connect.*`) populated in `config.yaml` and certificates written under `<config-dir>/certs/`.

### Privileges

A system installation (`.deb` / `.rpm`, or the installer's system path) must be enrolled with `sudo` — `/etc/tachyonik/tachyonikproxy` is not writable otherwise. Both flows check this before contacting Tachyonik, so an unprivileged attempt fails immediately with a hint and **does not consume the one-time enrollment token**.

The service itself runs as the unprivileged `tachyonikproxy` account, not as root. Enrollment therefore hands the cert directory, the certificates, and `config.yaml` to whichever account owns the config directory, and verifies the result before reporting success — the summary names it:

```
  Certificates written to: /etc/tachyonik/tachyonikproxy/certs
  Readable by service:     tachyonikproxy
```

A user-space install enrolls without `sudo` and owns everything already; nothing is changed there.

> Proxies enrolled with a version before 1.1.2 may have root-owned material under `/etc/tachyonik/tachyonikproxy`, which the service cannot read (it fails at startup with `permission denied` on `client.crt` or `server.crt`, even though `ls` shows the file world-readable — the 0700 cert *directory* is what blocks it). Repair with `sudo chown -R tachyonikproxy: /etc/tachyonik/tachyonikproxy` and restart; the certificates themselves stay valid, so no re-enrollment is needed.

### Online enrollment

```bash
tachyonikproxy enroll "https://tachyonik.example.com/enroll?token=<one-time-token>"
```

The proxy POSTs `{ token, hostname, port, ipAddresses }` to `/api/proxy-enroll` on the supplied host. ResourceManager (via ToolManager) returns the CA cert, the proxy's signed server cert + key (for outbound mode) or its client cert + key (for inbound mode), and the configured `connectionMode` and `toolManagerEndpoint`. The proxy persists everything atomically. Use `--insecure` only against self-signed development hosts.

### Reverse enrollment (`--listen`)

```bash
tachyonikproxy enroll --listen [--san dns1,dns2,1.2.3.4]
```

The proxy generates an ephemeral self-signed bootstrap certificate, prints a 6-digit pairing code, and listens on the configured port for a short window (10 minutes). The admin enters the pairing code in the Tachyonik WebUI; ToolManager dials the proxy, the proxy returns a CSR for its long-term key, and ToolManager replies with the signed cert chain. Used in strict-egress networks where the proxy cannot reach Tachyonik directly at enrollment time.

### Resetting

```bash
tachyonikproxy reset-enrollment           # interactive, requires typing "DELETE"
tachyonikproxy reset-enrollment --force
```

Removes all on-disk cert material and clears the relevant config sections so the proxy can be re-enrolled.

## Platform report

The `initialize` reply tells TachyonikCSM where and how the proxy is installed,
so the WebUI's Upgrade dialog can give the one update path that fits:

```json
"tachyonik": { "platform": {
  "os": "linux", "arch": "arm64", "osName": "Debian GNU/Linux 13 (trixie)",
  "installMethod": "deb", "autoUpdate": false
} }
```

- `os` / `arch` — the build target.
- `osName` — the operating system's own name: `PRETTY_NAME` from `/etc/os-release`, `macOS <sw_vers -productVersion>`, or the output of `ver` on Windows; `""` when unreadable.
- `installMethod` — read from what each installer leaves behind (`internal/platforminfo`):

  | Value | Recognised by |
  |---|---|
  | `deb` / `rpm` | the package marker `/usr/share/tachyonik/tachyonikproxy/package-managed`; dpkg's record of the package (`/var/lib/dpkg/info/tachyonikproxy.list`) tells `.deb` from `.rpm` |
  | `pkg` | the macOS installer's receipt `/var/db/receipts/com.tachyonik.tachyonikproxy.plist` |
  | `msi` | the binary in `Program Files\Tachyonik\TachyonikProxy` |
  | `user` | a binary under the user's home directory |
  | `tarball` | a system install on the self-update layout (`/opt/tachyonik/proxy/<version>/`) |
  | `tarball-legacy` | a system install from before that layout (the binary is `/usr/local/bin/tachyonikproxy` itself) |
  | `unknown` | anything else, e.g. a build run from a source tree |

- `autoUpdate` — `auto_update.enabled` in the configuration, and only for `tarball`, the one installation that updates itself.

Detection runs once at startup, only reads files and runs read-only version commands, and is logged as `Platform: …`. ToolManager forwards it to ResourceManager.

## Auto-update

The proxy can pull signed updates from Tachyonik's release server and apply them unattended, with automatic rollback if the new version fails its post-install health check.

> **Status:** the trust chain, the apply path with automatic rollback, **and** the periodic timer that drives the check unattended ship now. With a default install the proxy will check for signed updates roughly daily and apply them with automatic rollback on health failure. Fleet-wide telemetry (visibility of update outcomes from the Tachyonik WebUI) is not part of this release; local visibility is via `tachyonikproxy self-update --status` and journald.

> **Applies to the standalone (`.tar.gz`) install only.** A `.deb` or `.rpm` install belongs to your package manager: the built-in updater would write over files dpkg/rpm track, leaving the package database describing a version that is no longer on disk, and the next package upgrade would undo it. Those packages therefore ship no update timer, and `tachyonikproxy self-update` detects the marker at `/usr/share/tachyonik/tachyonikproxy/package-managed`, explains the situation and exits without changing anything. Upgrade them by re-running `install-tachyonikproxy.sh`, or by installing the current `.deb`/`.rpm` with your package manager.

### Trust chain

The auto-update mechanism is **not** secured by TLS to `tachyonik.com` alone — TLS is necessary but not sufficient. The proxy verifies a detached Ed25519 signature on every manifest using a public key compiled into the binary. A compromised CDN cannot substitute a malicious manifest because it cannot produce a valid signature without the offline-held signing key.

Order of validation on every check:

1. HTTPS GET of `auto_update.manifest_url` (rejected if not `https://`).
2. HTTPS GET of `<manifest_url>.sig`.
3. Ed25519 signature verified against any of the embedded public keys (multi-key support is for rotation: during a rotation window manifests are signed with both old and new keys; either one verifies).
4. JSON manifest parsed; `schemaVersion` must match.
5. Channel must equal `auto_update.channel`.
6. Manifest version must be **strictly greater** than the running binary's version (downgrade refused).
7. Manifest `publishedAt` must be **strictly newer** than the timestamp of the manifest that produced the currently installed version (replay refused).
8. The artifact entry for the running platform's `<goos>/<goarch>` must exist and have a non-empty SHA-256.

A failure at any step ends the check; nothing is downloaded or applied.

### Manifest format

```json
{
  "schemaVersion": 1,
  "channel": "stable",
  "latestVersion": "1.4.0",
  "publishedAt": "2026-05-04T10:00:00Z",
  "artifacts": {
    "linux/amd64":  { "url": "https://tachyonik.com/download/proxy/tachyonikproxy-1.4.0-linux-amd64.tar.gz",  "sha256": "…" },
    "linux/arm64":  { "url": "https://tachyonik.com/download/proxy/tachyonikproxy-1.4.0-linux-arm64.tar.gz",  "sha256": "…" },
    "darwin/amd64": { "url": "https://tachyonik.com/download/proxy/tachyonikproxy-1.4.0-darwin-amd64.tar.gz", "sha256": "…" },
    "darwin/arm64": { "url": "https://tachyonik.com/download/proxy/tachyonikproxy-1.4.0-darwin-arm64.tar.gz", "sha256": "…" }
  }
}
```

The companion `manifest.json.sig` is the raw 64-byte Ed25519 signature over `manifest.json`'s exact bytes. No JSON wrapping; no canonicalisation — sign the bytes the CDN serves.

### Configuration

```yaml
auto_update:
  enabled: true                                                       # default: true
  channel: stable                                                     # default: stable
  check_interval_hours: 24                                            # advisory; the timer is currently fixed at 24h
  health_window_seconds: 30                                           # rollback window after restart
  keep_versions: 3                                                    # cap on retained version dirs (always keeps active+previous+rolled-back)
  manifest_url: https://tachyonik.com/download/proxy/manifest.json
```

Set `enabled: false` to opt out entirely. Operators can also disable the systemd timer via `systemctl disable --now tachyonikproxy-update.timer`.

### Schedule

The package install (or `install-tachyonikproxy.sh`) deploys and enables the auto-update unit:

- **Linux**: `systemd` timer `tachyonikproxy-update.timer` running `tachyonikproxy-update.service` as a `oneshot`.
  - First fire: `OnBootSec=10min` after boot (so a fresh install picks up pending releases promptly).
  - Recurring: `OnUnitActiveSec=24h`.
  - Jitter: `RandomizedDelaySec=1h` so a fleet that booted together doesn't hit the manifest URL within seconds of each other.
  - `Persistent=true` so a system that was off when a tick was due fires on next boot.
  - The service runs as root with `Nice=10` and `IOSchedulingClass=idle`.
- **macOS**: LaunchDaemon `com.tachyonik.tachyonikproxy-update` with `StartInterval=86400` and `RunAtLoad=true`. Logs to `/var/log/tachyonik/tachyonikproxy-update.log`.
- **User-space install**: no managed timer. The operator either runs `tachyonikproxy self-update` manually or wires up their own cron / user systemd unit.
- **Windows**: not supported in this release.

The `auto_update.check_interval_hours` config knob is reserved for future use; the timer currently fires on a fixed 24h cadence baked into the unit. A configurable cadence requires templating the unit at install time and is not in this release.

To disable temporarily without uninstalling:

```bash
sudo systemctl disable --now tachyonikproxy-update.timer
```

To re-enable:

```bash
sudo systemctl enable --now tachyonikproxy-update.timer
```

A self-update fires regardless of whether the proxy is currently enrolled. If TLS material is missing, the apply path is skipped (with a clear log line) — so an unenrolled proxy does not pollute the rolled-back list.

Concurrent invocations are serialised via an exclusive `flock` on `<state-dir>/update.lock`; the second invocation exits immediately with a friendly message rather than racing.

### Local update visibility

```bash
tachyonikproxy self-update --status
```

Prints the contents of `update-state.json` in human-readable form: active version, previous, last check, last error, current phase, and the sticky rolled-back list. Useful when diagnosing why a fleet member is on an unexpected version.

The proxy daemon also logs a single `Auto-update: …` INFO line at startup summarising the most recent activity, captured by journald.

> **Fleet-wide visibility (not in this release).** Reporting update outcomes back to ToolManager so an admin can see the rollout state of an entire fleet from the WebUI is a separate workstream that touches ToolManager (DB schema, MCP notification), the WebUI (display), and the proxy (telemetry channel). Until that lands, fleet status is via SSH + `self-update --status` or via journald aggregation.

### On-disk layout

Auto-apply uses a versioned-symlink layout so a swap is a single atomic `rename(2)` and rollback is the same operation in reverse:

```
/opt/tachyonik/proxy/                         (system install)
├── 1.3.0/tachyonikproxy
├── 1.4.0/tachyonikproxy
└── current → 1.4.0                           (atomically flipped)

/usr/local/bin/tachyonikproxy → /opt/tachyonik/proxy/current/tachyonikproxy
/var/lib/tachyonik/proxy/update-state.json    (state machine + sticky rolled-back list)
```

User-space installs use the same shape under `~/.local/share/tachyonik/proxy/` with `~/.local/bin/tachyonikproxy` as the CLI symlink and the state file alongside.

Existing installs whose binary lives directly at `/usr/bin/tachyonikproxy` need a one-time migration:

```bash
sudo tachyonikproxy self-update --bootstrap-layout
```

`--bootstrap-layout` is idempotent — running it on an already-migrated install reports the layout state and exits without changes. The currently running daemon is unaffected because Linux keeps its open inode mapped; the next service restart picks up the new layout.

#### Pruning old version directories

Each successful apply leaves an additional directory under `<VersionRoot>`. Without bounds, that grows unboundedly (~20 MB per release). At the start of every `self-update` invocation that takes the apply/check path, the updater prunes obsolete directories:

- **Always kept**: the version pointed at by `current`, `state.Active`, `state.Previous`, and every entry in `state.RolledBack[]`. These are operationally required (Active is running, Previous is the rollback target) or part of the forensics record (rolled-back versions).
- **Cap**: on top of the always-keep set, the most-recently-modified `auto_update.keep_versions` directories are kept (default `3`, so steady state with no rollbacks is exactly 3 directories: active + previous + one older).
- **Defence in depth**: only directories that contain a `tachyonikproxy` binary are eligible for removal — anything else an operator put under `<VersionRoot>` is left alone.
- **Staging cleanup**: `<VersionRoot>/.staging/<v>/` directories left behind by crashed apply runs are also swept (the file lock guarantees no concurrent apply is in flight when prune runs).

To reclaim the disk used by previously rolled-back versions, an operator runs `tachyonikproxy self-update --reset-rollback-record` (which empties `state.RolledBack[]`); the next prune cycle removes the corresponding directories. Set `auto_update.keep_versions: 0` in `config.yaml` to keep only the safety set.

### Apply flow

When `tachyonikproxy self-update` is invoked (no flag), the subcommand runs the full state machine:

```
checking  →  download  →  stage  →  apply (swap symlink + restart)  →  verify (health window)
                                                  │
                                                  └─ unhealthy ─→  roll back (swap symlink + restart + verify)
                                                                                     │
                                                                                     ├─ healthy → mark <new> rolled-back
                                                                                     └─ still bad → state=degraded, exit
```

Every transition is persisted to `update-state.json` *before* the action, so a crash mid-flight is detectable on the next run.

**Health is intentionally a low bar.** The probe confirms the new binary came up and bound its listener — TLS handshake on the configured port for outbound mode, HTTP `GET /health` on `127.0.0.1:<port>` for inbound mode. Anything richer (real client `initialize` round-trip, ToolManager-side reachability) requires material the updater doesn't have, and would risk flapping on transient client issues.

### Rollback semantics

- Rollback is **automatic** when the post-restart health probe fails to succeed within `auto_update.health_window_seconds` (default 30 s).
- A version that was rolled back is recorded in `update-state.json::rolledBack[]` and **never auto-applied again**. The fleet stays on the previous good version until a new release moves the manifest forward.
- An operator can clear the sticky list with `tachyonikproxy self-update --reset-rollback-record` if they know better.
- If both the new version and the rolled-back-to previous version fail health, the state file is moved to `phase: degraded`. The subcommand exits non-zero with a clear error; manual intervention required.

### Subcommand

```bash
sudo tachyonikproxy self-update                       # check + apply + verify (+ auto-rollback on failure)
sudo tachyonikproxy self-update --dry-run             # check only, no changes
sudo tachyonikproxy self-update --status              # print the local update history from update-state.json
sudo tachyonikproxy self-update --bootstrap-layout    # one-time layout migration
sudo tachyonikproxy self-update --reset-rollback-record   # clear the sticky rolled-back list
```

Exit codes:
- `0` — success (or no update available).
- `1` — health failure that resulted in a successful rollback. The proxy is back on the previous version; the new version is on the sticky list.
- `2` — operational failure (signature mismatch, network error, missing layout, irrecoverable health failure). The on-disk state file holds the details.

### Public key rotation

Public keys live in `internal/selfupdate/pubkeys/` and are embedded via `go:embed`. To rotate, ship a release that embeds **both** the old and new key, then sign the next manifest with both during the overlap window. Once every proxy has been updated to that release, a subsequent release can drop the old key. See `internal/selfupdate/pubkeys/README.md` for the full procedure.

### Threat model summary

- **CDN compromise** — mitigated by the signature; CDN cannot re-sign.
- **MITM** — mitigated by TLS plus signature; signature is the load-bearing wall.
- **Downgrade attack** — refused at step 6.
- **Replay of old signed manifest** — refused at step 7.
- **Hostile ToolManager pushing an update** — impossible. The MCP channel cannot trigger an update; only the timer + signed manifest can.
- **Signing-key compromise** — mitigated by multi-key embedding and an offline rotation runbook.

## Integration

### ToolManager

ToolManager is the only platform component that talks directly to TachyonikProxy. It:

- Calls `tools/list`, `tools/call`, `tools/scan`, `config/get`, `config/update` over MCP.
- In outbound mode, connects via the SSE+HTTP transport and authenticates with its client certificate.
- In inbound mode, accepts the proxy's WebSocket and routes JSON-RPC traffic by `proxyName`.
- Owns the tool-detection routine library — the SHA-256-pinned bodies it sends to `tools/scan`.

### ResourceManager

Used during the enrollment handshake only. It:

- Issues the proxy's TLS material (CA cert, server cert + key, or client cert + key).
- Owns the `proxy-enroll` HTTP endpoint that consumes the one-time token.
- The proxy never talks to ResourceManager again after enrollment completes.

### ChatAI

ChatAI never talks to the proxy directly. It surfaces tools to the LLM and submits `tools/call` requests through ToolManager.

### Upstream MCP servers

Servers listed under `mcp_servers:` are advertised alongside the proxy's local tools. The proxy fetches their tool lists on first request and forwards `tools/call` to them transparently.

## Troubleshooting

### Proxy won't start

1. Check the listening port is free (outbound mode):
   ```bash
   lsof -i :9100
   ```
2. Verify the config file is readable and parses:
   ```bash
   tachyonikproxy --help && tachyonikproxy version
   ```
3. Tail the log:
   ```bash
   tail -f /var/log/tachyonik/tachyonikproxy.log
   ```

### Outbound mode refuses to start with "TLS not configured" / "TLS configuration is incomplete"

The outbound listener is HTTPS-only — the proxy does not start a plain-HTTP listener under any circumstance. Two distinct fatal messages tell you which case you're in:

- **`TLS not configured — proxy is not enrolled`** — all three of `tls.ca_cert` / `tls.server_cert` / `tls.server_key` are empty. Run `tachyonikproxy enroll <enrollment-url>` (online) or `tachyonikproxy enroll --listen` (reverse).
- **`TLS configuration is incomplete (missing: …)`** — some fields are set, others are not. The config has been edited or partially overwritten. Run `tachyonikproxy reset-enrollment` and re-enroll.
- **`TLS file <field>=<path> is not readable`** — the config references a cert path that does not exist. Run `tachyonikproxy reset-enrollment` and re-enroll.
- **`TLS file <field>=<path> cannot be read by <user>`** — the material exists but belongs to another account, typically root-owned leftovers from an enrollment run under `sudo` before 1.1.2. Do **not** re-enroll; the certificates are fine. Run the `chown -R` command the message prints and restart the service. The same check now runs for reverse-connect (inbound) mode, which previously logged `failed to load client certificate: … permission denied` on a retry loop with no startup diagnosis at all.

### TLS / mTLS handshake fails (outbound mode)

1. Confirm ToolManager's client certificate CN/DNS is listed in `tls.allowed_clients`.
2. Re-run enrollment if the cert has expired.

### `self-update` reports rollback

The new version came up but failed its health probe within the window, so the updater swapped the symlink back and restarted on the previous version. The new version is recorded in `update-state.json::rolledBack[]` and will not be auto-applied again.

To diagnose:

1. Tail the proxy log around the apply timestamp for the failing version.
2. Check `update-state.json::lastError` — captures the probe's last error before the window expired.
3. If the issue is fixed in a later release, the next manifest publication will move the fleet forward.
4. If you intentionally want to retry the same version, run `tachyonikproxy self-update --reset-rollback-record` and re-run.

### Auto-update isn't running on schedule

```bash
systemctl list-timers tachyonikproxy-update.timer       # next-fire time
systemctl status tachyonikproxy-update.timer            # is it enabled and active?
journalctl -u tachyonikproxy-update.service -n 50       # last invocation's log
```

If the timer is disabled, re-enable with `sudo systemctl enable --now tachyonikproxy-update.timer`. If `auto_update.enabled: false` is set in `config.yaml`, the timer will fire but the subcommand exits immediately with "Auto-update is disabled".

To inspect the local outcome history without waiting for the next tick:

```bash
sudo tachyonikproxy self-update --status
```

### `self-update` says "this install is not yet on the versioned-symlink layout"

The proxy was installed via a release that pre-dates the auto-update layout. Run once as root:

```bash
sudo tachyonikproxy self-update --bootstrap-layout
```

The migration is idempotent and does not require a service restart — the running daemon keeps its open inode and only the *next* service restart will switch to the new layout. After bootstrap, `self-update` works normally.

### Reverse-connect keeps reconnecting (inbound mode)

1. Check `reverse_connect.toolmanager_url` is reachable: `curl -v <https equivalent>`.
2. If the log says `missing TLS material … proxy is not enrolled`, run `tachyonikproxy enroll --listen` (or online enrollment) to populate the certs and `reverse_connect.*` fields.
3. If the log says `failed to load client certificate: … permission denied`, the cert material belongs to the wrong account — see the `cannot be read by` entry above. Since 1.1.2 this is caught at startup with the repair command instead of looping.
4. Otherwise look for `Reverse-connect error:` lines in the log — backoff doubles up to 60 s between attempts.

### Tool scan returns empty

1. Verify ToolManager is sending routines (`tools/scan` with a non-empty `routines` array).
2. Run `tachyonikproxy scan` locally — if no routines are bundled on the host, this is expected.
3. SHA-256 mismatches show up as per-routine errors; check the routine library version on ToolManager.

### Tool call rejected with "disallowed characters"

The argument violates the tool's `allowed_chars` allowlist. Either widen the allowlist for that tool in `config.yaml` or sanitize the input upstream — the allowlist is intentional defense-in-depth, do not disable it without reason.

### Remote config update rejected

`config/update` returns an error unless `allow_remote_config: true` is set in `config.yaml`. This is intentional — operators must opt in to allowing ToolManager to push tool definitions.

### A pushed tool is refused ("tool not found" when it is called)

Each tool in a `config/update` is checked separately. A tool with an empty name or command, no `allowed_chars`, or an `allowed_chars` that is not a valid character class is left out. The rest of the push is applied, and the answer lists the refused tools as `rejectedTools: [{name, reason}]`. The proxy logs `Remote config: refused tool "<name>": <reason>`, and ResourceManager logs the same against the proxy at every sync. Until the tool rule is fixed in TachyonikCSM, calling the tool fails with `tool "<name>" not found`. Earlier versions refused the whole push, which took every other tool on the proxy down with the faulty one.

## Architecture

- **MCP server**: JSON-RPC 2.0 dispatcher over two interchangeable transports (SSE+HTTP for outbound, WebSocket for inbound). Implemented in `internal/mcpserver/`.
- **Reverse-connect dialer**: long-lived WebSocket client with exponential-backoff reconnect, `register` handshake, and 30-second pings. Implemented in `internal/reverseconnect/`.
- **Tool registry**: in-memory map of local `ToolConfig` plus stubs for upstream MCP servers; reload-safe under a `sync.RWMutex`. Implemented in `internal/tools/registry.go`.
- **Tool executor**: `os/exec` with templated argv, JSON-schema arg validation, regex character allowlist, output-file capture, and POSIX rlimit-based CPU/memory caps. Implemented in `internal/tools/executor.go`.
- **Tool scanner**: `goja`-sandboxed JS runner with `which()` and `exec()` host helpers and SHA-256 routine integrity checks. Implemented in `internal/toolscan/scanner.go`.
- **Enrollment**: online flow plus listen-mode bootstrap (ephemeral cert, pairing code, CSR exchange). Implemented in `internal/enroll/`.
- **Auto-update**: Ed25519-signed manifest fetch with embedded public keys, SHA-256 artifact verification, version monotonicity, `publishedAt` replay protection, versioned-symlink layout with atomic-rename swap, post-restart health probe, automatic rollback on health failure, sticky rolled-back list, exclusive `flock`-based serialisation, and a periodic systemd timer / launchd job that drives the check unattended (24h cadence, 1h jitter). Implemented in `internal/selfupdate/`. Fleet-wide telemetry to ToolManager is a separate workstream.
- **TLS utilities**: server- and client-side mTLS config loaders with TLS 1.3 minimum. Implemented in `internal/tlsutil/`.
- **Configuration**: YAML with environment-variable overrides; persisted on remote `config/update`. Implemented in `internal/config/`.
- **Service integration**: `cmd/server/service_default.go` (POSIX) and `cmd/server/service_windows.go` (Windows Service Control Manager) provide the platform-specific main entry point.
- **Packaging**: `Makefile` + `nfpm.yaml` + `packaging/` produce native packages (`.deb`, `.rpm`, `.pkg`, `.msi`) and portable archives (`.tar.gz`, `.zip`) from cross-compiled binaries in `dist/`.
