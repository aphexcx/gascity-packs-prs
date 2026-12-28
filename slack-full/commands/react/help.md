# gc slack react

Add an emoji reaction to a Slack message — typically the latest
inbound message routed to the current session, used as a "got it,
working on a reply" receipt for human posters.

## Usage

```
gc slack react [--emoji NAME] [--session SID]
gc slack react --conversation-id Cxxx --message-id 1234.5678 [--emoji NAME]
```

## Default mode

With no arguments, the command:

1. Resolves the current session id from `GC_SESSION_ID`.
2. Queries `gc /v0/city/<city>/extmsg/transcript` for the latest
   inbound message routed to that session.
3. POSTs to the local Slack adapter `/react` with the message's
   conversation id + ts and the chosen emoji.
4. The adapter calls Slack `reactions.add`, on the seat's own app when the
   session is a seat and its app is in the channel, else on the switchboard's.

The command names no room, so it acts only when one room alone can be meant.
When lines of more than one room or direct message reached this session, or were
tried, in the last 30 minutes, nothing is sent: the command names the rooms, with
the flags to add for each. (After a longer quiet it looks at the half hour before
the last line.)

## Explicit mode

If you already know the channel id and message ts, pass them
directly. Both flags must be set together.

## Flags

- `--emoji NAME` — emoji name, with or without colons. Default: `eyes`.
- `--session SID` — override the session id (otherwise auto-resolved).
- `--conversation-id Cxxx` — explicit channel id (requires `--message-id`).
- `--message-id 1234.5678` — explicit message ts (requires `--conversation-id`).
- `--current` — explicit "use the latest inbound" mode (the default).

## Failure modes

- The session is a seat whose own bot token is missing → exit 1, nothing sent.
- Lines of more than one room lately → exit 1, nothing sent; the message has
  the explicit flags for each.
- No recent inbound for this session → exit 1, message tells you to
  pass explicit flags.
- Slack `channel_not_found`/`message_not_found` → receipt
  `delivered=false`, `failure_kind=not_found`.
- Slack `already_reacted` → benign, treated as success.

## Examples

```bash
# After a system-reminder in a rig channel:
gc slack react --emoji eyes

# Acknowledge with a different emoji:
gc slack react --emoji thinking_face

# React to a specific message (e.g. from a debug script):
gc slack react --conversation-id C0EXAMPLE1 \
               --message-id 1733184537.123456 \
               --emoji white_check_mark
```
