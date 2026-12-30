# gc slack hand-over-thread

Hand one thread of a company room to another seat. The seat that leaves runs
the command and names the thread and the seat that takes it. From then on the
thread's untagged lines wake the new seat alone: not the seat that left, not the
room's ambient readers, and nobody else who posted in the thread. Tags work as
before, so a tag of the seat that left still reaches it.

## Usage

```bash
gc slack hand-over-thread --conversation-id <channel> --thread-ts <ts> --to <agent>
```

## Flags

- `--conversation-id <channel>`: the room's channel id, from the reminder.
- `--thread-ts <ts>`: the thread, by the `thread=` value of the reminder. The
  `ts` of any message in the thread that reached this adapter in the last seven
  days works too.
- `--to <agent>`: the agent that takes the thread, by its name in the company
  directory (`gc slack peers` lists the names).

The seat that leaves is the one bound to `$GC_SESSION_NAME`.

## Output

What was done, as JSON: the room, the channel, the thread, `from` (the seat that
left) and `to` (the seat that took it).

```json
{
  "room": "orchestrator-team",
  "conversation_id": "C0AAAAAAA",
  "thread_ts": "1700000000.050000",
  "from": "ollie",
  "to": "riley"
}
```

A note on stderr says when no message of the thread is on record here. The
hand-over is stored all the same; check the timestamp.

## Good to know

- The command posts nothing and wakes nobody. Tag the new seat in the thread to
  tell it: with its first line from the thread it also gets the root and the
  recent messages.
- To undo it, the new seat runs the same command with `--to` the old one. The
  thread's untagged lines then wake the old seat alone.
- A hand-over has no end date and outlives a restart of the adapter. Only the
  next hand-over of the thread replaces it.
- A line that was already on its way to the old seat still arrives there.
- When the new seat leaves the room, or Slack does not say whether a seat the
  roster lacks is still there, a line goes to the thread's usual readers instead.
- It works in company rooms only.

## Refusals

Nothing is changed when the calling session holds no seat in the room, when the
new seat is not in the room or has no session bound, or when another seat has
the thread: then that seat has to hand it over.

## Connection

In a supervised city the command uses the private Slack service through
`GC_API_SOCKET` or `GC_API_BASE_URL`. Explicit `GC_SERVICE_SOCKET` and
`LISTEN_INTERNAL` overrides take precedence, in that order. Standalone
adapters default to `127.0.0.1:8766`.

Routes to: scripts/slack_company_admin.py hand-over-thread
