# Template, Expr, and Lua functions

The `secret(reference)` helper is available to Go templates and Expr expressions. It resolves
1Password (`op://...`) and Bitwarden (`bw://selector/item`) references lazily; see
[Secrets](secrets.md) for provider and authentication configuration.

Wuko exposes the same named helpers to Go templates, Expr, and Lua. Most are deterministic and
side-effect-free; the explicitly named generation and current-time helpers use secure randomness
or the host clock, as does `parseNaturalTime` when no reference is supplied. Go templates always
render strings, while Expr and Lua preserve typed results such as booleans, numbers, lists, and
objects. The terminal-presentation helper `sparkline` is intentionally Go-template-only.

Go template pipelines pass the value as the final function argument:

```gotemplate
{{ .vars.name | trim | lower | default "unknown" }}
```

Expr uses ordinary value-first calls:

```expr
default(lower(trim(vars.name)), "unknown")
```

Lua provides the helpers under `wuko.helpers` and uses snake_case names:

```lua
local name = wuko.helpers.default(wuko.helpers.lower(wuko.helpers.trim(wuko.args.name)), "unknown")
```

The tables below abbreviate `wuko.helpers` as `h`.

Invalid argument types, invalid encodings, and explicit validation failures stop template
rendering, Expr evaluation, or Lua execution.

Executable plugins may add workflow-scoped helpers. A plugin namespace `acme` declaring helper
`slug` exposes `acme_slug(value)` in Expr, `{{ acme_slug value }}` in templates, and
`wuko.helpers.acme_slug(value)` in Lua. Plugin helpers exchange only JSON-compatible arguments and
results and are available only when the workflow explicitly declares the pinned plugin. See
[Executable plugins](plugins.md#helpers) for the wire contract and lifecycle rules.

## Contents

- [String functions](#string-functions)
- [Text transformations](#text-transformations)
- [Defaults and validation](#defaults-and-validation)
- [Collections](#collections)
- [Expr-only typed collection operations](#expr-only-typed-collection-operations)
- [Parsing and serialization](#parsing-and-serialization)
- [Path functions](#path-functions)
- [Network and email functions](#network-and-email-functions)
- [URI functions](#uri-functions)
- [Conventional Commit functions](#conventional-commit-functions)
- [Time functions](#time-functions)
- [Encoding and decoding](#encoding-and-decoding)
- [Hashing and authentication codes](#hashing-and-authentication-codes)
- [Numbers and inspection](#numbers-and-inspection)
- [Secure generators and current time](#secure-generators-and-current-time)
- [Go-template terminal presentation](#go-template-terminal-presentation)
- [Lua regular expressions](#lua-regular-expressions)
- [Availability and safety](#availability-and-safety)

## String functions

All string functions require string arguments. `split` returns a string list; `join` accepts a
list or array containing only strings.

| Function | Go template | Expr | Lua | Result |
| --- | --- | --- | --- | --- |
| `lower` | `{{ value \| lower }}` | `lower(value)` | `h.lower(value)` | Unicode-aware lowercase string |
| `upper` | `{{ value \| upper }}` | `upper(value)` | `h.upper(value)` | Unicode-aware uppercase string |
| `alternateCase` | `{{ value \| alternateCase }}` | `alternateCase(value)` | `h.alternate_case(value)` | Alternating case beginning with lowercase |
| `camelCase` | `{{ value \| camelCase }}` | `camelCase(value)` | `h.camel_case(value)` | `camelCase` words |
| `capitalize` | `{{ value \| capitalize }}` | `capitalize(value)` | `h.capitalize(value)` | Uppercase each word's first character and preserve the rest |
| `constantCase` | `{{ value \| constantCase }}` | `constantCase(value)` | `h.constant_case(value)` | `CONSTANT_CASE` words |
| `dotCase` | `{{ value \| dotCase }}` | `dotCase(value)` | `h.dot_case(value)` | `dot.case` words |
| `kebabCase` | `{{ value \| kebabCase }}` | `kebabCase(value)` | `h.kebab_case(value)` | `kebab-case` words |
| `pascalCase` | `{{ value \| pascalCase }}` | `pascalCase(value)` | `h.pascal_case(value)` | `PascalCase` words |
| `sentenceCase` | `{{ value \| sentenceCase }}` | `sentenceCase(value)` | `h.sentence_case(value)` | Uppercase sentence starts and lowercase the rest |
| `snakeCase` | `{{ value \| snakeCase }}` | `snakeCase(value)` | `h.snake_case(value)` | `snake_case` words |
| `swapCase` | `{{ value \| swapCase }}` | `swapCase(value)` | `h.swap_case(value)` | Swap the case of every cased character |
| `titleCase` | `{{ value \| titleCase }}` | `titleCase(value)` | `h.title_case(value)` | Uppercase each word's first character and lowercase the rest |
| `trainCase` | `{{ value \| trainCase }}` | `trainCase(value)` | `h.train_case(value)` | `Train-Case` words |
| `trim` | `{{ value \| trim }}` | `trim(value)` | `h.trim(value)` | String with surrounding whitespace removed |
| `trimPrefix` | `{{ value \| trimPrefix prefix }}` | `trimPrefix(value, prefix)` | `h.trim_prefix(value, prefix)` | String with one matching prefix removed |
| `trimSuffix` | `{{ value \| trimSuffix suffix }}` | `trimSuffix(value, suffix)` | `h.trim_suffix(value, suffix)` | String with one matching suffix removed |
| `contains` | `{{ value \| contains substring }}` | `value contains substring` | `h.contains(value, substring)` | Boolean substring test |
| `hasPrefix` | `{{ value \| hasPrefix prefix }}` | `hasPrefix(value, prefix)` | `h.has_prefix(value, prefix)` | Boolean prefix test |
| `hasSuffix` | `{{ value \| hasSuffix suffix }}` | `hasSuffix(value, suffix)` | `h.has_suffix(value, suffix)` | Boolean suffix test |
| `replace` | `{{ value \| replace old replacement }}` | `replace(value, old, replacement)` | `h.replace(value, old, replacement)` | String with every match replaced |
| `split` | `{{ value \| split separator }}` | `split(value, separator)` | `h.split(value, separator)` | List of strings |
| `join` | `{{ values \| join separator }}` | `join(values, separator)` | `h.join(values, separator)` | Joined string |

The convention converters recognize Unicode letters and numbers. Non-alphanumeric characters are
word separators, and case changes split compact identifiers: `userFirstName` becomes
`user_first_name`, `parseHTTPResponse` becomes `parse_http_response`, and `version2Point0` becomes
`version_2_point_0`. Every conversion runs independently on each line and preserves `\n` or `\r\n`
line endings, empty lines, and a terminal newline.

`capitalize` preserves every character after a whitespace-delimited word's first character;
`titleCase` lowercases those remaining characters. `sentenceCase` lowercases text except for the
first letter of the input and the first letter after `.`, `!`, or `?`. `alternateCase` begins with
lowercase on every line and ignores non-letters when choosing the next case. The nondeterministic
`random-case` operation from txc is intentionally not exposed as a Wuko helper.

For example:

```yaml
with:
  args:
    - '{{ .vars.application | trim | lower | replace "_" "-" }}'
```

The equivalent Expr is `replace(lower(trim(vars.application)), "_", "-")`; Lua uses
`h.replace(h.lower(h.trim(wuko.args.application)), "_", "-")`.

Case conversions use the same names and data flow:

```gotemplate
{{ .vars.component | snakeCase }}
```

```expr
constantCase(vars.setting)
```

```lua
local branch = wuko.helpers.kebab_case(wuko.args.branch)
```

### Slugification

`slugify` converts text into a deterministic lowercase ASCII slug. It folds accented Latin
characters, drops remaining non-ASCII characters, replaces runs of punctuation or whitespace,
and trims separators. The options object is optional:

| Option | Values | Default |
| --- | --- | --- |
| `mode` | `"slug"` or `"git"` | `"slug"` |
| `separator` | `"-"`, `"_"`, or `"."` | `"-"` |
| `preserve_slash` | Boolean | `false`, or `true` in Git mode |

Go templates pass the value through the pipeline:

```gotemplate
{{ .vars.name | slugify }}
{{ .vars.name | slugify (dict "mode" "git") }}
```

Expr and Lua pass the value first:

```expr
slugify(vars.name, {"mode": "git"})
```

```lua
wuko.helpers.slugify(wuko.args.name, {mode = "git"})
```

Git mode preserves slash-separated hierarchy by default, producing values such as
`feature/payment-api`. It only permits `-` and `_` separators in that mode; `.` is rejected to
avoid Git-invalid trailing-dot and `.lock` components. Empty results and invalid option names or
types stop evaluation.

## Text transformations

These deterministic helpers cover common text cleanup and reshaping operations. Functions marked
as line-oriented transform each line independently and preserve the original `\n` or `\r\n`
separators, including a terminal newline. `reverseText`, `truncate`, and `rotate` count Unicode
grapheme clusters, so combining marks and joined emoji stay together.

| Function | Go template | Expr | Lua | Result |
| --- | --- | --- | --- | --- |
| `reverseText` | `{{ value \| reverseText }}` | `reverseText(value)` | `h.reverse_text(value)` | Reverse each line by grapheme cluster |
| `reverseWords` | `{{ value \| reverseWords }}` | `reverseWords(value)` | `h.reverse_words(value)` | Reverse the words on each line and normalize spacing |
| `repeat` | `{{ value \| repeat count separator }}` | `repeat(value, count, separator)` | `h.repeat_text(value, count, separator)` | Repeat the complete value with an optional separator |
| `truncate` | `{{ value \| truncate length suffix }}` | `truncate(value, length, suffix)` | `h.truncate(value, length, suffix)` | Limit each line to a grapheme length, including the suffix |
| `squeeze` | `{{ value \| squeeze }}` | `squeeze(value)` | `h.squeeze(value)` | Collapse whitespace runs on each line to one space |
| `removeWhitespace` | `{{ value \| removeWhitespace }}` | `removeWhitespace(value)` | `h.remove_whitespace(value)` | Remove every Unicode whitespace character |
| `removePunctuation` | `{{ value \| removePunctuation }}` | `removePunctuation(value)` | `h.remove_punctuation(value)` | Keep only Unicode letters, numbers, and whitespace |
| `removeAccents` | `{{ value \| removeAccents }}` | `removeAccents(value)` | `h.remove_accents(value)` | Remove Unicode combining marks after decomposition |
| `removeNonASCII` | `{{ value \| removeNonASCII }}` | `removeNonASCII(value)` | `h.remove_non_ascii(value)` | Remove every non-ASCII character |
| `stripHTML` | `{{ value \| stripHTML }}` | `stripHTML(value)` | `h.strip_html(value)` | Remove angle-bracketed tags and decode HTML entities |
| `tabsToSpaces` | `{{ value \| tabsToSpaces width }}` | `tabsToSpaces(value, width)` | `h.tabs_to_spaces(value, width)` | Replace each tab with `width` spaces |
| `spacesToTabs` | `{{ value \| spacesToTabs width }}` | `spacesToTabs(value, width)` | `h.spaces_to_tabs(value, width)` | Replace each run of `width` spaces with a tab |
| `newlinesToSpaces` | `{{ value \| newlinesToSpaces }}` | `newlinesToSpaces(value)` | `h.newlines_to_spaces(value)` | Join lines with one space |
| `spacesToNewlines` | `{{ value \| spacesToNewlines }}` | `spacesToNewlines(value)` | `h.spaces_to_newlines(value)` | Put each whitespace-separated word on its own line |
| `rotate` | `{{ value \| rotate count }}` | `rotate(value, count)` | `h.rotate(value, count)` | Rotate each line left; a negative count rotates right |
| `quote` | `{{ value \| quote delimiter }}` | `quote(value, delimiter)` | `h.quote(value, delimiter)` | Wrap each line with a delimiter |
| `escapeRegex` | `{{ value \| escapeRegex }}` | `escapeRegex(value)` | `h.escape_regex(value)` | Escape text for literal use in a Go RE2 pattern |
| `jsonPointerEscape` | `{{ value \| jsonPointerEscape }}` | `jsonPointerEscape(value)` | `h.json_pointer_escape(value)` | Escape one RFC 6901 JSON Pointer path token |
| `normalizeUnicode` | `{{ value \| normalizeUnicode form }}` | `normalizeUnicode(value, form)` | `h.normalize_unicode(value, form)` | Apply NFC, NFD, NFKC, or NFKD normalization |

The optional arguments use these defaults: `repeat` uses count `2` and an empty separator;
`truncate` uses length `80` and an empty suffix; tab conversion uses width `4`; `rotate` uses count
`1`; `quote` uses `"`; and `normalizeUnicode` uses NFC. Lua calls the repeat helper
`repeat_text` because `repeat` is a Lua keyword. Arguments may be omitted from the right:

```gotemplate
{{ .vars.message | truncate 72 "..." }}
{{ .vars.pattern_literal | escapeRegex }}
{{ .vars.label | normalizeUnicode "nfkc" }}
```

```expr
repeat(reverseWords(vars.words), 3, " | ")
rotate(vars.token, -1)
```

```lua
local h = wuko.helpers
local summary = h.truncate(h.squeeze(wuko.args.message), 72, "...")
wuko.output("summary", summary)
wuko.output("literal_pattern", h.escape_regex(wuko.args.pattern_literal))
```

Expr already provides `reverse(list)` for collections. Wuko leaves that builtin unchanged and
uses `reverseText(string)` for text, so both operations remain type-specific and unambiguous.
Counts and lengths must be non-negative, tab widths must be positive, a truncation suffix must fit
inside the requested length, and quote delimiters must not be empty. Invalid normalization forms
stop evaluation, as do expansions whose result would exceed the 64 MiB memory budget: `repeat` caps
both its count and its total output size, and `tabsToSpaces` caps its total output size. Numeric
arguments accept any integer type, so counts and lengths read from `parseJSON` output work the same
as literals.

`stripHTML` removes only real tags: a `<` is markup only when a name, `/`, `!`, or `?` follows it,
so `5 > 3 and 2 < 4` survives unchanged, and `>` inside a quoted attribute value does not end the
tag early. Because it decodes entities after removing tags, `&lt;b&gt;` becomes literal `<b>` — the
result is plain text for humans and logs, not sanitized HTML, so never inject it back into a page.

## Defaults and validation

`default`, `coalesce`, and `required` use Go template truth rules. These values are empty:

- `nil`
- `false`
- Numeric zero
- An empty string
- An empty list, array, or map
- A nil pointer, channel, or function

Struct values and non-nil pointers are not empty.

| Function | Go template | Expr | Lua | Result |
| --- | --- | --- | --- | --- |
| `default` | `{{ value \| default fallback }}` | `default(value, fallback)` | `h.default(value, fallback)` | `fallback` when `value` is empty; otherwise `value` |
| `coalesce` | `{{ coalesce first second ... }}` | `coalesce(first, second, ...)` | `h.coalesce(first, second, ...)` | First non-empty value, or `nil` |
| `required` | `{{ value \| required message }}` | `required(value, message)` | `h.required(value, message)` | Value, or an evaluation error containing `message` |

Templates remain strict. A missing field fails before `default` receives it:

```gotemplate
{{ .vars.missing | default "fallback" }}
```

Use the explicit optional lookup helper when absence is expected:

```gotemplate
{{ get "region" .vars | default "eu-west-1" }}
```

```expr
default(get(vars, "region"), "eu-west-1")
```

`required` is useful for a present but empty value:

```gotemplate
{{ .vars.application | required "application is required" }}
```

## Collections

| Function | Go template | Expr | Lua | Result |
| --- | --- | --- | --- | --- |
| `list` | `{{ list first second ... }}` | `list(first, second, ...)` | `h.list(first, second, ...)` | List containing the arguments |
| `has` | `{{ has needle values }}` | `has(values, needle)` | `h.has(values, needle)` | Boolean list-membership test |
| `dict` | `{{ dict "key" value ... }}` | `dict("key", value, ...)` | `h.dict("key", value, ...)` | String-keyed object |
| `get` | `{{ get key object }}` | `get(object, key)` | `h.get(object, key)` | Entry value, or `nil` when absent |
| `hasKey` | `{{ hasKey key object }}` | `hasKey(object, key)` | `h.has_key(object, key)` | Boolean key-presence test |
| `keys` | `{{ object \| keys }}` | `keys(object)` | `h.keys(object)` | Alphabetically sorted string keys |
| `sortAlpha` | `{{ values \| sortAlpha }}` | `sortAlpha(values)` | `h.sort_alpha(values)` | Alphabetically sorted copy of a string list |

`dict` requires alternating string keys and values. An odd argument count or non-string key is an
error. Repeated keys are allowed and the final value wins. `get`, `hasKey`, and `keys` accept maps
with string keys. `sortAlpha` never mutates the source list.

`has` accepts lists and arrays, and returns false for an empty or nil list. It uses Expr's
equality rules, including numeric equivalents such as `1` and `1.0`, and compares complete values
rather than substrings. Other containers are errors; `contains` remains string-only. Templates
put the list last for pipelines: `{{ .vars.running | has "api" }}`. Expr can also use
`"api" in vars.running` directly.

Expr also supports native list and object literals, which are usually clearer than constructors:

```expr
["linux", "darwin"]
{"enabled": true, "replicas": 3}
```

Use `"key" in object` as an idiomatic alternative to `hasKey(object, "key")`.

## Expr-only typed collection operations

Expr provides higher-order operations for transforming typed lists. These functions are available
wherever Wuko accepts Expr, including `set.expr`, `assert.expr`, conditions, batch items/sizes,
foreach items, and matrix axes. They are not Go-template or Lua helpers.

| Function | Example | Result |
| --- | --- | --- |
| `groupBy` | `groupBy(items, .tier)` | Object whose keys contain ordered lists of matching items |
| `indexBy` | `indexBy(items, "id")` | Object mapping each string field value to its original item |
| `sort` | `sort(items)` or `sort(items, "desc")` | Sorted copy of a scalar list |
| `sortBy` | `sortBy(items, .priority)` | Copy sorted by a computed value; accepts optional `"desc"` |
| `uniq` | `uniq(items)` | Copy containing the first occurrence of each value |
| `flatten` | `flatten(items)` | Recursively flattened, one-dimensional list |
| `chunk` | `chunk(items, 3)` | Ordered lists of at most three items |

Predicates use Expr's current item shorthand. For example, this groups services without changing
their order inside each group:

```expr
groupBy(vars.services, .tier)
```

`indexBy` accepts an exact top-level field name. Every item must be a string-keyed object, the
field must exist and contain a string, and keys must be unique. Invalid items and duplicate keys
stop evaluation rather than silently discarding or replacing data:

```expr
indexBy(vars.services, "id")
```

`sort`, `sortBy`, `uniq`, `flatten`, and `chunk` return new lists and do not modify their inputs.
`flatten` recursively removes all nested list levels. `chunk` requires a positive size and retains
a shorter final chunk. Collection operations compose naturally in pipelines:

```expr
vars.priorities | uniq() | sort("desc") | chunk(2)
```

Use `set` to retain a transformed value for later steps:

```yaml
- id: service_index
  type: set
  with:
    variable: services_by_id
    expr: 'indexBy(vars.services, "id")'
```

A collection expression can also feed foreach directly. This remains useful when further Expr
composition determines the chunks. For ordinary fixed-size execution, prefer the first-class
[`batch` control](workflow-control.md#batch), which provides `.batch.index`, `.batch.items`, fan-out
limits, and clearer tree/progress output.

The equivalent manual foreach form passes each list through `.foreach.item`:

```yaml
- id: deploy_batches
  foreach:
    items: chunk(vars.targets, 10)
    steps:
      - id: deploy
        type: shell
        with:
          command: ./deploy-batch
          args: ['{{ .foreach.item | toJSONCompact }}']
```

## Parsing and serialization

| Function | Go template | Expr | Lua | Result |
| --- | --- | --- | --- | --- |
| `indent` | `{{ value \| indent spaces }}` | `indent(value, spaces)` | `h.indent(value, spaces)` | Every line prefixed with `spaces` spaces |
| `nindent` | `{{ value \| nindent spaces }}` | `nindent(value, spaces)` | `h.nindent(value, spaces)` | A newline followed by the indented value |
| `toJSON` | `{{ value \| toJSON }}` | `toJSON(value)` | `h.to_json(value)` | JSON indented with two spaces |
| `toJSONCompact` | `{{ value \| toJSONCompact }}` | `toJSONCompact(value)` | `h.to_json_compact(value)` | Compact JSON |
| `toYAML` | `{{ value \| toYAML }}` | `toYAML(value)` | `h.to_yaml(value)` | YAML with a terminal newline |
| `parseJSON` | `{{ value \| parseJSON }}` | `parseJSON(value)` | — | Typed value decoded from one JSON value |
| `parseYAML` | `{{ value \| parseYAML }}` | `parseYAML(value)` | — | Typed value decoded from one YAML document |

Indent widths must be non-negative. A terminal newline is preserved without adding trailing
spaces after it. JSON object keys and string-keyed YAML map keys are serialized deterministically.
Encoding an unsupported value stops evaluation.

`parseJSON` and `parseYAML` return Wuko's runtime value types: null, booleans, strings, signed or
unsigned integers, floating-point numbers, lists, and string-keyed objects. JSON integral values
remain integers when they fit in 64 bits; fractional and exponent values become floating-point
numbers. YAML mappings must have string keys, and YAML-native scalar types outside Wuko's runtime
model, such as timestamps, are rejected.

Go templates can parse an object and continue through the normal collection helpers:

```gotemplate
{{ .vars.payload | parseJSON | get "name" }}
```

Expr preserves the parsed structure, so member access, indexing, and collection operations work
without an intermediate decode step:

```expr
parseJSON(vars.payload).services[0].name
```

```expr
parseYAML(vars.config).targets | sortAlpha()
```

Parsed scalar types are preserved as well:

```expr
parseJSON('{"enabled":true,"retries":3}').enabled == true
```

Parsing and serialization can be composed to normalize input into another format:

```yaml
- id: normalize
  type: set
  with:
    variable: normalized
    expr: 'toJSONCompact(parseYAML(inputs.configuration))'
```

Each parser accepts exactly one value or document. Whitespace after a JSON value is allowed, but
a second value is rejected:

```text
{"first": true} {"second": true}
```

YAML multi-document streams are also rejected, including streams whose additional document is
empty:

```yaml
name: first
---
name: second
```

Lua does not expose `h.parse_json` or `h.parse_yaml`. It decodes with
[`wuko.json`, `wuko.yaml`, and `wuko.toml`](steps-automation.md#lua) instead.

`nindent` is useful when embedding generated configuration:

```gotemplate
spec:
  labels:{{ .vars.labels | toYAML | nindent 4 }}
```

## Path functions

These helpers follow the host's Go `path/filepath` rules. They work on strings without reading
the filesystem, following symlinks, or resolving paths against the workflow's working directory.
Arguments have the same order in all three languages. A template pipeline supplies the last one.

| Function | Go template | Expr | Lua | Result |
| --- | --- | --- | --- | --- |
| `pathBase` | `{{ p \| pathBase }}` | `pathBase(p)` | `h.path_base(p)` | Last element, ignoring trailing separators |
| `pathDir` | `{{ p \| pathDir }}` | `pathDir(p)` | `h.path_dir(p)` | Cleaned directory portion, or `.` for a bare name |
| `pathExt` | `{{ p \| pathExt }}` | `pathExt(p)` | `h.path_ext(p)` | Suffix from the final dot in the last element, or an empty string |
| `pathStem` | `{{ p \| pathStem }}` | `pathStem(p)` | `h.path_stem(p)` | Base name without its last extension, or the whole name if only dots would remain |
| `pathJoin` | `{{ pathJoin a b c }}` | `pathJoin(a, b, c)` | `h.path_join(a, b, c)` | Cleaned path from any number of string arguments |
| `pathClean` | `{{ p \| pathClean }}` | `pathClean(p)` | `h.path_clean(p)` | Simplifies repeated separators, `.` and `..` |
| `pathRel` | `{{ target \| pathRel base }}` | `pathRel(base, target)` | `h.path_rel(base, target)` | Path from `base` to `target` |
| `pathIsAbs` | `{{ p \| pathIsAbs }}` | `pathIsAbs(p)` | `h.path_is_abs(p)` | Whether the path is absolute |
| `pathMatch` | `{{ p \| pathMatch pattern }}` | `pathMatch(pattern, p)` | `h.path_match(pattern, p)` | Whether the pattern matches the entire path |

For `dist/app.tar.gz`, the extension is `.gz` and the stem is `app.tar`. For `.env`, Go treats the
whole name as the extension and Wuko keeps `.env` as the stem. The stem of `.env.local` is `.env`.
`pathJoin` skips empty strings and returns an empty string if no non-empty parts are supplied.
`pathRel` fails if one argument is absolute and the other is relative.

`pathMatch` supports `*`, `?`, and character classes such as `[a-z]`. Wildcards do not cross
directory separators. A malformed pattern fails the call. Use the `glob` step for recursive
`**` file discovery, or apply `pathMatch` to the base name to filter a list at any depth.
The example below filters the file objects returned by a `glob` step with the ID `files`. For a list
of plain path strings, use `pathBase(#)` instead.

```yaml
- id: sources
  type: set
  with:
    variable: go_files
    expr: 'filter(steps.files.files, {pathMatch("*.go", pathBase(.path))})'
```

```gotemplate
{{ "src/cmd/main.go" | pathRel "src" | pathJoin "build" }}
```

This renders `build/cmd/main.go`. The equivalent Lua call is
`h.path_join("build", h.path_rel("src", "src/cmd/main.go"))`.

## Network and email functions

These helpers parse strings locally. They never resolve a hostname or open a connection.

| Function | Go template | Expr | Lua | Result |
| --- | --- | --- | --- | --- |
| `isIP` | `{{ ip \| isIP }}` | `isIP(ip)` | `h.is_ip(ip)` | Valid IPv4 or IPv6 address |
| `isIPv6` | `{{ ip \| isIPv6 }}` | `isIPv6(ip)` | `h.is_ipv6(ip)` | IPv6 address, including IPv4-mapped IPv6 |
| `isPrivateIP` | `{{ ip \| isPrivateIP }}` | `isPrivateIP(ip)` | `h.is_private_ip(ip)` | Private IPv4 or unique local IPv6 address |
| `isLoopbackIP` | `{{ ip \| isLoopbackIP }}` | `isLoopbackIP(ip)` | `h.is_loopback_ip(ip)` | Loopback address |
| `cidrContains` | `{{ ip \| cidrContains prefix }}` | `cidrContains(prefix, ip)` | `h.cidr_contains(prefix, ip)` | Address belongs to the CIDR prefix |
| `joinHostPort` | `{{ host \| joinHostPort port }}` | `joinHostPort(host, port)` | `h.join_host_port(host, port)` | Endpoint with IPv6 brackets added as needed |
| `splitHostPort` | `{{ endpoint \| splitHostPort }}` | `splitHostPort(endpoint)` | `h.split_host_port(endpoint)` | Object with a string `host` and integer `port` |
| `parseEmail` | `{{ value \| parseEmail }}` | `parseEmail(value)` | `h.parse_email(value)` | One mailbox with `name` and `address` strings |

The four `is` predicates return `false` for malformed addresses. `cidrContains` reports an error for
a malformed prefix or address. Guard an uncertain input with `isIP` before testing membership.
It ignores IPv6 zones and matches IPv4-mapped addresses such as `::ffff:10.0.0.1` against IPv4
prefixes.

```expr
isIP(vars.ip) && cidrContains("10.0.0.0/8", vars.ip)
```

Pass a bare host to `joinHostPort`. The port accepts an integer or decimal string in the range
0 through 65535. An empty host is valid for a listener such as `:8080`.
`splitHostPort` requires a numeric port and brackets around IPv6 addresses.

```lua
local endpoint = h.join_host_port("::1", 8080)  -- [::1]:8080
local port = h.split_host_port(endpoint).port  -- 8080
local sender = h.parse_email("Jan Kowalski <jan@example.com>")
```

Here `sender.name` is `Jan Kowalski` and `sender.address` is `jan@example.com`. A bare address
has an empty name. A list of addresses fails the call.

## URI functions

`parseURI` and `buildURI` parse and construct absolute or relative URI references without making
network requests. Hierarchical components and query parameters are decoded while represented as
typed values; `buildURI` applies the required percent-encoding when it creates the final string.
The `opaque` field follows Go's `net/url` representation and contains the encoded opaque payload.

| Function | Go template | Expr | Lua | Result |
| --- | --- | --- | --- | --- |
| `parseURI` | `{{ value \| parseURI }}` | `parseURI(value)` | `h.parse_uri(value)` | Object containing decoded URI components |
| `buildURI` | `{{ parts \| buildURI }}` | `buildURI(parts)` | `h.build_uri(parts)` | Canonically encoded URI string |

Build an HTTP endpoint in a template without manually escaping query values. A query value may be
a string or a list of strings; lists create repeated parameters:

```yaml
- id: fetch
  type: http
  with:
    url: >-
      {{ dict
          "scheme" "https"
          "host" "api.example.com"
          "path" "/releases/latest"
          "query" (dict
            "channel" "stable"
            "tag" (list "v1" "v2"))
        | buildURI }}
```

The resulting URL is:

```text
https://api.example.com/releases/latest?channel=stable&tag=v1&tag=v2
```

Parse a URI and select its host:

```gotemplate
{{ "https://api.example.com:8443/releases?id=42#notes" | parseURI | get "host" }}
```

The result is `api.example.com:8443`. Serialize the complete parsed object when it needs to remain
text inside a template:

```gotemplate
{{ "https://example.com/search?q=hello+world&q=wuko" | parseURI | toJSON }}
```

That produces:

```json
{
  "fragment": "",
  "host": "example.com",
  "opaque": "",
  "path": "/search",
  "query": {
    "q": [
      "hello world",
      "wuko"
    ]
  },
  "scheme": "https"
}
```

Expr preserves the typed result. Construct an endpoint inside a `set` step:

```yaml
- id: endpoint
  type: set
  with:
    variable: endpoint
    expr: |
      buildURI({
        "scheme": "https",
        "host": "api.example.com",
        "path": "/search",
        "query": {
          "q": vars.search_term,
          "include": ["releases", "prereleases"]
        }
      })
```

Parsed components and individual query values can be used directly:

```expr
parseURI(vars.endpoint).host
parseURI(vars.endpoint).query.include[0]
```

The second expression returns the first `include` value, `"releases"`. A scheme and host are not
required, so Expr can also create a relative reference:

```expr
buildURI({
  "path": "/search",
  "query": {"q": "hello world"}
})
```

The result is `/search?q=hello+world`.

Lua exposes the same operations with snake_case names:

```lua
local h = wuko.helpers

local endpoint = h.build_uri({
  scheme = "https",
  host = "api.example.com",
  path = "/releases",
  query = {
    channel = "stable",
    tag = {"v1", "v2"}
  }
})

local parts = h.parse_uri(endpoint)

wuko.output("uri", endpoint)
wuko.output("host", parts.host)
wuko.output("tags", parts.query.tag)
```

The outputs are the URI
`https://api.example.com/releases?channel=stable&tag=v1&tag=v2`, host `api.example.com`, and tag
list `["v1", "v2"]`.

Opaque URIs such as `mailto:` use `opaque` instead of `host` and `path`:

```lua
local mailto = wuko.helpers.build_uri({
  scheme = "mailto",
  opaque = "ops@example.com",
  query = {subject = "Deployment ready"}
})
```

The result is `mailto:ops@example.com?subject=Deployment+ready`.

Parsed objects always contain `scheme`, `opaque`, `host`, `path`, `query`, and `fragment`.
`username` appears only when userinfo is present, and `password` appears only when the URI contains
a password delimiter; an explicitly empty password is therefore distinct from no password. Query
keys map to ordered string lists so duplicate values remain ordered. Building sorts query keys for
deterministic output, preserves the order of values for each key, and uses standard form encoding
(`+` for spaces in query values). This is semantic canonicalization rather than a byte-for-byte
round trip.

Blank or malformed URIs, invalid percent escapes, unknown component names, non-string components,
invalid query value types, a password without `username`, and combinations of `opaque` with
userinfo, `host`, or `path` stop evaluation with an error.

## Conventional Commit functions

`buildConventionalCommit` creates a validated message without running Git. Its object accepts
`type`, optional `scope`, `subject`, optional `breaking` and `body`, the `types`, `scopes`, and
`force_scope` validation options, and an optional `task` suffix. `task` works by itself;
`task_regex` optionally validates it.

| Function | Go template | Expr | Lua | Result |
| --- | --- | --- | --- | --- |
| `buildConventionalCommit` | `{{ config \| buildConventionalCommit }}` | `buildConventionalCommit(config)` | `h.build_conventional_commit(config)` | Commit message string |
| `isConventionalCommit` | `{{ message \| isConventionalCommit options }}` | `isConventionalCommit(message, options)` | `h.is_conventional_commit(message, options)` | Boolean validity |

Build a task-bearing message in a Go template:

```gotemplate
{{ dict
    "type" "fix"
    "scope" "auth"
    "subject" "prevent expired session reuse"
    "task" "WUKO-142"
  | buildConventionalCommit }}
```

Validate a rendered value with options. Invalid messages return `false`; malformed options and
regexes stop template evaluation:

```gotemplate
{{ .vars.commit_message
   | isConventionalCommit
       (dict
         "strict" true
         "types" (list "feat" "fix")
         "task_regex" "WUKO-[0-9]+") }}
```

Expr uses value-first calls and preserves the boolean result:

```expr
buildConventionalCommit({
  "type": "fix",
  "scope": "auth",
  "subject": "prevent expired session reuse",
  "task": "WUKO-142"
})
```

```expr
isConventionalCommit(vars.commit_message, {
  "strict": true,
  "types": ["feat", "fix"],
  "task_regex": "WUKO-[0-9]+"
})
```

Lua exposes the same operations with snake_case names:

```lua
local h = wuko.helpers

local message = h.build_conventional_commit({
  type = "fix",
  scope = "auth",
  subject = "prevent expired session reuse",
  task = "WUKO-142",
})

if not h.is_conventional_commit(message, {
  strict = true,
  task_regex = "WUKO-[0-9]+",
}) then
  error("generated commit message is invalid")
end
```

The validation options are `types`, `scopes`, `force_scope`, `strict`, and `task_regex`. A configured
task pattern uses Go RE2, is automatically anchored to the end of the first-line header, must start
at the header's beginning or follow whitespace, and makes the suffix mandatory. Bodies may follow the
task-bearing header, but a `body` whose lines start with `#` is rejected because Git strips them.

## Time functions

Structured time helpers transform explicit string values. Natural-language parsing may use the
clock when its reference is omitted; use the [`time` step](steps-data.md#time) and pass its value as
the reference for recordable, overridable behavior. Go layouts use the reference instant syntax,
such as `2006-01-02` for a calendar date.

| Function | Go template | Expr | Lua | Result |
| --- | --- | --- | --- | --- |
| `parseTime` | `{{ value \| parseTime layout timezone }}` | `parseTime(value, layout, timezone)` | `h.parse_time(value, layout, timezone)` | Canonical RFC3339Nano string |
| `parseNaturalTime` | `{{ value \| parseNaturalTime options }}` | `parseNaturalTime(value, options)` | `h.parse_natural_time(value, options)` | Canonical RFC3339Nano string |
| `addTime` | `{{ value \| addTime adjustments }}` | `addTime(value, adjustments)` | `h.add_time(value, adjustments)` | Adjusted RFC3339Nano string |
| `formatTime` | `{{ value \| formatTime layout timezone }}` | `formatTime(value, layout, timezone)` | `h.format_time(value, layout, timezone)` | Formatted string |
| `parseDuration` | `{{ text \| parseDuration }}` | `parseDuration(text)` | `h.parse_duration(text)` | Signed seconds, including fractions |
| `formatDuration` | `{{ n \| formatDuration unit }}` | `formatDuration(n, unit)` | `h.format_duration(n, unit)` | Go duration string |
| `durationBetween` | `{{ end \| durationBetween start }}` | `durationBetween(start, end)` | `h.duration_between(start, finish)` | Elapsed seconds from start to end |
| `convertTimezone` | `{{ value \| convertTimezone zone }}` | `convertTimezone(value, zone)` | `h.convert_timezone(value, zone)` | Same instant as RFC3339Nano in the requested timezone |

`parseDuration("1h30m")` returns 5400 and `parseDuration("-250ms")` returns -0.25.
`formatDuration(5400, "s")` returns `1h30m0s`. The unit describes the input quantity.
Use `ns`, `us` (also `µs` or `μs`), `ms`, `s`, `m`, or `h`. Go durations have nanosecond
resolution and a range of about 292 years in either direction. Fractional quantities round to
the nearest nanosecond.

In Go templates, whole seconds render as plain integers. Very small or large fractional results
can render in scientific notation; use `printf "%.9f"` when a consumer needs plain decimals.

`durationBetween` subtracts two RFC3339 timestamps using their UTC offsets. Reversing the
arguments negates the result. `convertTimezone` accepts the same timestamps and an IANA zone
such as `Europe/Warsaw`. An empty zone preserves the original offset.

The timezone argument to `parseTime` and `formatTime` is optional. Zone-less parsing defaults to
UTC; an explicit IANA timezone supplies calendar and daylight-saving semantics. `addTime` accepts
an object containing `years`, `months`, `days`, `duration`, and optional `timezone`. A blank
`timezone` keeps the instant's own zone, so `.workflow.timezone` can be passed straight through in
a workflow that declares none. It requires at least one of `years`, `months`, `days`, or
`duration` to be present -- a computed adjustment may be zero, which returns the same instant --
applies calendar fields before the exact Go duration, and rejects unknown options:

```gotemplate
{{ .vars.stamp | addTime (dict "days" 1 "timezone" .workflow.timezone) | formatTime "January 2, 2006" .workflow.timezone }}
```

```expr
formatTime(
  addTime(vars.stamp, {"days": 1, "timezone": workflow.timezone}),
  "January 2, 2006",
  workflow.timezone,
)
```

```lua
local h = wuko.helpers
local parsed = h.parse_time(wuko.args.date, "2006-01-02", "UTC")
local next_week = h.add_time(parsed, {days = 7, timezone = "UTC"})
wuko.output("next_week", h.format_time(next_week, "2006-01-02", "UTC"))
```

`parseTime` accepts a custom source layout and normalizes it for composition. `addTime` and
`formatTime` consume RFC3339 or RFC3339Nano strings, so custom source text must be parsed first.
Offset-bearing inputs retain their instant before an explicit timezone conversion.

`parseNaturalTime` accepts one complete English date or time phrase of at most 1 KiB. Surrounding
and repeated whitespace is normalized and matching is case-insensitive, but surrounding prose and
unrecognized punctuation fail instead of being silently discarded. English support includes relative durations,
`today`, `tomorrow`, `yesterday`, weekdays, named calendar dates, and optional clock times:

```gotemplate
{{ "next monday" | parseNaturalTime
    (dict "reference" .vars.stamp "timezone" .workflow.timezone "language" "en") }}
```

```expr
parseNaturalTime("in two weeks", {
  "reference": vars.stamp,
  "timezone": workflow.timezone,
  "language": "en",
})
```

```lua
local due = h.parse_natural_time("tomorrow at 9:30", {
  reference = wuko.args.stamp,
  timezone = wuko.workflow.timezone,
  language = "en",
})
```

The optional object accepts only `reference`, `timezone`, and `language`. `reference` is an
RFC3339 or RFC3339Nano timestamp; when omitted, it is captured from the host clock in UTC.
`timezone` applies an IANA location and defaults to the reference's zone; a blank value preserves
that zone, so `workflow.timezone` can be passed directly. `language` defaults to `en`, the only
language in the initial rule registry. Unknown options, invalid values, and unsupported language
codes stop evaluation.

Date-only phrases preserve the reference's local clock time. Days, weeks, months, years, and
weekdays use calendar arithmetic in the selected timezone, so they preserve wall time across
daylight-saving transitions; seconds, minutes, and hours are exact durations. `next` is strictly
future, so `next monday` from a Monday means seven days later. An explicit clock phrase replaces
the whole time of day and sets seconds and fractional seconds to zero, so `tonight` and
`last night` are 23:00 of the current and previous day regardless of the reference's minute.

## Encoding and decoding

| Function | Go template | Expr | Lua | Result |
| --- | --- | --- | --- | --- |
| `base32Encode` | `{{ value \| base32Encode }}` | `base32Encode(value)` | `h.base32_encode(value)` | Standard padded Base32 text |
| `base32Decode` | `{{ value \| base32Decode }}` | `base32Decode(value)` | `h.base32_decode(value)` | Decoded UTF-8 text |
| `base64Encode` | `{{ value \| base64Encode options }}` | `base64Encode(value, options)` | `h.base64_encode(value, options)` | Base64 text |
| `base64Decode` | `{{ value \| base64Decode options }}` | `base64Decode(value, options)` | `h.base64_decode(value, options)` | Decoded UTF-8 text |
| `hexEncode` | `{{ value \| hexEncode uppercase }}` | `hexEncode(value, uppercase)` | `h.hex_encode(value, uppercase)` | Hexadecimal text |
| `hexDecode` | `{{ value \| hexDecode }}` | `hexDecode(value)` | `h.hex_decode(value)` | Decoded UTF-8 text |
| `urlEncode` | `{{ value \| urlEncode }}` | `urlEncode(value)` | `h.url_encode(value)` | RFC 3986 component encoding |
| `urlDecode` | `{{ value \| urlDecode }}` | `urlDecode(value)` | `h.url_decode(value)` | Decoded URI component |
| `htmlEncode` | `{{ value \| htmlEncode }}` | `htmlEncode(value)` | `h.html_encode(value)` | Escaped HTML text |
| `htmlDecode` | `{{ value \| htmlDecode }}` | `htmlDecode(value)` | `h.html_decode(value)` | Text with entities resolved |

The options argument is optional. Base64 options are `alphabet` (`standard` or `url`) and
`padding` (default `true`). Decoding uses the selected alphabet and padding mode strictly and
rejects binary results that are not valid UTF-8. URL encoding is for one URI component: it keeps
only RFC 3986 unreserved bytes, represents spaces as `%20`, and preserves a literal `+` during
decoding. Use `buildURI` when constructing a complete URI.

## Hashing and authentication codes

| Function | Go template | Expr | Lua |
| --- | --- | --- | --- |
| `md5` | `{{ value \| md5 options }}` | `md5(value, options)` | `h.md5(value, options)` |
| `sha1` | `{{ value \| sha1 options }}` | `sha1(value, options)` | `h.sha1(value, options)` |
| `sha256` | `{{ value \| sha256 options }}` | `sha256(value, options)` | `h.sha256(value, options)` |
| `sha512` | `{{ value \| sha512 options }}` | `sha512(value, options)` | `h.sha512(value, options)` |
| `hmacSHA256` | `{{ value \| hmacSHA256 key options }}` | `hmacSHA256(value, key, options)` | `h.hmac_sha256(value, key, options)` |
| `hmacSHA512` | `{{ value \| hmacSHA512 key options }}` | `hmacSHA512(value, key, options)` | `h.hmac_sha512(value, key, options)` |

Options are optional: `encoding` is `hex` (the default) or `base64`, and `uppercase` applies only
to hex output; combining it with `base64` is rejected rather than ignored. MD5 and SHA-1 are compatibility checksums and must not be used for security. Use
SHA-256 or SHA-512 for digests and HMAC for keyed authentication. Resolve HMAC keys with `secret`
or pass them through protected Lua arguments; never place them directly in workflow source.

## Numbers and inspection

| Function | Go template | Expr | Lua | Result |
| --- | --- | --- | --- | --- |
| `parseBytes` | `{{ size \| parseBytes }}` | `parseBytes(size)` | `h.parse_bytes(size)` | Integer byte count |
| `formatBytes` | `{{ n \| formatBytes }}` | `formatBytes(n)` | `h.format_bytes(n)` | Size with the largest exact binary unit |
| `mimeTypeByExtension` | `{{ ext \| mimeTypeByExtension }}` | `mimeTypeByExtension(ext)` | `h.mime_type_by_extension(ext)` | MIME type or an empty string for an unknown extension |
| `baseConvert` | `{{ value \| baseConvert from to uppercase }}` | `baseConvert(value, from, to, uppercase)` | `h.base_convert(value, from, to, uppercase)` | Signed integer in another base |
| `romanEncode` | `{{ value \| romanEncode }}` | `romanEncode(value)` | `h.roman_encode(value)` | Canonical Roman numeral |
| `romanDecode` | `{{ value \| romanDecode }}` | `romanDecode(value)` | `h.roman_decode(value)` | Integer |
| `ordinal` | `{{ value \| ordinal }}` | `ordinal(value)` | `h.ordinal(value)` | English ordinal such as `22nd` |
| `countBytes` | `{{ value \| countBytes }}` | `countBytes(value)` | `h.count_bytes(value)` | UTF-8 byte count |
| `countRunes` | `{{ value \| countRunes }}` | `countRunes(value)` | `h.count_runes(value)` | Unicode code-point count |
| — | — | — | `h.is_utf8(value)` | Whether a Lua byte string contains valid UTF-8 |
| `countGraphemes` | `{{ value \| countGraphemes }}` | `countGraphemes(value)` | `h.count_graphemes(value)` | User-perceived character count |
| `countWords` | `{{ value \| countWords }}` | `countWords(value)` | `h.count_words(value)` | Whitespace-separated word count |
| `countLines` | `{{ value \| countLines }}` | `countLines(value)` | `h.count_lines(value)` | Logical line count |

`baseConvert` supports bases 2 through 36 and arbitrary-size integers; `uppercase` is optional and
defaults to `false`. Roman numerals cover 1 through 3999 and decoding rejects non-canonical forms.
Empty text has zero lines, and a terminal newline does not add another empty line.

`parseBytes` uses the same units as the `file` step. Supply a non-negative integer immediately
followed by `B`, `KiB`, `MiB`, `GiB`, or `TiB`. Lua rejects counts that its number type would
round. `formatBytes(1048576)` returns `1MiB` and `formatBytes(1536)` returns `1536B`, so both
results parse back to the original byte count.

Pass the leading dot to `mimeTypeByExtension`. Go augments its MIME table with the host's
system database, so mappings can vary by machine and may include a charset parameter.

```gotemplate
{{ "logo.png" | pathExt | mimeTypeByExtension }}
```

## Secure generators and current time

| Function | Go template | Expr | Lua | Result |
| --- | --- | --- | --- | --- |
| `uuid` | `{{ uuid options }}` | `uuid(options)` | `h.uuid(options)` | UUID v4 or v7 string |
| `randomString` | `{{ randomString length charset }}` | `randomString(length, charset)` | `h.random_string(length, charset)` | Secure random characters |
| `randomInt` | `{{ randomInt min max }}` | `randomInt(min, max)` | `h.random_int(min, max)` | Inclusive secure random integer |
| `randomToken` | `{{ randomToken bytes encoding }}` | `randomToken(bytes, encoding)` | `h.random_token(bytes, encoding)` | Secure random token |
| `password` | `{{ password length options }}` | `password(length, options)` | `h.password(length, options)` | Secure random password |
| `currentTime` | `{{ currentTime }}` | `currentTime()` | `h.current_time()` | Current UTC RFC3339Nano time |
| `unixTimestamp` | `{{ unixTimestamp unit }}` | `unixTimestamp(unit)` | `h.unix_timestamp(unit)` | Current Unix timestamp |

Every argument shown after the function name is optional except both `randomInt` bounds.
Defaults are UUID v4, a 16-character alphanumeric string, a 32-byte hexadecimal token, a
20-character password, and Unix seconds. UUID options are `version` (`4` or `7`), `uppercase`, and
`compact`. Token encodings are `hex`, padded `base64`, and unpadded `base64url`.

Password groups `lower`, `upper`, `digits`, and `symbols` default to enabled. Set a group to
`false` to omit it or set `exclude_ambiguous` to `true`; at least one group must remain, the length
must accommodate every enabled group, and every enabled group is guaranteed to occur.

Each generator call and each clock call is evaluated independently. Capture a value once when it
must be reused:

```yaml
- id: identity
  type: set
  with:
    variable: run_id
    expr: 'uuid({"version": 7})'
```

For reproducible or `--var`-overridable time, continue to use the `time` step. Expr's implicit
`now()` builtin remains disabled; `currentTime()`, `unixTimestamp()`, and `parseNaturalTime`
without a reference are the explicit, documented nondeterministic boundaries.

## Go-template terminal presentation

`sparkline(width, height, values)` renders a monochrome, multi-row column chart for terminal
output. It accepts a numeric list or array, uses zero as its baseline, scales through the largest
value, and keeps the newest values when the list is wider than the chart. Width and height must be
positive. Negative, non-finite, overflowing, or nonnumeric values fail template rendering. An
empty list renders an empty string.

The helper is available only in Go templates. A dashboard can size it to the widget body with a
pipeline, which passes the values as the final argument:

```gotemplate
{{ .data.samples | sparkline .widget.width .widget.height }}
```

## Lua regular expressions

Lua patterns are not regular expressions and run slowly over large text. Lua scripts can use Go's
RE2 syntax through these helpers instead. Expr already has the `matches` operator for the same
syntax.

| Lua | Result |
| --- | --- |
| `h.regex_match(text, pattern)` | Whether `pattern` matches anywhere in `text` |
| `h.regex_find(text, pattern)` | Leftmost match followed by each capture group as separate values, or `nil` |
| `h.regex_find_all(text, pattern, limit)` | List of non-overlapping matches |
| `h.regex_captures(text, pattern)` | Table of the first match's groups by index and by name, with `[0]` as the whole match, or `nil` |
| `h.regex_replace(text, pattern, replacement)` | Text with every match replaced; `$1` and `${name}` expand groups and `$$` is a literal `$` |
| `h.regex_split(text, pattern, limit)` | List of the text between matches |

`limit` is optional; a negative or omitted limit returns every match or part, and a positive
limit returns at most that many, with the last part of a split holding the remainder. A capture
group that did not take part in the match is `nil` in `regex_find` and absent from
`regex_captures`. Use flags such as `(?m)` for line anchors and `(?i)` for case-insensitive
matching; Lua long strings such as `[[\d+]]` avoid doubling backslashes. An invalid pattern stops
the script with an error. Patterns work on Lua byte strings, so they also match text that is not
valid UTF-8.

```lua
local h = wuko.helpers
local version, major = h.regex_find(wuko.args.tag, [[^v(\d+)\.\d+\.\d+$]])
assert(version, "tag must look like v1.2.3")
wuko.output("major", major)
if h.regex_match(wuko.fs.read("notes.md"), [[(?m)^TODO:]]) then
  wuko.output("todo", true)
end
wuko.output("words", h.regex_split(wuko.args.list, [[[,\s]+]]))
```

## Availability and safety

Except for the Go-template-only `sparkline`, helpers are available in named and inline Go templates,
in every Wuko Expr surface, and in Lua as `wuko.helpers`. Expr surfaces include step conditions,
polling `until` expressions, batch, foreach, and matrix expressions, composite-action inputs and
outputs, and the `set` and `assert` steps.

Helpers cannot read arbitrary files or process environment variables, execute commands, access
the network, or quote shell commands. MIME and timezone lookups can use host system data. Hashes are deterministic; generator and current-time helpers, including
reference-less natural-time parsing, are the only nondeterministic functions. They use the
operating system's cryptographic random source or clock and may change whenever an expression or
template is evaluated again. JSON and YAML serialization does not make a value safe to interpolate
into executable shell source. Lua's existing
`wuko.json.encode` remains the compact JSON encoder; `wuko.helpers.to_json` adds the shared indented
form.
