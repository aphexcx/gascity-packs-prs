# gc slack drain-unacked

Trigger the adapter's ordered once-per-incarnation startup drain for any
unacknowledged guaranteed Slack messages (`POST /internal/inbound/session-start`).

Designed for `SessionStart` hooks: strictly bounded (default 2.0s) and
fail-open (always exits 0 with one status line on adapter down, missing socket,
timeout, or refusal so session startup never blocks; the adapter's 5s poll
fallback drains regardless).

## Usage

```
gc slack drain-unacked [--session <sid>] [--incarnation <key>] [--timeout <sec>] [--json]
```

## Defaults

- `--session`: defaults to `$GC_SESSION_ID`.
- `--incarnation`: defaults to `$GC_INSTANCE_TOKEN` (fallback `gen:$GC_RUNTIME_EPOCH`, then `$GC_SESSION_KEY`/`$SESSION_KEY`).
- `--timeout`: defaults to `2.0` seconds (`SLACK_DRAIN_UNACKED_TIMEOUT`).
