<h1 align="center">Wuko</h1>

<p align="center">
  <strong>Interactive, typed, local-first workflows for developers.</strong><br>
  Turn the scripts, checklists, and prompts around your code into readable YAML you can run,
  validate, share, and reuse.
</p>

<p align="center">
  <a href="https://github.com/up2jj/wuko/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/up2jj/wuko/actions/workflows/ci.yml/badge.svg"></a>
  <a href="https://github.com/up2jj/wuko/releases"><img alt="Release" src="https://img.shields.io/github/v/release/up2jj/wuko"></a>
  <a href="go.mod"><img alt="Go version" src="https://img.shields.io/github/go-mod/go-version/up2jj/wuko"></a>
</p>

<p align="center">
  <a href="#install">Install</a> ·
  <a href="#quick-start">Quick start</a> ·
  <a href="#gallery">Gallery</a> ·
  <a href="#whats-in-the-box">Built-ins</a> ·
  <a href="#documentation">Docs</a>
</p>

![An interactive Wuko workflow: text input, a choice, a diff review, and the run](docs/assets/interactive-workflow.gif)

## Why Wuko

- **Interactive when you want it, scriptable when you don't.** Prompts, choices, file pickers,
  diff reviews, tables, and live dashboards, all skippable with `--var` for CI and scripts.
- **Typed state, not string soup.** Step outputs, JSON, TOML, YAML, JSONPath, semantic versions,
  and list or object transforms stay typed between steps.
- **Real control flow.** Conditions, retries and polling, parallel DAGs, `foreach` and `matrix`,
  `try`/`catch`, guaranteed cleanup, early returns, and cron schedules.
- **Fewer platform-specific scripts.** Built-in steps cover Git, GitHub, HTTP, files, Docker,
  processes, Lua, and coding agents.
- **Fails before it runs.** Validation catches unknown steps, variables, and references with
  source locations and suggestions. Use `--dry-run` and `wuko tree` to see what will happen.

Wuko is not a GitHub Actions runtime. It is for local and interactive development automation; a CI
job can invoke Wuko, but the two workflow formats are separate.

## Install

```sh
brew install --cask up2jj/tap/wuko      # macOS
go install github.com/up2jj/wuko@latest # Go 1.26 or newer
nix profile add github:up2jj/wuko      # Linux or macOS, with Nix flakes enabled
```

On Nix releases older than 2.26, use `nix profile install`; to try Wuko without installing, run
`nix run github:up2jj/wuko -- --help`.

## Quick start

Create `.wuko/workflows/check.yaml` in your project:

```yaml
version: 1
name: check
description: Run the project checks

vars:
  package: ./...

steps:
  - id: tests
    type: shell
    with:
      command: go
      args: [test, "{{ .vars.package }}"]

  - id: summary
    type: shell
    with:
      command: printf
      args: ["tests exited with %s\n", "{{ .steps.tests.exit_code }}"]
```

Then run it:

```sh
wuko                                      # pick from every discovered workflow
wuko run check                            # run by name
wuko run check --var package=./cmd/...    # override a variable
wuko run check --dry-run                  # validate and preview without running
wuko run check --cpus 1.5 --memory 512MiB # shared local CPU and memory budget
```

To save defaults for bare `wuko`, add a `wuko.yml` to the current directory; explicit flags
override it and `--no-config` ignores it. See [Local configuration](docs/cli.md#local-configuration).

The binary bundles a reference with a complete example for every built-in:

```sh
wuko reference step shell
wuko reference example set basic --format yaml
wuko help run --format json
```

Next, the [Getting started guide](docs/getting-started.md) walks from here to prompts, retries,
parallel work, and composition.

## Gallery

Every recording is generated from an offline workflow in [`docs/demos/gallery`](docs/demos/gallery).
See all of them, with their YAML, in the [gallery](docs/gallery.md).

<table>
  <tr>
    <td width="50%"><a href="docs/gallery.md#workflow-picker"><img src="docs/assets/workflow-picker.gif" alt="Workflow picker"></a><br><b>Workflow picker</b>: search, run, and inspect workflows</td>
    <td width="50%"><a href="docs/gallery.md#parallel-dependency-graph"><img src="docs/assets/gallery/concurrent.gif" alt="Concurrent steps"></a><br><b>Parallel DAG</b>: run dependent checks concurrently</td>
  </tr>
  <tr>
    <td><a href="docs/gallery.md#validated-prompts"><img src="docs/assets/gallery/prompts.gif" alt="Prompts"></a><br><b>Prompts</b>: validated input, secrets, and confirmation</td>
    <td><a href="docs/gallery.md#live-dashboard"><img src="docs/assets/gallery/dashboard.gif" alt="Dashboard"></a><br><b>Dashboard</b>: refreshing widgets with actions</td>
  </tr>
  <tr>
    <td><a href="docs/gallery.md#retries-with-backoff"><img src="docs/assets/gallery/retry.gif" alt="Retries"></a><br><b>Retries</b>: back off and try again</td>
    <td><a href="docs/gallery.md#validation-before-execution"><img src="docs/assets/gallery/validate.gif" alt="Validation"></a><br><b>Validation</b>: mistakes caught before anything runs</td>
  </tr>
</table>

## Examples

**Ask, then act.** Interactive steps store answers in variables; pass `--var approved=true` to skip
the prompt. [Interactive steps →](docs/steps-interactive.md)

```yaml
- id: approval
  type: tui_confirm
  with:
    variable: approved
    message: Deploy to production?
    default: false

- id: deploy
  type: shell
  if: vars.approved
  with: {command: ./deploy, args: [production]}
```

**Retry flaky work.** `attempt` bounds, retries, or polls any block of steps.
[Attempts →](docs/execution.md#attempts)

```yaml
- id: publish
  attempt:
    max_attempts: 4
    initial_delay: 1s
    backoff_multiplier: 2
    steps:
      - {id: upload, type: shell, with: {command: ./upload}}
```

**Fan out.** Run a dependency graph in parallel, or every combination of a matrix.
[Workflow controls →](docs/workflow-control.md)

```yaml
- concurrent:
    steps:
      - {id: deps, type: shell, with: {command: go, args: [mod, download]}}
      - {id: lint, needs: [deps], type: shell, with: {command: golangci-lint, args: [run]}}
      - {id: test, needs: [deps], type: shell, with: {command: go, args: [test, ./...]}}
```

**Work with typed data.** Decode, query, reshape, and version values without `jq` or `sed`.
[Data steps →](docs/steps-data.md)

```yaml
- id: config
  type: decode
  with: {format: json, path: package.json}

- id: next
  type: semver
  with: {operation: increment, version: "{{ .steps.config.value.version }}", part: minor}
```

**Recover and clean up.** `try`/`catch` handles failures; `finally` always runs.
[Finally cleanup →](docs/finally.md)

```yaml
steps:
  - id: release
    try:
      steps: [{id: deploy, type: shell, with: {command: ./deploy}}]
    catch:
      steps: [{id: rollback, type: shell, with: {command: ./rollback}}]
finally:
  - {id: cleanup, type: shell, with: {command: ./cleanup}}
```

## What's in the box

| Area | Built in |
| --- | --- |
| [Interactive](docs/steps-interactive.md) | `tui_form`, `tui_input`, `tui_password`, `tui_choice`, `tui_date`, `tui_path`, `tui_confirm`, `tui_review`, `tui_table`, `dashboard`, [browser forms](docs/forms.md) |
| [Data](docs/steps-data.md) | `set`, `template`, `transform`, `decode`, `jsonpath`, `edit`, `markdown_edit`, [`extract`](docs/extract.md), `semver`, `time`, `assert`, `check`, `print`, `import_vars`, `key_value`, `changed` |
| [Git and GitHub](docs/steps-system.md#git_revision) | `git_diff`, `git_log`, `git_commit`, `git_conventional_commit`, [worktrees](docs/worktrees.md), squash, rebase, merge, branch checks, `github_pr`, `github_release`, `github_actions` |
| [Files and system](docs/steps-system.md) | [`file`](docs/filesystem-operations.md), `glob`, `scaffold`, `watch`, `log_wait`, [`log`](docs/steps-system.md#log), `temp`, `cache`, `require_tool`, `tcp_probe`, `multiplexer` |
| [Network, processes, and automation](docs/steps-automation.md) | `http`, [`tls`](docs/steps-system.md#tls), [`docker`](docs/docker-operations.md), `shell` (including scripted PTY sessions and the [Node and Bash SDKs](docs/script-sdk.md)), `process`, `process_call`, `lua` |
| [Controls](docs/workflow-control.md) | `if`, `attempt`, `concurrent`, `foreach`, `batch`, `matrix`, `loop`, `try`/`catch`, `cancel_on`, `observe`, `return`, `defer`, `finally`, `cron`, [`executor`](docs/executors.md) |
| [Composition](docs/execution.md#choosing-a-composition-mechanism) | `depends_on`, `run_workflow`, `targets`, `require`, `uses` composite actions, `once` |

## Use Wuko with your tools

- **[Logging](docs/logging.md).** Send structured records to streams, rotating files, syslog or plugins.
  Record progress with `wuko run check --log system.type=syslog --log system.sources=reporter`.
- **GitHub Actions.** Run any workflow in CI with annotations, a job summary, and typed outputs:
  `uses: up2jj/wuko@v0.23.0`. [GitHub Actions guide →](docs/github-actions.md)
- **Shell commands.** Create `./check` with `wuko shim create check`, or install it on PATH
  with `wuko shim install check`. Use `wuko shim create check --inline` to embed the workflow in the script.
  Expose a project's workflows from anywhere with
  `wuko shim install --project ./automation`. [Workflow shims →](docs/cli.md#workflow-shims)
- **Git hooks.** Bind workflows to `pre-commit`, `commit-msg`, or `pre-push` with
  `wuko git hook init`. [Git hooks →](docs/git-hooks.md)
- **Background services.** Install a local workflow with `wuko service` and run it at login
  or system startup on Linux (systemd or OpenRC) and macOS (launchd). [Workflow services →](docs/services.md)
- **Nix and devenv.** Pin Wuko in a project shell and run steps in devenv environments.
  [Nix and devenv guide →](docs/nix.md)
- **Remote servers.** Keep Wuko local and run a block's commands and file operations on a Linux
  server. [SSH executor →](docs/executors.md#ssh-executor)
- **Coding agents.** Hand tasks to Claude or Codex with `shell` steps and `stdin`, install Wuko's
  authoring skills with `wuko agent install`, and give agents structured discovery and execution
  reports. [Agent guide →](docs/agents.md) · [Calling agents →](docs/steps-automation.md#calling-coding-agents)
- **Remote workflows and marketplaces.** Run workflows from GitHub, reuse actions from private
  repositories, and install packages with `wuko install`.
  [Discovery →](docs/workflow-discovery.md) · [Marketplaces →](docs/execution.md#workflow-marketplaces)
- **Plugins.** Add namespaced steps, executors, and helpers in any language.
  [Executable plugins →](docs/plugins.md)

## Documentation

- **Start here:** [Getting started](docs/getting-started.md) · [CLI cheatsheet](docs/cli.md) ·
  [Reference](docs/reference.md) · [Validation](docs/validation.md) · [Gallery](docs/gallery.md)
- **Write workflows:** [Templates](docs/templates.md) · [Functions](docs/template-functions.md) ·
  [Workflow controls](docs/workflow-control.md) · [Early return](docs/return.md) ·
  [Cleanup with finally](docs/finally.md) · [Variable imports](docs/variable-imports.md) ·
  [Secrets](docs/secrets.md) · [Browser forms](docs/forms.md)
- **Steps:** [Interactive](docs/steps-interactive.md) · [Data](docs/steps-data.md) ·
  [System](docs/steps-system.md) · [Automation](docs/steps-automation.md) ·
  [Text extraction](docs/extract.md) · [Filesystem operations](docs/filesystem-operations.md) ·
  [Docker operations](docs/docker-operations.md)
- **Run and share:** [Workflow discovery](docs/workflow-discovery.md) ·
  [Execution and composition](docs/execution.md) · [Executor scopes](docs/executors.md) ·
  [Graceful shutdown](docs/graceful-shutdown.md) · [Persistent Git worktrees](docs/worktrees.md) ·
  [Git change recipes](docs/git-changes.md)
- **Extend:** [Executable plugins](docs/plugins.md) · Plugin protocol
  [v1](docs/plugin-protocol.md), [v2](docs/plugin-protocol-v2.md), [v3](docs/plugin-protocol-v3.md),
  [v4](docs/plugin-protocol-v4.md), [v5](docs/plugin-protocol-v5.md)

## Trust model

Workflows, composite actions, and plugins are trusted code: shell, Lua, Docker, and HTTP
steps can reach anything Wuko can. Review publishers and pin remote sources. Read the
[trust model](docs/security.md) before running workflows from someone else.

## Contributing

Bug reports and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md) for the
development loop and [Screenshot and demo maintenance](docs/screenshots.md) for re-recording the
gallery.
