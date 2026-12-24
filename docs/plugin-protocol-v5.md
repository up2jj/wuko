# Plugin protocol v5

`wuko.plugin/v5` extends [v4](plugin-protocol-v4.md) with log handlers.
Every frame is one UTF-8 JSON object followed by a newline. Read requests on
stdin and write only protocol frames to stdout. Use stderr for private diagnostics.
Echo each request's string `id` exactly once with either a `result` or an `error`.
Notifications have no id and receive no response.

## Complete exchange

Each request below is followed by the plugin response. The example uses a plugin
without lifecycle hooks. A lifecycle plugin also receives `plugin.start` before
opening its first session and `plugin.stop` after closing sessions.

```jsonl
{"id":"1","method":"initialize","params":{"protocol":"wuko.plugin/v5","host_version":"dev"}}
{"id":"1","result":{"namespace":"acme","protocol":"wuko.plugin/v5","lifecycle":false,"steps":[],"executors":[],"helpers":[],"actions":[],"log_handlers":[{"type":"acme.collector"}]}}
{"id":"2","method":"log.validate","params":{"type":"acme.collector","with":{"stream":"deploy"}}}
{"id":"2","result":{}}
{"id":"3","method":"log.open","params":{"type":"acme.collector","with":{"stream":"deploy"}}}
{"id":"3","result":{"session":"log-1"}}
{"id":"4","method":"log.write","params":{"session":"log-1","record":{"time":"2026-01-02T03:04:05Z","level":"notice","source":"step","message":"Ready","attrs":{"count":3},"workflow":"release","step_id":"deploy","sequence":1}}}
{"id":"4","result":{}}
{"id":"5","method":"log.close","params":{"session":"log-1"}}
{"id":"5","result":{}}
{"id":"6","method":"shutdown","params":{}}
{"id":"6","result":{}}
```

- `log_handlers` is an optional array of objects. Each `type` must be a unique
  namespaced string, distinct from step and executor types.
- `log.validate` checks the handler's `with` object without writing or opening files.
  The host sends an empty object when omitted. Startup configuration remains separate.
- `log.open` returns a nonempty, opaque session string. Opening is lazy. Filter-only
  overrides share the session. Different `with` settings get separate sessions.
- `log.write` acknowledges one accepted record. The plugin defines durability.
- `log.close` flushes and releases the session. Also release abandoned sessions
  during shutdown or EOF. Reject unknown or closed sessions.

## Record and delivery

`time` is an RFC 3339 string with optional fractional seconds. `level` is one of
`debug`, `info`, `notice`, `warn`, `error`, `crit`, `alert`, `emerg`. `source` is
`step`, `reporter` or `diagnostic`. `message` is a string. Optional `attrs` is a
JSON object. Optional `workflow`, `step_id`, `invocation_id`, `run_id` and
`step_run_id` are strings. `sequence` is an unsigned integer assigned by the host.
Filters can create gaps. The host masks known secrets before dispatch.

Each session has a FIFO queue of 256 pending records. Explicit writes wait for
acknowledgment. Automatic records enqueue without waiting. The host uses a
five-second delivery timeout and bounds queue draining. Resolving, starting and validating a handler have a separate 30-second budget. Overflow, timeouts,
negative replies and disconnects follow [on_error](logging.md#destinations-and-delivery).
Wuko does not retry an unacknowledged record or route transport errors back into the queue.

Keep reading while handling a slow request. Other sessions and steps can share
one process. A cancel notification such as
`{"method":"cancel","params":{"id":"4"}}` asks the plugin to stop the original
request. End that request with one response, for example
`{"id":"4","error":{"code":"canceled","message":"write canceled"}}`.
Other errors use the same object with string `code` and `message` fields, for
example `invalid_config` or `write_failed`. Keep credentials and record contents
out of errors. Cancellation cannot undo an accepted write.

## Go SDK

Register an unqualified name on an `*sdk.Plugin`. A native session implements
`Write(context.Context, sdk.LogRecord) error` and `Close(context.Context) error`.
The adapter below uses an existing Go handler.

```go
type Config struct {
    Stream string `json:"stream"`
}

func register(p *sdk.Plugin, sink slog.Handler) error {
    return sdk.RegisterLogHandler(p, "collector", sdk.LogHandler[Config]{
        Validate: func(ctx context.Context, cfg Config) error {
            if cfg.Stream == "" {
                return errors.New("stream is required")
            }
            return nil
        },
        Open: func(ctx context.Context, cfg Config) (sdk.LogHandlerSession, error) {
            h := sink.WithAttrs([]slog.Attr{slog.String("stream", cfg.Stream)})
            return sdk.NewSlogHandler(h), nil
        },
    })
}
```

The adapter calls `Enabled` and `Handle` with a `slog.Record`, placing metadata
under `wuko` and user fields under `attrs`. It leaves the writer open. Use a
native session to own flushing and closing. See the [level mapping](logging.md#configuration-and-filters)
and `sdk.LevelName` for custom level labels.

For a non-Go example run `wuko marketplace plugin init acme --template elixir`.
The generated collector writes JSON Lines to `with.path` and keeps stdout for frames.
