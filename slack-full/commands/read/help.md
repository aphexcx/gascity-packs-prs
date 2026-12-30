# gc slack read

Read Slack channel or thread history directly from the Slack Web API
(`conversations.history` / `conversations.replies`) using the pack's
bot token. No claude.ai MCP, no adapter process in the path — reads
work whenever slack.com and the adapter env file are reachable, which
is what makes mayors outage-proof for history recovery. A read with
`--as` is the exception: it goes through the adapter (below).

## Usage

```
gc slack read --conversation-id Cxxx [--limit N] [--oldest ts] [--newest ts]
gc slack read --conversation-id Cxxx --thread-ts 1234.5678 [...]
gc slack read --as SEAT --conversation-id Dxxx [...]
```

## Modes

- **Channel history** (default): latest messages of the conversation,
  printed oldest → newest. `--limit` keeps the *newest* N of the
  window — the "what did I miss?" case.
- **Thread** (`--thread-ts`): the thread rooted at that parent ts,
  oldest-first, parent included. `--thread-ts` must be the PARENT
  message's ts (shown in the `↳ N replies` hint of channel output).

## Flags

- `--conversation-id Cxxx` — channel (Cxxx), private group (Gxxx), or
  DM (Dxxx) id. Required.
- `--as SEAT` — read with that seat's own Slack app instead of the
  company's (below).
- `--thread-ts TS` — read a thread instead of channel history.
- `--limit N` — max messages, paginating under the hood. Default: 50.
- `--oldest TS` / `--newest TS` — bound the window by Slack ts.
- `--download` — spool attachments to the CLI's own namespace at
  `$INBOUND_FILE_STORE/<channel>/<ts>-<name>` (store root defaults to
  `/tmp/gc-slack-adapter/inbound`); output shows the local paths.
  The adapter writes to `<channel>.adapter/<ts>-<file-index>-<name>`
  under the same store root.
- `--download-dir PATH` — override the store root.
- `--no-names` — skip `users.info` author resolution (faster).
- `--json` — machine-readable output.

## Reading with a seat's own app

The company's app sees neither the direct messages to a seat's own app nor a
room that only that app is in. `--as SEAT` reads them with that app. SEAT is
the agent's name in the company directory. The other flags and the output are
the same, except that `--download` is refused.

- **Who may.** A seat may read with its own app. The mayor (the session gc
  knows as `mayor`) may read with any seat's. Everybody else is refused in one
  line, also a session that only posts with the app
  (`gc slack bind-company-agent --posts-only`).
- **Who decides.** The adapter does, at every call. It asks gc for the record
  of the session in `$GC_SESSION_ID` and compares that record's instance token
  with `$GC_INSTANCE_TOKEN`, which gc sets when it starts a session. Another
  session's id alone does not pass. While gc does not answer, nobody reads.
- **The token.** The adapter calls Slack with the token of the seat's app and
  hands back Slack's answer. The command never holds that token.
- **Reading only.** The adapter calls `conversations.history`,
  `conversations.replies` and `users.info`, and nothing else. No message is
  marked as read. Author names come from the company's app.
- **Scopes.** The pack's manifest gives a seat's app `im:history` and
  `mpim:history`. To read a room it also needs `channels:history` or
  `groups:history`.

## Requirements & failure modes

- Bot token comes from `~/.config/gc-slack-adapter/env` (or
  `$GC_SLACK_ADAPTER_ENV`); scopes `channels:history`,
  `groups:history`, `im:history`, `mpim:history` cover the read,
  `users:read` the author names, `files:read` the downloads.
- The bot must be **in the conversation**: Slack answers
  `not_in_channel` otherwise and the command tells you to invite it.
- Rate limits (HTTP 429) are retried honoring `Retry-After`.
- Cut response bodies are retried with smaller pages; if the cut persists,
  the command exits non-zero with a one-line reason — try `--limit 20` as a
  manual fallback or read from another network.

## No `gc slack search`

Slack's `search.messages` API only accepts a **user** token carrying
`search:read` — a bot token cannot search, period. This pack stays
bot-token-only by policy (the bot must never act as a person), so there is
deliberately no search verb. Recover history by reading the channels
you know (`gc slack read --conversation-id ...`), bounding with
`--oldest`/`--newest` as needed.

## Examples

```bash
# Catch up on the last 20 messages of a rig channel:
gc slack read --conversation-id C0EXAMPLE1 --limit 20

# Recover a verdict thread lost during an MCP outage:
gc slack read --conversation-id C0EXAMPLE1 --thread-ts 1754323330.000100

# Everything since a known ts, with attachments spooled locally:
gc slack read --conversation-id C0EXAMPLE1 --oldest 1754300000.000000 --download

# As the seat "desk": the direct messages to its own app:
gc slack read --as desk --conversation-id D0EXAMPLE1 --limit 20

# Feed a script:
gc slack read --conversation-id C0EXAMPLE1 --limit 200 --json | jq '.messages[].text'
```
