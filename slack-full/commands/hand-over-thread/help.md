# gc slack hand-over-thread

Hand one thread of a company room to another seat. The seat that leaves runs
the command and names the thread and the seat that takes it. From then on the
thread's untagged lines wake the new seat alone: not the seat that left, not the
room's ambient readers, and nobody else who posted in the thread. Tags work as
before, so a tag of the seat that left still reaches it. A handle counts as a
tag: a line that opens with one wakes the session of that handle too.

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

The seat that leaves is the one bound to `$GC_SESSION_NAME`. The adapter does not
check that the caller is that session.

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

When the adapter fails, or its answer does not name the thread and both seats,
the command ends with 1 and says that the outcome is not known. Run it again: a
hand-over that is already on record stays as it is.

## Good to know

- The command posts nothing and wakes nobody. The new seat hears of the thread
  with the next untagged line, and gets the root and the recent messages with it.
  Your tag of the new seat tells it at once only when both seats are on the
  room's roster and the new one is in its `mention_wake`; else it wakes nobody.
- To give the thread back, the new seat runs the same command with `--to` the old
  one. The thread's untagged lines then wake the old seat alone; the readers from
  before the first hand-over do not come back.
- A hand-over has no end date and outlives a restart of the adapter. Only the
  next hand-over of the thread takes its place.
- A line that was already on its way to the old seat still arrives there.
- A line goes to the thread's usual readers instead when the new seat cannot get
  it: it left the room, its session is no longer bound for the room, or Slack
  does not say whether a seat the roster lacks is still there.
- It works in company rooms only.

## Refusals

Nothing is changed, and the command says why, when

- the calling session holds no seat in the room;
- nothing shows that the seat holds the thread. For the first hand-over it must
  have posted there, have been woken there, or be one of the room's ambient
  readers;
- no message of the thread is on record. Messages are kept seven days;
- another seat has the thread: then that seat has to hand it over. Once that seat
  has left the room or lost its binding, any seat of the room can;
- the new seat is not in the room, or no session is bound to it for this room. A
  direct-message binding is not enough, for such a seat could not answer. Bind it
  with `gc slack bind-company-agent`, then reload the adapter (SIGHUP);
- the new seat's session is in another city. Its command to give the thread back
  would reach that city's adapter and not this one.

## Connection

In a supervised city the command uses the private Slack service through
`GC_API_SOCKET` or `GC_API_BASE_URL`. Explicit `GC_SERVICE_SOCKET` and
`LISTEN_INTERNAL` overrides take precedence, in that order. Standalone
adapters default to `127.0.0.1:8766`.

Routes to: scripts/slack_company_admin.py hand-over-thread
