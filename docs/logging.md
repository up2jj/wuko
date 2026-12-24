# Logging

A [log step](steps-system.md#log) writes a structured message. With no configuration
Wuko writes explicit messages at `info` and above to stderr in text format.
Configuring any handlers replaces that implicit destination.

```yaml
version: 1
name: release
logging:
  handlers:
    console:
      type: stderr
      level: info
    audit:
      type: file
      path: ./audit.jsonl
      format: json
      level: debug
      sources: [step, reporter]
      on_error: fail
      rotation:
        max_size: 100MiB
        interval: 24h
        max_backups: 5
        max_age: 720h
        compress: true
    system:
      type: syslog
      level: warn
      sources: [reporter]
      tag: release
      facility: local0
steps:
  - id: deploy
    type: log
    with:
      level: notice
      message: "Deploying {{ .workflow.name }}"
      attrs: {region: eu, attempt: 1}
      handlers: [audit]
  - id: verify
    type: lua
    with:
      source: |
        wuko.log.warn("Slow response", {
          handlers = {"console", "audit"},
          attrs = {latency_ms = 250}
        })
```

The first message goes only to the audit file. The Lua warning reaches both the
console and audit file. Both steps also produce independent lifecycle records.
Use the same Lua API with `with.file`. See [Script SDK](script-sdk.md#logging)
for Node.js and Bash.

## Configuration and filters

Place the `logging` block in [wuko.yml](cli.md#local-configuration) or a workflow.
Each name identifies one handler. A child workflow inherits its parent's handlers.
For the same name, each supplied field replaces the inherited value, including
individual keys inside `with` and `rotation`. Lists replace the entire list.
Changes stay local to that workflow. Changing type requires compatible fields.
Use `enabled: false` to disable a handler.

Repeat `--log NAME.FIELD=VALUE` to override individual fields. The last assignment
to each field wins. CLI overrides take precedence over workflow and global fields.
An override without a type applies only to workflows that have the named handler. Wuko
warns at the end of a successful command if no workflow had it.

```sh
wuko run release --log audit.level=warn --log console.enabled=false
wuko run release --log audit.rotation.max_size=10MiB
wuko run release --log trace.type=file --log trace.path=trace.jsonl \
  --log trace.format=json --log trace.sources=diagnostic,reporter --log trace.level=debug
```

A new handler defaults to `level: info`, `sources: [step]`, `on_error: warn` and
text for built-in destinations. Set the sources independently for each handler.

| Source | Records |
| --- | --- |
| `step` | Explicit YAML, Lua, Node.js and Bash messages. |
| `reporter` | Workflow and step starts and finishes, retries and background failures. Includes identifiers, status and timing. Excludes command output, error text and UI messages. |
| `diagnostic` | Internal diagnostics from global configuration or CLI. Details use `debug` and failures use `error`. Can include rendered non-secret configuration. |

Use global configuration for diagnostics and failures that occur before Wuko can
load the workflow. Workflow handlers apply to steps and lifecycle events. The
`--debug` terminal trace and the choice of `plain`, `quiet` or other reporters remain
independent. Dry runs validate configuration and skip delivery.

An explicit message reaches all matching destinations unless `handlers` narrows
the selection. Unknown names and empty lists are errors. Repeating a name has no
effect. Each destination still checks the source, enabled flag and minimum level.
A filtered message produces no fallback output.

| Level (least to most severe) | Go slog | Syslog severity |
| --- | ---: | ---: |
| debug | -4 | 7 |
| info | 0 | 6 |
| notice | 2 | 5 |
| warn | 4 | 4 |
| error | 8 | 3 |
| crit | 12 | 2 |
| alert | 16 | 1 |
| emerg | 20 | 0 |

`warning` and `err` are aliases for `warn` and `error`. Severity alone never fails
a step. The host masks known secret-provider values in messages and nested
attributes before delivery. Keep other sensitive data out of logs.

## Destinations and delivery

- `stderr`, `stdout` and `file` support `format: text` or `json`. Each line contains
  `time`, uppercase `level`, `msg`, a `wuko` metadata group and optional user `attrs`.
  When stdout is reserved for a machine-readable result such as `--report-json -`,
  Wuko routes stdout logs to stderr.
- `file` requires `path`. Relative paths use the invocation directory. Create its
  parent directory first. Wuko appends records and creates new files with mode 0600.
- `syslog` uses text. The default `tag` is `wuko` and the default `facility` is `user`.
  Use 1–48 ASCII letters, digits, dots, underscores or hyphens in the tag. Other
  facilities include `kern`, `mail`, `daemon`, `auth`, `syslog`, `lpr`, `news`, `uucp`,
  `cron`, `authpriv`, `ftp` and `local0` through `local7`. Wuko tries Unix datagram
  sockets at `/dev/log`, `/var/run/syslog` and `/var/run/log` in order. Set
  `WUKO_SYSLOG_SOCKET` to select one socket. Control characters become spaces.
  Records are limited to 2,000 bytes. After a one-second timeout Wuko pauses
  delivery for 30 seconds. The host controls storage and forwarding.
- Namespaced types such as `acme.collector` receive structured records through
  [plugin protocol v5](plugin-protocol-v5.md). Put plugin-specific settings in `with`.

Wuko tries the other destinations after a write error. By default it emits one
warning per failing handler name to stderr. With `on_error: fail`, an explicit write
failure fails the caller. Automatic delivery or finalization failures fail the
command at completion and preserve the workflow result in its execution report.
A scheduled workflow reports them after each occurrence and keeps its schedule.

### File rotation

Set `rotation.max_size` (B, KiB, MiB, GiB or TiB), `rotation.interval` (a Go
duration such as `24h`) or both. At each append the first satisfied condition
rotates the active regular file. The size calculation includes the next encoded
line and its newline. An oversized line stays intact in an empty file. Wuko
persists the period start across invocations. There is no timer during idle time.

Archives live in `PATH.wuko-archives` with UTC timestamp names. Optional
`compress: true` creates gzip archives. Compression failure preserves the original.
Compression and retention run in the background after a rotation, and the command
waits for them before it exits. Work skipped while another process maintains the same
archives happens after a later rotation.
On rotation Wuko drops expired archives first (`max_age`), then the oldest beyond
`max_backups`. Zero or omitted retention limits are unlimited. The active file is
excluded. Use matching policies for all writers to a path. Rotating Wuko processes
coordinate via a lock. Other programs, redirected streams and syslog are outside
this rotation mechanism.

## Plugin handlers

```yaml
plugins:
  acme: {source: ./plugins/acme/plugin.json}
logging:
  handlers:
    central:
      type: acme.collector
      sources: [step, reporter]
      with: {path: /tmp/events.jsonl}
```

This example uses the Elixir template's collector. Declare a workflow plugin
as described in [Plugins](plugins.md#declared-plugins-and-local-lockfiles).
For global handlers run `wuko plugin lock wuko.yml` first. The selected CLI
configuration file determines the directory for local sources and `wuko.lock`,
including with `--config`. Global handlers require an existing pin. Lock generation
and help do not start the handler. A discovered `wuko.yml` can start a pinned
executable before the workflow loads. Use `--no-config` to skip CLI configuration.
Global declarations authorize only the logger. Workflow steps still need their
own plugin declarations. Keep sources and startup options consistent.

## Migrating syslog

Replace `type: syslog` steps with `type: log` and move `tag` and `facility` to a
`type: syslog` handler. Replace `reporter: syslog` and its object form with
`sources: [reporter]` or `[step, reporter]`. Set `on_error: fail` to require delivery.
See [examples/syslog.yaml](../examples/syslog.yaml). Replace `--reporter syslog`
with the following flags, omitting `--reporter quiet` to keep ordinary progress.

```sh
wuko run check --reporter quiet --log system.type=syslog --log system.sources=reporter
```
