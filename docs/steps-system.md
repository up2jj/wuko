# System steps

[Back to the step reference](reference.md#steps)

System steps provide portable filesystem, network, cache, temporary-resource, and container
operations. Relative runtime paths normally resolve from the directory where Wuko was invoked.

## Contents

- [Git operations](#git-operations)
- [`git_revision`](#git_revision)
- [`git_merge_base`](#git_merge_base)
- [`git_log`](#git_log)
- [`git_diff`](#git_diff)
- [`git_diff_check`](#git_diff_check)
- [`git_files`](#git_files)
- [`git_conventional_commit`](#git_conventional_commit)
- [`git_commit`](#git_commit)
- [`git_clean`](#git_clean)
- [`git_branch`](#git_branch)
- [`git_remote_branch`](#git_remote_branch)
- [`git_branch_name`](#git_branch_name)
- [`git_on_branch`](#git_on_branch)
- [`github_pr`](#github_pr)
- [`github_release`](#github_release)
- [`github_actions`](#github_actions)
- [`require_tool`](#require_tool)
- [`tcp_probe`](#tcp_probe)
- [`multiplexer`](#multiplexer)
- [`file`](#file)
- [`scaffold`](#scaffold)
- [`glob`](#glob)
- [`watch`](#watch)
- [`log_wait`](#log_wait)
- [`syslog`](#syslog)
- [`temp`](#temp)
- [`cache`](#cache)
- [`http`](#http)
- [`tls`](#tls)
- [`docker`](#docker)

## Git operations

Git steps run the installed `git` executable in the workflow run directory and work inside executor
blocks. Repository assertions are read-only and return no outputs on success. Remote-branch checks
inspect local remote-tracking references; they do not fetch from a remote. `git_commit` is the only
operation here that changes the repository, while `git_conventional_commit` is a pure text operation
that does not invoke Git.

## `git_revision`

Read one commit as structured workflow data. Omit `revision` to inspect the current `HEAD`, or
provide any commit, branch, or tag accepted by Git. Branches and tags are peeled to their commit,
and the resolved full object ID is returned as `sha`.

```yaml
- id: current
  type: git_revision
```

The step exposes `found`, `sha`, `short_sha`, `subject`, `body`, `message`, `parents`, `is_merge`,
`author`, `committer`, and `conventional`. Author and committer objects contain mailmap-aware
`name`, `email`, and RFC 3339 `date` values. `short_sha` uses Git's unambiguous abbreviation.
Trailing line endings are removed from `body` and `message`. See [`git_log`](#git_log) for the
shared commit shape.

Use the direct outputs without indexing a history list:

```yaml
- id: current
  type: git_revision

- id: print_commit
  type: shell
  with:
    command: printf
    args:
      - "%s %s\n"
      - "{{ .steps.current.short_sha }}"
      - "{{ .steps.current.subject }}"
```

Inspect a tag, branch, or commit selected at runtime:

```yaml
- id: release_commit
  type: git_revision
  with:
    revision: "{{ .vars.release_tag }}"
```

An omitted `revision` defaults to `HEAD`. In an unborn repository that default succeeds with
`found: false`, empty strings and identity fields, empty `parents`, `is_merge: false`, and an
invalid `other` conventional classification. An explicitly configured revision that does not
resolve fails, including an explicit `revision: HEAD` in an unborn repository. This distinction
lets a workflow probe a new repository while still treating a requested tag or commit as required.

Require a current commit when an empty repository is not meaningful:

```yaml
- id: current
  type: git_revision

- id: require_commit
  type: assert
  with:
    expr: steps.current.found
    message: The repository must contain at least one commit
```

## `git_merge_base`

Find the best common ancestor of two Git revisions without parsing command output. `from` is
required and `through` defaults to `HEAD`, matching the endpoint vocabulary used by `git_diff`.
Both inputs accept commits, branches, or tags and are resolved to full commit IDs before the graph
query runs:

```yaml
- id: branch_point
  type: git_merge_base
  with:
    from: origin/main
    through: HEAD
```

| Field | Required | Meaning and default |
| --- | --- | --- |
| `from` | yes | First revision to compare |
| `through` | no | Second revision; defaults to `HEAD` |

The step exposes `from`, `through`, `sha`, and `short_sha`. The endpoint outputs are their resolved
full commit IDs, `sha` is the common ancestor, and `short_sha` is Git's unambiguous abbreviation.
Use the result as a stable boundary for branch-only diffs and history:

```yaml
- id: branch_point
  type: git_merge_base
  with: {from: origin/main}

- id: branch_files
  type: git_diff
  with:
    from: "{{ .steps.branch_point.sha }}"
    through: HEAD

- id: branch_commits
  type: git_log
  with:
    after: "{{ .steps.branch_point.sha }}"
    through: HEAD
```

Missing revisions and histories with no common ancestor fail. The latter error notes that shallow
history may be responsible. Wuko asks Git for every best common ancestor and fails if a rare
criss-cross history produces more than one, rather than silently choosing an unstable boundary.
The step never fetches commits; CI must check out enough history for both revisions.

## `git_log`

Read a useful, bounded slice of repository history as structured workflow data. The step is
designed for release automation, changelog inputs, and workflow decisions rather than as a YAML
copy of every `git log` flag.

```yaml
- id: changes
  type: git_log
  with:
    after: v1.4.0
    through: HEAD
```

`after` is an optional exclusive boundary and must be an ancestor of the inclusive `through`
revision. `through` defaults to `HEAD`. Equal boundaries return an empty successful result. With
no `after`, history begins at `through` and walks toward the repository roots.

| Field | Required | Meaning and default |
| --- | --- | --- |
| `after` | no | Exclusive ancestor boundary |
| `through` | no | Inclusive endpoint; defaults to `HEAD` |
| `paths` | no | Non-empty Git pathspec list used to filter history |
| `ancestry` | no | `all` or `first_parent`; defaults to `all` |
| `merges` | no | `include`, `exclude`, or `only`; defaults to `include` |
| `limit` | no | Maximum returned commits from 1 through 1000; defaults to 100 |

The result contains resolved `after` and `through` commit IDs, `count`, `has_more`, and `commits`.
Commits are newest first. Wuko asks Git for one record beyond `limit`; that probe is not returned,
but sets `has_more: true` so release automation can refuse incomplete input or deliberately raise
the limit.

```yaml
- id: release_history
  type: git_log
  with:
    after: "{{ .vars.previous_tag }}"
    merges: exclude
    limit: 500

- id: complete_history
  type: assert
  with:
    expr: "!steps.release_history.has_more"
    message: Release history exceeds 500 commits; increase the git_log limit
```

### Choosing ancestry and merge filtering

`ancestry` decides which path through the commit graph is walked. `merges` independently decides
which commits from that path are returned. Consider this history:

```text
A──B────────M──D   main
    \      /
     C1──C2        feature
```

Normal `ancestry: all` traversal after `B` can return `D`, `M`, `C2`, and `C1`. With
`ancestry: first_parent`, traversal follows the primary parent of each merge and returns `D` and
`M`, skipping the feature branch's internal commits.

First-parent traversal is useful when merge commits represent pull requests, their subjects are
polished release-note entries, or the release should describe what landed on the main branch. It
is less useful with squash merging, where normal history already contains one squashed commit per
pull request, and it can hide meaningful work when merge messages are generic.

Use the two fields together according to the history the workflow needs:

```yaml
# Mainline merge commits, often one entry per merged pull request.
- id: merged_pull_requests
  type: git_log
  with:
    after: v2.3.0
    ancestry: first_parent
    merges: only
```

- `ancestry: first_parent` with `merges: only` returns mainline merge commits.
- `ancestry: first_parent` with `merges: exclude` returns direct non-merge mainline commits.
- `ancestry: all` with `merges: include` returns every reachable commit in the selected range.

### Paths and commit records

Use `paths` for a component in a monorepo. Entries use native Git pathspec semantics and are passed
after `--`. They filter which commits appear; the step does not return changed-file details.

```yaml
- id: api_changes
  type: git_log
  with:
    after: v2.3.0
    paths:
      - services/api
      - packages/contracts/**/*.proto
    merges: exclude
```

Every item in `commits` has the same fields as a found `git_revision` result except `found`:

```yaml
sha: 8f7261f98125641e7ad37a809165034b758a9d12
short_sha: 8f7261f
subject: "feat(cli): add JSON output"
body: "Expose structured results for automation."
message: |-
  feat(cli): add JSON output

  Expose structured results for automation.
parents: [e763826ac4310ef947fb082fedde710f24076a31]
is_merge: false
author:
  name: Jane Developer
  email: jane@example.com
  date: "2026-09-03T10:42:11+02:00"
committer:
  name: Jane Developer
  email: jane@example.com
  date: "2026-09-03T10:45:02+02:00"
conventional:
  valid: true
  classification: conventional
  type: feat
  scope: cli
  subject: add JSON output
  breaking: false
  body: "Expose structured results for automation."
```

`conventional` is best-effort metadata. A recognized Conventional Commit has `valid: true`.
Merge and autosquash messages use their corresponding `classification` with `valid: false`, and
other messages use `classification: other`. A non-conventional message never fails the history
step.

Browse the records directly in a terminal table:

```yaml
- id: history
  type: git_log
  with:
    after: v2.3.0

- id: review_history
  type: tui_table
  with:
    message: Commits since v2.3.0
    from: steps.history.commits
    columns:
      - {header: Commit, field: short_sha, width: 12}
      - {header: Type, field: conventional.type, width: 10}
      - {header: Scope, field: conventional.scope, width: 14}
      - {header: Subject, field: subject}
      - {header: Author, field: author.name, width: 20}
```

Or process each commit and collect a smaller release-oriented record:

```yaml
- id: history
  type: git_log
  with:
    after: v2.3.0
    merges: exclude

- id: entries
  foreach:
    items: steps.history.commits
    collect: |
      {
        "sha": foreach.item.sha,
        "type": foreach.item.conventional.type,
        "scope": foreach.item.conventional.scope,
        "subject": foreach.item.conventional.subject,
        "breaking": foreach.item.conventional.breaking
      }
    steps:
      - id: print
        type: shell
        if: foreach.item.conventional.valid
        with:
          command: printf
          args:
            - "%s: %s\n"
            - "{{ .foreach.item.conventional.type }}"
            - "{{ .foreach.item.conventional.subject }}"
```

Git output is captured rather than printed. Wuko fails instead of returning partial or malformed
history if the internal 16 MiB capture bound is exceeded. The step never fetches remotes; callers
must fetch any remote-tracking references before using them.

## `git_diff`

Read committed, staged, or unstaged Git changes as structured workflow data. This step is designed
for path policy, selective testing, release scope, and review summaries rather than as a YAML copy
of every `git diff-tree` flag.

```yaml
- id: changes
  type: git_diff
  with:
    source: commit
    from: origin/main
    through: HEAD
    paths: [src, go.mod]
    renames: true
    copies: false
```

| Field | Required | Meaning and default |
| --- | --- | --- |
| `source` | no | `commit`, `staged`, or `unstaged`; defaults to `commit` |
| `from` | no | Commit comparison base; only valid for `commit` |
| `through` | no | Commit comparison endpoint; defaults to `HEAD` |
| `paths` | no | Non-empty Git pathspec list |
| `renames` | no | Detect renames; defaults to `true` |
| `copies` | no | Detect copies; defaults to `false` and requires renames |

With no `from`, a commit is compared with its first parent. A root commit is compared with the
empty tree. Explicit endpoints compare two trees and do not need to be ancestors. `staged`
compares the index with `HEAD` and works in an unborn repository. `unstaged` compares tracked
worktree files with the index; it does not include untracked files.

The result contains `source`, resolved `from` and `through` commit IDs where applicable,
`changed`, `count`, `additions`, `deletions`, `binary_files`, and `files`. Every file has `status`,
`path`, `previous_path`, `old_mode`, `new_mode`, `old_oid`, `new_oid`, `additions`, `deletions`,
`binary`, and `score`. Status is one of `added`, `copied`, `deleted`, `modified`, `renamed`,
`type_changed`, `unmerged`, or `unknown`. Binary files have zero line counts and are counted by
`binary_files`.

Wuko enables deterministic rename detection by default and disables it explicitly when `renames`
is `false`, so the repository's `diff.renames` setting never changes the result. Copy detection is
opt-in. `git_diff_check` always detects renames so that a pure move is not reported as a
whole-file addition. Names are read
from NUL-delimited Git output, so whitespace and Unicode in paths remain unambiguous. The step
fails rather than returning partial data if either internal capture exceeds 16 MiB. It never
fetches a remote. See [Git changes and policy recipes](git-changes.md) for task-oriented examples.

## `git_diff_check`

Fail when a Git diff introduces whitespace errors or conflict markers.

```yaml
- id: whitespace
  type: git_diff_check
  with:
    source: staged
```

`source` is required and accepts `commit`, `staged`, `unstaged`, or `pushed`. Commit comparisons
accept the same `from`, `through`, and `paths` fields and semantics as `git_diff`; staged and
unstaged checks accept `paths`. The step returns no outputs on success and includes Git's path and
line diagnostics in its error.

Inside a `pre-push` workflow, `pushed` uses `.git.hook.payload.updates` automatically:

```yaml
- id: outgoing_whitespace
  type: git_diff_check
  with:
    source: pushed
```

Deleted refs are skipped. Existing refs contribute commits reachable from the local object but not
the reported remote object. New refs contribute commits not already reachable from local
remote-tracking refs. Merge commits are skipped because they introduce no changes of their own;
checking one against a parent would report problems that belong to the merged branch. Wuko
deduplicates commits shared by several updates, compares each remaining commit with its first
parent (or the empty tree), and stops on the first violation.

Outside a `pre-push` hook, `pushed` checks what pushing the current branch would send: `HEAD`
against `@{push}`, or its upstream when there is no push destination. Without either, the branch
counts as a new ref, so only commits no remote-tracking ref has are checked. A detached `HEAD`
works the same way, and a repository without commits has nothing to push. To check other refs,
provide the same four-field update records with an expression:

```yaml
- id: outgoing_whitespace
  type: git_diff_check
  with:
    source: pushed
    updates:
      expr: vars.push_updates
```

Each item must contain non-empty `local_ref`, `local_oid`, `remote_ref`, and `remote_oid` strings.
An all-zero local object denotes deletion regardless of the repository's object format.

## `git_files`

Select the files a check should inspect, the way a pre-commit framework does: what is staged, what
a push sends, or everything tracked. Paths are relative to the run directory, so they can be passed
straight to later steps.

```yaml
- id: files
  type: git_files
  with:
    source: staged
    exclude: ['^dist/', '^vendor/']

- id: gofmt
  if: len(filter(steps.files.text, {# endsWith ".go"})) > 0
  type: shell
  with:
    argv: {expr: 'concat(["gofmt", "-l", "--"], filter(steps.files.text, {# endsWith ".go"}))'}
```

| Field | Required | Meaning |
| --- | --- | --- |
| `source` | yes | `staged`, `unstaged`, `pushed`, or `all` tracked files; may be a template such as `"{{ .vars.source }}"` |
| `paths` | no | Non-empty Git pathspec list that limits the selection |
| `exclude` | no | Go RE2 patterns; a path matching any of them is left out of every output |
| `updates` | no | `{expr: ...}` returning push update records; only with `pushed` |
| `attributes` | no | Git attribute names, such as `filter`, to read for each selected file |
| `detect_case_conflicts` | no | `true` to report paths that differ only in letter case |

`pushed` lists the paths changed by the commits the push sends: for an existing ref, the commits
not reachable from the remote object; for a new ref, the commits no remote-tracking ref already
has. Like [`git_diff_check`](#git_diff_check), it skips merge commits and deleted refs, reads the
updates from an active `pre-push` hook or an `updates` expression, and otherwise selects what
pushing the current branch would send.

| Output | Meaning |
| --- | --- |
| `source` | The selected source |
| `files` | Sorted paths whose latest change keeps them and that are regular files in the working tree |
| `text` | The `files` whose first 8000 bytes contain no NUL byte and are valid UTF-8 |
| `binary` | The remaining `files` |
| `added` | The `files` the change adds; always empty for `unstaged` and `all` |
| `deleted` | Paths whose latest change deletes them |
| `count` | Number of `files` |
| `state` | The operation in progress: `merging`, `rebasing`, `cherry_picking`, `reverting`, or `none` |
| `case_conflicts` | Sorted paths that collide on a case-insensitive filesystem with a selected file; empty unless `detect_case_conflicts` |
| `attributes` | `{attribute: {path: value}}` for each requested attribute, leaving out unspecified ones; values are `set`, `unset`, or the assigned text |

`state` comes from the pseudo-refs an interrupted operation leaves behind, such as `MERGE_HEAD`,
so a merge-marker check can run only while a conflict may be in progress:

```yaml
- id: markers
  if: steps.files.state != "none"
  type: text_check
  with:
    files: {expr: steps.files.text}
    forbid: ['(?m)^(<<<<<<< |>>>>>>> )']

- id: large_files
  type: text_check
  with:
    files: {expr: steps.files.added}
    max_size: 500KiB
    size_exempt: {expr: 'filter(steps.files.added, {steps.files.attributes.filter[#] == "lfs"})'}
```

`case_conflicts` compares the selected files and every indexed path, directory names included,
and reports both spellings of each collision that involves a selected file, such as `README.md`
and `readme.md`, or `Src` and `src`.

Renames count as a deletion plus an addition. Symbolic links, directories, submodules, and paths
missing from the working tree never appear in `files`. A path that one pushed ref deletes stays
selected when another ref in the same push still has it. Inside an executor scope, files are read
through the executor's filesystem.

## `git_conventional_commit`

Create or validate a Conventional Commit message without invoking `git commit`. The step is a pure
text operation and does not require a Git repository. Both operations expose `valid`, `value`,
`message`, `cleaned_message`, `classification`, `type`, `scope`, `subject`, `breaking`, `body`, and
`task`. A created message may also be assigned to `variable`.

| Field | `create` | `validate` | Meaning and default |
| --- | --- | --- | --- |
| `operation` | required | required | `create` or `validate` |
| `type` | required | rejected | Commit type; creation normalizes it to lowercase |
| `subject` | required | rejected | Header subject; surrounding whitespace is trimmed |
| `scope` | optional | rejected | Scope placed in parentheses |
| `breaking` | optional | rejected | Adds `!`; defaults to `false` |
| `body` | optional | rejected | Multiline body, separated from the header by one blank line |
| `task` | optional | rejected | Subject suffix; no regex is required during creation |
| `task_regex` | optional | optional | Validates a creation task or requires and extracts a validation suffix |
| `message` | rejected | required | Commit message to validate |
| `types` | optional | optional | Allowed types; defaults to the standard list below |
| `scopes` | optional | optional | Allowed scopes; unrestricted when omitted |
| `force_scope` | optional | optional | Requires a scope; defaults to `false` |
| `strict` | rejected | optional | Disables merge/autosquash exemptions; defaults to `false` |
| `variable` | optional | rejected | Variable receiving the generated message |

`valid` is `true` for every successful run. `value` and `message` contain the original validated or
generated message, while `cleaned_message` has Git comment lines and verbose-diff content removed.
`classification` is `conventional`, `merge`, or `autosquash`. The `type`, `scope`, `subject`,
`breaking`, `body`, and `task` outputs contain the parsed components; exempt merge/autosquash
messages leave the conventional components empty. Validation never writes a workflow variable.
Failures identify the invalid component, such as the type, scope, separator, subject, body, or task.
Creation lowercases `type` for canonical messages but preserves the casing of `scope`, `subject`,
and `task`. Validation remains case-insensitive for types and configured scopes, and parsed outputs
preserve the casing present in the validated message. Task regexes are case-sensitive unless they
use an inline RE2 flag such as `(?i)`.

Create a basic message and make it available to later steps as `.vars.commit_message`:

```yaml
- id: commit
  type: git_conventional_commit
  with:
    operation: create
    type: feat
    scope: workflow
    subject: add conventional commit support
    variable: commit_message
```

This produces `feat(workflow): add conventional commit support`. Add `breaking: true` and a body
to create a breaking change with multiline context:

```yaml
- id: commit
  type: git_conventional_commit
  with:
    operation: create
    type: feat
    scope: api
    subject: replace authentication protocol
    breaking: true
    body: |
      Clients must now send OAuth 2 access tokens.

      Existing API keys are no longer accepted.
```

The result is:

```text
feat(api)!: replace authentication protocol

Clients must now send OAuth 2 access tokens.

Existing API keys are no longer accepted.
```

`task` is an optional subject suffix and does not require a regex:

```yaml
- id: commit
  type: git_conventional_commit
  with:
    operation: create
    type: fix
    scope: auth
    subject: prevent expired session reuse
    task: WUKO-142
```

This produces `fix(auth): prevent expired session reuse WUKO-142`. Add `task_regex` when creation
should verify the supplied task. The regex uses Go RE2 syntax and must match the complete task:

```yaml
- id: commit
  type: git_conventional_commit
  with:
    operation: create
    type: fix
    subject: prevent expired session reuse
    task: WUKO-142
    task_regex: 'WUKO-[0-9]+'
```

For validation, `message` is required and an invalid message fails the step. `types` and `scopes`
restrict the case-insensitive allowlists, while `force_scope` requires a non-empty scope:

```yaml
- id: validate_commit
  type: git_conventional_commit
  with:
    operation: validate
    message: "{{ .vars.commit_message }}"
    types: [feat, fix, docs]
    scopes: [api, cli, workflow]
    force_scope: true
    strict: true
```

When validation includes `task_regex`, the cleaned first-line header must end with a matching task.
The pattern is anchored automatically and must start at the header's beginning or follow whitespace,
so a match inside a longer word is not a task; a body may still follow:

```yaml
- id: validate_commit
  type: git_conventional_commit
  with:
    operation: validate
    message: |-
      fix(auth): prevent expired session reuse WUKO-142

      Clear cached credentials after refresh rejection.
    task_regex: 'WUKO-[0-9]+'
```

The `subject` output excludes the matched suffix and `task` contains `WUKO-142`. Invalid regexes,
patterns that can match an empty task, and missing validation task suffixes fail with an error.

Validation follows `conventional-pre-commit`: the default types are `build`, `chore`, `ci`, `docs`,
`feat`, `fix`, `perf`, `refactor`, `revert`, `style`, and `test`; types and configured scopes are
case-insensitive; `!:` marks a breaking change; a body requires a blank separating line; Git comment
lines and verbose diff sections are ignored during validation, so `create` rejects a `body` whose
lines start with `#` rather than emit a message Git would silently truncate. Scopes may combine allowed values with `:`, `,`, `-`,
`/`, `.`, or `#`. Custom `types` preserve the upstream behavior of adding `feat` and `fix` when
neither is listed.

By default, Git-generated merge and autosquash messages are exempt:

```yaml
- id: validate_fixup
  type: git_conventional_commit
  with:
    operation: validate
    message: "fixup! feat(workflow): add commit support"
```

Set `strict: true` to reject `Merge ...`, `amend! ...`, `fixup! ...`, and `squash! ...` messages.
If `task_regex` is configured, its task requirement also applies to non-strict exemptions.

## `git_commit`

Create a Git commit from the repository index. The step can first stage selected pathspecs, but it
always commits the complete resulting index, including changes staged before the step. Omit `paths`
to commit only what is already staged. A pathspec that matches no file stages nothing instead of
failing, so `on_empty` still decides the outcome when a build or generator produced no output.

```yaml
- id: commit
  type: git_commit
  with:
    message: "feat(workflow): add commit support"
    paths: [steps/git, docs]
```

| Field | Required | Meaning and default |
| --- | --- | --- |
| `message` | yes | Main commit message; may be multiline |
| `body` | no | Additional message paragraph |
| `trailers` | no | Ordered `{token, value}` entries appended by Git; repeated tokens are allowed, but Git collapses identical neighbors |
| `paths` | no | Pathspecs staged with `git add -A --`; must not be an empty list; unmatched pathspecs stage nothing |
| `author` | no | `{name, email}` author identity; also supplies the committer unless overridden |
| `committer` | no | `{name, email}` committer identity override |
| `signoff` | no | Add Git's `Signed-off-by` trailer; defaults to `false` |
| `verify` | no | Run pre-commit and commit-msg hooks; defaults to `true` |
| `on_empty` | no | `skip`, `fail`, or `commit`; defaults to `skip` |

`on_empty: commit` is the one policy that is not idempotent: retrying the step after a commit
succeeded but its `HEAD` lookup failed appends a second, empty commit.

`created` reports whether the step created a commit. `commit` contains the resulting full `HEAD`
object ID. A skipped step returns the current `HEAD`; it returns an empty string only when the
repository does not yet have a commit.

Use `body` and ordered trailers without manually managing message separators:

```yaml
- id: commit
  type: git_commit
  with:
    message: "fix(auth): prevent expired session reuse"
    body: |
      Clear cached credentials after refresh rejection.
    trailers:
      - token: Refs
        value: WUKO-142
      - token: Co-authored-by
        value: Jane Doe <jane@example.com>
      - token: Co-authored-by
        value: John Doe <john@example.com>
    signoff: true
```

`signoff` uses the effective committer identity. By default both identities come from Git
configuration. An explicit author supplies both identities so a fresh CI environment can commit
without persistent configuration; an explicit committer replaces only the committer:

```yaml
- id: commit
  type: git_commit
  with:
    message: "chore: update generated files"
    paths: [generated]
    author:
      name: Wuko Automation
      email: wuko@example.com
    committer:
      name: Release Bot
      email: releases@example.com
    signoff: true
```

Identity overrides are passed only to `git commit` through Git's environment variables. The step
never writes repository or global Git configuration. Existing request environment values remain
available, and explicitly configured identities take precedence over them.

When the index has no changes, `on_empty: skip` makes repeated automation idempotent. Use
`on_empty: fail` when an unchanged index is an error, or `on_empty: commit` to pass `--allow-empty`:

```yaml
- id: heartbeat
  type: git_commit
  with:
    message: "chore: record automation run"
    on_empty: commit
```

Git hooks run normally. Set `verify: false` only when the workflow deliberately needs Git's
`--no-verify` behavior. Configured commit signing and message cleanup remain under Git's control.
If staging succeeds but a hook or commit fails, the index remains staged; the step does not reset
repository state.

Compose with `git_conventional_commit` when the message should be built and validated separately:

```yaml
- id: message
  type: git_conventional_commit
  with:
    operation: create
    type: feat
    scope: workflow
    subject: add commit support

- id: commit
  type: git_commit
  with:
    message: "{{ .steps.message.value }}"
    paths: [steps/git]
```

## `git_clean`

Assert that the working tree has no staged, modified, deleted, or normal untracked files. Ignored
files are excluded.

```yaml
- id: clean
  type: git_clean
```

## `git_branch`

Assert whether a local branch exists. `operation` is currently required to be `assert`; it leaves
room for future branch operations such as creation or switching. `branch` and `exists` are required.

```yaml
- id: no_release_branch
  type: git_branch
  with:
    operation: assert
    branch: release/v1
    exists: false
```

## `git_remote_branch`

Assert whether a remote-tracking branch exists locally. Omit `remote` to match any remote; provide
it to restrict the check to one remote.

```yaml
- id: upstream_release
  type: git_remote_branch
  with:
    branch: release/v1
    remote: origin
    exists: true
```

## `git_branch_name`

Assert that a string is accepted by Git as a branch name.

```yaml
- id: valid_branch
  type: git_branch_name
  with:
    name: "{{ .steps.fetch.branch }}"
```

## `git_on_branch`

Assert that the repository is currently checked out on the requested branch. Detached HEAD fails.

```yaml
- id: on_main
  type: git_on_branch
  with:
    branch: main
```

## `github_pr`

Find an open GitHub pull request through the installed `gh` CLI. This is currently a read-only
operation; it does not open, close, edit, merge, or otherwise mutate pull requests. `operation:
find` is required so future GitHub operations cannot be confused with lookup behavior. With no
repository or branch configured, the step uses a pull-request ref or head branch from GitHub Actions
when available, then falls back to the current Git branch. Set `repository` and `branch` to override
that inference.

```yaml
- id: pull_request
  type: github_pr
  with:
    operation: find
    repository: acme/project
    branch: feature/release
```

In GitHub Actions, the following resolves the PR associated with the event or checkout:

```yaml
- id: pull_request
  type: github_pr
  with:
    operation: find
```

The result includes `found`, `number`, `url`, `title`, `state`, `is_draft`, `head_branch`, `head_sha`,
`base_branch`, and `repository`. A branch with no open pull request succeeds with `found: false`
and empty metadata. If multiple open pull requests match a branch, the step fails as ambiguous.
Authentication, repository, and other `gh` failures also fail the step. Use `require_tool` when a
workflow should report a missing `gh` executable before attempting the lookup:

```yaml
- id: require_gh
  type: require_tool
  with:
    tool: gh

- id: pull_request
  type: github_pr
  with:
    operation: find
```

## `github_release`

Check whether a GitHub repository's default branch has commits after its latest stable release.
The step uses the installed `gh` CLI and performs only read-only lookups. `operation:
check_drift` is required; the repository must use the `owner/repository` form.

```yaml
- id: release_status
  type: github_release
  with:
    operation: check_drift
    repository: acme/project
```

The step resolves the repository's default branch, reads GitHub's latest stable release, and
compares `release_tag...default_branch`. A repository without a stable release succeeds with
`status: no_release`; authentication, repository, `gh`, and API failures fail the step. Use
`require_tool` before the step when a workflow wants to report a missing `gh` executable early.

Outputs include `repository`, `found`, `status`, `has_changes`, `release_tag`, `release_url`,
`published_at`, `branch`, `ahead_by`, `behind_by`, `total_commits`, and `compare_url`. `status` is
`changed` when `ahead_by` is greater than zero, otherwise it is `current` when a release exists.

## `github_actions`

Watch one GitHub Actions workflow run to completion through the installed `gh` CLI. `operation` is
required and currently supports `watch`.

```yaml
- id: ci
  type: github_actions
  with:
    operation: watch
    workflow: ci
```

With only `workflow`, Wuko selects the latest existing run, pins its id, and passes that id to
`gh run watch --compact`. Discovery fails when the workflow has no runs; it does not wait for a
future run to appear. It also fails when that latest run has already completed, because nothing
distinguishes it from the run a preceding step just triggered but GitHub has not created yet;
reporting a finished run's conclusion as this step's would be a silent false pass. Watching a run
that may already be finished requires an explicit `run_id`, `pull_request`, or `head_sha`. Set
`interval` to a positive number of seconds to override the CLI's refresh interval.

Select a matrix job and return its complete log:

```yaml
- id: action_logs
  matrix:
    axes:
      os: [ubuntu-latest, macos-latest]
    collect: steps.ci.log
    steps:
      - id: ci
        type: github_actions
        with:
          operation: watch
          workflow: ci
          job: 'action ({{ .matrix.os }})'
```

Add `step` to conservatively scope the returned log to one exact step name:

```yaml
- id: action_build
  type: github_actions
  with:
    operation: watch
    repository: up2jj/wuko
    workflow: ci
    job: action (ubuntu-latest)
    step: build action test binary
```

`job` and `step` are ordinary templated `with` strings and may use variables, earlier step outputs,
dependencies, inputs, environment values, and active control bindings. Matching uses exact GitHub
display names and fails when no match or more than one match exists. `step` requires `job`. A job
selector returns the complete job log; adding a step returns the timestamp-scoped step log. Bare
expression-like values such as `vars.job` are literal names; there are no `job_expr` or `step_expr`
fields.

`repository` is optional. Resolution prefers the configured value, then `GITHUB_REPOSITORY`, then
`GH_REPO`; when none is set, `gh` derives the repository from the Git checkout containing Wuko's
run directory. Running outside a checkout requires one of those explicit contexts. Set `run_id` to
watch a known run directly. Otherwise configure `workflow`, optionally with `pull_request` or
`head_sha`; `run_id`, `pull_request`, and `head_sha` are mutually exclusive.

The result includes `run_id`, `run_number`, `workflow`, `workflow_id`, `status`, `conclusion`,
`terminal`, `success`, `event`, `head_sha`, `head_branch`, `url`, `attempt`, `created_at`,
`started_at`, and `updated_at`. Log selection also adds `log`, `log_scope`, `log_truncated`,
`job_id`, `job`, and, when selected, `step`. Job log capture stops at 4 MiB and sets
`log_truncated`; a step selection whose log falls past that cut fails rather than returning a
partial step log. Completed workflow failures are returned with `success: false` so a following
assertion can decide whether the Wuko workflow should fail.

GitHub exposes complete job logs but no supported per-step log download. Step scoping therefore
uses the structured step interval and timestamps in the job log. GitHub truncates step timestamps
to whole seconds, so a step shares its first and last timestamp bucket with its neighbors; both
buckets are kept, because short steps emit most of their output inside them. Scoping preserves the
raw log text and fails only when the job log has no lines in the interval. A step's log may
therefore include up to one second of adjacent-step output at each boundary. The CLI's `run watch`
command does not support fine-grained personal access tokens because the required `checks:read`
permission is unavailable to them.

## `require_tool`

Require an executable before dependent work begins. The step runs the configured version command
in the current execution environment, including inside an executor block.

```yaml
- id: require_go
  type: require_tool
  with:
    tool: go
    version_args: [version]
    constraint: ">= 1.25.0"
```

`tool` is required. `version_args` defaults to `[--version]`; set it to `[]` for tools whose
availability probe takes no arguments. Without `constraint`, a successful invocation is enough.
Wuko extracts the first complete semantic version from stdout, then stderr, when one is present.
With a constraint, it validates that version with the same constraint syntax as the `semver` step.
A lowercase `v` prefix is accepted.

`required` defaults to `true`, preserving strict behavior: an unavailable tool, failed probe,
unreadable required version, or constraint mismatch fails the step. Set `required: false` when any
of those outcomes should be data instead:

```yaml
- id: lsof
  type: require_tool
  with:
    tool: lsof
    version_args: [-v]
    required: false

- if: steps.lsof.available
  steps:
    - id: report_lsof
      type: shell
      with: {command: "{{ .steps.lsof.path }}", args: [-v]}
```

A probe that exits non-zero reports `available: false` even when the executable exists, so pick
`version_args` the tool actually accepts — `lsof --version` exits 1 on BSD and macOS. When a
constraint is configured, gate dependent work on `constraint_matched` rather than `available`: an
installed tool of the wrong version is available.

Every successful step exposes `available`, `path`, `version`, and `constraint_matched`. An
unavailable or failed optional probe returns `false`, `""`, `""`, and `false`, respectively. A
successful probe sets `available: true`, resolves `path` through the workflow's effective local
`PATH` (or keeps the configured tool name inside an executor), and returns a normalized `version`
when detected.
`constraint_matched` is true for an available tool with no constraint or a matching version, and
false otherwise. Cancellation and configuration errors still fail even when `required` is false.

## `tcp_probe`

Probe TCP listeners without requiring `lsof`, `netstat`, or another platform-specific command.
The step checks every host and port combination in host-major order:

```yaml
- id: ports
  type: tcp_probe
  with:
    hosts: [127.0.0.1]
    ports: [4000, 4001, 5432, 6379]
```

`hosts` and `ports` must both be non-empty and contain no duplicates. Ports range from 1 through
65535 and accept a template, so `ports: ["{{ .vars.port }}"]` works alongside `ports: [4000]`;
surrounding whitespace is trimmed from a host before it is dialed or compared for duplicates.
Each connection attempt has a one-second timeout by default; set a positive Go duration with
`timeout` to change it. Wuko probes up to 16 endpoints concurrently but returns `results` in the
declared host and port order.

Each result contains `host`, `port`, `address`, `state`, `matched`, `detail`, and `owners`.
`address` is the resolved remote IP after a successful connection and is empty otherwise. State is
one of:

- `listening` when the TCP handshake completed;
- `free` when the connection was refused; or
- `indeterminate` for DNS failures, timeouts, unreachable networks, and other inconclusive errors.

`free` means that no listener accepted a connection at probe time. It does not promise that a
later bind will succeed: another process may reserve an address without listening, and the usual
check-then-use race still applies.

Omit `expect` to use the result as data. Set it to `free` for a doctor-style conflict check or to
`listening` for a readiness check:

```yaml
- id: ports
  type: tcp_probe
  with:
    hosts: [127.0.0.1]
    ports: [4000, 4001, 5432, 6379]
    timeout: 500ms
    expect: free
```

An expectation requires every endpoint to match. A different or indeterminate state fails the
step while preserving the complete observation for attempt and error handling. The top-level
outputs are `count`, `listening`, `free`, `indeterminate`, `matched`, `ownership`, and `results`.

Without `expect` there is nothing to match, so the top-level `matched` and every
`results[].matched` are null rather than true. Read `state` to ask whether a port is in use;
`matched` only answers whether the state met a stated expectation.

Owning-process discovery is optional because it scans operating-system process data:

```yaml
- id: ports
  type: tcp_probe
  with:
    hosts: [127.0.0.1]
    ports: [5432, 6379]
    owners: true
```

For local listening addresses, Linux reads procfs and macOS uses native process-information
syscalls. No external executable is invoked. Owner entries contain `pid`, `name`, and `executable`;
command-line arguments are never collected. Shared listeners may report multiple owners, sorted by
PID. The `ownership` object reports `requested`, `supported`, `complete`, and `detail`. Failures,
disappearing processes, or an unsupported platform make lookup incomplete without changing
listener states or expectation matching. Remote listeners never expose an owner.

A listening endpoint with an empty `owners` list always means the scan could not see the owner,
never that the port is unowned: the endpoint answered a handshake moments earlier. That case sets
`complete` to `false` and names the endpoint in `detail`, so `complete` is what separates "nothing
owns this port" from "something does and Wuko could not identify it". A process belonging to
another user is the usual cause, and `detail` then says how many processes were unreadable and
which UID created the socket. Ownership is found by socket inode rather than by user, so a server
that binds and then drops privileges is still reported.

`tcp_probe` always inspects the host running Wuko and is rejected inside executor blocks.

## `multiplexer`

Control the terminal context hosting Wuko. The step detects tmux, Herdr, then cmux in that order;
set `provider` to `tmux`, `herdr`, or `cmux` only when a nested environment should target a
specific outer integration. When the selected integration is absent the step succeeds with
`active: false`, `changed: false`, and empty `provider` and `target` outputs.

Set a persistent pane or tab label:

```yaml
- id: label
  type: multiplexer
  with:
    operation: title
    title: "Deploy {{ .vars.environment }}"
```

Use `operation: clear_title` to clear the explicit label. Changes are not restored when the
workflow finishes; sequential changes are last-write-wins. To require an active multiplexer,
assert the step output:

```yaml
- id: require_multiplexer
  type: assert
  with:
    expr: steps.label.active
    message: This workflow must run inside tmux, cmux, or Herdr
```

### Tab scope

`title` and `clear_title` accept `scope`, which is `pane` by default. Set `scope: tab` to label
the tab or window containing the current pane instead:

```yaml
- id: tab
  type: multiplexer
  with:
    operation: title
    scope: tab
    title: "Deploy {{ .vars.environment }}"
```

Tab scope resolves the tab from the detected pane. herdr reads it from `HERDR_TAB_ID` when that
is set and otherwise asks `herdr pane get`; tmux uses the window owning `TMUX_PANE`; cmux uses
`rename-tab` and reports an unsupported operation when the installed release does not advertise
it. Only `title` and `clear_title` accept tab scope - `zoom`, `notify`, and the provider-specific
operations remain pane or surface operations.

Every title operation outputs `previous_title`, the label the target carried beforehand. herdr
has no tab equivalent of `pane rename --clear`, so restoring a tab means setting the previous
value back rather than clearing it:

```yaml
- id: tab
  type: multiplexer
  with: {operation: title, scope: tab, title: "Deploy production"}

finally:
  - id: restore_tab
    type: multiplexer
    if: steps.tab.active
    with:
      operation: title
      scope: tab
      title: "{{ .steps.tab.previous_title }}"
```

`previous_title` is empty when the target had no label or the provider cannot report one, and
`scope` is echoed back on the step output. For tmux, `clear_title` with `scope: tab` restores
tmux's own `automatic-rename` rather than blanking the window name.

Portable operations are:

| Operation | Fields | Behavior |
| --- | --- | --- |
| `title` | `title` | Set the current context label |
| `clear_title` | none | Clear the current context label |
| `zoom` | `mode: on`, `off`, or `toggle` | Set current-pane zoom where supported |
| `notify` | `title`, optional `body` | Show a native notification or tmux message |
| `read` | optional `target`; optional `scrollback`; `lines` with scrollback | Read visible terminal text or up to 10,000 recent lines |
| `send_text` | `text`, optional `target` | Type literal text without submitting it |
| `send_keys` | non-empty `keys`, optional `target` | Press normalized navigation, editing, function, or modifier keys |
| `split` | `direction: right` or `down`, optional `target` | Create and focus a terminal split |
| `resize` | `direction`, optional `target` and `amount` | Resize a pane by one provider-default increment or a native amount |

Provider detection applies to every operation. Do not set `provider` for ordinary workflows; use
it only to override the `tmux`, Herdr, then cmux precedence in a nested environment. Explicit
operation names preserve provider semantics instead of guessing what a target means:

| Operation | Fields | Providers |
| --- | --- | --- |
| `focus_pane` | required pane `target` | tmux, cmux |
| `focus_direction` | `direction`, optional origin pane `target` | tmux, Herdr |
| `close_pane` | required pane `target` | tmux, Herdr |
| `close_surface` | required surface `target` | cmux |

Close operations always require an explicit target. On cmux, `read`, `send_text`, `send_keys`,
`split`, and `close_surface` take a surface ID; `resize` and `focus_pane` take a pane ID. tmux and
Herdr use pane IDs. Existing operations also accept `target`: cmux sidebar operations interpret it
as a workspace ID, while terminal operations use their native pane or surface selector.

`split` returns `created_target`, which is ready for terminal I/O, and `created_pane`, which is
ready for layout operations. For tmux and Herdr they are the same pane ID; for cmux they are the
new surface and pane IDs:

```yaml
- id: worker
  type: multiplexer
  with:
    operation: split
    direction: right

- id: type_command
  type: multiplexer
  with:
    operation: send_text
    target: "{{ .steps.worker.created_target }}"
    text: npm test

- id: submit
  type: multiplexer
  with:
    operation: send_keys
    target: "{{ .steps.worker.created_target }}"
    keys: [enter]

- id: inspect
  type: multiplexer
  with:
    operation: read
    target: "{{ .steps.worker.created_target }}"
    scrollback: true
    lines: 100
```

Visible-screen reads omit `scrollback` and `lines`. Read text is returned in `text`, reads report
`changed: false`, and capture fails rather than silently truncating beyond 1 MiB. `send_text` is
literal and does not synthesize Enter; use `send_keys` for Enter or control input. Key names are
case-insensitive and normalize to `enter`, `escape`, `tab`, `backspace`, `delete`, `insert`,
`home`, `end`, `pageup`, `pagedown`, arrows, `space`, `f1` through `f12`, `ctrl+<letter>`,
`alt+<letter>`, and `shift+tab`.

Resize amounts deliberately retain native units after auto-detection. tmux and cmux accept positive
whole terminal cells; Herdr accepts a fractional layout delta greater than zero and at most one.
Omit `amount` for a portable one-increment resize:

```yaml
- id: grow_worker
  type: multiplexer
  with:
    operation: resize
    target: "{{ .steps.worker.created_pane }}"
    direction: right
```

Provider-specific operations are rejected when the detected provider or installed CLI does not
advertise them:

| Provider | Operations and fields |
| --- | --- |
| cmux | `status` (`key`, `value`, optional `icon`, `color`, `priority`), `clear_status` (`key`), `progress` (`progress` from 0 to 1, optional `label`), `clear_progress`, `log` (`message`, optional `level` and `source`), `clear_log` |
| Herdr | `metadata` with optional `source`, `title`, `display_agent`, `state_labels`, `tokens`, `clear_title`, `clear_display_agent`, `clear_state_labels`, `clear_tokens`, and `ttl_ms` |

Herdr metadata sources default to `wuko.<workflow>.<step>`. State-label keys are `idle`, `working`,
`blocked`, `done`, or `unknown`; `ttl_ms` may be at most 86400000. cmux compatibility depends on
the commands advertised by the installed release: older releases label the current tab, while the
noun-first CLI labels the current pane. Older cmux releases without pane zoom or sidebar commands
return an explicit unsupported-operation error.

All successful active operations output `active`, `provider`, `operation`, `scope`, `target`,
`changed`, `previous_title`, `text`, `created_target`, and `created_pane`; fields unrelated to the
operation are empty.
The step controls the local host terminal and is not available inside executor blocks. Display
text rejects terminal control characters. Raw provider commands remain available through `shell`.

## `file`

Perform strict, shell-independent filesystem operations.

Write an executable atomically:

```yaml
- id: write_script
  type: file
  with:
    operation: write
    path: scripts/release.sh
    content: |
      #!/bin/sh
      exec ./release "{{ .vars.version }}"
    overwrite: true
    mode: "0755"
```

Read a file or copy a directory:

```yaml
- id: read_manifest
  type: file
  with: {operation: read, path: dist/manifest.json}

- id: stage_assets
  type: file
  with:
    operation: copy
    path: assets
    destination: dist/assets
    recursive: true
```

Other operations are `move`, `remove`, `mkdir`, `list`, `stat`, `chmod`, `find`, `link`,
`truncate`, `tail`, `disk_usage`, `atomic_swap`, `permissions`, `touch`, `append`, `ensure_line`,
and `ensure_block`. See
[Filesystem operations](filesystem-operations.md) for every field, output, safety rule, and example.

## `scaffold`

Render a packaged directory tree into the active run directory. `from` is a required relative path
within the owning workflow or composite-action package; `into` is required and resolves from
`run.dir` unless it is absolute. Both configuration fields, every relative source path component,
and every regular file body use the owning workflow or action's strict Go-template environment.
Filename suffixes are preserved.

```yaml
- id: new_service
  type: scaffold
  with:
    from: templates/service
    into: "services/{{ .vars.name }}"
    on_conflict: fail
```

For example, `templates/service/cmd/{{ .vars.name }}/main.go` becomes
`services/<name>/cmd/<name>/main.go`, with its contents rendered from the same `.vars`, `.inputs`,
`.env`, `.steps`, control bindings, functions, and named templates available to ordinary step
configuration. The source directory itself is not added below `into`. Hidden files are included,
and new files preserve source permission bits. Empty directories and directory permission bits
survive only while the owning workflow or action runs from a directory: packaging carries files
alone, so a scaffold tree shipped inside a workflow package or action archive loses its empty
directories and the directories the step creates fall back to `0755`. Keep a placeholder file in
any directory that must survive packaging.

`on_conflict` defaults to `fail`:

- `fail` checks the complete rendered plan before writing and fails when any destination file
  exists.
- `skip` leaves existing files or leaf symbolic links unchanged and creates the remaining files.
- `overwrite` atomically replaces existing files or leaf symbolic links.

Existing directories are merged without changing their modes. File/directory type mismatches,
symbolic-link destination directories, source symbolic links, special files, invalid UTF-8, unsafe
rendered path components, and duplicate rendered paths fail. Two entries whose rendered paths
differ only in case are rejected as duplicates on every platform, because such a tree cannot be
written on a case-insensitive filesystem. Every source regular file is treated as text; binary
assets are not supported. `from` requires a directory the owning package carries, so a remote
action loaded as a plain YAML manifest is refused rather than read from the caller's package. The
step is local-filesystem-only and cannot run inside an executor block.

Outputs are absolute `from` and `into` paths, integer `created`, `skipped`, and `overwritten`
counts, and `files`, a sorted list of absolute destination paths represented by the scaffold.

## `glob`

Discover regular files with portable patterns. Patterns use forward slashes on every platform and
support `*`, `?`, character classes, and recursive `**`.

Find source and script files:

```yaml
- id: sources
  type: glob
  with:
    root: .
    patterns: ["**/*.go", "scripts/[a-z]*.sh"]
```

Match normally hidden workflow files explicitly:

```yaml
- id: workflows
  type: glob
  with:
    root: .
    patterns: [".github/**/*.yaml", ".wuko/workflows/*.yml"]
```

Compute the patterns and tolerate a root that may not exist:

```yaml
- id: zsh_config
  type: glob
  with:
    root: "{{ .env.ZDOTDIR }}"
    missing_root: empty
    patterns: {expr: vars.zsh_files}
```

Patterns form a union and results are deduplicated and path-sorted. Wildcards skip hidden paths
unless the leading dot is explicit. Outputs include absolute `root`, `count`, and `files` metadata.

`patterns` is a literal list or `{expr: ...}` returning a list of strings; an expression may return
an empty list, which matches nothing. Computed patterns follow the same rules as literal ones:
relative to `root`, no `..` components. `missing_root` is `fail` (default) or `empty`; with `empty`, a
root that does not exist produces `count: 0` and no `files`, while a root that is a file still fails.

## `watch`

Wait for the first matching native filesystem notification without polling or invoking a shell.
Patterns use the same relative, forward-slash syntax and hidden-path behavior as `glob`.

This is the one-shot step form. For a background development loop that reruns a block and keeps the
foreground workflow moving, use the [`observe` workflow control](workflow-control.md#observe) with
the `filesystem` source.

Wait up to five minutes for Go source activity:

```yaml
- id: source_changed
  attempt:
    timeout: 5m
    steps:
      - id: watcher
        type: watch
        with:
          root: .
          patterns: ["src/**/*.go"]
          ignore: ["node_modules", "**/testdata"]
          events: [create, modify, rename, remove]
```

`root` defaults to `.` and must already be a directory. `patterns` is required and forms a union.
`ignore` is optional and uses the same pattern syntax; a match on a path or on any directory above
it excludes that path, so `node_modules` excludes the whole subtree. `events` defaults to all four
supported operations; `modify` means file content was written and
does not include permission-only changes. The step returns absolute `root`, slash-normalized
relative `path`, and an `operations` list. Native notifications may combine operations, so consume
the list rather than assuming exactly one value.

Wuko registers a directory only when some pattern can still match beneath it and no `ignore`
pattern excludes it, adds newly created directory trees on the same terms, and does not follow
directory symlinks. Pruning what cannot match is automatic -- `**/*.go` never registers `.git`,
because a wildcard never matches a hidden component -- but it cannot guess intent: `**/*.go` really
can match inside `node_modules`, so excluding it needs `ignore`. Recursive trees consume one or
more operating-system watch resources per directory, and on macOS one file descriptor per file in
each watched directory, so keep the root narrow and ignore generated trees. A directory moved into the tree is watched from
that point onward, but native APIs may not report activity that happened within it before Wuko
registered the new directories.

A rename reports the old path. When both locations are watched, the destination normally arrives
as a separate create notification; because version 1 returns the first match, that later event is
not included. Native notifications require filesystem support and are unavailable or unreliable on
NFS, SMB, FUSE, `/proc`, and `/sys`; there is no polling fallback. The step may wait indefinitely,
so wrap it in an `attempt` with a `timeout` unless an unbounded workflow is intentional. `watch` observes the local
host filesystem and is rejected inside executor blocks.

## `log_wait`

Follow a growing regular file until a Go regular expression matches. Existing content is scanned
first, so a readiness message written before the step starts is still observed.

Wait for a service to report readiness:

```yaml
- id: await_service
  attempt:
    timeout: 2m
    steps:
      - id: follow_log
        type: log_wait
        with:
          path: logs/service.log
          pattern: 'ready on port (?P<port>[0-9]+)'
          max_bytes: 2MiB
```

`path` is resolved from the workflow run directory. The containing directory must already exist,
but the file may be created after the step starts. The follower handles truncation and atomic file
replacement by reopening and scanning the replacement from the beginning; a present non-regular
file is an error. `max_bytes` defaults to `1MiB` and bounds unmatched content retained in memory.

Successful output contains the resolved `path`, the full matched `match`, and a `captures` object
containing named regular-expression captures. Unnamed expressions are supported and produce an
empty captures object. Wrap it in an `attempt` with a `timeout` because the step waits
indefinitely until a match,
timeout, or cancellation. `log_wait` observes the host filesystem and is rejected inside executor
blocks.

## `syslog`

Send one message to the system log on the Wuko host. For automatic progress logging, select
the [syslog reporter](execution.md#syslog-reporter). The [example](../examples/syslog.yaml)
uses both. Each has its own tag and facility.

```yaml
- id: log_backup
  type: syslog
  with:
    message: "Backup completed for {{ .workflow.name }}"
    tag: wuko-backup
    facility: local0
    level: notice
```

- `message` is a required nonblank string. Wuko masks known secret-provider values and
  replaces line breaks and control characters with spaces. Keep sensitive data out of messages.
  Wuko shortens messages so the whole record fits in 2,000 bytes, and marks the cut with `...`.
- `tag` defaults to `wuko`. Use 1–48 ASCII letters, digits, dots, underscores or hyphens.
- `facility` defaults to `user`. Other choices are `kern`, `mail`, `daemon`, `auth`, `syslog`,
  `lpr`, `news`, `uucp`, `cron`, `authpriv`, `ftp` and `local0` through `local7`.
- `level` defaults to `info`. Other choices are `emerg`, `alert`, `crit`, `err` (or `error`),
  `warning` (or `warn`), `notice` and `debug`.

The step has no outputs. A delivery error fails the step. The priority alone never fails it.
Wuko sends a Unix datagram directly, trying `/dev/log`, `/var/run/syslog` and `/var/run/log`
in order. Set `WUKO_SYSLOG_SOCKET` in the environment that starts Wuko to use a specific
socket for both the step and reporter. Writes have a one-second deadline. A successful send
means the local socket accepted the message. Host configuration determines storage and forwarding.

## `temp`

Create a managed empty file, directory, or POSIX FIFO. Wuko removes it after root workflow cleanup,
including when the resource was created in an action, retry, polling loop, or concurrent branch.

Create a build directory:

```yaml
- id: workspace
  type: temp
  with: {kind: directory, pattern: wuko-build-*}

- id: build
  type: shell
  with:
    command: ./build
    args: [--output, "{{ .steps.workspace.path }}"]
```

Create a response file:

```yaml
- id: response
  type: temp
  with: {kind: file, pattern: api-*.json}

- id: write_response
  type: file
  with:
    operation: write
    path: "{{ .steps.response.path }}"
    content: "{{ .steps.request.body }}"
    overwrite: true
```

Create a FIFO before starting cooperating processes, then use its committed path from both
concurrent branches:

```yaml
- id: channel
  type: temp
  with: {kind: fifo, pattern: events-*}

- concurrent:
    max_concurrency: 2
    timeout: 30s
    steps:
      - id: consumer
        type: shell
        with:
          script: cat "$1" > received.txt
          args: ["{{ .steps.channel.path }}"]
      - id: producer
        type: shell
        with:
          script: printf '%s\n' "$2" > "$1"
          args: ["{{ .steps.channel.path }}", "ready"]
```

The FIFO can also connect a process that Wuko did not launch. Publish its generated path through a
known, unused rendezvous file and keep the workflow active while the external process connects:

```yaml
steps:
  - id: channel
    type: temp
    with: {kind: fifo}
  - id: publish_channel
    type: file
    with:
      operation: write
      path: "{{ .vars.rendezvous }}"
      content: "{{ .steps.channel.path }}"
  - id: receive
    type: shell
    timeout: 10m
    with:
      script: cat "$1"
      args: ["{{ .steps.channel.path }}"]

finally:
  - id: remove_rendezvous
    type: file
    with: {operation: remove, path: "{{ .vars.rendezvous }}"}
```

Run that workflow with an unused path in one terminal:

```sh
wuko run external-fifo --var rendezvous="$PWD/.channel-path"
```

Then write from another terminal as the same operating-system user:

```sh
fifo_path=$(cat .channel-path)
printf '%s\n' "external message" > "$fifo_path"
```

Prefer an ordinary shell pipeline such as `producer | consumer` when both programs can be launched
together and do not require a filesystem path. Opening a FIFO may block until its opposite endpoint
connects, so run its producer and consumer concurrently and bound the operation with a timeout. A
FIFO is a byte stream and provides no message boundaries.

`kind` is `file`, `directory`, or `fifo`. The optional `pattern` defaults to `wuko-*`. Outputs are
`path` and `kind`; validation and dry runs create nothing. FIFOs use mode `0600` inside a private
`0700` temporary directory. They are available only to same-host, same-user processes while the
workflow is running, and they are not automatically visible inside executor containers. Version 1
does not support arbitrary or persistent FIFO paths, configurable FIFO permissions, or FIFO
read/write operations in the `temp` step. The FIFO kind is supported on Wuko's Linux and macOS
release targets.

## `cache`

Restore and save a group of directories using a deterministic key derived from key-file contents
and target paths. Target directories must exist before restore.

```yaml
- id: prepare_vendor
  type: file
  with: {operation: mkdir, path: vendor, recursive: true}

- id: restore_dependencies
  type: cache
  with:
    operation: restore
    cache_dir: .wuko/cache
    key_files: [go.mod, go.sum]
    paths: [vendor]

- id: vendor
  type: shell
  if: "!steps.restore_dependencies.hit"
  with: {command: go, args: [mod, vendor]}
```

Save after a miss:

```yaml
- id: save_dependencies
  type: cache
  if: "!steps.restore_dependencies.hit"
  with:
    operation: save
    cache_dir: .wuko/cache
    key_files: [go.mod, go.sum]
    paths: [vendor]
```

A restore miss succeeds with `hit: false`; a hit includes `key`. Save returns `key`, `stored`, and
compressed `size`. Entries are immutable and stored as `<cache_dir>/<key>.tar.gz`.

## `http`

Make structured HTTP requests. The defaults are `GET`, any `2xx` status, and a text response.

Fetch JSON with retries and bearer authentication:

```yaml
- id: release
  attempt:
    timeout: 30s
    max_attempts: 3
    statuses: [408, 429, "500-599"]
    steps:
      - id: request
        type: http
        with:
          url: https://api.example.com/releases/latest
          query: {channel: stable}
          auth: {bearer_token: "{{ .env.API_TOKEN }}"}
          response: json
          success_statuses: [200]
```

Post JSON with Basic authentication and persistent cookies:

```yaml
- id: create_release
  type: http
  with:
    method: POST
    url: https://api.example.com/releases
    auth:
      basic:
        username: "{{ .env.API_USER }}"
        password: "{{ .env.API_PASSWORD }}"
    cookies: {jar: .wuko/api.cookies}
    json:
      version: "{{ .vars.version }}"
      channel: stable
    response: json
    success_statuses: [201]
```

Submit a URL-encoded form:

```yaml
- id: create_session
  type: http
  with:
    method: POST
    url: https://api.example.com/session
    form:
      username: "{{ .vars.username }}"
      remember: "true"
```

Upload files with multipart form data:

```yaml
- id: publish_artifact
  type: http
  timeout: 10m
  with:
    method: POST
    url: https://api.example.com/releases
    form:
      channel: stable
    files:
      - {field: artifact, path: dist/release.tar.gz}
      - {field: attachment, path: docs/release-notes.txt}
```

Stream a large response directly to a file:

```yaml
- id: download_artifact
  type: http
  timeout: 30m
  with:
    url: https://api.example.com/releases/latest/artifact
    download:
      path: downloads/release.tar.gz
      overwrite: true
```

Supply one request body mode: `body`, `json`, or `form`/`files`. A `form` without files uses
`application/x-www-form-urlencoded`; adding `files` switches the request to `multipart/form-data`
and includes the form fields. Each file requires a multipart `field` and a `path`; multiple entries
may use the same field. Relative paths resolve from the workflow or action that owns the step, and
absolute paths are accepted.

Uploads must be regular files. The filename comes from the path's base name, and the media type is
inferred from its extension with `application/octet-stream` as the fallback. Wuko streams files
from disk with a computed `Content-Length`, so uploads are not buffered in memory and have no
Wuko-specific size limit. Do not set `Content-Type` for multipart requests because Wuko supplies
the required boundary. Files are reopened for retries and body-preserving redirects; do not modify
them while the request is running.

Use `download` instead of `response` to stream a successful response to disk. Relative download
paths resolve from the run directory; absolute paths are also accepted. Downloads have no
Wuko-specific size limit and expose `status`, `headers`, resolved `path`, and `size` without
buffering `body` or `value`. The destination's parent directory must already exist. Existing
destinations are rejected unless `overwrite: true` is set, and an overwritten regular file keeps
its permissions.

Downloads are written to a temporary file beside the destination and installed atomically only
after the entire successful response has been read and synced. Cancellation, connection/read
errors, and unsuccessful HTTP statuses remove the temporary file without changing the destination.
Unsuccessful responses retain the normal bounded `body` and `value` outputs so retry and error
handling continue to work normally. A status listed in `success_statuses` is considered successful
and is therefore downloaded even when it is outside `2xx`.

Buffered responses expose `status`, `headers`, and raw `body`; `value` is text or decoded JSON.
Buffered response bodies are limited to 10 MiB. Dedicated bearer/Basic auth is mutually exclusive
with a raw `Authorization` header. The step also supports explicit proxies, cookie values/jars,
and mutual-TLS certificate files.

HTTP retries use the enclosing `attempt` control's timing and attempt limits. Unless overridden with
`attempt.methods`, only idempotent methods (`GET`, `HEAD`, `OPTIONS`, `PUT`, `DELETE`, and `TRACE`)
are retried. The default retryable statuses are `408`, `425`, `429`, and `500-599`; individual
codes and inclusive quoted ranges can be supplied with `retry.statuses`. Include `POST` or `PATCH`
explicitly when the endpoint makes those requests safe to repeat.

`retry.when` replaces method and status eligibility when present, so it can accept a normally
terminal response or reject a normally transient one. Inspect the response code as
`error.outputs.status`; connection, DNS, TLS, and timeout failures never reach a response, so they
report status `0` and carry no other outputs. Because the expression replaces the defaults
entirely, retry those transport failures explicitly:

```yaml
- id: publish
  attempt:
    max_attempts: 4
    when: 'error.outputs.status == 0 || error.outputs.status >= 500'
    steps:
      - id: request
        type: http
        with: {method: POST, url: "{{ .vars.endpoint }}"}
```

`when` cannot be combined with explicit `attempt.methods` or `attempt.statuses`; encode the complete
eligibility decision in the expression instead. HTTP `Retry-After` handling still applies after the
expression permits a retry.

A retryable response's `Retry-After` delta-seconds or HTTP date can extend the next backoff, up to
the policy's `max_delay` and `max_elapsed_time`. For buffered responses containing `ETag` or
`Last-Modified`, the next attempt sends `If-None-Match` or `If-Modified-Since` unless that header
was configured explicitly. A `304 Not Modified` then succeeds with the previous response's body
and value while exposing the `304` status and refreshed headers. Validators are retained only
between attempts of that one step execution and are not applied to downloads.

The optional `root_ca_file` adds PEM certificates to the system trust roots used by this step. It
is useful with a local intercepting proxy and is independent of `client_certificate`, which
authenticates the client to the server. Relative certificate paths resolve from the workflow or
action directory.

## `tls`

Issue a server certificate for a local process or plugin. By default each execution creates its
own temporary CA and server key. Pass the server certificate and key to the service, and pass the CA
certificate to clients that should trust that service.

```yaml
- id: endpoint_tls
  type: tls
```

Omitting `hosts` covers `localhost`, `127.0.0.1`, and `::1`. Set `hosts` to replace the entire list
with the DNS names and IP addresses clients use in their URLs. A name can end in a DNS root dot.
Use bare names or addresses and leave out URL schemes, ports, brackets, and wildcards.

```yaml
- id: endpoint_tls
  type: tls
  with: {hosts: [api.test, 127.0.0.1]}
```

| Output | Absolute path to a PEM file |
| --- | --- |
| `cert_file` | Server certificate for the configured hosts. |
| `key_file` | Server private key, readable only by the owner. |
| `ca_file` | CA certificate used by clients to verify the server. |

Both certificates are valid for 24 hours after issuance. Set `validity` to a duration of at least
`1m`, such as `720h`, to change that. The CA private key is only used in memory and is never written.
By default the files live in a private temporary directory on the host. Wuko removes that directory after
managed services stop and `finally` finishes, including when a step fails or the run is canceled.
If the Wuko process is forcibly terminated, files may remain. Each new execution creates and
manages its own directory.

### Keep a certificate between runs

Set `directory` to keep the files, so that clients on other devices need to trust the CA only once.
Relative paths resolve from the run directory. Wuko creates the directory if needed and leaves the
files in place after the run.

```yaml
- id: endpoint_tls
  type: tls
  with:
    hosts: [192.168.1.20]
    validity: 19776h # 824 days
    directory: '{{ .env.HOME }}/.config/my-service/tls'
```

Later executions reuse the certificate. Wuko issues a new CA and certificate, which clients must
trust again, when:

- `hosts` or `validity` changes;
- the server certificate or key is missing, damaged, or not signed by the stored CA;
- less than a day, or a tenth of a shorter `validity`, remains before expiry.

A certificate is not renewed while a workflow is running. Use a separate directory for each set of
hosts and keep it out of version control, because it holds the server's private key. The step fails
instead of replacing certificate files that it did not issue. Apple platforms reject server
certificates valid for more than 825 days. Certificates start one minute in the past to allow for
clock differences, so stay below that limit.

### Test a local HTTPS service

The runnable example uses Python 3 to start a local HTTPS server on an available port. Wuko's
`http` step sends a verified request using the generated CA. [Local HTTPS workflow](../examples/tls-local.yaml)

```sh
wuko run --file examples/tls-local.yaml --once
```

### Pass a certificate to a plugin

A server plugin that accepts certificate paths in its configuration can take them from the
`tls` step. In this example, `example.api` represents an installed plugin with `cert_file` and
`key_file` inputs and a `url` output. The client uses `root_ca_file` for the CA certificate.

```yaml
- id: endpoint_tls
  type: tls
- id: api
  type: example.api
  with:
    cert_file: '{{ .steps.endpoint_tls.cert_file }}'
    key_file: '{{ .steps.endpoint_tls.key_file }}'
- id: check
  type: http
  with:
    url: '{{ .steps.api.url }}'
    root_ca_file: '{{ .steps.endpoint_tls.ca_file }}'
```

## `docker`

Run containers, wait for container health, transfer container files, and perform Docker image,
registry, build, network, or volume operations. The `operation` field defaults to `run`, so
existing Docker steps remain compatible.

Run tests with a read-only project mount:

```yaml
- id: tests
  type: docker
  with:
    image: golang:1.26
    command: go
    args: [test, ./...]
    working_directory: /workspace
    mounts:
      - {source: "{{ .run.dir }}", target: /workspace, read_only: true}
    network: none
    pull: if-missing
```

The other operations are `pull`, `push`, `tag`, `inspect`, `health_wait`, `copy_to`, `copy_from`,
`login`, `verify_digest`, `network_create`, `volume_create`, and `build`. See
[Docker operations](docker-operations.md) for every field, output, lifecycle rule, and example.
