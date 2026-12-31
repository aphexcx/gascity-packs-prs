# gc slack hand-over-thread

Hand one thread to another seat. The seat that leaves runs the command and names
the thread and the seat that takes it. From then on the lines that people write
in the thread without a tag wake the new seat alone: not the seat that left, not
the others who read the channel, and nobody else who posted in the thread. Tags
work as before, so a tag of the seat that left still reaches it. A handle at the
start of a line counts as a tag. In a company room such a line wakes the session
of the handle beside the new seat.

It works in a company room and in any other channel. In a company room both sides
are seats of the room. In another channel both sides are sessions.

## Usage

```bash
gc slack hand-over-thread --conversation-id <channel> --thread-ts <ts> --to <name>
```

## Flags

- `--conversation-id <channel>`: the channel's id, from the reminder.
- `--thread-ts <ts>`: the thread, by the `thread=` value of the reminder. The
  `ts` of any message in the thread works too; in a company room the message must
  have reached this adapter in the last seven days.
- `--to <name>`: who takes the thread. In a company room, the agent by its name in
  the company directory (`gc slack peers` lists the names). In another channel, the
  session by its name or id, or an agent of the directory, which stands for the
  session it is bound to.

Who leaves is `$GC_SESSION_NAME`: in a company room the seat bound to it, in
another channel the session itself. The adapter does not check that the caller is
that session.

## Output

What was done, as JSON: the room, the channel, the thread, `from` (who left) and
`to` (who took it).

```json
{
  "room": "orchestrator-team",
  "conversation_id": "C0AAAAAAA",
  "thread_ts": "1700000000.050000",
  "from": "ollie",
  "to": "riley"
}
```

In a channel that is no company room there is no `room`. There `to` is what you
wrote, and `to_session` is the session that it means.

When the adapter fails, or its answer does not name the thread and both sides,
the command ends with 1 and says that the outcome is not known. Run it again: a
hand-over that is already on record stays as it is.

## Good to know

- The command posts nothing and wakes nobody. The new seat hears of the thread
  with the next untagged line, and gets the root and the recent messages with it.
  In a company room your tag of the new seat tells it at once only when both seats
  are on the room's roster and the new one is in its `mention_wake`; else it wakes
  nobody.
- To give the thread back, the new seat runs the same command with `--to` the old
  one. The thread's untagged lines then wake the old seat alone; the readers from
  before the first hand-over do not come back.
- A hand-over has no end date and outlives a restart of the adapter. Only the
  next hand-over of the thread takes its place.
- A line that was already on its way to the old seat still arrives there.
- When the new seat cannot get a line, the line goes to the thread's usual readers
  instead. In a company room that is so when the seat left the room, when its
  session is no longer bound for the room, or when Slack does not say whether a
  seat the roster lacks is still there. In another channel it is so when gc has no
  session of that name or does not answer, or when the session of that name
  neither posted in the thread nor is bound to the channel.
- Only people's lines are handed over. What an app posts in the thread goes the
  way it went before.

## In a channel that is no company room

- gc wakes everybody bound to such a channel with each line that the adapter gives
  it. So the adapter gives gc no copy of a handed-over line. Those lines are not in
  gc's transcript and not in `gc slack status`, and acknowledged delivery does not
  cover them. Slack has them all.
- A line with a tag or a handle goes the way it went before the hand-over, gc's copy
  included.
- When gc goes down while the adapter gives the new session a line, the adapter
  tries again for a day at most. After five minutes the message in Slack gets the
  warning sign. A restart of the adapter ends those tries.
- In a group message that a seat's own app is in, an untagged line wakes nobody,
  and a hand-over does not change that.

## Refusals

Nothing is changed, and the command says why. In a company room that is when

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

In another channel it is when

- the calling session or the new one neither posted in the thread nor is bound to
  the channel (`gc slack bind-room`);
- this city's gc has no such session, or does not answer;
- another session has the thread: then that one has to hand it over. Once it has
  ended or lost its binding, any session that posted in the thread or is bound to
  the channel can;
- Slack does not show the message of `--thread-ts`.

## Connection

In a supervised city the command uses the private Slack service through
`GC_API_SOCKET` or `GC_API_BASE_URL`. Explicit `GC_SERVICE_SOCKET` and
`LISTEN_INTERNAL` overrides take precedence, in that order. Standalone
adapters default to `127.0.0.1:8766`.

Routes to: scripts/slack_company_admin.py hand-over-thread
