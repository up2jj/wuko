# Templates

Wuko renders strings with Go's standard [`text/template`](https://pkg.go.dev/text/template)
package. Templates are strict: referring to a missing map key fails with an error instead of
silently producing an empty value.

## Contents

- [Template data](#template-data)
- [Typed step values](#typed-step-values)
- [Execution provider contexts](#execution-provider-contexts)
- [Named templates](#named-templates)
- [File-backed templates](#file-backed-templates)
- [Remote workflows and actions](#remote-workflows-and-actions)
- [One-off template rendering](#one-off-template-rendering)
- [Template trees](#template-trees)
- [Typed action inputs](#typed-action-inputs)
- [Execution order](#execution-order)
- [Safety](#safety)

## Template data

Every rendered string can access these roots:

| Root | Contents |
| --- | --- |
| `.vars` | Workflow variables, including values written by earlier sequential steps. |
| `.env` | The effective workflow environment, including any enclosing scoped `env` blocks. |
| `.steps` | Outputs committed by earlier sequential steps. |
| `.checks` | Latest committed findings by ID, as `{id, status, message, fix}` records; initially an empty list. |
| `.workflow.name` | The owning workflow or action name. |
| `.workflow.dir` | The directory containing the owning workflow or materialized action. |
| `.workflow.timezone` | The workflow's declared IANA timezone, or an empty string when none is declared. |
| `.run.dir` | The active run directory: initially where Wuko was invoked, or the directory established by an enclosing `working_directory` or `worktree` block. |
| `.run.environment_loaders` | Ordered invocation environment loaders that actually changed the environment, such as `mise` and `direnv`; always a list, empty when none applied. |
| `.run.os` | The Wuko host operating system using Go's canonical lower-case name, such as `darwin` or `linux`. |
| `.run.arch` | The Wuko host architecture using Go's canonical lower-case name, such as `arm64` or `amd64`. |
| `.run.interactive` | Whether prompts can read from a terminal at this point of the run; `false` without a terminal and inside concurrent groups, background jobs, and parallel control iterations. |
| `.inputs` | Composite-action inputs; empty in a top-level workflow. |
| `.batch` | Active zero-based batch index and current item chunk; available only inside a batch body. |
| `.foreach` | Active foreach item and zero-based index; available only inside a foreach body. |
| `.matrix` | Active named axis values; available only inside a matrix body. |
| `.github` | GitHub Actions execution context; available only when `GITHUB_ACTIONS=true`. |

Strings can use standard template actions and built-in functions such as `if`, `range`, `with`,
`index`, `len`, and `printf`:

```yaml
with:
  args:
    - "{{ .vars.application }}"
    - "{{ index .vars.regions 0 }}"
```

Wuko also provides string, defaulting, collection, indentation, JSON, YAML, encoding, hashing,
number, inspection, natural-time, clock, and secure-generator helpers. See [Template, Expr, and Lua
functions](template-functions.md) for the complete reference and equivalent syntax in each language.

Lua `source` is deliberately not rendered. Pass dynamic values through the Lua step's typed
`args` instead.

## Typed step values

Built-in steps accept an exact one-key `{expr: ...}` binding for runtime values under `with`.
Bindings can appear inside lists and objects, or supply a whole value-bearing list or object:

```yaml
- id: report
  type: shell
  with:
    command: printf
    args:
      - "%s\n"
      - {expr: 'join(filter(vars.selected, # in vars.running), " ")'}

- id: selected
  type: set
  with:
    variable: selection
    value:
      names: {expr: 'filter(vars.selected, # in vars.running)'}
      active: {expr: 'len(vars.running) > 0'}
      expression_shaped_object: {literal: {expr: keep-this-text}}
```

Expressions use the normal workflow roots, providers, secrets, and declared plugin helpers.
They run when the step prepares to execute, after its `if` condition succeeds. Results retain
their types and are passed directly to the step; strings and expression-shaped objects returned
by a binding are not interpreted again. A string field requires a string result. Convert other
values explicitly, for example `{expr: 'string(vars.count)'}` or `{expr: 'toJSON(vars.payload)'}`.
An exact `{literal: ...}` wrapper preserves its contents without rendering templates or evaluating
bindings inside them. An integer field accepts any whole number, so a count read from JSON, Lua, or
an Expr division (which produce floats) works; `2.5` is still rejected.

> **Behavior change:** any one-key `expr` or `literal` mapping under `with` is now a binding,
> including inside free-form data such as an `http` `json` body, a `process_call` `payload`, a
> `key_value`, `set`, or `edit` `value`, `devenv_task` `inputs`, or `changed` `values`. A workflow
> that sends such a mapping as data must wrap it: `json: {literal: {expr: "status == 'ok'"}}`.
> Mappings with more than one key, and the step-owned fields listed below, are unaffected.

Static errors, expression syntax, and references are checked before execution. Constraints that
need expression results are checked once those values are available. Structural selectors remain
static, including variable names, operation names, form field IDs/types, workflow names/targets,
and shell `sdk`/`replace`. Bindings supply field values, not the entire `with` mapping or workflow
fragments such as form fields and dashboard groups.

Existing specialized expression fields keep their own grammar and timing: action inputs,
`template.data`, Lua arguments, form values/validation, transform operations, and dashboard
callbacks continue to resolve in their established scopes. An `assert.message` expression is
evaluated only when the assertion fails. Lua and template source remain owned by their steps.

Executable plugins retain their existing configuration grammar. Generic field bindings apply
to built-ins; plugin helpers can still be called from those bindings. See
[Executable plugins](plugins.md#helpers) for examples.

## Execution provider contexts

Wuko can add read-only top-level contexts for the system executing the workflow. A provider root
is available consistently in workflow environment rendering, inline and named templates, `if` and
other Expr expressions, Lua as `wuko.<provider>`, composite actions, dependency workflows,
retries, scheduled runs, and lifecycle steps. More than one provider may be active at once. A
registered provider that is not active is absent, and static validation reports references to it
as unavailable rather than substituting an empty object.

GitHub Actions is the built-in provider. It activates only when `GITHUB_ACTIONS` is exactly
`true`, then exposes this stable `.github` contract:

```yaml
github:
  repository:
    owner: up2jj
    name: wuko
    full_name: up2jj/wuko
  actor: up2jj
  event:
    name: pull_request
    action: synchronize
  pull_request: # present only when the event contains a pull request
    number: 123
    head: {sha: abc123, ref: feature/foo}
    base: {sha: def456, ref: main}
  sha: abc123
  ref: refs/pull/123/merge
  run:
    id: 123456789
    number: 42
    attempt: 1
  server_url: https://github.com
  api_url: https://api.github.com
  payload: {}
```

Use `.github.sha` for the runner's `GITHUB_SHA`. For pull-request events, the source revision is
separate at `.github.pull_request.head.sha`. `ref` may be an empty string. The `pull_request` key
is optional, so test for it before reading nested fields:

```gotemplate
{{- if hasKey "pull_request" .github -}}
PR #{{ (index .github "pull_request").number }}
{{- end -}}
```

The equivalent Expr guard is `hasKey(github, "pull_request")`; Lua can compare
`wuko.github.pull_request` with `nil`.

`.github.payload` contains the complete event JSON object with native boolean, string, number,
list, object, and null values. Its subtree is intentionally open for static validation because
GitHub event schemas evolve. Treat every payload value as untrusted input: validate it before using
it in a command, path, URL, generated configuration, or log message. Curated fields outside
`payload` are closed and misspellings fail validation.

Wuko reads and validates the event file before loading the workflow. An active GitHub context
therefore fails immediately when required runner metadata or the event file is missing, malformed,
not a regular file, or larger than 25 MiB. No command-line context override is provided.

## Named templates

Declare reusable templates at the top level of a workflow:

```yaml
version: 1
name: deploy

vars:
  registry: ghcr.io/acme
  application: payments
  version: v1.8.0

templates:
  image: '{{ .vars.registry }}/{{ .vars.application }}:{{ .vars.version }}'
  message: 'Deploying {{ template "image" . }}'

steps:
  - id: deploy
    type: shell
    with:
      command: deploy
      args:
        - '{{ template "message" . }}'
```

Invoke a named template with `{{ template "name" . }}`. Passing `.` gives the named template the
same data roots as the string invoking it. Named templates may invoke other declared templates.
Names must start with a letter or underscore and contain only letters, digits, and underscores.

Wuko validates static data references before constructing or running any step. Variable names must
be declared under `vars`, supplied by the invocation, or written by an earlier step that names the
variable it assigns; `lua` and `import_vars` name their variables only at run time, so they end
variable checking for the steps after them. Step IDs must be visible at the point where the
template is used. Environment names are not checked, because the effective environment inherits the
host process environment and would make the same workflow validate on one machine and fail on
another. Constant-key forms such as `{{ index .vars "application" }}` are checked too; genuinely
dynamic keys remain allowed, as does the key a `hasKey` presence test asks about.

Named templates are checked both as declarations and in the scope of each invocation. Output
fields below a visible step remain open because step output shapes are runtime-defined. A
reference to an earlier step is therefore valid even when that step has an `if`; if the step is
skipped, strict rendering still reports the missing runtime value when the consumer starts.

## File-backed templates

A named template can load its body from a file:

```yaml
templates:
  deployment:
    file: templates/deployment.yaml.tmpl

steps:
  - id: write_deployment
    type: file
    with:
      operation: write
      path: deployment.yaml
      overwrite: true
      content: '{{ template "deployment" . }}'
```

`templates/deployment.yaml.tmpl` contains the body directly:

```gotemplate
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ .vars.application }}
spec:
  replicas: {{ .vars.replicas }}
  template:
    spec:
      containers:
        - name: {{ .vars.application }}
          image: {{ template "image" . }}
```

Do not wrap the file in `{{ define }}`. Each entry in `templates` already supplies the template
name, and nested definitions are rejected to keep the namespace explicit.

Template file paths must be relative. Local workflow paths resolve from the directory containing
the workflow file. A template file is read once while the workflow loads and is limited to 1 MiB;
editing it during a run does not change that run.

## Remote workflows and actions

Remote workflow archives may include template files alongside their root `wuko.yaml` or
`wuko.yml`. Paths cannot escape the extracted archive:

```text
wuko.yaml
templates/
  deployment.yaml.tmpl
```

A workflow fetched as a single YAML document has no companion files. Publish a ZIP or gzip tar
archive when it uses file-backed templates.

Composite actions may declare their own inline and file-backed templates. A local action reads
template files from its manifest directory and keeps them within that action root. A remote or
command-fetched action must include file-backed templates in an archive alongside `action.yml` or
`action.yaml`; a standalone fetched manifest cannot carry companion template files.

Caller and action template namespaces are isolated. Templates used in the caller's `with`
bindings come from the caller workflow. Templates used by the action's internal steps come from
the action manifest:

```yaml
# action.yml
version: 1
name: package

inputs:
  target:
    type: string
    required: true

templates:
  command:
    file: templates/package.sh.tmpl

steps:
  - id: package
    type: shell
    with:
      script: '{{ template "command" . }}'
```

Inside the action template, the bound value is available as `.inputs.target`.

## One-off template rendering

Use the `template` step when one template needs explicit parameters and its rendered text should
be kept in workflow state or written directly to a file. Inline source and packaged files share
the workflow's named templates and helper functions:

```yaml
- id: message
  type: template
  with:
    source: '{{ template "prefix" . }} {{ .data.name }}'
    data:
      name: "{{ .vars.application }}"
```

The result is available as `.steps.message.content`. Passed values live under `.data`, while the
usual roots such as `.vars` and `.steps` remain available. Inline `source` is rendered only by the
step, so delimiters in it are not consumed while Wuko renders the rest of the step configuration.

Use `{expr: ...}` for runtime values that must keep their type:

```yaml
data:
  enabled: {expr: vars.enabled}
  targets: {expr: steps.configuration.value.targets}
  expression_shaped_object: {literal: {expr: keep-this-text}}
```

For a file carried by the workflow or action package, replace `source` with `file`. Relative source
paths stay inside that package and may themselves use ordinary workflow template values to select
a file:

```yaml
- id: configuration
  type: template
  with:
    file: "templates/{{ .vars.environment }}.yaml.tmpl"
    data:
      service: {expr: vars.service}
    destination: config.yaml
    overwrite: true
```

Omitting `destination` publishes `content` and `size`. Providing it selects file mode, which writes
atomically through the active host or executor filesystem and returns file metadata without
retaining the rendered content. The parent directory must already exist; `mode` uses the same
quoted octal format and permission-preservation rules as the `file` step.

## Template trees

Use the `scaffold` step when a workflow or action needs to render a complete directory instead of
passing one named template to one `file` step:

```yaml
- id: new_service
  type: scaffold
  with:
    from: templates/service
    into: "services/{{ .inputs.name }}"
    on_conflict: fail
```

`from` resolves from the owning workflow or action package, so the complete source tree can be
bundled in a remote archive. An archive carries files alone: empty directories do not survive
packaging, and directory modes fall back to `0755`. A remote action published as a plain YAML
manifest carries no files at all, so `scaffold` refuses it rather than reading the caller's
package. Each UTF-8 regular file and each relative path component is rendered with that owner's
template namespace and runtime data. Nested files may invoke declared named
templates. Filename suffixes are preserved, and binary files and symbolic links are rejected.

See [`scaffold`](steps-system.md#scaffold) for conflict policies, outputs, and path safety rules.

## Typed action inputs

Go templates always render strings. They work directly for string inputs:

```yaml
with:
  target: '{{ template "target" . }}'
```

Use `expr` when a dynamic input must remain a boolean, number, array, or object:

```yaml
with:
  enabled:
    expr: vars.enabled
  targets:
    expr: steps.configuration.value.targets
```

Expr roots omit the leading dot: `vars`, `env`, `steps`, `workflow`, `run`, and `inputs`.

## Execution order

Named templates are parsed when the workflow or action loads, but each consuming string is
executed at its normal lifecycle point. A sequential step can therefore use an earlier result:

```yaml
templates:
  artifact: '{{ .steps.build.stdout }}'

steps:
  - id: build
    type: shell
    with:
      command: ./build

  - id: publish
    type: shell
    with:
      args: ['{{ template "artifact" . }}']
```

Concurrent children share the state snapshot taken before their group starts and cannot consume
one another's results. Batch, foreach, and matrix iterations also use isolated snapshots; see
[Workflow controls](workflow-control.md). Action sources are rendered before execution and
therefore cannot depend on `.steps`, `.batch`, `.foreach`, or `.matrix`.

## Safety

Templates do not provide shell or HTML escaping automatically. Use the documented JSON or YAML
serialization helpers where appropriate, quote values for their destination format, and avoid
treating untrusted values as executable shell source. Wuko does not add filesystem,
command-execution, or environment-lookup functions; templates receive only the documented data
roots and [helpers](template-functions.md). The clock and secure randomness are reachable only
through the explicitly named `currentTime`, `unixTimestamp`, generator helpers, and
`parseNaturalTime` when its reference is omitted. MIME mappings and timezone rules can vary
with the system databases installed on the host.
Prefer capturing time with the recordable, `--var`-overridable [`time`
step](steps-data.md#time), then pass its output or variable to the time helpers.
