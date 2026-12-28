# gc slack context-reset

Tell the Slack adapter that this session's context was replaced under it
(`POST /internal/session/context-reset`): a compaction or a `/clear` keeps the
gc session but not what the session had read. The adapter drops what it
recorded as delivered to the session, so the next reminder in each thread
quotes the thread whole once, the session's own posts included.

Designed for a `SessionStart` hook with the matcher `compact|clear`, called
with no arguments: strictly bounded (default 2.0s) and fail-open (always exits
0 with one status line on adapter down, missing socket, timeout, or refusal, so
session startup never blocks).

A handoff and a `gc session reset` need no hook: the adapter sees gc's
session_key and continuation_epoch move before the next reminder. Until a
hook calls this verb, a fall in the session's context_pct between two
reminders counts as a compaction.

## Usage

```
gc slack context-reset [--session <sid>] [--timeout <sec>] [--json]
```

## Defaults

- `--session`: defaults to `$GC_SESSION_ID`.
- `--timeout`: defaults to `2.0` seconds (`SLACK_CONTEXT_RESET_TIMEOUT`).
