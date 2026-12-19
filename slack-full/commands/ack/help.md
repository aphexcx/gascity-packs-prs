# gc slack ack

Explicitly acknowledge a guaranteed Slack delivery for the current live session
incarnation (`POST /internal/inbound/ack`).

## Usage

```
gc slack ack --delivery-id <id> [--session <sid>] [--incarnation <key>] [--json]
```

## Defaults

- `--session`: defaults to `$GC_SESSION_ID`.
- `--incarnation`: defaults to `$GC_INSTANCE_TOKEN` (fallback `gen:$GC_RUNTIME_EPOCH`, then `$GC_SESSION_KEY`/`$SESSION_KEY`).
