# Execution and composition

[Back to the README](../README.md)

This guide covers the workflow-level features that connect Wuko steps: state, conditions,
concurrency, scheduling, failure policies, file composition, and remote reuse.

## Contents

- [Choosing a composition mechanism](#choosing-a-composition-mechanism)
- [Workflow targets](#workflow-targets)
- [State and execution order](#state-and-execution-order)
- [Idempotency across runs](#idempotency-across-runs)
- [Workflow prerequisites](#workflow-prerequisites)
- [Running child workflows](#running-child-workflows)
- [Conditions](#conditions)
- [Scoped environments](#scoped-environments)
- [Scoped working directories](#scoped-working-directories)
- [Git worktrees](#git-worktrees)
- [Concurrency](#concurrency)
- [Attempts](#attempts)
- [Scheduled runs](#scheduled-runs)
- [Run reporters](#run-reporters)
- [Splitting a workflow across files](#splitting-a-workflow-across-files)
- [Remote workflows](#remote-workflows)
- [Workflow installation](#workflow-installation)
- [Composite actions](#composite-actions)
- [Environment and templates](#environment-and-templates)
- [Cleanup and cancellation](#cleanup-and-cancellation)
- [Inspection and debugging](#inspection-and-debugging)

## Choosing a composition mechanism

Wuko offers five deliberately different ways to compose automation. Choose based on the boundary
you need, not merely where the YAML lives:

| Mechanism | Use it when | Boundary and data flow |
| --- | --- | --- |
| `depends_on` | Another discovered workflow is a prerequisite | Runs the prerequisite first in its own workflow state; only declared typed workflow outputs cross through `.dependencies` |
| `run_workflow` | A discovered workflow must run at one step in the caller | Blocks that step until the child finishes and publishes declared outputs directly under the step ID |
| `targets` | One logical workflow has named execution variants | Selects one target as the ordinary workflow root; targets share workflow identity and templates but use their selected steps and target overrides |
| `require` | One workflow is too large for one file | Inserts the fragment's steps into the current workflow; steps share the same IDs, variables, environment, state, and execution flow |
| `uses` | A step-sized capability should be reusable behind a stable interface | Invokes a composite action with declared inputs and outputs; internal steps and variables are isolated from the caller |

Use `depends_on` when the producer makes sense as an independently discoverable workflow—for
example, a build workflow that a release workflow must run first. Dependencies form a validated
execution graph, have their own `finally`, and do not expose internal variables or step results:

```yaml
depends_on:
  build: build-artifacts

steps:
  - id: publish
    type: shell
    with:
      command: ./publish.sh
      args: ["{{ .dependencies.build.artifact }}"]
```

Use `require` only to organize one logical workflow across files. It is structural inclusion, not a
call: the inserted steps behave as if they were written at the `require` location and can consume
earlier workflow state directly:

```yaml
steps:
  - id: prepare
    type: shell
    with: {command: ./prepare.sh}
  - require: steps/build.yaml
  - id: publish
    type: shell
    with: {command: ./publish.sh}
```

Use `uses` when callers should pass explicit inputs and receive explicit outputs without seeing the
implementation's internal state. A local action is reusable by multiple workflows but is not
itself discovered or run as a workflow:

```yaml
steps:
  - id: build
    uses: ../actions/build
    with: {target: linux}
  - id: publish
    type: shell
    with:
      command: ./publish.sh
      args: ["{{ .steps.build.artifact }}"]
```

As a quick rule: choose `depends_on` for prerequisite orchestration, `run_workflow` for invocation
at a particular step, `targets` for named variants of one workflow, `require` for file organization
within one workflow, and `uses` for reusable encapsulated behavior. Do not use `require` to
simulate an action interface, or wrap a simple file split in a separate dependency.

## Workflow targets

Targets divide one workflow file into named executable variants. The declaration is optional: a
workflow without `targets` keeps the legacy `wuko run workflow` form. Once `targets` is declared,
the target is required for direct execution:

```yaml
version: 1
name: deploy
description: Deploy the application
vars:
  app: web
env:
  LOG_LEVEL: info
form:
  fields:
    - name: version
      type: text
targets:
  production:
    description: Deploy to production
    vars:
      environment: production
    env:
      REGION: eu-west-1
    steps:
      - id: deploy
        type: shell
        with: {script: ./deploy production}
  staging:
    steps:
      - id: deploy
        type: shell
        with: {script: ./deploy staging}
```

Run a target with `wuko run deploy production`; `wuko run deploy` reports that a target is
required. A target workflow cannot be used as a `depends_on` prerequisite, because its target is
part of the direct invocation. A target may depend on an ordinary workflow, and its own
`depends_on` and `outputs` replace the corresponding workflow-level maps.

Target resolution happens in the workflow loader and produces one ordinary definition for the
engine. The sharing rules are intentionally small:

| Declaration | Target behavior |
| --- | --- |
| `name`, `version`, `invokable`, `templates` | Shared by every target |
| `vars`, `env` | Inherited, then merged with target keys taking precedence |
| `depends_on`, `outputs` | Replaced when declared by the target |
| `steps`, `finally` | Supplied by the selected target |
| `description`, `cron`, `timezone`, `form` | Inherited unless overridden by the target |
| `install`, `uninstall` | Workflow-level lifecycle hooks; they are not target declarations |

Target workflows use target-local `steps` and may not also declare top-level `steps` or
`finally`. Target names must be valid workflow identifiers. Validation checks every declared
target, including its steps, output contract, schedule, form, and action references, even when a
different target is selected. Forms follow the same inheritance rule: `u` in the picker opens the
selected target's form, and a target form replaces the shared form when present.

Each target can declare its own `cron` and `timezone`. The selected target's schedule is the one
used by `wuko run`; target schedules are not combined. Lifecycle hooks remain shared at the
workflow level, including when a targeted workflow is installed or uninstalled.

The interactive picker shows one row per workflow source, with target names and a count for
workflows declaring targets. Enter or `t` opens a separate, searchable target picker, including
when only one target exists. Targets appear alphabetically with their descriptions, forms, and
dependencies. Enter runs a target, `u` opens its form, and Shift+Enter prints the exact command,
such as `wuko run deploy production`. These actions on a workflow row first ask for the target.
Escape closes an action palette or clears a search filter first; from an unfiltered target list,
it returns to the workflow list with its previous filter and selection. Ctrl+C exits either picker.
Inspection results return to the target list; `return: {to: picker}` returns to the workflow list,
remembering the last selected target for that session. GitHub workflow pickers use the same flow.
Non-interactive picker output still emits one row per target. Shell completion offers target names
after the workflow name.

On terminals that confirm Kitty graphics protocol support, the main workflow picker adds a
gently pulsing text `W` before `Wuko` and the build version (for example, `W  Wuko v1.2.3`).
Source builds show `dev` as the version. The animation is hidden in small terminals and disabled
when `NO_COLOR` is set. Terminals without graphics support show `Wuko` and the version without
the animated `W`; Kitty keyboard protocol support alone does not enable the animation.

## State and execution order

Top-level steps run in declaration order. After a step succeeds, Wuko commits its outputs beneath
`.steps.<id>` and any variables it writes beneath `.vars`. Later sequential steps can consume that
state:

```yaml
steps:
  - id: build
    type: shell
    with: {command: ./build}

  - id: package
    type: shell
    with:
      command: ./package
      args: ["{{ .steps.build.stdout }}"]
```

Templates use `.steps` and `.vars`; Expr conditions use `steps` and `vars`. Steps remain sequential
outside a `concurrent` group; workflow-level prerequisites are described below. Failed steps and
condition-based skips commit no state. A replayed `once` block is the exception: it reports skipped
while republishing its recorded state. Concurrent roots share the snapshot from group entry. A
concurrent child with `needs` can additionally consume the committed sub-state of those sibling
ancestors.

Use the anonymous `return` control to finish the current workflow or composite action successfully
with typed Expr outputs. It may appear in sequential conditional or working-directory scopes, still
runs `finally`, and cannot appear inside concurrent or fan-out bodies. See
[Early successful return](return.md) for the complete contract and examples.

## Idempotency across runs

Use a named `once` block for work that should be considered complete after one successful run for
an explicit key: local bootstrap, fixture downloads, or a schema migration. The key is rendered
when execution reaches the block, so changing an input can intentionally create a new completion:

```yaml
- id: migrate
  once:
    key: "schema-{{ .vars.version }}"
    scope: local
    steps:
      - id: apply
        type: shell
        with: {command: ./migrate}
```

`key` and `scope` are required. Scope follows `key_value`: `local` stores beside the workflow in
`.wuko/values/`, while `global` stores in Wuko's user configuration directory. A direct remote
workflow or URL action has no local store and must use `global`. Keys are not prefixed with workflow
identity, so choose globally scoped keys accordingly.

The first successful execution records the block's child results and variable writes. Later runs
report the outer block as skipped, execute no children, and republish the same data:

```text
steps.migrate.steps.apply = {status: succeeded, error: null, outputs: {...}}
steps.migrate.vars = {...}
```

Recorded variables are also restored into `.vars`. Child step IDs remain private to the block and
do not appear directly under the surrounding `.steps` map. Only a completely successful body is
recorded; failure or cancellation leaves the key incomplete, so a later run tries again.

Concurrent processes claim each key independently. `on_busy` accepts `error` or `wait` and defaults
to `error`: the contender fails immediately with a busy error. `wait` waits cancelably, then replays
the owner's successful result or takes ownership if that execution failed. Different keys do not
block each other. Recursive use of the same scope and key fails rather than deadlocking.

Nesting `once` blocks makes a run hold several keys at once, so two runs can claim the same keys in
opposite orders. A holder publishes the key it is waiting for beside its claim, and a contender that
would close the resulting loop is refused with the cycle named in the error rather than blocking on
it. Whichever side looks second is refused, so the other finishes normally. The check follows claims
across scopes and across processes on the same machine, and ignores a claim whose process is gone.
It only refuses a wait it can prove would cycle: an unreadable or half-written claim record is
treated as no evidence, leaving that wait to proceed.

`once` may have an outer `if`, which is evaluated before persistence is read. It cannot be combined
with ordinary step fields or execution policies, cannot run inside cleanup, and cannot contain
declared `defer` cleanup or a `return`: the body runs on a private state clone, so a `return` could
not end the surrounding workflow and would be baked into the record. The body keeps the enclosing
scope's restrictions, so wrapping a step in `once` does not lift the rules of the nesting it sits
in. There is no expiry or reset operation; change the key to invalidate a completion. If a process
crashes after causing external effects but before recording success, the next run retries because
Wuko cannot atomically commit arbitrary external effects with local state.

## Workflow prerequisites

Use `depends_on` when one discovered workflow must finish successfully before another starts. The
mapping key is a local alias and the value is a workflow name resolved through the normal project
and user discovery order:

```yaml
version: 1
name: release

depends_on:
  build: build-artifacts

steps:
  - id: publish
    type: shell
    with:
      command: ./publish.sh
      args: ["{{ .dependencies.build.artifact }}"]
```

The prerequisite declares the values it exports. Output names and dependency aliases are
identifiers, and output values must match one of `string`, `boolean`, `number`, `array`, or
`object`:

```yaml
version: 1
name: build-artifacts
invokable: false

outputs:
  artifact:
    type: string
    description: Path to the release archive
    value: steps.package.path
  publishable:
    type: boolean
    value: steps.package.exit_code == 0

steps:
  - id: package
    type: shell
    with: {command: ./package.sh}
```

Set `invokable: false` when a producer exists only as a prerequisite. It remains discoverable by
`depends_on` and available to `wuko list`, `wuko validate`, and `wuko tree`, but direct `wuko run`
and `wuko ui` selectors—including file and remote selectors—reject it. Omitting `invokable` keeps
the default directly invokable behavior.

Use `.dependencies.<alias>.<output>` in Go templates and
`dependencies.<alias>.<output>` in Expr:

```yaml
- id: publish
  type: shell
  if: dependencies.build.publishable
  with:
    command: ./publish.sh
    args: ["{{ .dependencies.build.artifact }}"]
```

Dependencies may form chains. If `release` depends on `package`, and `package` depends on `build`,
the execution order is `build`, `package`, `release`. Shared prerequisites in a diamond run once per
root invocation. Independent prerequisites run sequentially in alias order. Cycles, missing
workflows, and references to undeclared outputs fail before execution begins.

Only direct dependency outputs are visible. A workflow that needs a transitive prerequisite's
output must also declare that workflow directly; deduplication prevents a second run. Workflows do
not share variables, step results, environment mutations, cleanup state, or statistics. Invocation
`--var`, `--var-file`, and `--env` overrides are applied independently to every workflow.

Declared output expressions are evaluated after ordinary steps and `finally` finish successfully.
An early `return` in a workflow with an output contract must supply exactly the declared names and
matching types:

```yaml
outputs:
  artifact: {type: string, value: steps.build.path}
  cached: {type: boolean, value: "false"}

steps:
  - return:
      outputs:
        artifact: steps.restore.path
        cached: "true"
    if: steps.restore.hit
  - id: build
    type: shell
    with: {command: ./build.sh}
```

Dependency values are runtime state. They may be used by step templates, step and control
conditions, controls, and workflow output expressions. They cannot determine top-level `env`, a
composite action `uses` source, or another field resolved while loading the workflow.

`validate` and `tree` resolve and check the complete graph without executing prerequisites and may
inspect a dependency-only workflow directly. `run --dry-run` is still a direct invocation and
rejects a dependency-only root. A prerequisite's own `cron` is ignored when it is invoked by
another workflow. A scheduled root reloads and executes its dependency graph for every occurrence.

`tree` renders the requested workflow as the root and nests the complete transitive chain beneath
`depends_on`. Aliases that differ from their workflow names show both values. In a diamond, the
first occurrence is expanded and later occurrences are marked `shared; shown above`.

```sh
wuko validate release
wuko tree release
wuko run release --dry-run
wuko run release --var target=linux --env MODE=production
```

Runnable chain, diamond, conditional-output, early-return, and scheduling examples live in
[`examples/dependencies/`](../examples/dependencies/).

## Running child workflows

`run_workflow` is a blocking step that invokes another workflow through normal local discovery.
The child must be directly invokable. Its dependency graph, steps, `finally`, managed-resource
cleanup, and declared outputs all finish before the step returns:

```yaml
- id: build
  type: run_workflow
  with:
    workflow: build-artifacts
    target: linux
    vars:
      revision: {expr: steps.revision.sha}
```

`workflow` is a required static name and `target` is an optional static target. File, HTTPS,
GitHub, and templated selectors are not accepted. `vars` contains only explicit child-variable
overrides. Ordinary strings use normal recursive template rendering; an exact `{expr: ...}` value
keeps its evaluated type, while `{literal: ...}` forces an expression-shaped object to remain
literal. These wrappers may appear inside nested objects and arrays.

On success, declared child outputs are the step output directly, without an `outputs` wrapper:

```yaml
- id: publish
  type: shell
  with:
    args: ["{{ .steps.build.artifact }}", "{{ .steps.build.digest }}"]
```

Child variables, step results, dependency values, and environment mutations do not escape. The
child starts from its own declarations plus the original invocation environment, CLI `--env`
overlays, providers, and secrets; it does not inherit parent workflow variables, workflow `env`,
or an active `env` block.

The same isolation applies to the run directory. A child is always discovered and executed
against the directory the command was invoked from, so a call placed inside a `working_directory`
or `worktree` block runs in the original directory rather than the scoped one. Pass the scoped
path as a variable when the child needs it.

A failure commits no step output and is reported as:

```text
workflow "parent" step "build" (run_workflow): running workflow "build-artifacts" target "linux": <child error>
```

Use `try`/`catch` for recovery. The catch binding reports the invoking step ID and
`type: run_workflow`; partial child outputs are never available.

The step itself is sequential and blocking. Put fixed calls in `concurrent`, or call it from
`foreach`/`matrix` for runtime fan-out. Because each iteration remains active until its child
finishes, the surrounding `max_concurrency` is also the child-workflow concurrency limit:

```yaml
- id: builds
  foreach:
    items: vars.targets
    max_concurrency: 4
    collect: '{"target": foreach.item, "artifact": steps.build.artifact}'
    steps:
      - id: build
        type: run_workflow
        with:
          workflow: build-artifacts
          vars:
            target: {expr: foreach.item}
```

Cancellation and enclosing timeouts propagate into the child. Parallel calls are non-interactive;
a sequential call retains ordinary interactive behavior. Invocation cycles fail validation.
`run_workflow` is rejected inside executor scopes and from remote, stdin, remote-action, or plugin
provenance so it cannot cross into trusted local workflow discovery. A child's `cron` declaration
does not start a schedule: that child runs exactly once. `wuko tree` and dry-run show the call as a
leaf and never execute it. A complete runnable example is in
[`examples/run-workflow/`](../examples/run-workflow/).

## Conditions

Use an Expr expression returning a boolean:

```yaml
- id: deploy
  type: shell
  if: vars.deploy && steps.tests.exit_code == 0
  with: {command: ./deploy}
```

Guard a consumer when the producer might have been skipped:

```yaml
- id: upload
  type: shell
  if: '"prepare" in steps'
  with:
    command: upload
    args: ["{{ .steps.prepare.path }}"]
```

The guard runs before `with` is rendered. Conditions must be boolean; missing fields and evaluation
errors fail the workflow. Use an anonymous block when several sequential steps share one guard:

```yaml
- if: vars.deploy
  steps:
    - id: build
      type: shell
      with: {command: ./build}
    - id: deploy
      type: shell
      with: {command: ./deploy}
```

The block condition is evaluated once. Its children remain in the surrounding output namespace.

## Scoped environments

Use `env` with `steps` when several descendants need the same environment overlay:

```yaml
- env:
    GOOS: linux
    CGO_ENABLED: "0"
  steps:
    - id: build
      type: shell
      with: {command: go, args: [build, ./...]}
    - id: test
      type: shell
      with: {command: go, args: [test, ./...]}
```

An env block is transparent: it has no ID or outputs, and only its executable descendants appear
in progress and run statistics. Its entries overlay the effective host, workflow, and invocation
environment. Nested env blocks override enclosing keys, while keys they do not set
remain inherited. The previous environment is restored when the block exits, including after
failure, cancellation, or an early `return`. Set an entry to YAML `null` to remove that variable;
`""` keeps it present with an empty value, and `"null"` sets literal text.

Values are rendered together when the block is entered, against the enclosing environment and all
state committed by earlier sequential steps. Entries in the same assignment map cannot refer to
one another:

```yaml
- env:
    RELEASE: "{{ .steps.prepare.version }}"
    CACHE_ROOT: "{{ .env.HOME }}/.cache/wuko"
  steps:
    - id: publish
      type: shell
      with: {command: ./publish}
```

Use a list of operations when ordering matters. Each operation contains exactly one `set` or
`unset` field. The flat map above is shorthand for one `set` operation:

```yaml
- env:
    - unset: ["AWS_*", LEGACY_TOKEN]
    - set:
        AWS_REGION: "{{ .vars.region }}"
        DEBUG: null
        TOKEN: {expr: 'vars.keep_token ? env.TOKEN : nil'}
    - unset: {expr: vars.extra_cleanup}
  steps:
    - id: publish
      type: shell
      with: {command: ./publish}
```

Operations run top to bottom, once on entry. Each operation sees the environment produced by
previous operations; entries inside one `set` operation share its pre-operation snapshot.
Putting `unset` before `set` lets selected values replace removed ones. Putting it afterward
removes matching values even if this block just assigned them. All operations resolve against a
private snapshot before any child runs, so an error leaves the enclosing environment untouched.

`set` accepts a nonempty assignment map. Values may be template strings, YAML null, or an exact
`{expr: ...}` object returning a string or `nil`. Expressions returning booleans, numbers, arrays,
or objects fail rather than being converted to strings. Environment names remain literal.

`unset` accepts a nonempty string list or `{expr: ...}` returning a list of strings. List entries
may use templates such as `"{{ .vars.prefix }}_*"`; expression results are used directly without
another template pass. An expression returning `[]` is a no-op. Selectors match whole environment
names case-sensitively using Go `path.Match` syntax: `*`, `?`, character classes such as `[A-Z]`,
and exact names. Quote wildcard patterns in YAML. Empty or malformed patterns fail; duplicates
and unmatched selectors are harmless. An unset-only operation list is valid.

This syntax applies only to scoped blocks. Workflow-level and target-level `env` remain string-only.
There is no sibling `unset` field, and flat-map keys named `set` or `unset` remain ordinary variable
names. Removal affects Wuko's inherited environment snapshot; explicit step overrides and
executor/runtime-provided values may introduce variables afterward.

See [`examples/scoped-environment.yaml`](../examples/scoped-environment.yaml) for runnable examples
of both operation orders.

The overlay reaches nested conditions, controls, executor sessions, and composite-action execution.
Independent concurrent branches receive independent environment snapshots. A `defer` attached to a
successful child retains the environment active when that child ran, even though its cleanup runs
after the env block has exited; workflow-level `finally` remains outside the block.

Composite-action sources are resolved while loading the workflow, before runtime blocks are entered.
Consequently, a child step's `uses` URL, path, or source command uses only the workflow and invocation
environment. The already-resolved action's inputs and child steps do receive the scoped overlay.
Structural output such as `wuko tree` and `--dry-run` lists names and operations without values.
Literal unset patterns appear in declaration order; templated and expression-based selectors show
`<dynamic>` without exposing their contents or resolved values.

The block boundary also provides the execution scope for future secret bindings without exposing a
credential to the whole workflow.

## Scoped working directories

Use `working_directory` when several steps should run from the same existing directory:

```yaml
- working_directory: ./backend
  steps:
    - id: generate
      type: shell
      with: {command: go, args: [generate, ./...]}
    - id: test
      type: shell
      with: {command: go, args: [test, ./...]}
```

`working_directory` is a transparent execution-scope wrapper. It changes `.run.dir` for its
descendants without becoming a step itself. Relative nested paths resolve from the enclosing scoped
directory, and the previous scope is restored automatically when the block ends, including after
failure or cancellation. The target must already be a directory; the block neither creates nor
removes it.

Wuko does not change the process-wide working directory. It passes the scoped directory to child
steps through their execution request, so independently scoped concurrent branches are safe. Child
IDs, outputs, and variables remain in the surrounding namespace, and only executable leaf steps
appear in run statistics and progress.

Use an [executor scope](executors.md) when selected shell steps should run in a persistent Docker
container while the rest of the workflow stays local. Executor scopes share workflow state and
bind-mounted workspace files, restore local execution on exit, and may declare cleanup steps that
run before the executor session closes.

Paths may be absolute or relative and may use templates. The block path is rendered when the block
is entered, using the enclosing `.run.dir` and all state committed by earlier sequential steps:

```yaml
- working_directory: "{{ .vars.project_dir }}"
  steps:
    - working_directory: packages/api
      steps:
        - id: build_api
          type: shell
          with: {command: go, args: [build, ./...]}
```

The inner path above resolves beneath `{{ .vars.project_dir }}`. A step-level
`with.working_directory`, when supported by that step type, still applies only to that one step and
resolves relative to the active scoped `.run.dir`.

## Git worktrees

Use a named `worktree` block when a group of steps should run against an isolated detached checkout
of the repository containing the active `.run.dir`:

```yaml
- id: apply_fix
  worktree:
    revision: HEAD
    publish:
      branch: "wuko/fix-{{ .vars.issue }}"
    steps:
      - id: edit
        type: shell
        with: {command: ./apply-fix.sh}
      - id: commit
        type: git_commit
        with:
          message: Apply automated fix
          paths: [.]
          on_empty: fail
```

The block runs `git worktree add --detach` from the repository discovered through `.run.dir`. Its
children inherit the worktree as `.run.dir`, so shell steps, Docker steps, Docker Buildx contexts,
and relative file operations see the checked-out files. The `docker` step must still bind-mount
`{{ .run.dir }}` when the container needs access to the host worktree.

Nested steps may create multiple commits. When `publish.branch` is present, Wuko requires at least
one new commit, refuses to overwrite an existing branch, and creates the result branch at the final
`HEAD` without checking it out. The parent output contains `path`, `revision`, `base_commit`,
`commit`, `branch`, and `published`.

The worktree is removed, and Git worktrees are pruned, when the block exits. Cleanup also runs after
nested failures and cancellation. Attached `defer` cleanup for nested steps runs before the
worktree is removed. Without `publish`, the block is suitable for isolated build and test work.

Command-backed composite-action sources are resolved while the workflow is loaded. When such an
action is inside a `working_directory` block, the block path must therefore be resolvable from the
initial workflow values; it cannot depend on earlier step outputs or active batch, foreach, or matrix
bindings. HTTPS action sources remain loadable inside runtime-resolved directory blocks, and their
internal steps receive the scoped directory when the action executes.

### Composition with controls

| Composition | Behavior |
| --- | --- |
| With `if` | The fields cannot share one wrapper; place one block inside the other. |
| Around `concurrent` | Every concurrent branch inherits the scoped directory. |
| Directly inside `concurrent` | The block is one atomic branch; its children run sequentially using one concurrency slot and commit together. |
| Around `batch`, `foreach`, or `matrix` | The directory is resolved once, then inherited by every iteration. |
| Inside `batch`, `foreach`, or `matrix` | The directory is resolved per iteration and may use the active `.batch`, `.foreach`, or `.matrix` binding. |
| Nested `working_directory` | Relative paths resolve from the enclosing scoped directory. |
| Composite actions | Internal action steps inherit the caller's active scoped directory. |
| `finally` | The scope behaves normally and is restored when the block finishes. |

Condition several scoped steps by putting the directory block inside an anonymous `if` block:

```yaml
- if: vars.build
  steps:
    - working_directory: ./backend
      steps:
        - id: build
          type: shell
          with: {command: go, args: [build, ./...]}
```

Use independent directory blocks as concurrent branches when each branch has its own sequential
work:

```yaml
- concurrent:
    max_concurrency: 2
    steps:
      - working_directory: ./backend
        steps:
          - id: generate
            type: shell
            with: {command: go, args: [generate, ./...]}
          - id: backend_tests
            type: shell
            with: {command: go, args: [test, ./...]}
      - working_directory: ./frontend
        steps:
          - id: lint
            type: shell
            with: {command: npm, args: [run, lint]}
```

The backend wrapper is one concurrent branch: `backend_tests` may consume `generate` outputs, and
the branch consumes one concurrency slot. Its state is committed atomically with the other branch
only if the group succeeds.

A directory block outside a fan-out control is resolved once:

```yaml
- working_directory: ./services
  steps:
    - id: test_services
      foreach:
        items: vars.services
        steps:
          - id: test_service
            type: shell
            with: {command: ./test-service, args: ["{{ .foreach.item }}"]}
```

Place it inside the iteration body when each iteration needs a different directory:

```yaml
- id: test_services
  foreach:
    items: vars.services
    steps:
      - working_directory: "services/{{ .foreach.item }}"
        steps:
          - id: test_service
            type: shell
            with: {command: ./test}
```

Matrix bindings work the same way:

```yaml
- id: test_packages
  matrix:
    axes:
      package: [api, worker]
      go: ["1.25", "1.26"]
    steps:
      - working_directory: "packages/{{ .matrix.package }}"
        steps:
          - id: test_package
            type: shell
            with:
              command: go
              args: [test, ./...]
              env: {GOTOOLCHAIN: "go{{ .matrix.go }}"}
```

Composite actions inherit the active scope, and cleanup may establish its own scope:

```yaml
steps:
  - working_directory: ./backend
    steps:
      - id: package
        uses: https://example.com/actions/package-v1.yaml

finally:
  - working_directory: ./backend
    steps:
      - id: cleanup
        type: shell
        with: {command: ./cleanup}
```

Working-directory wrappers preserve the normal nesting rules. They cannot be used to bypass the
restrictions on directly nested concurrent, batch, foreach, or matrix controls.

## Concurrency

Group a fixed set of work in a bounded fork/join bracket. Add sibling-scoped `needs` edges when
some children consume others:

```yaml
- concurrent:
    max_concurrency: 4
    timeout: 10m
    fail_fast: true
    steps:
      - id: deps
        type: shell
        with: {command: go, args: [mod, download]}
      - id: lint
        type: shell
        needs: [deps]
        with: {command: golangci-lint, args: [run]}
      - id: test
        needs: [deps]
        attempt:
          timeout: 3m
          max_attempts: 3
          steps:
            - {id: go_test, type: shell, with: {command: go, args: [test, ./...]}}
      - id: build
        type: shell
        needs: [lint, test]
        with: {command: go, args: [build, ./...]}
```

`needs` may name only direct siblings in the same group. Forward references are valid, but unknown,
duplicate, self-referential, and cyclic edges fail validation. A root reads the group-entry snapshot;
a dependent reads that snapshot plus all successful transitive ancestors, merged in dependency order
and then sibling declaration order, so a later write in a chain overwrites the earlier one.
Unrelated siblings remain invisible. A condition-skipped prerequisite satisfies its edge
without adding state.

`max_concurrency` defaults to 4 and accepts 1–100. `fail_fast` defaults to true. A failed, canceled,
or timed-out child skips its descendants. With `fail_fast: false`, independent work continues; with
`fail_fast: true`, Wuko also cancels running siblings and stops new independent admission. Child
results are committed in declaration order only after the whole group succeeds. Variable conflicts
are still detected at that final join, including conflicts between ancestors and descendants.
Interactive children require pre-supplied values. Directly nested concurrent groups are not
supported. A group without `needs` or `after` retains the original independent fan-out behavior.

### Ordering without dependency

Use `after` when a child must wait for siblings but does not depend on their success or state,
such as checks that read files a fixer may rewrite:

```yaml
- concurrent:
    max_concurrency: 4
    fail_fast: false
    steps:
      - {id: fix_whitespace, type: lua, with: {source: ...}}
      - {id: fix_newlines, type: lua, after: [fix_whitespace], with: {source: ...}}
      - {id: check_yaml, after: [fix_newlines], uses: ./actions/check-yaml}
      - {id: vet, after: [fix_newlines], type: shell, with: {command: go, args: [vet, ./...]}}
```

An `after` child starts once each listed sibling has ended, whether it succeeded, failed, was
skipped by its condition, or was skipped because a need failed. It reads neither their outputs nor
their variables, and their failures do not skip it, so `fix_newlines`, `check_yaml`, and `vet` still
run and report when `fix_whitespace` fails. The group still fails with every child error.
`after` follows the same sibling rules as `needs`: it names direct siblings only, and unknown,
duplicate, and self-referential entries fail validation. A sibling cannot appear in both lists,
and cycles across both kinds of edge are rejected. Edges only order admission inside the group;
with `fail_fast: true`, a failure still stops new admission, including children waiting on `after`.
`wuko tree` and dry runs show the edges as `[needs: ...]` and `[after: ...]`.

For repeated blocks, use [batch, foreach, and matrix controls](workflow-control.md).

## Attempts

`attempt` is the single control for bounding, repeating, and polling work. It governs a `steps:`
body, so it works over one step or a whole group:

```yaml
- id: publish
  attempt:
    timeout: 2m
    max_attempts: 4
    initial_delay: 500ms
    backoff_multiplier: 2
    max_delay: 10s
    jitter: 0.2
    max_elapsed_time: 6m
    operation_id: "{{ .vars.release_id }}:publish"
    when: 'error.exit_code == 75 || error.stderr contains "rate limit"'
    steps:
      - {id: package, type: shell, with: {command: ./package}}
      - {id: upload,  type: shell, with: {command: ./upload}}
```

### One loop, two reasons to repeat

| Pass outcome | Consumes an attempt | Waits |
|---|---|---|
| fails | yes | the backoff delay |
| succeeds, `until` false | no | `interval` |
| succeeds, `until` true or unset | — | the control succeeds |

`timeout` bounds **one pass** of the body. `max_elapsed_time` bounds the whole control: every pass,
backoff delay, and poll interval together.

The two predicates never overlap. **`when` asks "is this failure worth another try?"; `until` asks
"is this success good enough?"** `until` is only ever evaluated after a pass has already succeeded,
so it has no `error` root.

Defaults are 1 attempt, a 1-second initial delay, multiplier 2, 30-second maximum delay, and 20%
jitter. `max_attempts` defaults to 1 because `attempt` is also the spelling for a bare timeout:
declaring the control must not silently start repeating. Workflow cancellation stops immediately.
Repeated operations have at-least-once semantics: Wuko commits state only after success, but cannot
roll back external effects.

### The body is isolated

Every pass runs on a private copy of the state that existed before the control. A pass that fails,
or that succeeds while `until` is false, is discarded whole — including any body step that had
already succeeded within it. Only the winning pass publishes, atomically, and only through the
control's own output:

```yaml
steps.publish:
  attempts: 2        # which failure-budget pass won; 1 = succeeded first try
  polls: 0           # until evaluations; 0 when until is unset
  steps:
    package: {...}   # the winning pass's body outputs, by body step id
    upload:  {...}
  vars:
    artifact: dist/app.tar   # variables the winning pass wrote
```

Body outputs and variable writes therefore never become top-level `steps.<id>` or `vars.<name>`
entries. Read them as `steps.publish.steps.upload.stdout` and `steps.publish.vars.artifact`. An
`id` is required, since the output is the only way to reach the body. Name the control for the goal
and the body step for the action.

If the control fails, it publishes nothing at all — no counters, no partial body outputs, no
variable writes.

Managed resources follow the same rule. A `temp` directory or `docker` container created inside a
discarded pass is released as that pass is discarded, so a long poll does not accumulate one per
iteration. Only the winning pass's resources are promoted to the scope that owns the attempt, where
they live until that scope ends. A release failure ends the control rather than being swallowed.

Body step ids are still checked against the enclosing scope, exactly as `once`, `try`/`catch`, and
`cancel_on` bodies are, so a body step may not shadow an enclosing id.

### Polling

Set `until` to repeat a *successful* body until it reports readiness:

```yaml
- id: await_release
  attempt:
    interval: 5s
    max_elapsed_time: 5m
    timeout: 10s
    until: steps.release.value.status == "ready"
    steps:
      - id: release
        type: http
        with: {url: https://api.example.com/releases/42, response: json}
```

`until` is a boolean Expr expression over the normal runtime roots — with `steps` scoped to the body
that just ran — plus the one-based `poll` counter. Because `timeout` bounds one pass rather than the
loop, `until` requires `max_elapsed_time`.

Readiness that is expressed by a command *succeeding* needs no `until` at all — that is a bounded
retry:

```yaml
- id: await_socket
  attempt:
    max_attempts: 60
    initial_delay: 1s
    backoff_multiplier: 1      # 1 = fixed cadence
    jitter: 0
    max_elapsed_time: 1m
    steps:
      - {id: probe, type: shell, with: {command: test, args: [-S, /tmp/app.sock]}}
```

For a reachable-but-not-ready HTTP probe, make not-ready a success with `success_statuses` so it
costs no attempt:

```yaml
until: steps.probe.status == 200
steps:
  - {id: probe, type: http, with: {url: ..., success_statuses: [200, 503]}}
```

A fixed delay is the body-less form:

```yaml
- id: settle
  attempt: {duration: 30s}
```

### Retry eligibility

By default every failure is eligible. A failure carrying HTTP request metadata is filtered by
`methods` and `statuses`, which default to `GET HEAD OPTIONS PUT DELETE TRACE` and
`408, 425, 429, 500-599` — so a failing `POST` is not retried unless you say so. Eligibility is
decided from the error, not from a declared step type, because a body is a sequence.

Add `when` to decide conditionally. It is evaluated after each failed pass except the last, using
the normal runtime roots plus a pass-local `error`. Inside a `catch` block it replaces the enclosing
handler's `error` for the duration of the expression. `false` returns the original failure
immediately; an evaluation error is terminal. `when` cannot be combined with `methods` or
`statuses`.

`error` contains `status`, `message`, `step`, `type`, `errors`, and `outputs`, plus `failed_step`,
`steps`, `vars`, `attempts`, and `polls` describing the pass. `step` is the attempt's id and
`failed_step` names the body step that failed. The failing step's outputs are available under
`error.outputs` and, where the name does not collide with a reserved field, directly — so shell
bodies can use `error.exit_code` and `error.stderr`. A conflicting output remains reachable only in
`error.outputs`; an HTTP response code is `error.outputs.status` while `error.status` is the
execution status.

### Dynamic options

Every scalar option accepts either a literal or an Expr expression, resolved once when execution
reaches the control — the same literal-or-expression form `loop.delay` and `batch.size` use:

```yaml
- id: deploy
  attempt:
    timeout: vars.deploy_timeout
    max_attempts: vars.retries
    steps:
      - {id: apply, type: shell, with: {command: ./deploy}}
```

Numeric rules for a literal are checked by `wuko validate`; for an expression they are checked when
the control runs. `wuko validate` compiles each expression, as it does `loop.delay`, so a syntax
error is reported before the run starts. Write `vars.deploy_timeout`, not
`{{ .vars.deploy_timeout }}`: these options are expressions, not templates, and validation suggests the
expression when it finds one written as a template.

### Attempt metadata

Process steps and Lua environment access receive `WUKO_STEP_ATTEMPT`, `WUKO_STEP_MAX_ATTEMPTS`, and
`WUKO_STEP_OPERATION_ID`. The pass is the unit being repeated, so every step in one body sees the
same values, and the operation ID is stable across passes. Use it as a receiving service's
idempotency key when supported.

### What `timeout` bounds

| Where | Bounds |
|---|---|
| `attempt.timeout` | one pass of the body |
| `attempt.max_elapsed_time` | all passes, backoff delays, and poll intervals |
| `concurrent.timeout` | queueing and all children |
| `batch`/`foreach`/`matrix.timeout` | post-expansion: queueing, iterations, nested work |
| `loop.timeout` | the whole loop |

### Attempt and loop

`loop` repeats a body until a condition holds and commits every iteration; `attempt` repeats a body
and commits only the winning pass. Reach for `loop` when each iteration is real progress, and for
`attempt` when the repeats are interchangeable tries at the same work.

### Known limits

- `max_attempts` is a cumulative budget, not a consecutive one. Over a long poll, failures spread
  anywhere across the run add up and can end the wait.

## Scheduled runs

Top-level `timezone` is the workflow's IANA timezone for scheduled runs and explicit time
operations. It is available as `.workflow.timezone`, `workflow.timezone` in Expr, and
`wuko.workflow.timezone` in Lua. It may be declared without `cron`; when omitted, scheduling and
the `time` step use the machine's local timezone.

Add `cron` to keep `wuko run` alive on a five-field schedule, or a six-field schedule with seconds
first.

```yaml
version: 1
name: cleanup
cron: "0 0 9 * * *"
timezone: Europe/Warsaw
steps:
  - id: cleanup
    type: shell
    with: {command: ./cleanup}
```

Attempts never overlap, and missed occurrences are not replayed. Wuko reloads and validates the
workflow before every occurrence. A run or reload failure is reported and scheduling continues.
Stop the process with Ctrl+C. Cron descriptors such as `@daily` and embedded `CRON_TZ` prefixes are
not supported.

Use `--once` when another system owns the schedule and Wuko should execute immediately instead of
waiting for cron occurrences:

```sh
wuko run cleanup --once
```

## Run reporters

With no reporter selection, `wuko run` uses `plain` for terminal progress. A workflow can select
any reporter available through `--reporter`, using shorthand or shared presentation settings:

```yaml
reporter: quiet
```

```yaml
reporter:
  type: plain
  quiet: [set, decode, extract, jsonpath]
  hide_skipped: true
```

`type` defaults to `plain`, `quiet` to an empty list, and `hide_skipped` to false. CLI `--reporter`
flags replace the YAML selection while retaining its shared presentation settings. Repeat the flag
to select several reporters; `plain` and `quiet` are mutually exclusive. Events are delivered in
declaration order:

```sh
wuko run check --reporter plain --reporter github
```

The `quiet` reporter shows explicit [`print`](steps-data.md#print) and Lua `wuko.ui` messages,
prompts, process output, and failures. It omits progress, polling, retries, and success summaries.
Messages go to stderr, with a level symbol and terminal-only color; printing at `error` level does
not fail the workflow. A print step's own progress is quiet by default.

Use `quiet: true` on a step or block to suppress its progress, including descendants and associated
cleanup. An explicit child `quiet: false` restores progress unless the run-wide reporter is quiet:

```yaml
steps:
  - quiet: true
    steps:
      - id: prepare
        type: lua
        with:
          source: 'wuko.ui.info("Preparing the project...")'
      - id: tests
        type: shell
        quiet: false
        with:
          command: go
          args: [test, ./...]
```

Local settings override inherited block settings, which override defaults from the reporter's
quiet step-type list. Siblings do not inherit one another's settings. `hide_skipped` hides skipped
rows while preserving skipped counts. Workflow defaults apply to its targets and composite actions;
child workflows use their own type defaults while inheriting the caller's active quiet setting.
Only the selected root chooses reporters for the invocation. Git hooks retain their host reporter
unless the workflow or command line selects a reporter explicitly.

Shared settings reach every selected reporter. Each applies relevant options to its presentation:
for example, GitHub summaries omit quiet successful rows and hidden skipped rows, while keeping
failure details and complete aggregate statistics. The engine and reporting session still deliver
every event. Canonical JSON reports retain their full data and existing schema.

Collected [`check`](steps-data.md#check) findings appear in the optional `checks` array of JSON
reports, including failed runs. Records contain `id`, `status`, `message`, and `fix`; they are
redacted independently of `--report-json-include`. Check failures affect the workflow status
without counting the successful `check` step as an execution failure.

Use `--report-json PATH` independently of the selected reporters to write the canonical execution
report when the invocation finishes. Relative paths are resolved from the invocation directory,
the parent directory must exist, and the destination is atomically replaced with a private
mode-`0600` file. A report is attempted for successful runs and for discovery, loading, validation,
execution, timeout, and graceful-cancellation failures:

```sh
wuko run check --once --report-json ./wuko-report.json
```

Use `--report-json -` to return the report directly on stdout without saving a file. In this mode,
stdout contains exactly one compact JSON document; Wuko routes prompts, workflow output, progress,
and diagnostics to stderr so interactive runs remain usable and stdout stays machine-readable:

```sh
wuko run check --once --report-json -
```

The report is still written on failure before the command returns its non-zero status, including
setup failures such as an unknown `--reporter`. `--pick` cannot be combined with `--report-json -`,
because the picker may run several workflows or none. Keep stdin
and stderr attached to the terminal when an interactive workflow needs to prompt the user.

The version 2 report is a compact, safe projection. It contains no raw causes, source excerpts,
environment, or inputs, and by default no variables or intermediate step outputs. Validation failures may include the
same safe `validation_issues` projection emitted by `wuko validate --format json`:

```json
{
  "schema_version": 2,
  "invocation_id": "01K...",
  "run_id": "01K...",
  "workflow": "check",
  "status": "failed",
  "dry_run": false,
  "duration_ms": 42381,
  "failed_step": "integration-tests",
  "stats": {
    "run_duration_ms": 41002,
    "steps": {
      "total": 8,
      "succeeded": 6,
      "failed": 1,
      "skipped": 1,
      "canceled": 0,
      "timed_out": 0
    },
    "attempts": 9,
    "retries": 2,
    "retry_wait_ms": 1000,
    "polls": 14,
    "poll_wait_ms": 7000
  }
}
```

`invocation_id`, `status`, `dry_run`, `duration_ms`, and `stats` are always present. `run_id`,
`workflow`, and `failed_step` are omitted when unavailable. `replaced` is `true` only when the final
step replaced the Wuko process; such a run has no `outputs`. `failed_step` is the declared ID of the
first recorded unsuccessful top-level step and is omitted when that step has no ID. Successful non-dry runs that were not replaced also contain `outputs`,
including an empty object when the workflow declares none; failed and dry runs omit it. The
optional `validation_issues` array contains stable codes, messages, hints, YAML paths, and sanitized
source spans; it never contains excerpts or underlying error text. The
top-level duration covers the whole invocation, while `stats.run_duration_ms` covers only the
engine run. Scheduled commands write one final report when the scheduler exits; use `--once` for
one report per workflow run.

When a step fails because of data rather than a command, such as an unexpected type, an empty list or
a wrong path, add `--report-json-include` to see what the run saw. It takes a comma-separated list and
requires `--report-json`:

```sh
wuko run check --once --report-json - --report-json-include outputs,vars
```

- `outputs` adds `step_outputs`, mapping each step ID whose result reached the workflow's state to its
  outputs.
- `vars` adds `vars`, the final workflow variables.

Both reflect the state when the selected workflow finished, including after a failure; prerequisite
workflows are not included. Values are redacted before they are written: values resolved through the
`secret` helper, values entered at `password` steps and `form` password fields (including copies of
them inside other strings), values under credential-like keys such as `password`, `token` or
`api_key` (a variable with such a name is redacted entirely), and the user information and query of
HTTP(S) URLs. Redaction matches known values and names, so a secret that reached the workflow some
other way, for example a shell step printing an environment variable, can still appear; treat the
report as sensitive. Each string is limited to 4 KiB and ends in `…<truncated>` when shortened, and
each step's outputs or variable is limited to 64 KiB of JSON and replaced by `"<truncated: N bytes>"`
when larger. `values_truncated` is `true` when any value was shortened.

The `stats.steps` counters are not a partition. `total` is the planned leaf step count, so steps
that never started are counted nowhere else, and the remaining fields do not sum to it. `succeeded`,
`skipped`, and `canceled` count terminal steps, `failed` counts every step that ended unsuccessfully
including one that timed out, and `timed_out` counts timed-out *attempts*, so it overlaps `failed`
and can exceed the number of steps when a retried step timed out more than once. `failed_step`
likewise names the first step that ended failed, timed out, or canceled, so a canceled invocation
reports one even though `stats.steps.failed` is zero.

Use the opt-in `multiplexer` reporter to animate root workflow progress in the detected tmux,
cmux, or Herdr title while retaining the ordinary terminal log:

```sh
wuko run check --reporter plain --reporter multiplexer
```

It renders a compact title such as `⠋ check · 3/8 · test`, including retry, poll, and control
activity. Animation requires a detected multiplexer and an interactive stderr; otherwise the
reporter is a no-op. It stops on every completion path and leaves a final `✓`, `✗`, `■`, or `⏱`
title. Dry runs leave `◇ NAME · dry run`. Title writes are sanitized, capped at 80 characters,
and best effort, so display failures never change the workflow result. While enabled, this
reporter owns the title: a `multiplexer` title step may be replaced by its next frame.

The `github` reporter requires the `GITHUB_OUTPUT` and `GITHUB_STEP_SUMMARY` files provided to a
GitHub Actions run step. It emits error annotations for located workflow diagnostics and appends a
job summary containing aggregate run statistics, one row per recorded step, focused failure
details, and retry, polling, timeout, and longest-step statistics. Failure details include a
repository-relative workflow location when one is available. Named controls appear as one row;
transparent blocks expose their recorded child steps, while composite-action internals are not
expanded.

The reporter always exports `wuko_status`, `wuko_execution_id`, `wuko_duration_ms`,
`wuko_failed_step`, and the compact versioned report under `wuko_report`. It also exports successful
workflow return values: strings are preserved, other values are compact JSON, and the complete
typed map is available under `wuko_outputs`. Workflow output values are not written for failed or
dry runs. These six `wuko_*` names are reserved by the GitHub reporter; rename a workflow return
value with one of those names before enabling the reporter.

Reporters do not change workflow execution, interactivity, or scheduling. A reporter initialization
or finalization failure does fail the Wuko command, while leaving the recorded workflow outcome
unchanged; multiplexer title writes are deliberately best effort. Pair the GitHub reporter with
`--once` when GitHub owns the schedule. GitHub and multiplexer environment variables do not enable
reporters implicitly.

Go integrations can implement the public `reporter.Reporter` interface. Progress and diagnostic
events are delivered synchronously and in order, followed by a safe final outcome containing only
the workflow name, status, invocation duration, statistics, declared outputs, error, dry-run state,
and correlation identity. `reporter.NewExecutionReport` projects that outcome into the public JSON
schema without error text. Reporters never receive the workflow's full engine state, environment,
inputs, variables, or intermediate values.

Explicit user output arrives as `engine.MessagePrinted`, with `Message`, correlation identity, and
the same serialized sequence as other events. `ProgressEvent.Presentation` carries shared options
and `Quiet` the effective visibility preference. Reporters can also implement optional
`reporter.Configurer` to receive shared configuration before execution. `step.Request.UI` delivers
messages from native steps; `PrintMessage` falls back to stderr when a runner is used directly.
Message text and plain-failure metadata pass through secret redaction before reaching reporters.

Use `reporter.Session` when wiring reporters outside the CLI. It supplies one opaque invocation ID
and a shared sequence across progress and diagnostic events. Every `Engine.Run` attempt has a run
ID, including validation failures and dry runs, and every concrete step occurrence has a step-run
ID. Composite action runs point to both their parent run and the exact calling step. Retries retain
the step-run ID and use the existing attempt number as attempt identity; loop and fan-out
occurrences receive distinct step-run IDs. Treat ID encodings as opaque.

The existing step operation ID remains separate: it is an idempotency key that may be user-defined,
shared by retries, and repeated across workflow runs. It is never reused as reporter correlation
identity. Correlation IDs are not added to workflow templates or step environments. The GitHub
reporter exports the invocation ID directly and includes the root run ID in `wuko_report` when one
was created.

### Syslog reporter

Use `reporter: syslog` to send progress to the host system log with tag `wuko` and facility
`user`. To route the entries separately, set a custom tag and facility on the root workflow.

```yaml
reporter:
  type: syslog
  tag: wuko-backup
  facility: local0
  hide_skipped: true
```

Select both reporters to keep terminal progress. On Linux with systemd-journald, filter
the default tag with `journalctl`.

```sh
wuko run --file examples/syslog.yaml --reporter plain --reporter syslog
journalctl -t wuko -n 20
```

The reporter logs workflow and step starts and finishes, including nested runs, skipped
steps and scheduled retries. It also logs background jobs and `observe` sources that fail
after their step has started, as `background_finished` and `background_source_failed`. A
scheduled occurrence that fails before its workflow starts, such as after an invalid edit,
is logged as `schedule_failed`. Records include the event, workflow, status, invocation and
run IDs, sequence and depth. Step records identify the step and its occurrence. Finish
records include elapsed milliseconds. Workflow summaries include success, failure, skip
and retry counts. Normal events use `info`, retries and cancellations use `warning`, and
failures and timeouts use `err`. The reporter respects `quiet` and `hide_skipped`.

Commands, output, error text, diagnostics and UI messages stay out of automatic entries.
Use the [`syslog` step](steps-system.md#syslog) for custom messages, supported tags and
facilities, and socket configuration. Wuko uses the local syslog interface shared by
journald and rsyslog. Routing depends on the host. Dry runs send no records.
A delivery error leaves workflow execution running and fails the command at reporter
finalization. If the system log stops accepting records for one second, the reporter drops
records for 30 seconds before trying again, so a stalled daemon does not hold up every step.

## Splitting a workflow across files

`require` inserts steps from another local YAML file at that location:

```yaml
# workflow.yaml
version: 1
name: release
steps:
  - require: steps/prepare.yaml
  - id: publish
    type: shell
    with: {command: ./publish}
```

The required file may be a bare list or wrap the list in `steps`:

```yaml
# steps/prepare.yaml
- id: test
  type: shell
  with: {command: go, args: [test, ./...]}
- id: build
  type: shell
  with: {command: go, args: [build, ./...]}
```

Paths are relative to the file containing `require`, so fragments may require other fragments.
All expanded IDs must be unique. Cycles are rejected. Remote archives can bundle required files;
direct remote YAML files cannot. Required steps remain part of the caller: they do not declare
inputs or outputs, receive a separate state, or run independently. Use a composite action instead
when reuse needs an explicit interface, or a workflow dependency when the included work needs a
separate prerequisite state.

## Remote workflows

Run an HTTPS workflow, a GitHub locator, or an ordinary GitHub repository/blob URL:

```sh
wuko run https://example.com/workflows/release.yaml
wuko run github:acme/wuko-workflows
wuko run github:acme/wuko-workflows@main:workflows/release.yaml
wuko run https://github.com/acme/wuko-workflows/blob/main/workflows/release/wuko.yaml
```

An HTTPS response may be YAML or a ZIP/tar.gz archive with exactly one root `wuko.yaml` or
`wuko.yml`. A GitHub workflow is downloaded from the repository archive without cloning. Its
containing directory becomes the workflow package root, so sibling scripts, templates, required
fragments, and local composite actions are available. Files outside that directory cannot be read
by the workflow package. A workflow at the repository root is fetched alone, without the rest of
the repository; move it into a subdirectory when it needs companion files. Set `GH_TOKEN` or `GITHUB_TOKEN`, or authenticate the `gh` CLI, to access a
private repository. Pin a commit SHA when reproducibility matters.

A repository can contain multiple workflow packages. Put each workflow in a directory with a
`wuko.yaml` or `wuko.yml`, then open a picker for the whole repository or one subtree:

```sh
wuko run --pick https://github.com/acme/automation
wuko run --pick https://github.com/acme/automation/tree/main/workflows
wuko run --pick github:acme/automation@main:workflows
```

The repository archive is downloaded once to an isolated temporary directory and removed when the
command exits. In a non-interactive environment, `--pick` prints reproducible `wuko run` commands
instead of opening the terminal picker. GitHub blob URLs select one workflow and therefore cannot
be combined with `--pick`.

GitHub URLs use a one-segment ref because `/tree/` and `/blob/` URLs cannot distinguish a slash in a
branch name from the repository path. Use the canonical syntax for such refs:

```sh
wuko run github:acme/automation@feature/new-deploy:workflows/deploy/wuko.yaml
```

## Workflow installation

Install a standalone workflow locally or globally:

```sh
wuko install ./workflow.yaml
wuko install https://example.com/workflows/release.yaml
wuko install --global github:acme/workflows@main:release.yaml
wuko install https://example.com/workflows
wuko install --global https://example.com/workflows
```

Without `--global`, standalone workflows are saved under `.wuko/workflows/` in the current
directory. `--global` saves them under `~/.wuko/workflows/`.

### Workflow marketplaces

An HTTPS source is first checked for `manifest.json` at its repository root. Version 1 contains
workflow archives only; version 2 can publish both workflows and executable plugins. `wuko install SOURCE`
opens the workflow picker, while `wuko plugin install SOURCE` opens a plugin picker.
Space toggles the highlighted package, `ctrl+a` selects visible matches, `ctrl+x` clears visible
matches, and Enter installs selected packages in manifest order.

Scripts and CI can bypass the picker with repeatable `--package` flags:

```sh
wuko install --package release https://example.com/wuko-marketplace
wuko install --global --package release --package lint https://github.com/acme/wuko-marketplace
```

Package names are validated before any archive is downloaded or installed. A non-interactive
marketplace install without `--package` fails with a usage hint. Direct workflow URLs retain their
existing behavior.

Normal GitHub repository URLs are also accepted. Wuko resolves a repository-root URL such as
`https://github.com/up2jj/wuko-marketplace` against the repository's default branch, so users do
not need to construct a `raw.githubusercontent.com` URL manually.

The marketplace manifest keeps workflow archives in `packages` and plugin releases in a separate
`plugins` collection. Both collections are optional:

```json
{
  "version": 1,
  "packages": [
    {
      "name": "release",
      "package_version": "1.4.0",
      "source": ".wuko/workflows/release",
      "path": "packages/release.tar.gz",
      "format": "tar.gz",
      "entry": "wuko.yaml",
      "description": "Release the project",
      "source_sha256": "...",
      "sha256": "..."
    }
  ],
  "plugins": [
    {
      "namespace": "acme",
      "plugin_version": "1.2.0",
      "description": "Acme workflow operations",
      "source": ".wuko/plugin-sources/acme",
      "source_sha256": "...",
      "path": "plugins/acme/plugin.json",
      "sha256": "...",
      "platforms": [
        {"os": "darwin", "arch": "arm64"},
        {"os": "linux", "arch": "amd64"}
      ]
    }
  ]
}
```

Create and rebuild the manifest from a marketplace repository with:

```sh
wuko marketplace init
wuko marketplace build
wuko marketplace build --check
```

Maintainers can add and remove validated workflow source packages without copying directories by
hand. These commands change source only, so follow them with an explicit build:

```sh
wuko marketplace workflow add ../workflows/release
wuko marketplace workflow remove release --yes
wuko marketplace build
wuko marketplace build --check
```

`build` discovers package directories containing a root `wuko.yaml` or `wuko.yml` below
`.wuko/workflows/`. Every regular file in the package directory is included in a deterministic
`tar.gz` archive. The package source digest and archive digest are recorded in the manifest.
Only new or changed packages are rebuilt; unchanged archives and manifest files are left untouched.
Stale generated archives are removed only when they still match their recorded digest. Symlinks,
unsafe paths, duplicate files, oversized packages, and packages without a root manifest are rejected.
The root workflow may declare `package_version` separately from its workflow schema `version`; the
package version is copied into the manifest, shown in the picker, and checked against the archive.

Plugin maintainers scaffold generic, Go, or Elixir projects with `wuko marketplace plugin init
--template ...`. Each project carries a conventional `wuko.release.yaml` that uses its native
toolchain and returns a `bundle` directory. For local projects, `wuko marketplace plugin release`
runs that trusted workflow, validates and transactionally adds or updates its bundle, and rebuilds
the catalog. Remote sources are treated only as completed bundles and are never executed. The lower-level
`plugin add` and `plugin update` commands remain available for source-only changes. Imported manifests
and all declared platform archives live under `.wuko/plugin-sources/<namespace>/`, which is deliberately
separate from the `.wuko/plugins/` installation root; build validates and copies only those public
release files beneath `plugins/<namespace>/`. It never executes foreign-platform binaries.
`build --check` validates that the manifest and all generated workflow and plugin files are current
without modifying them, making it suitable for CI. See
[Executable plugins](plugins.md#create-and-publish-a-marketplace-plugin) for the complete maintainer
workflow and [version-resolution rules](plugins.md#version-resolution-and-conflicts).

Selected packages install beneath a repository-related directory such as
`.wuko/workflows/wuko-marketplace/release/`; `--global` uses the analogous directory below
`~/.wuko/workflows/`. The complete package tree, including JSON sidecars, is preserved. A package
marker records the package metadata and marketplace URL; press `m` in the workflow picker to open
that marketplace or `r` to reinstall the package from it. Reinstallation verifies and stages the
new package before atomically replacing the existing package. Wuko refuses to mix a different
repository into an existing same-named marketplace directory. A partially successful multi-package install leaves earlier
successful packages in place and stops at the first failure.

The optional `install` and `uninstall` fields contain normal Wuko step lists. Install steps run from
the staged package root before the package directory is committed. Uninstall steps run from the
installed package directory after confirmation and before removal:

```yaml
install:
  - id: setup
    type: shell
    with: {script: echo setup}

uninstall:
  - id: cleanup
    type: shell
    with: {script: echo cleanup}
```

Lifecycle hooks receive workflow values and the command’s `--var`, `--var-file`, and `--env`
overrides. `wuko uninstall NAME` asks for confirmation. Pass `--yes` for non-interactive use;
without `--global`, it removes the current project’s package, while `--global` removes the
home-global package. Hook failures leave the installed package in place.

### Marketplace workflow packages and Wuko actions

A marketplace package and a Wuko action can both bundle scripts, templates, binary files, and
other companion data, but they are consumed at different levels. A marketplace package installs a
complete workflow that users run. A Wuko action supplies one reusable step-like unit that another
workflow invokes with `uses`.

| Capability | Marketplace workflow package | Wuko action |
| --- | --- | --- |
| Primary purpose | Distribute an independently runnable workflow | Reuse an operation inside a workflow |
| Root manifest | `wuko.yaml` or `wuko.yml` | `action.yaml` or `action.yml` |
| How it is consumed | `wuko install`, then normal workflow discovery and execution | A workflow step with `uses` and optional `with` inputs |
| Interface | Top-level workflow values, targets, dependencies, and steps | Declared typed `inputs` and declared `outputs` |
| Companion files | Installed with the workflow package | Materialized as the action root and addressed with `.workflow.dir` |
| Lifecycle | May define package `install` and `uninstall` steps | Runs only when its caller step runs |
| Persistence | Installed project-locally or globally until updated or removed | Local actions run in place; remote actions are prepared for the current load |
| Distribution and integrity | Marketplace manifest plus a deterministic `tar.gz` and SHA-256 | Local path, HTTPS payload, command output, or GitHub repository directory; GitHub directories use commit refs instead of `sha256` |
| Private GitHub access | Marketplace sources currently use the public HTTPS installation path | Native `uses.github` supports explicit, environment, or stored `gh` credentials |

Choose a marketplace package when the reusable thing should appear as its own runnable Wuko
workflow. Choose an action when callers should embed the behavior in their own step graph and
exchange values through a small typed interface. Despite containing a complete file tree, a
GitHub-hosted Wuko action is not an installed marketplace package and is not a GitHub Actions
action.

## Composite actions

Invoke a Wuko-native action at a step position. A local reference may name an action directory:

```yaml
- id: build
  uses: ../actions/build
  with:
    target: linux
```

The directory must contain exactly one root `action.yml` or `action.yaml`. A direct manifest path
is also accepted:

```yaml
- id: build
  uses: ../actions/build/action.yaml
  with: {target: linux}
```

Local paths are resolved from the file containing the `uses` declaration. A reference inside a
required step fragment therefore resolves from that fragment's directory, including when the
fragment belongs to a packaged remote workflow. Caller `working_directory` scopes and the process
working directory do not change this path base. `../` traversal is allowed as long as the rendered
reference remains relative.

Local actions execute in place. Their manifest directory is the action root, so internal steps and
file-backed templates can use companion files such as `scripts/build.sh` or
`templates/message.tmpl`. Local action archives and `sha256` are not supported; local actions are
trusted workspace content.

An HTTPS reference fetches an action instead:

```yaml
- id: build
  uses: https://actions.example.com/v1/build
  sha256: 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
  with:
    target: linux
```

The URL may return an action manifest or an archive containing one root `action.yml` or
`action.yaml`. Pin immutable releases with the SHA-256 of the exact downloaded bytes. A fetched
action has no local key-value store: `key_value` and `wuko.kv` steps inside it can use `scope:
global` but not `scope: local`, exactly as in a remote workflow. Path and command actions are
workspace content and keep the caller's local store. A manifest
declares typed inputs, internal steps, and exported outputs:

```yaml
version: 1
name: build
inputs:
  target: {type: string, required: true}
outputs:
  artifact:
    description: Produced artifact
    value: steps.package.stdout
steps:
  - id: package
    type: shell
    with:
      command: "{{ .workflow.dir }}/scripts/build.sh"
      args: ["{{ .inputs.target }}"]
      stdout: capture
```

Action inputs may be `string`, `boolean`, `number`, `array`, or `object`. Use `{expr: "..."}` to
pass a typed runtime expression and `{literal: value}` to disambiguate a literal object. Internal
IDs and variables are isolated; only declared outputs appear beneath the caller step ID.

### GitHub-hosted Wuko actions

A Wuko action package may live in a public or private GitHub repository. It remains a Wuko
composite action: it uses Wuko's `version`, `inputs`, `outputs`, and `steps` schema, not the GitHub
Actions `runs` schema. It also remains distinct from an installable
[marketplace workflow package](#marketplace-workflow-packages-and-wuko-actions). Point the locator
at the action directory rather than its manifest:

```text
private-wuko-actions/
└── actions/
    └── build/
        ├── action.yaml
        ├── scripts/
        │   └── build.sh
        ├── templates/
        │   └── message.tmpl
        └── bin/
            └── helper
```

The directory must contain exactly one root `action.yml` or `action.yaml`. Nested files are
downloaded as raw bytes and materialized as the action root, so packages may include binary files.
Regular and executable modes are preserved and symlinks are rejected. Wuko downloads the
repository archive once and keeps only the action directory from it, so the whole load costs a
single GitHub API request no matter how many files the directory holds. The archive must stay
under 100 MB, and the retained directory is still bound by the action entry and size limits.
Git submodule contents are not part of a repository archive, so a submodule inside an action
directory contributes no files.

```yaml
# actions/build/action.yaml
version: 1
name: build
description: Build an artifact for one target platform

inputs:
  target: {type: string, required: true}

outputs:
  artifact:
    description: Produced artifact path
    value: steps.package.stdout

templates:
  message:
    file: templates/message.tmpl

steps:
  - id: package
    type: shell
    with:
      command: "{{ .workflow.dir }}/scripts/build.sh"
      args: ["{{ .inputs.target }}", "{{ .workflow.dir }}/bin/helper"]
      env:
        MESSAGE: '{{ template "message" . }}'
      stdout: capture
```

```sh
#!/bin/sh
# actions/build/scripts/build.sh
set -eu

target="$1"
helper="$2"
artifact="dist/application-${target}.tar.gz"
# The bundled helper may itself be a binary file.
"$helper" "$target"
printf '%s' "$artifact"
```

```gotemplate
{{/* actions/build/templates/message.tmpl */}}
Building {{ .inputs.target }}
```

Reference a branch or tag with `owner/repository@ref:directory`:

```yaml
- id: build
  uses:
    github: acme/private-wuko-actions@v2:actions/build
  with: {target: linux}
```

Omit `@ref` to use the repository's default branch:

```yaml
- id: build
  uses:
    github: acme/private-wuko-actions:actions/build
  with: {target: linux}
```

A scalar `uses` accepts the same locator, so a step that needs no token can skip the object form.
The `github:` prefix is optional; without it, a value shaped like `owner/repository[@ref]:directory`
is read as a GitHub locator, and any other scalar stays a relative path. Prefix a local path with
`./` when its directory name contains a colon:

```yaml
- id: build
  uses: acme/private-wuko-actions@v2:actions/build
  with: {target: linux}

- id: package
  uses: github:acme/private-wuko-actions@v2:actions/package

- id: verify
  uses: ./actions/verify:staging
```

Movable branches and tags are accepted. Use a complete commit SHA when the action must be
immutable:

```yaml
- id: build
  uses:
    github: acme/private-wuko-actions@0123456789abcdef0123456789abcdef01234567:actions/build
  with: {target: linux}
```

For a private repository, Wuko resolves credentials in this order: an explicit rendered `token`,
`GH_TOKEN`, `GITHUB_TOKEN`, and the active credential returned by `gh auth token --hostname
github.com`. When none is available, it tries anonymous access so the same form works for public
repositories. The token needs read access to the repository's contents. Wuko never starts an
interactive GitHub login.

An explicit token can come from a Wuko secret provider:

```yaml
- id: build
  uses:
    github: acme/private-wuko-actions@main:actions/build
    token: '{{ secret "op://Engineering/GitHub/token" }}'
  with: {target: linux}
```

When `token` is omitted, either export a token or authenticate GitHub CLI before running Wuko:

```sh
GH_TOKEN="$TOKEN" wuko run release
GITHUB_TOKEN="$TOKEN" wuko run release
gh auth login
wuko run release
```

The `sha256` field is not supported for a GitHub directory because the action package is rebuilt
from the repository archive rather than downloaded as one fixed payload. Pin the locator to a
commit SHA when integrity must not depend on a movable ref.

Before native GitHub directory sources, the equivalent manifest-only form used an action command:

```yaml
- id: build
  uses:
    command: gh
    args: [api, repos/acme/private-wuko-actions/contents/actions/build/action.yml,
      --header, "Accept: application/vnd.github.raw+json"]
```

That command source remains supported, but it returns only the selected manifest unless the
command constructs an archive. Prefer `uses.github` for complete Wuko action packages.

The available source forms are:

| `uses` form | Resolves from | Companion files | `sha256` |
| --- | --- | --- | --- |
| Relative file or directory | Declaring workflow or fragment | Read from the local action root | Rejected |
| HTTPS URL | Network | Only when the response is an action archive | Optional and recommended |
| GitHub-hosted Wuko action object | GitHub repository directory | Yes | Rejected; pin a commit ref instead |
| Command object | Active load-time run directory | Only when stdout is an action archive | Optional and recommended |

Scalar references and GitHub locator/token fields may use load-time templates based on workflow
variables, environment values, and secrets. After rendering, scalar references must be either a
valid HTTPS URL or a relative local path. Action references are resolved before execution and
therefore cannot use prior `.steps` values or active
`.batch`, `.foreach`, or `.matrix` bindings. Composite actions cannot invoke another composite
action in schema version 1.

An action is not a child workflow: it follows the action manifest schema, receives only declared
inputs, isolates its internal IDs and variables, and exports only declared outputs. Use
`depends_on` to compose discovered workflows and `require` to split one workflow's steps without an
input/output boundary.

## Environment and templates

Environment precedence is step environment, CLI `--env`, workflow environment, then the host
environment. Before loading a workflow, Wuko prepares that host environment with an invocation
environment-loader chain. Automatic mode is the default: the nearest native mise configuration
selects mise, while `.tool-versions` selects asdf when available and otherwise mise; an installed
direnv runs afterward. A native mise file wins over `.tool-versions` in the same directory. The
search climbs from the invocation directory and stops at your home directory, so configuration in
a shared parent such as `/Users` or `/` never selects a manager.

Direct local commands, including TTY runs and `require_tool` probes, use the effective `PATH`
after environment loaders and overrides. Relative search entries resolve from the command's
working directory. An explicitly empty `PATH` disables name lookup; explicit executable paths
still work. Hosts embedding the local executor without a `PATH` retain host command lookup.

Steer the chain explicitly with repeatable `--env-loader` flags:

```sh
wuko run build --env-loader mise --env-loader direnv
wuko run build --env-loader mise,direnv
wuko validate --env-loader asdf
wuko run build --env-loader none
```

`WUKO_ENV_LOADERS=mise,direnv` supplies the default when no flag is present, overriding
`flags.env-loader` in [local CLI configuration](cli.md#local-configuration). When neither a flag
nor the environment variable is supplied, configured loaders apply before the automatic default.
Valid values are
`auto`, `none`, `mise`, `asdf`, and `direnv`, repeated or comma-separated. `auto` and `none` must
be used alone; an explicit chain accepts at most one of mise or asdf, followed optionally by
direnv. Flags replace the environment variable. Explicit loaders are required to be installed.
Automatic mode treats a missing direnv as a no-op, but a manager selected by a discovered marker
is required: when a mise file or `.tool-versions` applies and no matching executable is on `PATH`,
the invocation fails rather than running with an unmanaged toolchain. Wuko does not install tool
versions, trust configuration, or modify manager files; a `.tool-versions` naming an uninstalled
version is not an error here. An applicable `.envrc` must already be allowed.

The ordered loaders that actually changed the invocation environment are available as
`.run.environment_loaders` in templates, `run.environment_loaders` in expressions, and
`wuko.run.environment_loaders` in Lua. A loader that ran without activating anything is omitted:
mise when it exported no variables, asdf when its shims directory does not exist, and direnv
without an active `.envrc`. The value is always a list and is empty when no loader applied:

```yaml
steps:
  - id: managed_build
    type: shell
    if: '"mise" in run.environment_loaders'
    with:
      command: make
```

The Wuko host platform is available as `.run.os` and `.run.arch` in templates, `run.os` and
`run.arch` in expressions, and `wuko.run.os` and `wuko.run.arch` in Lua. Values use Go's canonical
lower-case names, such as `darwin`, `linux`, `arm64`, and `amd64`, and remain unchanged inside
working-directory, worktree, action, control, lifecycle, and executor scopes:

```yaml
steps:
  - id: macos_arm64
    type: shell
    if: 'run.os == "darwin" && run.arch == "arm64"'
    with: {command: ./scripts/macos-arm64.sh}
```

`.run.interactive` (`run.interactive` in expressions, `wuko.run.interactive` in Lua) reports
whether prompts can read from a terminal at that point of the run. It is `false` when stdin is not a
terminal and inside concurrent groups, background jobs, and parallel control iterations. See
[Answering prompts unattended](steps-interactive.md#answering-prompts-unattended).

Strings use strict Go templates. Templates can read `.vars`, `.env`, `.steps`, `.workflow`,
`.run`, and action `.inputs`. See [Templates](templates.md) and
[Template, Expr, and Lua functions](template-functions.md).

## Cleanup and cancellation

A workflow or action may have one `finally` list. It runs after main success, failure, timeout, or
cancellation and can inspect structured outcome data:

```yaml
finally:
  - id: release_lock
    type: shell
    timeout: 30s
    with: {command: ./release-lock}
```

See [Finally cleanup](finally.md) for lifecycle and state rules. On the first SIGINT/SIGTERM, Wuko
cancels active work and waits; a second signal forces termination. See
[Graceful shutdown](graceful-shutdown.md) for process and control behavior.

## Inspection and debugging

Inspect without executing:

```sh
wuko validate release
wuko tree release
wuko run release --dry-run
```

Add `--debug` to trace discovery, loading, required-file expansion, action resolution, validation,
and execution:

```sh
wuko run release --debug
wuko tree --file ./workflow.yaml --debug
```

Debug configuration is compact JSON. Fields with sensitive-looking names are redacted and URL
queries are removed, but secrets embedded in ordinary command arguments, scripts, prompts, or
action inputs may still appear. Review debug logs before sharing them.
