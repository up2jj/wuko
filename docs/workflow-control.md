# Workflow controls

Wuko has eight controls for scheduling, repeating, recovering, or monitoring operations:
`concurrent`, `batch`, `foreach`, `matrix`, `loop`, `try`/`catch`, `cancel_on`, and `observe`.

- Use `concurrent` for a fixed bounded DAG; omit `needs` when every child is independent.
- Use `batch` when each block should receive a fixed-size chunk of one runtime list.
- Use `foreach` when one runtime list determines how many times a block runs.
- Use `matrix` when every combination of several named dimensions must run.
- Use `loop` when a sequential block should repeat until a runtime expression becomes true.
- Use `try`/`catch` when a failed sequential operation needs an explicit recovery path.
- Use `cancel_on` when a sequential body should stop as soon as one named monitor finishes.
- Use `observe` for a background loop driven by filesystem, HTTP, shell, Unix signal, or plugin events.

## Contents

- [Observe](#observe)
  - [Unix signals](#unix-signals)
  - [Plugin events](#plugin-events)
- [Try and catch](#try-and-catch)
- [Cancel on](#cancel-on)
- [Attempt](#attempt)
- [Loop](#loop)
- [Foreach](#foreach)
- [Batch](#batch)
- [Matrix](#matrix)
- [Scheduling and failures](#scheduling-and-failures)
- [State and nesting](#state-and-nesting)
- [Composite actions and required files](#composite-actions-and-required-files)
- [Conditions, inspection, and dry runs](#conditions-inspection-and-dry-runs)
- [Limitations](#limitations)

## Observe

`observe` opens and validates its selected source, publishes a ready result, and continues the
foreground workflow while its body runs in the background. After the foreground sequence succeeds,
filesystem, HTTP, shell, and signal observers keep the workflow running until interruption.
Plugin event observers close their intake and finish processing queued events. Background jobs are always
joined before workflow `finally` and managed-resource cleanup begin.

```yaml
steps:
  - id: go_tests
    observe:
      source:
        type: filesystem
        with:
          root: .
          paths: ["**/*.go"]
          ignore: ["node_modules", "**/testdata"]
          events: [create, modify, rename, remove]
      debounce: 300ms
      on_change: restart
      steps:
        - id: test
          type: shell
          with: {command: go, args: [test, ./...]}

  - id: server
    type: shell
    with: {command: ./server}
```

`id`, `source.type`, and a non-empty `steps` body are required. `debounce` defaults to `300ms`,
`on_change` defaults to `restart`, and `on_error` defaults to `fail`; an explicit `0s` disables
debounce. The `filesystem` source requires `paths`, defaults `root` to `.` and events to `create`,
`modify`, `rename`, and `remove`, and otherwise matches the one-shot
[`type: watch`](steps-system.md#watch) step. Optional `ignore` patterns exclude paths that `paths`
would otherwise reach: a match on a path or on any directory above it excludes that path, so
`node_modules` excludes the whole subtree. Use it for generated trees, which are watched by
default because a pattern such as `**/*.go` genuinely can match inside them.

Filesystem, HTTP, and shell observers run the body immediately once, then receive an `.observe`
binding on each trigger. Every source
provides `initial`, the one-based `iteration`, and `source`. Filesystem runs additionally provide
`.observe.filesystem.paths` and sorted `.observe.filesystem.changes` records containing `path` and
`operations`. Each run starts from a private snapshot taken when the control was declared; later
foreground outputs and previous body outputs are deliberately unavailable.

HTTP observation polls a response and triggers when it changes by default:

```yaml
- id: api_health
  observe:
    source:
      type: http
      with:
        every: 5s
        timeout: 10s
        trigger: change       # change | always
        request:
          url: https://example.test/health
          response: json      # text | json
    on_change: queue
    steps:
      - id: report
        type: shell
        with:
          command: ./report-health
          args: ['{{ .observe.http.status }}']
```

The HTTP source performs its first request during synchronous readiness and exposes that response
to the initial run under `.observe.http`. Later polls emit only changed responses unless `trigger`
is `always`. HTTP status failures remain observable responses with an `error` field; transport,
timeout, oversized-body, and decoding failures are fatal source errors.

Shell observation polls a command and triggers when its result changes:

```yaml
- id: revision
  observe:
    source:
      type: shell
      with:
        command: git
        args: [rev-parse, HEAD]
        working_directory: .   # relative paths resolve against the run directory
        env: {GIT_PAGER: cat}  # overlays the workflow environment
        every: 10s
        timeout: 30s
        trigger: change        # change | always
        output: text           # text | json
    steps:
      - id: rebuild
        type: shell
        with:
          command: ./rebuild
          args: ['{{ .observe.shell.value }}']
```

`command` is required; use `command: sh` with `args: [-c, ...]` for a script. The source runs the
command once during synchronous readiness and exposes that result to the initial run under
`.observe.shell` as `command`, `stdout`, `stderr`, `exit_code`, `truncated`, and `value` — trimmed
stdout, or its parsed JSON when `output` is `json`. A non-zero exit is an observation carrying an
`error` field, not a source failure, because an exit code is often the thing worth watching; a
command that cannot be started at all, a poll that exceeds `timeout`, and unparsable JSON from a
command that *succeeded* are fatal source errors. `trigger: change` compares stdout and the exit
code; stderr is captured for the body but stays out of that comparison, so a command that
annotates every run does not retrigger it forever. Output is captured, never streamed to the
workflow, and each stream is truncated past 1 MiB. Commands run on the host, like filesystem
observation, and start from the workflow environment visible where the control was declared.

- `restart` cancels and joins the active body before starting a replacement.
- `queue` coalesces changes into at most one pending run.
- `skip` ignores triggers received while the body is active. A skipped trigger is dropped, not
  deferred, and on a polling source with the default `trigger: change` it is never reported again:
  the source compares each poll against the previous one, and the skipped poll already became that
  baseline. The body can therefore sit on an older state until the source changes *again* — a
  status that goes bad during a run and then stays bad triggers nothing further. Choose `queue`
  when the body has to end up on the current state, or `trigger: always`, which re-reports that
  state on the next poll.

`on_error` decides what a source failure does:

- `fail`, the default, stops the observer and cancels the foreground workflow and sibling
  observers. Use it when a source that stopped working means the run is no longer meaningful.
- `continue` reports the failure and keeps observing. Use it for sources whose failures are
  routinely transient, such as a polled command that times out once or a health endpoint that
  refuses a connection between polls. The active body is left alone, and the failure does not fail
  the workflow.

A tolerated failure is retried immediately when it took real work to produce, because a source is
also the only thing draining its own events and a paused observer is one losing them. A source that
fails *instantly* is instead retried at most every `50ms`, and one that keeps failing instantly for
200 consecutive retries is treated as permanently broken: observation ends with that error even
under `continue`, so a source that can never recover surfaces instead of quietly idling. Any
observation, and any failure that took real work, starts that count over.

`on_error` governs failures observed while running. A source that cannot be opened always fails its
step, because there is nothing to observe: sources that poll, such as `http` and `shell`, make
their first request during readiness, so a first request that fails is a launch failure whatever
`on_error` says.

```yaml
- id: pods
  observe:
    source:
      type: shell
      with: {command: kubectl, args: [get, pods, -o, json], every: 10s, output: json}
    on_error: continue     # fail | continue
    steps:
      - id: reconcile
        type: shell
        with: {command: ./reconcile}
```

For filesystem, HTTP, shell, and signal sources, body failures are reported and observation continues,
whatever `on_error` says. A workflow `return` deliberately cancels and joins observers
without turning that shutdown into a failure. The immutable launch result at `steps.<id>` contains
`status: observing`, source type and readiness metadata, `debounce`, `on_change`, and `on_error`;
it is never mutated from a background goroutine.

Version 1 permits the control only in the main sequential workflow flow, including transparent
`env` and `working_directory` scopes. It is rejected in actions, lifecycle hooks, cleanup,
executors, worktree blocks, concurrent or fan-out bodies, and nested observers. Use workflow `finally` for shutdown
work; it runs after the observer body and its child processes have stopped.

### Unix signals

Use `signal` to trigger work on demand while a workflow runs. The observer subscribes before the
next foreground step starts and waits for a signal before running its body. The first delivery
has `.observe.iteration` set to 1. Every delivery has `.observe.initial` set to `false`.

```yaml
steps:
  - id: reload
    observe:
      source:
        type: signal
        with: {signals: [SIGHUP]}
      debounce: 0s
      on_change: queue
      steps:
        - id: refresh
          type: shell
          with: {command: ./reload-config}
  - id: ready
    type: print
    with:
      message: 'To reload, run kill -HUP {{ .steps.reload.source.pid }}'
```

Send the signal to the Wuko PID printed by the workflow. The subscription applies to that
process, so every observer listening for the same signal can react. Wuko removes each
subscription when its observer stops. The launch result also lists the configured names in
`.steps.reload.source.signals`.

Supply a non-empty `signals` list of unique names. Wuko accepts `SIGHUP`, `SIGUSR1`, `SIGUSR2`,
and `SIGWINCH`, ignoring case and an optional `SIG` prefix. For example, `usr1` becomes
`SIGUSR1`. Wuko reserves `SIGINT` and `SIGTERM` for [graceful shutdown](graceful-shutdown.md).

The body receives the latest notification's canonical `.observe.signal.name` and platform-specific
integer `.observe.signal.number`. When debounce or `on_change: queue` combines notifications,
`.observe.signal.names` lists each distinct name once in first-received order. For example, use
`if: '"SIGHUP" in observe.signal.names'` to handle a reload even if another signal arrived last.
Set `on_change: queue` when an observer listens for several signals. Under the default `restart`,
a new signal cancels the running body and the replacement sees only the signals received since
that body started. `skip` drops signals received while the body is active.

Unix and Go can coalesce or drop signals during bursts. Use signals for notifications where
repeating the same request has the same effect, and avoid relying on an exact delivery count.

Wuko ignores `SIGHUP` during graceful shutdown so a late reload request cannot interrupt cleanup.
When an observer stops for another reason, such as a workflow `return` or a failed step, `SIGHUP`
regains its default action and terminates Wuko, even during `finally`. Prefer `SIGUSR1` or
`SIGUSR2` if a sender may signal at that point.

Try [the runnable example](../examples/observe-signal.yaml) with
`wuko run --file examples/observe-signal.yaml --once --reporter plain`. Run the printed commands
in a second terminal and press Ctrl-C in the first terminal to stop.

### Plugin events

Use `plugin_event` to react to [events emitted by plugin steps](plugins.md#publishing-workflow-events)
in the same workflow run. Declare the observer before the emitters so the subscription is ready
when they start. Each `match` entry pairs a step ID (`from`) with an exact event name. A match on
any pair delivers one copy to this observer.

For example, if `demo.watch` emits `status.changed` and `demo.upload` emits `artifact.ready`, the
following observer handles both event types with the same steps.

```yaml
version: 1
name: plugin-events
steps:
  - id: events
    observe:
      source:
        type: plugin_event
        with:
          queue_size: 256
          match:
            - {from: watch, name: status.changed}
            - {from: upload, name: artifact.ready}
      steps:
        - id: show
          type: print
          with:
            message: '{{ .observe.plugin_event.from }} emitted {{ .observe.plugin_event.name }}'
  - id: watch
    type: demo.watch
  - id: upload
    type: demo.upload
```

Every accepted event starts a separate body run when the observer is free, in the order the
observer accepted the events. `.observe.initial` is `false`, and `.observe.plugin_event`
provides `from`, `plugin` (the plugin namespace), `name`, and `payload`. This source rejects
explicit `debounce`, `on_change`, and `on_error` settings. `from` names a step of the workflow
that declares the observer; events emitted by steps inside an action do not match.

Each observer has its own queue. `queue_size` is a positive integer and defaults to `128` events.
It counts events waiting to run. The total JSON payload size of waiting events is limited to 1 MiB
per observer. If admitting an event would exceed either limit for a matching observer, the publication returns
`event_queue_full` to the plugin and is rejected for all matching observers. A single payload
larger than 1 MiB is rejected with `event_too_large` whenever an observer matches.

After ordinary foreground completion, or when a service with `exit_on_end` ends the workflow,
Wuko runs all queued reactions before `finally`. Intake stays open while something can still
emit: a `keep_alive` service, another observer, a service that is shutting down, or a running
reaction. A reaction that keeps triggering its own observer therefore keeps the workflow running.
Observers have ended by the time `defer` and `finally` run, so events emitted there succeed
without a reaction.

A failed reaction is reported immediately and remaining reactions still run. The workflow returns
an error after draining, with the error available in `finally`. Foreground failure, explicit
`return`, and interruption cancel the running reaction and drop queued events; reactions that
had already failed still fail the workflow.

## Try and catch

`try`/`catch` is an ordinary named control step. Both blocks are required and each contains a
non-empty `steps` list. The parent `id` is also required: it gives the complete, stable result one
path under `steps.<id>` instead of exposing child IDs at the outer workflow level.

```yaml
version: 1
name: recover-deployment
steps:
  - id: deployment
    try:
      steps:
        - id: deploy
          type: shell
          with: {script: ./deploy.sh}
    catch:
      steps:
        - id: rollback
          type: shell
          with: {script: ./rollback.sh}
        - id: report
          type: http
          with:
            url: https://example.com/deployment-failures
            body: '{{ .error.step }}: {{ .error.message }}'

  - id: notify_success
    type: http
    if: steps.deployment.recovered == false
    with: {url: https://example.com/deployments}
```

The `try` steps run sequentially. If all of them succeed, `catch` is recorded as skipped and
ordinary execution continues. If a try child fails or reaches its own timeout, Wuko stops the rest
of `try`, makes the structured `error` root available only while `catch` runs, and executes every
top-level catch entry. A failed or timed-out catch entry does not prevent later catch entries from
running. If at least one catch entry runs and every entry that ran succeeds, the failure is
recovered and ordinary execution continues; otherwise the parent fails after all catch entries have
been attempted. A catch whose entries are all skipped by their own `if:` recovers nothing: the
`catch` phase is recorded as skipped and the original failure stands.

`error` contains `status`, `message`, `step`, `type`, and an ordered `errors` list. Each list entry
contains the same four fields. Prefer `status`, `step`, and `type` in conditions; `message` is
informational and may change. Templates and the typed expression environments of steps such as
`assert`, `set`, `shell`, and Lua expose the same root. An `attempt` control's `when` expression
replaces this root with its own pass-local `error` for the duration of the expression; its `until`
expression has no `error` root at all, because `until` only ever inspects a pass that succeeded.

Parent cancellation and an expired parent deadline bypass `catch`; they are not recoverable
failures. Registered defers owned by successful try or catch children still run on a detached
cleanup context. These control-local defers run after catch, before the parent result is published.
Cleanup is best effort, and any cleanup failure fails the parent. Nested `try`/`catch` and `return`
are rejected inside the control. `try`/`catch` is also rejected inside `cancel_on`; a `cancel_on`
may appear inside `try` or `catch`, subject to its own restrictions. Other children keep the
restrictions of the enclosing scope.

### Try/catch outcome

On an ordinary success, the stable parent result is:

```yaml
steps.deployment:
  ok: true
  recovered: false
  status: succeeded
  error: null
  try:
    status: succeeded
    error: null
    steps:
      deploy:
        status: succeeded
        error: null
        outputs: {stdout: "deployed\n", exit_code: 0}
    vars: {}
  catch:
    status: skipped
    error: null
    steps:
      rollback: {status: skipped, error: null, outputs: null}
      report: {status: skipped, error: null, outputs: null}
    vars: {}
  cleanup: {status: skipped, error: null, steps: {}, vars: {}}
  vars: {}
```

After `deploy` fails and both recovery entries succeed, the parent still succeeds, with the
original failure retained under `try.error`:

```yaml
steps.deployment:
  ok: true
  recovered: true
  status: succeeded
  error: null
  try:
    status: failed
    error:
      status: failed
      message: 'workflow "recover-deployment" step "deploy" (shell): attempt 1/1 failed: exit status 1'
      step: deploy
      type: shell
      errors:
        - {status: failed, message: 'attempt 1/1 failed: exit status 1', step: deploy, type: shell}
    steps:
      deploy: {status: failed, error: 'attempt 1/1 failed: exit status 1', outputs: null}
    vars: {}
  catch:
    status: succeeded
    error: null
    steps:
      rollback: {status: succeeded, error: null, outputs: {}}
      report: {status: succeeded, error: null, outputs: {status: 200}}
    vars: {}
  cleanup: {status: skipped, error: null, steps: {}, vars: {}}
  vars: {}
```

Successful child variable writes are committed atomically with the parent and are also copied into
the phase-local and final `vars` records. Child outputs are read through paths such as
`steps.deployment.try.steps.deploy.outputs` and
`steps.deployment.catch.steps.rollback.outputs`. If catch or local cleanup fails, the parent result
and its variable writes are not published at all; the workflow fails normally. A failure captured
as data by `cancel_on` does not trigger catch because the `cancel_on` parent succeeded—follow it
with an `assert` when that recorded outcome should become a recoverable failure.

## Cancel on

`cancel_on` is one named logical step. It starts its sequential body and every monitor concurrently
from isolated copies of the state that existed before the control. The first participant that
finishes wins, except that a monitor whose steps were all skipped never triggers. A body whose steps
were all skipped still ends the race. Wuko cancels and joins the other participants, then records the
complete outcome under `steps.<cancel_on-id>` instead of merging child state into the workflow.

```yaml
version: 1
name: monitored-deployment
steps:
  - id: deployment_watch
    cancel_on:
      monitors:
        - id: deployment_finished
          attempt:
            interval: 5s
            max_elapsed_time: 30m
            until: steps.status_check.status == 200
            steps:
              - id: status_check
                type: http
                with:
                  url: https://example.com/status

      steps:
        - id: prepare
          type: lua
          with:
            source: |
              wuko.set_var("artifact", "dist/app.tar")

        - id: deploy
          type: shell
          with:
            command: ./deploy
```

The parent ID and every monitor ID are required and must be valid and unique. A control must contain
at least one monitor and one body step, and at most 100 monitors: every monitor races at once from
its own copy of the state, so the count bounds concurrency and memory the way `max_concurrency`
does for the fan-out controls. Multiple monitors are ordinary declarations in the
`monitors` list; all of them race the body and one another. A monitor may be a concrete step, action,
conditional or working-directory block, worktree, executor, `concurrent`, `batch`, `foreach`,
`matrix`, or `loop`. The monitor ID also labels declarations such as `concurrent` that are normally
anonymous. Conditions, retries, timeouts, templates, and owned cleanup retain their ordinary
behavior. Monitor branches have no shared interactive standard input.

Nested `cancel_on`, `return`, `require`, declared `defer`, and `observe` are rejected anywhere
inside the control. An observer is registered with the run-level background supervisor rather
than with the participant that declared it, so it would win the race the instant it registered
as a monitor, and outlive the cancellation that ended the race when used in the body. The control races its own participants, so it is rejected inside an executor block, where
every branch would share the one open session. Elsewhere its participants keep the restrictions of
the scope the control sits in: a `cancel_on` inside a `concurrent` group or a `foreach` body may
contain only what that scope already allows. Child outputs and variables are isolated: they do not become top-level `.steps` or `.vars`
entries. Read them through the parent output instead.

### Outcome shape

If the body wins after both body steps succeed, the output has this shape. This example assumes the
shell step captured its standard output.

```yaml
steps.deployment_watch:
  ok: true
  triggered: false
  status: succeeded
  error: null
  winner:
    monitor: ""
    kind: body
  steps:
    prepare:
      status: succeeded
      error: null
      outputs: {}
    deploy:
      status: succeeded
      error: null
      outputs:
        stdout: "deployed\n"
        exit_code: 0
  vars:
    artifact: dist/app.tar
  monitors:
    deployment_finished:
      kind: wait
      status: canceled
      error: null
      outputs: null
      steps: {}
      vars: {}
  result: null
```

If `deployment_finished` wins after `prepare` commits but while `deploy` is running, the body keeps
the completed variable and step record. The canceled step has a null error because cancellation was
caused by winner selection, and only successful declarations publish non-null outputs.

```yaml
steps.deployment_watch:
  ok: true
  triggered: true
  status: succeeded
  error: null
  winner:
    monitor: deployment_finished
    kind: wait
  steps:
    prepare:
      status: succeeded
      error: null
      outputs: {}
    deploy:
      status: canceled
      error: null
      outputs: null
  vars:
    artifact: dist/app.tar
  monitors:
    deployment_finished:
      kind: wait
      status: succeeded
      error: null
      outputs:
        status: 200
        headers: {}
        body: "ready\n"
      steps: {}
      vars: {}
  result: null
```

If the monitor wins before `prepare` starts, every known unstarted body declaration is recorded as
`skipped`; no body variable exists.

```yaml
steps.deployment_watch:
  ok: true
  triggered: true
  status: succeeded
  error: null
  winner:
    monitor: deployment_finished
    kind: wait
  steps:
    prepare:
      status: skipped
      error: null
      outputs: null
    deploy:
      status: skipped
      error: null
      outputs: null
  vars: {}
  monitors:
    deployment_finished:
      kind: wait
      status: succeeded
      error: null
      outputs:
        status: 200
        headers: {}
        body: "ready\n"
      steps: {}
      vars: {}
  result: null
```

`winner.monitor` is empty when the body wins and is the required monitor ID otherwise.
`winner.kind` is `body` or the winning monitor's executable kind, such as `attempt`, `foreach`, or
`concurrent`. `triggered` is equivalent to `winner.monitor != ""`. The top-level `ok`, `status`, and
`error` describe the winner, not every participant. Body declarations are under `steps`, body
variables are under `vars`, and monitor records are keyed by ID under `monitors`. Each step record
has `status`, nullable `error`, and nullable `outputs`; statuses are `succeeded`, `failed`,
`timed_out`, `canceled`, or `skipped`.

Read the recorded outcome with ordinary conditions and templates:

```yaml
if: steps.deployment_watch.status == "succeeded"
```

```yaml
if: steps.deployment_watch.steps.deploy.status == "succeeded"
```

```yaml
if: steps.deployment_watch.monitors.deployment_finished.status == "succeeded"
```

```yaml
"{{ .steps.deployment_watch.vars.artifact }}"
```

A body or monitor failure and a participant timeout still win the race. They are captured as
`ok: false`, `status: failed` or `timed_out`, and a non-null `error`; the `cancel_on` parent itself
completes successfully so later steps can inspect that outcome. Parent cancellation, validation
errors, internal engine errors, and collection errors fail the parent normally.

### Collection

Add `collect` when a later step needs a smaller typed summary:

```yaml
- id: deployment_watch
  cancel_on:
    monitors:
      - id: deployment_finished
        attempt: {duration: 5s}
    steps:
      - id: prepare
        type: lua
        with:
          source: |
            wuko.set_var("artifact", "dist/app.tar")
      - id: deploy
        type: shell
        with: {command: ./deploy}
    collect: |
      {
        "deployed": steps.deploy.status == "succeeded",
        "artifact": vars.artifact,
        "monitor": cancel_on.winner.monitor
      }
```

Collection runs once after every participant stops. Its Expr environment exposes the namespaced
`steps`, `vars`, `monitors`, and `cancel_on` outcome roots plus ordinary workflow roots. The typed
value is stored at `steps.deployment_watch.result`. Without `collect`, `result` is always null; the
full body and monitor records remain available either way.

## Attempt

`attempt` bounds, repeats, and polls one sequential body. It is the only spelling for an execution
policy: `timeout` bounds one pass, the retry fields repeat a failing pass, and `until` repeats a
succeeding-but-not-ready one. See [Attempts](execution.md#attempts) for the full reference.

```yaml
- id: publish
  attempt:
    timeout: 2m
    max_attempts: 4
    when: 'error.exit_code == 75'
    steps:
      - {id: package, type: shell, with: {command: ./package}}
      - {id: upload,  type: shell, with: {command: ./upload}}
```

Every pass runs on a private copy of the state that existed before the control, and only the winning
pass publishes — under the control's own id, never as top-level `steps` or `vars` entries. Read the
body at `steps.publish.steps.upload` and its variable writes at `steps.publish.vars`. An `id` is
required. A body may not contain `defer` or `return`, and its step ids may not shadow enclosing ids.

### Attempt vs loop

Both repeat a `steps` body until a condition holds, and both read that body through `steps.<id>` in
`until`. They differ in what a repeat means:

| | `loop` | `attempt` |
|---|---|---|
| Iterations | each one is progress | each one is an interchangeable try |
| State | every iteration commits | only the winning pass commits |
| A failing body | fails the loop | consumes an attempt and repeats |
| `timeout` | bounds the whole loop | bounds one pass |

Reach for `loop` when the body advances something, and for `attempt` when the repeats are attempts
at the same work.

## Loop

`loop` repeats its child steps sequentially, evaluates `until` after each iteration, and supports
an optional delay, timeout, and maximum iteration limit. Child outputs remain available in `steps`
and the loop output contains `iterations`, `count`, and `last`.

```yaml
- id: wait_for_deployment
  loop:
    until: steps.poll.status == 200
    delay: 10s
    timeout: 30m
    max_iterations: 180
    steps:
      - id: poll
        type: http
        with:
          url: https://deployments.example.test/status
          success_statuses: [200, 503]
```

`batch`, `foreach`, and `matrix` are logical parent steps. Each iteration receives an isolated copy of
the state that existed before the parent began and runs its child steps in order. The optional
`collect` expression controls which value each completed iteration contributes to the parent's
ordered result.

An anonymous `if` wrapper can guard a sequential block containing any of these controls:

```yaml
- if: vars.enabled
  steps:
    - {id: prepare, type: shell}
    - concurrent:
        steps:
          - {id: lint, type: shell}
          - {id: test, type: shell}
```

The condition is evaluated once. The wrapper adds no ID, state, output, or step-count entry of its
own. A false condition reports its ordinary children and concurrent leaves as skipped and skips
fan-out parents without expansion. Conditional wrappers may appear inside batch, foreach, and matrix
bodies, but not directly inside a concurrent group.

Conditional wrappers may nest. An inner condition is evaluated only when execution reaches it, so
it can read outputs from earlier children of the outer block without a `"<id>" in steps` guard.
When the outer condition is false, the inner condition is never evaluated and every leaf beneath
it is reported as skipped:

```yaml
- if: '!vars.skip_check'
  steps:
    - id: check
      type: shell
      with: {command: ./check-tools}
    - if: steps.check.exit_code != 0
      steps:
        - id: offer
          type: shell
          with: {command: ./offer-install}
        - id: install
          type: shell
          with: {command: ./install-missing}
```

## Foreach

`foreach.items` is an Expr expression evaluated when execution reaches the parent. It may read
inputs, variables, environment values, and outputs from earlier steps. The result must be a list
or array.

```yaml
version: 1
name: deploy-targets
vars:
  targets: [api, worker]
steps:
  - id: deployments
    foreach:
      items: vars.targets
      collect: '{"target": foreach.item, "url": steps.deploy.url}'
      steps:
        - id: deploy
          type: lua
          with:
            args: {target: "{{ .foreach.item }}"}
            source: |
              wuko.output("url", "https://example.com/" .. wuko.args.target)
```

Inside the block, templates use `.foreach.item` and `.foreach.index`. Conditions and other Expr
fields omit the leading dot:

```yaml
- id: checked-deployments
  foreach:
    items: vars.targets
    steps:
      - id: deploy
        type: shell
        if: foreach.index < 10
        with:
          command: ./deploy
          args: ["{{ .foreach.item }}"]
```

Indexes are zero-based. Lua steps can read the same values from `wuko.foreach.item` and
`wuko.foreach.index`.

A successful parent with `collect` exposes one evaluated value per iteration in expansion order:

```yaml
steps.deployments:
  count: 2
  results:
    - {target: api, url: "https://example.com/api"}
    - {target: worker, url: "https://example.com/worker"}
```

`collect` is a typed Expr expression evaluated against each iteration's final state after every
iteration succeeds. It can read `steps`, iteration-local `vars`, `inputs`, `env`, `run`, and the
active `batch`, `foreach`, or `matrix` binding. It may return null, a scalar, a list, or an object. Nested
lists remain nested.

Iteration-local variables can be exported deliberately even though they do not otherwise escape:

```yaml
- id: generated
  foreach:
    items: vars.targets
    collect: vars.artifact
    steps:
      - id: prepare
        type: lua
        with:
          args: {target: "{{ .foreach.item }}"}
          source: |
            wuko.set_var("artifact", "dist/" .. wuko.args.target .. ".tgz")
```

Without `collect`, a successful parent exposes only its expansion count:

```yaml
steps.deployments:
  count: 2
```

An empty input list succeeds. With `collect` it exposes `count: 0` and `results: []`; without
`collect` it exposes only `count: 0`.

## Batch

`batch.items` is an Expr expression whose result must be a list or array. `batch.size` accepts a
positive YAML integer or a non-empty Expr string evaluated when execution reaches the parent.
Items retain their input order, and the final chunk is shorter when the list does not divide
evenly.

```yaml
version: 1
name: deploy-batches
vars:
  targets: [api, worker, web, cron, admin]
steps:
  - id: deployments
    batch:
      items: vars.targets
      size: 2
      steps:
        - id: deploy
          type: shell
          with:
            command: ./deploy-batch
            args: ['{{ .batch.items | toJSONCompact }}']
```

This runs three blocks with `[api, worker]`, `[web, cron]`, and `[admin]`. Templates use
`.batch.items` and the zero-based `.batch.index`; Expr fields omit the leading dot. Conditions can
therefore select individual chunks:

```yaml
- id: checked
  batch:
    items: vars.targets
    size: 2
    steps:
      - id: deploy
        type: shell
        if: batch.index < 10
        with:
          command: ./deploy-batch
          args: ['{{ .batch.items | toJSONCompact }}']
```

Use an expression when the size is runtime data. It may read inputs, variables, environment
values, workflow/run metadata, and outputs committed by earlier steps:

```yaml
vars:
  targets: [api, worker, web, cron]
  batch_size: 2
steps:
  - id: deployments
    batch:
      items: vars.targets
      size: vars.batch_size
      steps:
        - id: deploy
          type: shell
          with:
            command: ./deploy-batch
            args: ['{{ .batch.items | toJSONCompact }}']
```

An expression such as `size: 'vars.worker_count * 2'` is also valid. Its result must be positive,
exactly integral, and within the platform `int` range. Zero, negative, fractional, non-numeric,
and overflowing results fail the parent during expansion before any child starts. The `batch`
binding does not exist while `items` or `size` is being evaluated.

`collect` evaluates once per completed chunk and preserves expansion order even when chunks run
concurrently:

```yaml
- id: processed
  batch:
    items: vars.records
    size: 100
    collect: |
      {
        "batch": batch.index,
        "items": batch.items,
        "stdout": steps.process.stdout
      }
    max_concurrency: 4
    max_iterations: 100
    timeout: 15m
    fail_fast: false
    steps:
      - id: process
        type: shell
        with:
          command: ./process-records
          args: ['{{ .batch.items | toJSONCompact }}']
```

The parent exposes the chunk count and ordered collected values:

```yaml
steps.processed:
  count: 3
  results:
    - {batch: 0, items: [...], stdout: "..."}
    - {batch: 1, items: [...], stdout: "..."}
    - {batch: 2, items: [...], stdout: "..."}
```

Lua steps use `wuko.batch.index` and `wuko.batch.items`:

```yaml
- id: transformed
  batch:
    items: vars.values
    size: 10
    collect: steps.transform.values
    steps:
      - id: transform
        type: lua
        with:
          source: |
            wuko.output("values", {
              index = wuko.batch.index,
              items = wuko.batch.items,
            })
```

An empty source succeeds with `count: 0` and, when `collect` is present, `results: []`.
`max_iterations` counts chunks rather than source items.

## Matrix

A matrix generates the Cartesian product of its axes. Axis names must be Wuko identifiers. An
axis can be an inline YAML list or an Expr whose runtime result is a list or array.

```yaml
version: 1
name: platform-tests
vars:
  go_versions: ["1.25", "1.26"]
steps:
  - id: checks
    matrix:
      axes:
        os: [linux, darwin]
        go_version: vars.go_versions
      collect: steps.build.path
      max_concurrency: 2
      max_iterations: 100
      steps:
        - id: build
          type: lua
          with:
            args:
              os: "{{ .matrix.os }}"
              go_version: "{{ .matrix.go_version }}"
            source: |
              wuko.output("path", "dist/app-" .. wuko.args.os .. "-" .. wuko.args.go_version)
```

Axis declaration order is significant and preserved. The rightmost axis changes fastest, so the
example expands in this order:

1. `{os: linux, go_version: "1.25"}`
2. `{os: linux, go_version: "1.26"}`
3. `{os: darwin, go_version: "1.25"}`
4. `{os: darwin, go_version: "1.26"}`

Templates use `.matrix.<axis>`, Expr uses `matrix.<axis>`, and Lua uses
`wuko.matrix.<axis>`. Successful results retain the same expansion order even when iterations
finish in a different order:

```yaml
steps.checks:
  count: 4
  results:
    - dist/app-linux-1.25
    - dist/app-linux-1.26
    - dist/app-darwin-1.25
    - dist/app-darwin-1.26
```

Collect an object when later steps also need the matrix coordinates:

```yaml
collect: '{"os": matrix.os, "version": matrix.go_version, "artifact": steps.build.path}'
```

A matrix must declare at least one axis. If any axis is empty, the complete matrix has zero
combinations and succeeds with `count: 0` plus `results: []` when `collect` is present. Duplicate
axis values are allowed and produce duplicate combinations.

## Scheduling and failures

All three fan-out controls accept the same policies:

```yaml
- id: work
  foreach:
    items: vars.items
    max_concurrency: 4
    max_iterations: 1000
    timeout: 15m
    fail_fast: false
    steps:
      - id: process
        type: shell
        with: {command: ./process}
```

- `max_concurrency` defaults to `1` and must be from 1 through 100. One preserves item order for
  external effects; larger values allow iterations to overlap.
- `max_iterations` defaults to `10,000`, may be lowered for a workflow-specific safety bound, and
  cannot exceed the absolute limit of `1,000,000`. Expansion fails before iteration state is
  allocated when the batch chunk count, foreach list, or Cartesian product exceeds the configured limit.
- `fail_fast` defaults to `true`. After an iteration fails, Wuko cancels running siblings and does
  not start queued work where possible. With `false`, Wuko runs every iteration and reports all
  failures in expansion order.
- `timeout` is optional and begins after fan-out input expressions and expansion complete. It covers
  queueing, child steps, retries, polling delays, and nested concurrent groups during the execution
  phase. It cancels active work at the deadline and then waits for cleanup, so total wall-clock
  duration can be longer.
- Each child retains its own condition, timeout, retry, polling, and action behavior.

The parent result is committed only after every iteration and every collection evaluation
succeeds. A failure exposes no partial `steps.<parent-id>` aggregate. Commands, files, HTTP
requests, containers, agents, and other external effects completed before a failure are not
rolled back.

Collection runs after all child work. Expressions are evaluated sequentially in expansion order;
the first error fails the parent with its zero-based iteration index. For example, this fails when
`inspect` was skipped and therefore published no output:

```yaml
collect: steps.inspect.value
```

Returning `nil` explicitly is valid and adds a null entry. Other collected values must be
YAML/JSON-compatible.

Cancellation and fail-fast scheduling stop admitting queued iterations and wait for all active
iterations to return. Terminal progress reports how many iterations started, succeeded, and were
not run. Expansion itself checks cancellation while cloning batch/foreach values and constructing
matrix bindings. Expr does not accept a context during expression evaluation, so cancellation is checked
immediately before and after each fan-out input or `collect` expression rather than during its
evaluation.

See [Graceful shutdown](graceful-shutdown.md) for signal escalation, nested-control propagation,
timeout boundaries, atomic result commits, and partial external effects.

Parallel controls are non-interactive so iterations cannot compete for terminal input. Sequential
controls retain normal interactive behavior. Pre-supplied `tui_input`, `tui_password`, `tui_date`, and
`tui_choice` variables remain usable in parallel iterations. An optional `tui_choice` without a
supplied variable resolves to no selection.
## State and nesting

Each iteration starts from the same pre-parent state. Its child steps run sequentially and may
consume variables and outputs written by earlier children in that iteration. Those variables do
not escape the iteration except through an explicit `collect` expression.

Child IDs are local to a control body, so separate controls may both use an ID such as `build`.
A child ID may not collide with an ID in its enclosing workflow or composite action.

A control body may contain one existing `concurrent` group for a fixed set of independent child
steps. The following are not supported:

- batch, foreach, or matrix inside another fan-out control;
- batch, foreach, or matrix inside a concurrent group;
- nested concurrent groups;
- conditional blocks directly inside concurrent groups.

Put dependent work after the inner concurrent group or after the complete control parent.

An early [`return`](return.md) may follow a completed concurrent, batch, foreach, or matrix control and
consume its committed outputs. It cannot appear inside a concurrent branch or fan-out body because
parallel branches or iterations could race to publish conflicting workflow results. A composite
action used by a branch or iteration may return internally; that finishes only the individual
action invocation.

## Composite actions and required files

Required step fragments can appear inside batch, foreach, and matrix bodies. Relative paths continue to
resolve from the file containing the `require` entry.

Composite actions may also be children. Their `with` values and typed input expressions can use
the active batch, foreach, or matrix bindings. Every `uses` source is resolved while loading the
workflow, before iterations exist, so it cannot reference `.batch`, `.foreach`, or `.matrix`.
Choose a static action source and pass the varying value as an action input. A local action path in
a required fragment resolves from the fragment containing the `uses`, not from the top-level
workflow or an active `working_directory`.

## Conditions, inspection, and dry runs

A parent may have an `if` condition. A skipped parent is absent from `steps`, like any other
skipped step. Child conditions can use the active binding.

`wuko tree` displays the declared control and its child block without expanding runtime values.
Likewise, `wuko run --dry-run` validates collection expressions and child definitions, then prints
each body once. It does not evaluate runtime collections or predict their expansion count.

## Limitations

- Batch/foreach items and dynamic matrix axes must be lists or arrays; map iteration is not supported.
- Matrix is Cartesian-only. GitHub Actions-style `include` and `exclude` rules are not supported.
- Fan-out controls cannot be nested.
- Action sources are static with respect to iteration bindings.
- Expansion is capped by `max_iterations`; choose a lower workflow-specific value when the default
  of 10,000 is larger than expected.
- Parallel iterations cannot prompt interactively, and their stdout or stderr may interleave at
  write boundaries.
- Failed controls do not expose partial aggregate results.
- Wuko cannot roll back external effects from completed or concurrently running iterations.
