# slack-full (v0.0.1 preview — scaffold)

## Arrival reactions and stopwatch

`ACK_REACTION` is empty (off) by default. Set it to `jev` to send only the
message's text to TypeSafe, cut to 1,000 Unicode characters after Slack's secret redaction,
using `JEV_API_KEY`; no sender, room, IDs or attachment bytes are sent. Jev
chooses from the arrival rows of `reactions.json`; absent credentials, unusable
catalogs, timeouts and unusable answers use the fixed eyes reaction.

A fixed arrival row's `slack_name` also works in every adapter. Claim rows,
`auto`, `model`, and unknown names are rejected at startup. With an unusable
catalog, only `jev` and `eyes` are available. `ACK_SCOPE=addressed` is the
default; `all` includes delivered room messages. Own messages, bots, mutations,
reactions, keeper events, replays, duplicates, and messages over 60 seconds old
are excluded. A durable attempt marker prevents a second acknowledgement after
a restart, even if a channel response was lost; markers older than a day are
removed at start and once a day. Acknowledgements are never removed.
`ACK_SCOPE` is read only when `ACK_REACTION` is set; unset, any value starts as
before this feature.

The adapter env file overrides inherited values; otherwise `JEV_API_KEY` comes
from the process environment. Key changes require an adapter restart. Status
reveals only whether a key is set. `JEV_API_BASE_URL` defaults to
`https://api.typesafe.ai` and requires HTTPS (local HTTP is allowed for tests);
`JEV_MODEL` defaults to `jev-latest`. There are at most four concurrent choices,
each with a budget of 1,500 milliseconds from first sight. Delivery to gc runs
independently of choices and channel requests. The reaction request target is
two seconds from first sight; channel confirmation can take longer.

Slack rejects an acknowledgement that overlaps `BUSY_REACTION`, and rejects enabling both `ACK_REACTION` and `SLACK_COMPANY_VISIBLE_ACKS`. The busy reaction has its own rules, below. There is no local reaction pace; a channel refusal is not retried by the arrival path.

Slack words times use Slack post timestamps, including file-share timestamps. With `ACK_REACTION` unset the stopwatch makes no Slack call of its own, so an upload whose answer carries no shares gets no words line. Existing session acts and authenticated company self-echo receipts feed the stopwatch; no second session observer is added. Standalone state defaults to the city's `.gc/slack` directory, or `/tmp/gc-slack-adapter` without a city.

The stopwatch runs even with acknowledgement off. It writes monthly UTC
`stopwatch-YYYY-MM.jsonl` files with mode 0600, containing coordinates and
timestamps only. Inbound lines include the first 12 SHA-256 hex characters of
the running binary, or `unknown` with one warning when it cannot be read; the
adapter starts either way.
Reaction lines record the first confirmation, actor and adapter choice method;
words lines record posts. An unwritable journal warns once and delivery continues.
Lines are written by one background writer with a queue of 1,024 lines, so no
delivery or post waits on a disk flush; a full queue drops the line with that
one warning, never a message.
The adapter never deletes these files. `GC_SERVICE_STATE_ROOT` overrides the
timing directory for every adapter.

Run `gc slack stopwatch` with the pack's installed alias. It requires Python 3.11+
and needs no running adapter.
With city context it discovers the service's state directory when present.
`--state-dir DIRECTORY` selects a custom directory; `--since TIME` and
`--until TIME` filter inbound channel timestamps inclusively; `--json` prints
the same numbers as JSON. Each release reports count, nearest-rank median and
p90 seconds to the first reaction and first words, plus messages older than an
hour without words. A reply answers all waiting messages in its conversation
and thread; torn journal lines are skipped.

A Slack provider extension for Gas City. Modeled directly on the
upstream `discord` pack
(https://github.com/gastownhall/gascity-packs/tree/main/discord) so
the same primitives can be ported one at a time.

This pack lives at `slack-full/` in the
[`gastownhall/gascity-packs`](https://github.com/gastownhall/gascity-packs)
catalog. A city opts in by importing it from that repository (see
"Install" below).

## The hourglass on a message (`BUSY_REACTION`)

A message for the assistant, by a handle or by a mention of the bot, gets the
`BUSY_REACTION` emoji (default `hourglass`) when gc has it. The answer takes it
off again. Set `BUSY_REACTION=` (empty) to have no such reaction.

- An answer at the top of the channel takes it off every older message in that
  channel.
- An answer in a thread takes it off the messages of that thread, and off the
  older messages that the same person wrote at the top of the channel for the
  same assistant. It stays on a message that came later, on one of another
  person or for another assistant, and on one inside another thread.
- Without an answer it goes after 30 minutes, when the next message or answer
  passes through the adapter.
- A restart of the adapter forgets which messages wear it. An answer in a thread
  then takes it off the message that the answer names, the first one of the
  thread as a rule. It stays on the other messages from before the restart, and
  on that one too when a later message in its thread got an hourglass since.
  One that a session put on a message itself stays. With
  `SLACK_INGESTION_OBSERVER_DISABLED=1` the adapter cannot tell the two apart, and
  takes none off after a restart.
- A handle and a mention of the bot count as two assistants, also when the same
  session answers both. Two bot apps in one room count as two as well: it goes by
  which of them the message mentions, and one that mentions both is for both.

## Tiering

`slack-full` is **Tier 3** of the Slack pack family — workspace-grade
orchestration. It is the original, full-surface pack; the two smaller
tiers were later extracted from it for cities that need less.

- **[slack-mini](../slack-mini)** (Tier 1) — single-file adapter, one
  outbound verb (`gc slack-mini post-message`), `app_mention` → mayor.
  No channel bindings, no state. Reach for it when you only need the
  mayor to speak into one channel.
- **[slack-channel](../slack-channel)** (Tier 2) — the "team channel ↔
  session graph" middle tier: channel bindings, per-session identities,
  handle aliases, reactions, threaded replies. No multi-rig routing,
  slash commands, peer fanout, or launcher mode.
- **slack-full** (Tier 3, this pack) — workspace-grade orchestration:
  multi-rig routing, slash commands + interactions, peer fanout,
  launcher mode, bidirectional file attachments, and per-session
  identity overrides.

### Choosing a tier

- Need the mayor to post status into a single channel and nothing
  else? → **slack-mini**.
- Need a handful of named sessions sharing one or more channels with
  distinct identities, but no slash commands or cross-rig routing? →
  **slack-channel**.
- Need slash commands, interactive modals/buttons, peer fanout across a
  room, launcher-mode session spawning, or multi-rig channel routing? →
  **slack-full** (this pack).

See the [Slack pack tiering design memo](../docs/design/slack-pack-tiering.md)
for the full rationale.

> **Scope: not yet at parity with the discord pack.** The discord pack
> ships ~350K LOC of provider-agnostic Python state-machine logic.
> Slack pack is a feature-by-feature port; today's surface is enough
> to run a multi-session oversight loop end-to-end (DMs + rooms +
> peer fanout + identity overrides + bidirectional file
> attachments), but several discord-pack features are still missing
> (see "Not yet implemented" below). If you need parity today, use
> the discord pack.

## Inbound secret redaction

Inbound message text (including nested Block Kit content, fetched thread
context, resolved display names, slash commands, action values, and modal inputs) is redacted before
adapter receipts/spools/dead letters and before gc
receives it for its events journal or mail. Matches become
`[REDACTED:<kind>:...<last-four>]`; the original text is not retained in those
records. The shared rules in `adapter/redact/patterns.json` cover provider keys
(`sk-`, `sk-ant-`, Slack `xoxb-`/`xoxp-`/`xapp-`, GitHub, AWS `AKIA`, Google
`AIza`), Bearer tokens, JWT-shaped strings, 32+ hex and 40+ base64/base64url
runs. The base64 rule requires at least five distinct characters (excluding
padding) and ignores digit-only runs. Specific rules still apply, including
the 32+ hex rule, so long numeric identifiers can still redact as hex.
Canonical Slack permalink paths and HTTPS `x.com` paths/queries are exempt
from the base64 rule through its shared allowlist. An overlapping match from
another rule, such as a JWT or Slack token, disables that URL exception.
The `x.com` exception requires an ASCII HTTPS scheme and exact host. It starts
only at the beginning of text, after ASCII whitespace, or after Slack's `<`
link bracket. Its span uses printable ASCII URL characters; Unicode, controls,
quotes, parentheses, brackets, braces, backslashes, backticks, carets and `|`
end it. Lookalike hosts, userinfo, and nested URLs in another URL are not
exempt. Neither Markdown parentheses nor the Slack label separator `|` grants
an exception, including a repeated URL directly after `|`. Slack webhook
URLs, generic keys in Slack permalink queries, and slash-containing keys
outside exempt URLs still redact. Other hosts have no URL exception.
Protocol routing IDs and attachment download URLs stay
intact; attachment bytes and outbound posts are outside this text filter.

`scripts/slack_tail.py` imports `slack_redact.redact_text` from this pack and
redacts before its 420-character display limit (including errors before their
limit). It preserves the mayor helper's ALLOW/WITHHOLD/TOKENS behavior. With
ALLOW or WITHHOLD set, set `ME_ID` to your bot's Slack user id too: the script
knows no id of its own and stops without it. `ME_HANDLE`, the bot's name as
people type it (`@example-bot`), is optional: a hidden message that holds it as
text then counts as a mention too. Install that script as the implementation
behind `.gc/184th-slack-tail.py`, with the pack's scripts on `sys.path`; keep
`slack_redact.py` and `adapter/redact/patterns.json` together in the installed
pack. Missing rules fail closed at import/startup. Pending company receipts,
including mention-only replay, also scrub old text and frozen context before
delivery; receipt updates sanitize that context. Old shutdown spools are
scrubbed before reminder clipping. Restored held replay text is scrubbed on
state load before it can be saved or logged on expiry. Historical receipt body
sidecars and existing journal records are not rewritten. Redacted attachment
names include a file identity/index so matching suffixes cannot overwrite
another attachment. Generated local file paths remain usable after attachment
rejection and spool replay; their provenance stays in adapter state.

## Never silent (opt-in)

Set `NEVER_SILENT=on` to enable notices for newly admitted human messages addressed to the mayor. It is off by default. Edits, deletions, reactions, bots and recovery traffic do not start notices. A busy mayor is never reported just for taking time to reply.

Company rooms and agent DMs use their frozen local mayor target: the directory agent named `mayor`, or an identity bound to the local `mayor` session. Other agents and other cities do not use this city's mayor health. Notices use that target's bot token. Confirmed company replies and recovered published intents count as session activity; admission acknowledgments and notices do not.

The adapter knows `not_delivered` when it stops trying, or observes three continuous minutes of definite delivery failures or connection/dial errors, city-not-found responses or server errors. A successful HTTP response saying pending resets the failure wait. An uncertain stopped delivery raises operator mail immediately but waits three minutes without a session reply or reaction before telling the owner.

A line the adapter holds and re-posts is not a stop, and gc's held answer does not start the three-minute wait. A dead letter stays stopped until gc accepts a replay; the adapter's separate held notice after one minute counts as no session act.

The other causes are `no_seat`, `seat_at_cap` and `session_down`. They require delivery (including a concluded pending receipt with every member's whole message pasted), three minutes without words or a reaction from the addressed session, and fresh health evidence. A reaction from the session counts even when the adapter's acknowledgement placed the same one first; the acknowledgement alone never does. Set `MAYOR_HEALTH_FILE` to override `<city>/.gc/mayor-health.json`. The JSON contains `state` (ok, no_seat, seat_at_cap or session_down), RFC 3339 `since` and `checked_at`, and optional RFC 3339 `resets_at`. Missing, malformed, unrecognized or more than five-minute-old health reads unknown.

Nothing in these packs writes that file yet. Its writer must run independently of gc's supervisor so evidence remains fresh when the supervisor fails. It must never call an asleep, drained or suspended session down: gc wakes those sessions for incoming messages. Until a writer exists, only not_delivered can fire.

The owner receives one of these exact lines in the same conversation and thread, with the usual reply identity:

- not_delivered or session_down: "I can't read your message right now. The team that runs me has been told, and I'll answer as soon as I'm back."
- no_seat: "I can't answer yet because no Claude account is signed in for me. The team that runs me has been told."
- seat_at_cap: "I've reached my usage limit for now and can't answer until it resets. The team that runs me has been told."

A durable reservation permits at most one attempt per conversation in six hours. A refused post is logged once, and restart never repeats that attempt. There are no reminders or recovery messages to owners. Notices do not count as session replies. The local mayor also learns which fixed line was posted.

Set `NEVER_SILENT_OPERATOR_CONTEXT` to the operator city's gc context. `NEVER_SILENT_OPERATOR_AGENT` defaults to mayor; `GC_BIN` defaults to gc. Without a context the adapter logs once when an outage starts and sends no remote mail. Each adapter/cause outage gets a start mail and a cleared mail, with durable sent marks and failed-send retries at most once a minute for 24 hours. Remote gc accepts `--dedup` but the pinned implementation does not forward it; the adapter's durable sent mark provides the guard.

Operator mail contains only city, adapter, cause, times, aggregate counts and age, owner-notice counts, relevant health state/check time and a status command. It contains no customer text, name, address or conversation coordinates. Local state retains the coordinates needed to reply; those never leave the city in operator mail.

`gc slack status` and its `--json` output include enabled state, health and its age or unknown reason, open outages with aggregate counts and sent marks, and the number of owner lines posted in seven days.

## Status

Slack reminders support opt-in progressive disclosure with
`SLACK_INJECTION_MODE=minimal` (`full` remains the default). Minimal reminders
retain message and reply coordinates, sender, text, a short thread anchor and
one on-demand read pointer; previous thread text is read on demand. Allowlisted
peer posts arrive independently and wake the session in both modes, using the
same reminder shape as human posts. New text stays whole; failed forwards
remain queued with an explicit deferred count. Full context quotes every
author under one budget rule. Channel and thread reads return every author
and keep the newest N messages (default 50). The old `wake` and
`immediate_channels` keys still parse but no longer limit peer delivery.
Before re-pinning, populate the peer registry as described in the
[peer-parity upgrade note](CHANGELOG.md#upgrade). An oversized recovery head
rides whole on the next delivery; context fits newest-first with a counted
remainder and a 1,200-byte floor when the protected message exhausts its budget.
Before enabling it, add the reply and context-reading contracts to
every receiving agent's prompt. The setting takes effect at the next adapter
start; invalid values fail startup. A text-free inbound journal records forward
metadata and gc receipts, with seven-day retention by default. See
[configuration and the operator step](adapter/SETUP.md#optional--inbound-token-efficiency-gp-729-gp-9e7)
and the [measurement and synthesis](docs/injection-progressive-disclosure-20261025.md).


Implemented:

- [x] `gc slack bind-dm` — bind a Slack DM channel to one named session
- [x] `gc slack bind-room` — bind a room to multiple sessions; requires
      exactly one of `--binding-owner SESSION` / `--group-only` to
      declare the room's binding shape; further flags
      `--enable-peer-fanout`, `--allow-untargeted-publication`,
      `--max-peer-triggered-publishes`, `--max-total-peer-deliveries`,
      `--default-handle`, `--handle HANDLE=SESSION` (creates a
      launcher-mode group + participants under the hood);
      `--mentions-only` binds the sessions in mention-only mode instead
      (adapter-side lane, not gc participants — see "Mention-only
      rooms" below)
- [x] `gc slack reply-current` — reply to the latest Slack event in the
      current session, by default through gc's `/extmsg/outbound` so
      transcript recording + peer fanout fire (`--via adapter` keeps the
      old direct-to-adapter path for diagnostics). A thread-reply
      inbound is answered in its thread by default (`--no-thread`
      forces a channel-level post)
- [x] `gc slack publish` — publish to a session's saved binding (target
      session required, no event-scan fallback — fail-fast when the
      session has no active binding)
- [x] `gc slack publish-to-channel` — publish to an arbitrary channel
      ID (no session binding required; useful for one-shot ops posts)
- [x] `gc slack status` — read-only diagnostics (adapters, bindings,
      recent traffic). `--session SID` for one-session detail,
      `--since 5m` for a time window (default `168h`; `--since ''`
      reads the full history), `--json` for scripting. Exits 0
      when every section was read, 2 when any section could not be;
      an unreadable section is marked `(UNREADABLE: <reason>)` rather
      than being shown as empty, and the readable sections still print.
- [x] `gc slack read` — native channel + thread history reads
      (`conversations.history` / `conversations.replies`) straight off
      the Slack Web API with the pack's bot token, no claude.ai MCP and
      no adapter process in the path. `--thread-ts` for threads,
      `--limit`/`--oldest`/`--newest` for windows, `--download` to
      spool attachments into the `$INBOUND_FILE_STORE` layout,
      `--json` for scripting. The bot must be a member of the
      conversation (`not_in_channel` maps to an invite-the-bot error).
      There is deliberately NO `gc slack search`: Slack's
      `search.messages` accepts only a user token with `search:read`,
      and this pack stays bot-token-only — the app must never act as a
      human user. Read known channels with `--oldest`/`--newest`
      windows instead.
- [x] `gc slack react` — add an emoji reaction to a Slack message
- [x] `gc slack identity` — register/unregister a per-session
      `chat:write.customize` identity (display name + icon) so each
      bound session posts under its own persona; a person's line that
      has the name reaches the seat ("A line that names a seat")
- [x] `gc slack handle-alias` — register/unregister a cross-channel
      `@handle` → session-id alias used by the address-by-handle
      protocol
- [x] `gc slack seat-copies` — list the copies of lines that are owed to the
      seats a person named, or that were set aside, and end one
- [x] `gc slack upload` — bidirectional file attachments
      (`/publish-file` outbound + auto-download of inbound files into
      `$INBOUND_FILE_STORE/<channel>.adapter/<ts>-<file-index>-<filename>`
      or `$INBOUND_FILE_STORE/<channel>.adapter/<ts>-<file-index>-<file-id>-<filename>`
      for a redacted filename, scrubbed by an in-process retention janitor)
- [x] `template-fragments/slack-v0.template.md` — composable prompt
      fragment for any agent in a slack-bound session; every company seat
      composes it (see Company seats compose slack-v0)
- [x] Pack-owned intake service (`[[service]]` proxy_process). Phase A:
      adapter is the same Go binary, but gc supervises it via UDS for
      `/publish` while the public Slack webhook still terminates at
      adapter TCP `:8775` (Funnel unchanged). See "Adapter as a
      proxy_process service" below for the cutover.

Slash-command / launcher / projection surface (operator CLI verbs):

- [x] `gc slack import-app` — register a Slack app manifest with the gc
      city ([`manifest/README.md`](./manifest/README.md#importing-into-gc-gc-slack-import-app))
- [x] `gc slack map-channel` — bind a Slack channel to a session;
      backs the adapter's `/slack/interactions` slash-command
      dispatcher. (Note: the legacy `--rig` flag on this verb is
      deprecated as of gc-cby.25; use `gc slack map-rig` for
      rig→channel bindings. The flag still works for back-compat
      and emits a stderr deprecation warning.)
- [x] `gc slack map-rig` — bind a rig to a set of channels as the
      fall-through default for slash-command resolution. Per-channel
      `map-channel --session` bindings override rig defaults; channel
      mapping wins. Cross-store conflict detection refuses contradictory
      writes in either direction. `--remove` drops the entire rig
      record; `--remove-channels c1,c2` drops just the listed channels
      (the record itself is deleted if the set becomes empty). Both
      removal paths are idempotent.
- [x] `gc slack sync-commands` — register/refresh the city's slash
      commands against the Slack app (read by the adapter's
      `/slack/interactions` dispatcher).
- [x] `gc slack sync-subteam-aliases` — reconcile
      `<city>/.gc/slack/subteam-aliases.json` (the Slack User Group
      ("subteam") id → gc handle map) with the workspace's live User
      Groups via Slack `usergroups.list`. Like `sync-commands`, it diffs
      live against on-disk and supports `--dry-run` and
      `--output text|json`; unlike it, the write is a non-destructive
      MERGE — existing entries are preserved, handles are refreshed where
      the live name differs, new User Groups are added, and entries with
      no matching live group are kept and reported as "local-only" rather
      than dropped. The bot token (`--token` / `$SLACK_BOT_TOKEN`) must
      carry the `usergroups:read` scope; without it the verb reports a
      readable `missing_scope` error and writes nothing. After a write it
      prints the same SIGHUP reminder as the other registry-writing verbs.
- [x] `gc slack post-message` — post (or `--update <ts>`) a Block Kit
      message to a channel via `chat.postMessage`/`chat.update`. The
      one-shot verb is shipped; automatic workflow-status projection
      from gc events is not yet wired.
- [x] `gc slack retry-peer-fanout` (walks `extmsg.peer_fanout_failed`
      events, dedupes against successful `extmsg.peer_fanout_retried`
      events, re-issues each notification via the gc retry endpoint with
      a small cooldown between attempts)

Not yet implemented (planned):

- [ ] `gc slack enable-room-launch` — the CLI verb writes the
      `(workspace_id, channel_id) → pool_template` mapping today, but the
      adapter-side `@@<handle>` thread-scoped session spawn is still a
      stub: an `@@<handle>` post in an enabled channel currently gets an
      ephemeral "launcher not yet available" reply rather than spawning a
      session (tracked under the gc-cby epic).

The adapter exposes `POST /slack/interactions` (HMAC-verified) for
slash-command, `block_actions`, and `view_submission` dispatch.

`block_actions` (button clicks, select-menu finalizations, datepickers,
etc.) routes through the same channel-binding flow as slash commands:
the action's originating channel (`payload.channel.id` falling back to
`payload.container.channel_id`) must be bound via `gc slack
map-channel` (session target) or `gc slack map-rig` (rig target — the
rig branch is recorded but routing is deferred to gc-cby.18).

`view_submission` (modal submits) carries no channel context, so the
modal opener MUST set `view.private_metadata` to the JSON string
`{"session_id":"<gc-session-id>"}` when calling `views.open`/`views.push`.
On submit, the adapter strict-decodes that field (extra keys rejected,
session_id length-capped) and posts a system-reminder to that session
describing the `callback_id` plus `view.state.values`. Any decode
failure responds `{"response_action":"clear"}` so Slack closes the
modal stack and the user knows the submit did not process.

The adapter's workspace gate (`SLACK_WORKSPACE_ID` / `cfg.accountID`)
applies on both branches — `payload.team.id` must match. `response_url`
(valid ~30 minutes / 5 uses on `block_actions`) is forwarded to the
agent in the system-reminder; persistent storage of `response_url` for
later use is out of scope.

Other Slack interaction types (`shortcut`, `message_action`,
`view_closed`, `block_suggestion`) return an ephemeral "unsupported
interaction type" reply — they need separate routing logic and are
tracked under the gc-cby epic.

## Binaries

This pack ships **two** Go binaries, each with its own `go.mod` so
either can travel intact when the pack is mirrored upstream:

- **Adapter** — `slack-full/adapter/gc-slack-adapter`,
  built from `adapter/main.go`. The public-facing webhook receiver
  (Slack → `:8775` over Tailscale Funnel) and outbound publisher
  (`/publish` over the controller-managed UDS). Long-running; gc
  supervises it via the `[[service]]` block in `pack.toml`.

- **Operator CLI** — `slack-full/cli/gc-slack-cli`, built
  from `cli/main.go` + `cli/cmd/`. Backs the `gc slack <cmd>` verb
  surface (import-app, map-channel, map-rig, sync-commands,
  sync-subteam-aliases, enable-room-launch, post-message). One-shot per invocation; not
  supervised. The pack's `commands/<cmd>.sh` wrappers exec it at
  `$GC_PACK_DIR/cli/gc-slack-cli` so operator command-line ergonomics
  stay identical to the pre-relocation gc-binary verbs.

Build commands and CI for both binaries are documented in
[CONTRIBUTING.md](./CONTRIBUTING.md#build-flow).

The six CLI wrappers use `commands/_cli.sh` to build a missing CLI or replace
a legacy shell wrapper. Builds use a unique temporary file beside the CLI
and rename it into place only after success; a failed build leaves the old
wrapper intact. To build the CLI manually, including over a legacy wrapper:

```sh
(
  cd slack-full/cli &&
  tmp=$(mktemp .gc-slack-cli.build.XXXXXX) &&
  trap 'rm -f "$tmp"' 0 &&
  go build -o "$tmp" . &&
  mv -f "$tmp" gc-slack-cli
)
```

## Architecture (current)

The Go adapter at `slack-full/adapter/gc-slack-adapter`
(built from `adapter/main.go` colocated with this pack) is the
public-facing webhook receiver and outbound publisher. This
pack adds CLI surface around it: `bind-dm` writes to gc's
`/extmsg/bind` and to the pack's local config; `reply-current` reads
recent gc events to find the conversation, then POSTs to gc's
`/extmsg/outbound` (which calls the registered HTTP adapter's
`/publish` endpoint internally and emits `ExtMsgOutbound` so peer
fanout fires for bind-room sessions). `--via adapter` is available
for adapter-only diagnostics that bypass gc.

The adapter registers gc's short envelope (`envelope_format: "short"`: the
header `Slack <channel>:` and the line `ts=<ts> (thread=<root>)`, the same
fields as `New message in shared conversation slack/<channel>:` and
`Message id: <ts> (in thread <root>)`) and this static reply instruction for
every inbound:

```text
Reply: gc slack reply-current --conversation-id {conversation_id} --reply-to {thread_ts} --body-file <file>
```

A gc that predates `envelope_format` keeps its long labels; one that predates
`reply_instructions` prints its own line.
This relies on gc's `renderExtmsgReplyInstructions` placeholder contract:
`{thread_ts}` is the inbound's thread root, falling back to `{message_ts}`
(the message's own timestamp) for a top-level post. The same command thus
replies at an existing thread's root or starts a thread under a top-level
message. The slack-v0 fragment explains `--reply-to <ts>` and `--no-thread`,
the explicit top-level override.

`SLACK_REPLY_INSTRUCTIONS=compact` registers `reply-to {thread_ts}` instead,
with the command in the slack-v0 fragment and once per channel per adapter
run in the reminder. The adapter learns each session a channel reminder
reaches from gc's delivery receipt and checks its agent's prompt once per run
(`gc prime <agent> --strict`) for the fragment's command. An agent without it
is logged, and when the compact line is registered the adapter registers the
whole line again for the rest of the run. `gc slack status` and
`gc slack status --reply-check` (the pack's doctor check) list every agent
checked; company seats are checked from their bindings and listed by
`gc slack company-status` too.
Coalesced headers also use `--reply-to` with the newest member's thread root
or own timestamp; older members follow the same root-or-own-timestamp rule.

When a live company turn is present, an explicit `--conversation-id`,
`--reply-to`, or `--turn-ts` cannot silently redirect to its channel or root.
A target outside that company turn is honored through ordinary resolution
only when this session has an active gc binding to the target conversation
(or a mention-only route through the adapter). All active bindings are checked,
not just the newest. Without a binding, or when the binding check fails, the
command refuses before posting and names both the requested and company targets.
This check also applies to `--via adapter`. A thread-only override resolves its
conversation using the usual inbound/binding lookup. Matching explicit company
channel/root selectors retain the company route and acting agent's token;
`--turn-ts` uses ordinary transcript resolution or refuses. Implicit replies
retain the existing company/mention-only newest-turn selection.

WeCom does not render this Slack Reply line: `wecom/adapter/src/inbound.js`
provides a separate `gc wecom publish --chat … --text-file …` how-to, and
`wecom/adapter/src/index.js` registers its matching WeCom Reply template.

```
                   ┌──── public ────┐
Slack  ──HMAC──▶  Go adapter :8775  ──▶ gc /extmsg/inbound
                  Go adapter :8766  ◀── gc /extmsg/outbound  ◀── gc slack reply-current
                                    ◀── (--via adapter) ─────── gc slack reply-current
                   └────────────────┘
```

The `:8775` public port above is the reference Funnel-fronted
deployment (`LISTEN_PUBLIC=:8775`, with a Tailscale Funnel rule
`:443 → :8775`). The bare adapter default is `:8765` — see the
`LISTEN_PUBLIC` row in "Adapter env contract" below.

The adapter's `/publish` endpoint **requires session attribution**: every
request must carry a `session_id` (or, for older gc binaries, the legacy
`metadata.source_session_id`). A request with neither is rejected with HTTP
400 and nothing is posted to Slack:

```json
{"error": "publish requires session attribution: provide session_id or metadata.source_session_id"}
```

This fails closed against identity-less channel-root posts under the default
bot identity. System/bot status notifications that intentionally post as the bot
go through `gc slack post-message` (direct to Slack `chat.postMessage`),
which bypasses `/publish` entirely and is unaffected by this guard.

When a `/publish` or `/publish-file` session resolves to a seat (matched via
`dm_bindings.json` or `company_bindings.json` to a loaded directory agent
with a loadable bot token), the adapter posts or uploads through that seat's
own Slack app with no name or icon override; if Slack refuses with `ok: false`
(such as `not_in_channel`, `channel_not_found`, or `missing_scope`), it falls
back once to the switchboard (mayor) app with the session's stored override,
while non-seats post on the switchboard as before and unknown transport or
decode outcomes never fall back. Receipts report `metadata.posted_as` (the
agent name or `switchboard`), `metadata.posted_app_id`, and on fallback
`metadata.own_app` with Slack's error word, and `publish-to-channel`,
`publish`, `reply-current`'s adapter road, and `upload` print one plain
fallback sentence on stderr without changing their exit code. A post carries a
session id and the bindings carry names, so the adapter asks gc and remembers
the answer. Once it is 5 minutes old, or when it had no alias, a post uses it
and asks again in the background, so a live session whose alias has changed
posts as before until gc's next answer. The first post waits 3 seconds; a
slower answer serves the next post, and this one goes out on the switchboard
app with `own_app=session_lookup_failed`. Untagged human
replies in a thread a seat started reach that seat in both company and
non-company rooms, with two limits: in a company room thread enrolment lasts
only as long as ingress receipts are kept (seven days), and a seat's post
that fell back to the switchboard enrols nobody (top-level file uploads also
write no thread row). A seat that already gets the room through gc, by a
binding to its session or to its agent, or as a group participant, gets the
reply that way alone. A session bound with `gc slack bind-company-agent
--posts-only` posts through the agent's app, and its threads do not wake it.

### Held inbound deliveries and dead-letter replay

An accepted channel, DM, peer-bot message or alias injection whose receipt does
not vouch for delivery becomes a durable **HOLD**, outside the normal coalescing
buffer. Fresh traffic continues. Recovery preserves Slack timestamp order per
target session, using the channel only when no session is known. Active holds
retry after five seconds when a `held` or `failed` receipt explicitly reports
zero bytes delivered overall and for every recipient. The quiet ladder for
other failures attempts at 20s, 1m20s, 3m20s, 8m20s and 18m20s, then makes a final attempt
at the default 30-minute bound. Longer bounds permit 15-minute intervals.
A vouch releases held lines for that session, at most once per line per minute.
A follower's due rung wakes its FIFO head; when that head settles, due followers
run in order in the same tick.
After an HTTP 2xx receipt says `held` and all its members and parsed counts agree
that nothing landed, the adapter records the time of the answer. With receipt
checking enabled, it offers the oldest eligible line again within 60 seconds.

| Variable | Default | Meaning |
| --- | --- | --- |
| `SLACK_INBOUND_HOLD_CEILING` | `15m` | Maximum interval between reposts. A room or direct line that gc did not take waits 30 seconds at most while a person's line waits in its queue. Alias copies keep the slow steps: gc does not recognize a repeated one |
| `SLACK_INBOUND_HOLD_BOUND` | `30m` | Hold bound, including a final send or receipt poll |
| `SLACK_INBOUND_HOLD_NOTICE` | `on` | `off/0/false/no` disable; `on/1/true/yes` or empty enable; trimmed and case-insensitive; other values fail startup |
| `SLACK_INBOUND_HOLD_NOTICE_ROOMS` | empty | Comma-separated conversation IDs allowed to receive hold notices alongside one-to-one DMs when room notices are enabled. |
| `SLACK_INBOUND_REPLAY_MAX_AGE` | `24h` | Positive duration limiting automatic and bare-command replay, counted from the time the line was written; `0` or `off` disables those paths |

**Late lines.** A copy that reaches a session more than three minutes after the
line was written says so before the line's text: `LATE COPY, not a new message.
It was written at <time>, more than 10 minutes ago. Check whether it still holds
before you act on it.` This holds for direct messages, alias copies, buffered
rooms (each line of a digest by itself), held or replayed lines and lines carried
to a session's next conversation, in both reminder forms. A copy for the
conversation behind one that was given the line already ends with `You may have
this already: look before you act on it.` instead. It says so before three minutes
too, and then begins with `This message was written at <time>.` The age is named in
steps (3, 10 and 30 minutes, then hours and days), so the text rarely changes
between two tries: gc finishes its own stuck paste only when the next post has the
same text. The mark does not count when the adapter looks for a copy in a session,
nor against the reminder budget: a late copy has as much room for context as the
copy before it, and is longer by its mark. Reactions carry no mark.

**Lines gc does not take.** When a post of buffered lines fails, the channel
tries again after its window, and the pause doubles up to five minutes. While a
person's line waits, it is 30 seconds at most. The second failure in a row is
mailed to the local mayor once for each run of failures, without a wake, with the
channel and the number of lines. At a restart these lines go to the spool file
and are delivered by the next start.

**A start** takes its port, and then the lock file beside the spool
(`inbound_spool.jsonl.lock`), before it reads any state. The adapter it replaces
gives its port back when it begins to shut down, and the lock only when its
process is gone, after its last lines are in the spool. For each of the two the
new one tries again every second for three minutes, and answers gc's health check
with `starting`. When one of them stays taken it exits with status 1. With the
spool switched off, or where the lock file cannot be made, it waits for the port
only.

The queue persists in `.gc/slack/inbound-holds/state.json`, retaining original
receipts, targets and deadlines across restart. Active holds poll pending
receipts every five seconds. Lines in one batch share a receipt check during
each recovery pass. Polls do not consume repost rungs. At the hold bound,
including on startup, the adapter checks a pending receipt one last time.
For a line gc queued for a session, the ingestion observer keeps watching
for proof for up to 30 minutes even if the hold bound ends sooner. With
a shorter bound, a failure after the last poll can go unreported until
that observation window ends. If the final journal write fails, the
adapter saves the conclusion and retries the write across restarts without
polling gc again. After settlement, repeated failures slow to one retry per
minute. A line that went straight into gc's queue does not delay an earlier
hold notice in the room.

When gc queues or delivers one room member's copy and reports a failed,
held or incomplete copy for another member, the adapter retries only the
missing copies through direct session messages. If two selectors name the
same session, a complete or queued copy takes precedence over a failed one.
A replacement session can receive a guaranteed message directly when its
predecessor received the paste but did not acknowledge it.

When nobody was queued, the observer sends an unseen alert after three
minutes without proof of a delivered copy. It keeps looking for late proof
without recording a dead letter. A queued copy, including a queued direct
retry, has a 30-minute window.

A gc that answers after 250 ms names only the sessions it has resolved so
far, without a byte count. The line therefore does not end with their proof.
The adapter first reads gc's conclusion, at once when the proof is there and
then every five seconds, and follows the line for every session that the
conclusion names. When gc no longer knows the receipt, or has not concluded at
the hold bound, the sessions known of the channel stand in. The adapter looks
for the line in the transcript of each one that gc did not speak for, or for
its answer in Slack, and sends it no second copy. Without proof the line is
reported for manual verification 40 minutes after gc's last word, or after the
end of the polls. When the journal has no finished delivery for the channel
either, the proof of the named sessions ends the line.

A line can be given up before gc's last word. It is then lost for every session
known of the channel, and a late proof of one does not close that for the
others. A session of the quick answer that a conclusion with a name in every
row leaves out was replaced or has left, and nobody looks for the line there
any more.

With `SLACK_ACKED_DELIVERY=on` the ledger reads no receipt again. When gc's
answer to a guaranteed line is `pending` without a byte count, the hold loop
takes the line over, for its target too. An older gc answers so when the
delivery takes more than 15 seconds. The ledger waits for the target's
acknowledgement. When the target restarts without having read the line, its new
incarnation gets it from the ledger, directly:

- at once, when gc's last word was that the target was given the line, and it
  restarted after that
- not at all, when the hold loop sent its own copy after the restart: that one
  is the new incarnation's
- three minutes after gc's last word, when the delivery began before the restart
  and ended after it, and the new incarnation has not shown the line; the
  operator then also gets the "not seen" mail
- after 30 minutes, when there is no last word yet

The hold loop follows that replay too when gc answers it with `pending`: a send
that fails is repeated. The proof that the target has read the replay also ends
the wait for the copy before it. The ledger knows a copy that went to the target
alone in the transcript by the digest of what was sent.

A response that counts bytes is already gc's conclusion. It names every
session, so the line ends with their proof alone. For a partial
paste, the adapter normally reads those same counts at the first five-second
poll and retries that member directly. If the session has already shown the
whole line, the adapter skips the retry. If lookup stays unavailable, the
observer keeps checking the session transcript. A paste still unproven
after 40 minutes is reported for manual verification. If the last poll at
the hold bound first identifies a missed member, the adapter records a dead
letter and sends an alert for that member without another send.

For other pending receipts, proof of delivery or a complete paste settles
the line. Otherwise the line needs verification by hand. The adapter records
a dead letter and alerts the
mayor once, then stops polling and blocks replay. An unknown receipt ID alone
never authorizes another paste.

A replay that gets a new pending receipt has its own hold bound starting at
that submission. Its polls slow to every 30 seconds after two minutes.
If it expires, the original dead letter remains open for verification without
a second alert. The gc gf-52ym `held` status means nothing landed and permits
a retry. Per-member composer details remain recorded as evidence.
An unpollable receipt or a concluded `pending` without landing evidence stays
visible for verification by hand and cannot block later lines. Pending deliveries
can hold their FIFO only within the bound.

A recovery response without usable proof, or disabling
`SLACK_DELIVERY_RECEIPT_GATE` while holds exist, records uncertainty for a hand
check; it never labels those holds delivered or reposts a possibly active send.
Fresh receipt-less traffic retains its existing compatibility policy. A complete
terminal paste prevents duplicate delivery even when submission is unconfirmed;
it is not evidence the session read the line. Only a true vouch triggers other
dead-letter replays.

The 400/413/415/422 rejection path still strips attachments once, then
dead-letters. Trusted local attachment paths survive recovery. A refused replay
(400/413/415/422, or permanent alias 4xx) is durably excluded from further replay,
including explicit redrive. Alias 408/429 remain transient: HOLD retries within
the bound, makes one final attempt, then records a dead letter and lets later
lines flow. Transient replay failures delay followers only until
their backoff ends. A fresh follower can advance an active HOLD, but cannot
shorten a history replay's cooldown after a start, vouch or explicit redrive.
The 60-second clock caps that cooldown after a fresh held answer.
A `no_route` response remains subject to the hold bound.
Reactions whose receipt establishes loss return to their coalescer side buffer.
They ride a real message or a new overflow of 100 fresh reactions; returned
reactions never count toward that threshold or arm a solo retry, even with a
zero coalescing window. Pending reactions are polled and never sent alone.
The ownership handoff is serialized with channel delivery so a concurrent flush
cannot discard the only reaction copy.
After waiting for that lock, recovery rechecks ownership and receipt generation
so it cannot restore a second copy or replace a newer pending/completed outcome.
Recovery persists a durable mirror even for an immediately failed reaction,
before returning it to the side buffer. Restarts and shutdown spool replay use
that mirror to retain one no-wake owner. Recovery keeps it until the piggyback
completes and appends completion to existing dead-letter history. A new receipt replaces the
old one; its generation prevents a delayed history write from reviving an older
receipt. Complete paste evidence, including mixed fanout, prevents another send.
If a returned reaction is permanently refused, both its side-buffer ownership
and durable mirror become non-replayable; restart also classifies legacy refusal
history before folding it into an existing mirror.

After a minute, the adapter sends the hold notice and later its outcome to the operator inbox, with the channel, thread and message timestamps, saving each report under `hold-notices/` in the inbound dead-letter directory if mail is refused.
A report that could not be sent waits only while it is news: it is dropped once the line is two hours old or was answered in Slack, and a hold notice also once the outcome is known.
A hold that ends in a loss gets the loss mail below and no outcome report.
With `SLACK_INBOUND_HOLD_NOTICE` enabled, one-to-one DMs and conversations in `SLACK_INBOUND_HOLD_NOTICE_ROOMS` also get the thread reply and its closing edit.
Pending-only deliveries wait three minutes before a notice,
which says it is checking the outstanding receipt. The outcome states
terminal handoff by the latest confirmed time, distinguishes an unconfirmed
submission, and never asserts reading. Unknown or gate-off outcomes explicitly
require verification by hand. At the bound, the notice says delivery was not
confirmed and the recorded line may arrive late; a later incident gets a new
notice. A failed retirement write never produces a terminal-delivery claim.
Only held human messages open notices, never imported dead letters,
reactions or peer riders. Failed posts and edits use persisted ladder backoff
and log each distinct error once. Missing threads/channels/messages, removed
bots, archived channels and permanent edit refusals end that incident's notice.

For each message that gets a dead-letter row, one mail in the local mayor's mailbox and one request to gc for a turn of the local mayor; where an operator is named, one count-only mail to the operator's city for each pass that has new such messages; a mail command may run up to 120 seconds; a road that is down is tried again on the hold ladder for as long as the message is outstanding and was written less than twelve hours ago (for unread replies of a thread, for a day after the row).

A line that was answered in Slack raises neither mail: each session it was meant for reacted to the line, or replied to the line itself. A post elsewhere in its thread is no answer, because that session may never have seen the line. The row stays in the status and in the history. When gc never said whether a lost line landed, the mail says that it may have arrived.

gc can deliver a line after the adapter's post ran out of time. It then answers the next post with `no_route`, or not at all. The adapter looks for such a line in the transcripts of the sessions that the channel's last finished delivery was for, also one that it missed, of those that a `pending` answer named since, or named for a newer line, and of those that gc named for this line: when gc says `no_route`, and before it gives the line up. If all of them have it, it counts as delivered and the lines behind it go out. With more than three sessions it does not look, nor while the channel has no finished delivery in the journal: a `pending` answer can name only some of the sessions.

A held line that was for several sessions ends as delivered when each of them has it. Until a finished answer of gc has listed them, these are all sessions known of the channel, and so it is for the answers in Slack that keep a loss mail back: when a delivery takes more than 15 seconds, and with `no_route`, gc names only the session that the channel is bound to. When its sender deletes the line while the adapter still posts it, the next post carries the notice of the deletion, and the old text in a session no longer ends the line.

The alarm works independently of `NEVER_SILENT`, checks for arrival before each send and leaves replay to the hold queue. An unknown local result is retried with the same key. If the first mail was created and archived before that retry, the mayor can receive a second mail for a message still outstanding. An ambiguous operator send is recorded and never retried. Remote mail and dedup behavior (Q3) are UNPROVEN, an operator turn (Q4) is UNPROVEN, and local mail and wake behavior (Q5) are UNPROVEN.

### Lines for seats and mention-only sessions

A person's line in an imported company room, a seat's DM or group DM, or on the
mention-only road goes to gc as a session message. gc accepts it first and
looks at the session's pane afterwards. The adapter goes by what happened to the
line:

- **gc put nothing into the session** (a prompt's hooks run there, the composer
  cannot be read or holds another text, other messages keep gc busy, gc is down
  or answers 409, 429 or 503), or the adapter could not record the turn and
  posted nothing. The line is posted again, at most 30 seconds apart, until it
  lands, for a day at most. Newer lines of the same session wait behind it, also
  after a restart. Two answers end it at once, because waiting does not help: the
  name fits several sessions, or the session is closed. On the mention-only road
  so does a third: gc knows no session of that name.
- **gc refused it in words the adapter does not know**, or refused it after an
  earlier post with no known end. The adapter looks for the line first, half a
  minute after the refusal, and posts it again when it finds it nowhere.
- **Nobody knows whether it landed** (no answer to the post, no result, gc's own
  limit of four minutes ran out). gc often delivers such a post later, so the
  adapter does not post again on a guess. It looks for the line first, from four
  and a half minutes after the post on.
- **gc says it pasted the text**, but not that it was submitted. It is never
  posted again, and holds no newer line back.

A person's line that could not go to the session when it came keeps its place in
company rooms, DMs and group DMs: the newer ones wait until it is typed or its end
is known, also while it has no session yet and while gc has a post of it. A line
that goes out at once holds nothing. If gc takes a newer one and then refuses the older, the
older lands later and says when it was written.

A look reads gc's own queue (`.gc/nudges/state.json`), then the session's input
line, then its transcript. Found in the transcript, the line is delivered. Found
nowhere, it is posted again. "Nowhere" also needs that no pasted text stands in
the input line, that the transcript reaches back to before the post, and that
the session has read its input since. An idle session has. A session at work
shows it when a turn ended a minute ago, or when it is given another queued line:
half a minute or more after a refusal, eight minutes or more after a post with no
known end. The end of a turn is written before the queue is taken up. A
tool result does not show it: with a line typed at the start at the head of its
queue, Claude Code reads nothing behind it before the first turn ends. Otherwise
the line waits.

**gc's success says that the line was typed, not that it was read.** Claude Code
keeps typed lines in a queue while a turn runs and loses the queue at a handoff,
and gc names a seat by a record that outlives its conversations. A person's line
is therefore `delivered` only when the session's transcript shows it. Until then
the receipt says `typed_not_read_yet`:

- A session with gc's tool hooks (`GC_TOOL_CONTEXT=1` in its environment) gets the
  line between two tool calls and not typed. The transcript shows it there. Until
  the running tool call ends the receipt says `waits_for_the_next_tool_call`. The
  line gets the eyes, holds no newer one back and is not posted again, however long
  that takes, because the session's next conversation would get it too.
- A line that a tool hook or Claude Code's own queue gave to a conversation on its
  way out (after `gc handoff` or `gc session restart`) is `delivered` only when that
  conversation finishes a turn after it: until then the receipt says
  `given_to_a_conversation_on_its_way_out`, nobody is mailed about it, and when the
  next conversation begins first, that one gets the line. A post with no known end
  whose line a look finds there has an end with that: from then on the line counts as
  typed into that conversation. A company bot's line keeps gc's last answer on its
  receipt instead.
- While the same conversation goes on, the line waits and is not typed a second
  time behind the same turn. Newer lines are typed behind it.
- When another conversation has begun, the line is posted to that one, once and
  before newer lines, and says `You may have this already`. When the earlier
  conversation answered it (below), it is `delivered` instead.
- gc's yes can also mean that it put the line into its own queue. The receipt then
  says `waits_in_gcs_queue`. When the line still stands there after five minutes,
  and gc had a turn's end or a new conversation to give it at, the adapter posts it
  itself, once for each conversation. When gc does not take that post, the line is
  tried again like any that gc refused. gc's copy can still come later.
- When the turn ended, the transcript has gone on since the line was typed and the
  line is not there, it is posted again. A live session can stop writing its
  transcript and work on. Nobody can see there what it read, so its lines are typed
  once and say `typed_and_the_transcript_is_silent`; the mail says so, and the next
  conversation gets them.
- A day after its first post it ends as `unknown`, with a mail. An operator's
  redrive begins that day anew.

**A session can answer a line and hand off between two looks.** gc serves only the
present conversation, so the adapter reads the earlier one where Claude Code keeps
it: `$HOME/.claude/projects/*/<conversation>.jsonl`, by the name that it saw while
that conversation went on. The line counts as answered when that conversation was
given it and then did one of two things:

- It ended a turn before it began to leave: by `gc handoff`, `gc session restart`,
  `gc runtime request-restart` or `drain-ack`, or by a claim that says
  `"action":"drain"` (`gc hook --claim --drain-ack --json`, or the wrapper
  `gc <alias> claim` of the Gas City pack). The adapter reads the command as a shell
  does, so gc can also be called by a quoted path, behind `exec` or `timeout`, or in
  an `if`; a command that is only quoted is none. One in a branch that was not taken
  is none either, when the command ran to its end and its output, which would show
  gc's words, has none of them. Where a command cannot be followed to its end, may run
  a text that it holds, or keeps gc's words from its output, each leave that it shows
  counts as run, so that a line rather comes a second time than is lost. bash and zsh
  read an apostrophe in a double-quoted `${ }` in two ways, and there a leave that
  either of them reads counts. The closing
  word that most sessions say after they began to leave answers nothing.
- It ran `gc slack reply-current`, `publish`, `publish-to-channel` or `upload` with
  the line's own reference or timestamp, and Slack took it. On the mention-only road
  and on gc's own inbound road the timestamp of the line's thread counts too. When
  gc gave the session several lines as one text, each of them needs an answer. Slack
  has to have taken every answer that the command holds. Where bash and zsh read
  different ones in it, that is every answer of the reading with more of them. Where
  both have as many, the answers of a reading count only when the other one has each of
  them too.

A reaction does not count here: the first one says that the session has the message,
before the work starts. A line that was read and not answered goes to the next
conversation, and so does every line that is in doubt, because a second copy says
that it may be one.

Nobody asks the earlier conversation, and the line goes on as if this rule were not
there, in these cases: a Codex session; a session whose transcripts gc finds by
`observe_paths`; an earlier conversation that the adapter never saw; a post to which
gc gave no answer, or whose answer named no session, unless a look found the line in
a conversation on its way out. With `SLACK_ACKED_DELIVERY` on, its ledger asks before
it posts to the next conversation, when one of its own looks saw the earlier one. The
last look before a dead letter does not ask, so an adapter that was down for the
whole wait can mail a loss first and correct it a moment later.

This reading is measured against the commands that sessions really ran in 30 days:
`adapter/testdata/real_commands.txt` holds their shell forms, how often each was run and
what the adapter says of it, and
`REAL_COMMANDS_FROM="$HOME/.claude/projects" go test -count=1 -timeout 1h -run TestMakeRealCommands .`
in `adapter` makes it again. No command goes into it as it was typed, and no path, name, id,
word of an output or line of a person, but only the shell's and gc's own words and a
placeholder for each other one.

A company bot's line keeps gc's word. So does every line for an agent other than
Claude Code and Codex whose transcript gc serves without a single entry two minutes
after the line was typed. A session counts as one of the two when its provider's
name has `claude` or `codex` in it or is missing, or when it showed such a
conversation since the adapter started. Of a Codex session the adapter knows when
another conversation began, but not when it read its input queue: its line is typed
once for each conversation.

A line that was typed into a conversation that is over, or while there was none,
holds newer lines back until it is posted to the next conversation, but not longer
than the first ten minutes of that conversation. When gc refuses that post, the line
waits like any other that gc refused, and the newer ones behind it.

Three roads bring a person's line to a session. Company rooms, direct messages to
an agent's own app and group messages keep this rule, and so does the mention-only
road. A direct message to the switchboard app goes through gc's own inbound road:
there the handoff carry below brings an unread line to the next conversation, and
the observer of ingested lines mails about it after three minutes. None of this
needs `SLACK_ACKED_DELIVERY`.

With `SLACK_COMPANY_VISIBLE_ACKS` set, a message in a company room or in a direct
message to an agent's app gets the eyes when a live session has it, in its queue or
in a turn, and the check mark when it is read. A message that no session has gets
no eyes.

A look knows a company line by the Reply line at the end of its own reminder:
every post of a line to one session carries the same `--turn-ref`, with the reply
command around it or without, and under gc's short labels or the long ones. A
reminder of the form before the compact one is known by the receipt id in its
third line, so lines that an older adapter posted are found too. A line of the
mention-only road is known by its first line. All this counts only in a reminder
at the beginning of a text the session was given. The same words in somebody's
message do not.

When a look can tell neither that the line is there nor that it is not, it proves
nothing, and the line is not posted again for it. That is so when the line stands
behind another text, when a reminder has no end, when it carries the same message
under another reference, and when it has a form the adapter does not know. gc's
queued block holds several reminders and says how many. When it seems to hold more
or fewer, nobody can say where one ends, and only a first line proves anything. In
the output of a prompt hook only that queued block counts.

Claude Code gives a session only the beginning of a prompt hook's long output,
and gc's queued block comes in such an output. The transcript keeps the whole of
it, so the look can tell whether the line stands behind the cut, where the
session was not given it. When the cut is in gc's queued block, no line of that
block counts as landed, not even one whose beginning the session was given: its
text can stand behind the cut. A person's line is then posted again and says `You
may have this already: look before you act on it`. A company bot's line is not: it
ends as `unknown`, with a mail.

Ten minutes after it came in, a line that is still looked for holds no newer
line back. If gc never named the end of its post, or said that it pasted it, the
line then ends as `unknown`, but not before a look eight minutes after its last
post. If gc refused it, the adapter goes on looking, every five minutes, for a
day. A restart does not begin these times again. For a session in another city,
whose queue the adapter cannot read, and for a session that does not run Claude
Code, whose input line and turns it cannot read, a look never shows that a line
is absent.

A line that no post brings into the session has an end too. In the company rooms
and DMs that is after twelve posts whose end nobody knew. On the mention-only road
a person's line is tried for a day and a bot's for ten minutes, with a pause
between two posts of a quarter of the time since the first. A line that had to
wait behind an older one until its day was over still gets ten minutes of tries.

After a restart the adapter first looks for every line that the last run left on
record and may have posted. Mentions that come in during the start wait until it
is through, and keep their order.

A copy that did not land at once says first when the line was written. From
three minutes on it begins like every late line, `LATE COPY, not a new message.`
(see **Late lines** above). A copy that may be the second one ends that sentence
with `You may have this already: look before you act on it.`

When no turn has read a person's line five minutes after it came in, or when it
ended without landing, the adapter tells about it by a mail with a wake to a second
reader. The mail says whether the line waits in the queue of a live session or no
live session is known to have it. A line that the pane did not take is mailed to
the session itself too, without a wake. A post with no known end is told about at
ten minutes, when it is settled, and a line that waits behind an older one at
twelve, unless the older one's mail spoke for it. Each mail goes out once, also
after a restart; a line that was still being tried is told about once more if it
ends without landing. If the reader's mail fails, it is sent again; the session's
follows it and is tried once. The message in Slack carries a warning sign until the
line lands, but not while a live session has it in its queue. The mail counts the
lines that wait behind the late one and speaks for them.

| Variable | Default | Meaning |
| --- | --- | --- |
| `SLACK_COMPANY_LATE_LINE_READERS` | empty | `session=reader` pairs, separated by commas: who is mailed, and woken, when a line does not reach that session. `*=reader` names the reader of every other session; without it that is `mayor`. Name a reader for `mayor` too: a session's own pane is not woken. |

Known limits:

- The first posts of two lines run side by side, so the newer one can land while
  the older one is refused.
- gc can still paste a message it gave up on, when other messages to that
  session stand before it. The waits above make a second copy unlikely, not
  impossible.
- On the mention-only road outside company rooms the waiting lines are kept in
  memory only. A restart ends them. An orderly one sets the warning sign and
  tries to send the mail; a crash does neither. A line that was typed and not read
  is mailed about by the observer of ingested lines after the restart, and is not
  posted to the next conversation. One that a later conversation had read can be
  mailed about too, for its first copy.
- A session whose pane shows a dialog in place of its input line, and an agent other
  than Claude Code, count as not there until the line is read: no eyes, the warning
  sign, and a mail that says that no live session is known to have the line.
- Lines on the mention-only road get no eyes.
- A line typed while a session starts, just before the first entry of its
  transcript, can be typed a second time. That copy says so.
- When Claude Code shortened a prompt hook's output and the transcript does not
  hold the whole of it, a look takes every line that it does not find for one that
  may stand behind the cut. The same goes for a line that the session was given
  whole, in front of a cut in the same queued block.
- A person's line that gc refuses for 24 hours is given up, with a mail. So is a
  line that was looked for that long.
- A company bot's line follows the same rules for an unknown end, but gives up
  after twelve tries, or after ten minutes on the mention-only road. Nobody is
  mailed, except when the line may stand behind the cut of a shortened hook output.
  The alarm about a bot's tag that reached nobody is a mail of its own.
- A restart can still bring a mention twice, without a word: its mention copy was
  posted, and the message itself, which the adapter refused while it stopped or
  started, comes again after the next start.
- A line on the mention-only road that is older than a day at a start is set aside
  on its receipt (`mention_only_set_aside`), without a mail.
- A line that `company-redrive` posted again, and that ends again, is not told
  about a second time.

**Going back to an adapter without these rules.** It posts a line whose end is
not known again without looking, so the session can get it twice, and it can give
up a line that gc only refused so far. `gc slack company-status --open` lists
every line on record that is not done, without its text. Go back when it lists
nothing: stop the adapter, run it once more, then start the older one. If a line
stays on the list, read it in Slack and look for it in the session first, and
tell the session yourself what it does not have.

### Messages in flight across a session handoff

When a bound session hands off to a new conversation under the same session bead ID, a `queued_command` attachment in the ending or restarting conversation only counts as ingestion proof if that conversation completes a turn after it (or records a session reaction/reply). The adapter retains a private handoff-carry copy of each delivered message until ingestion is proven (pruned at ingestion or after the 2-hour late-proof horizon); if the session switches to a new conversation and reaches its first prompt without ingesting the line, the adapter delivers it once to the new conversation. When the ended conversation answered the line after the adapter last looked, its own file proves that and the line is settled: no second copy, no dead letter and no mail (see "A session can answer a line and hand off between two looks"). Messages that are delivered and ingested in a living conversation are settled immediately and never re-delivered. When a pending receipt concludes without transport byte proof during a handoff, HOLD waits through the 3-minute ingestion window checking both session transcripts (including deferred-reminder `hook_success` injections) and session acts before dead-lettering; if proof arrives after a dead-letter row was already written, recovery clears the hand-check block, marks the entry arrived, and appends completion history.

With `SLACK_ACKED_DELIVERY=on`, the carry stands down for a line that acknowledged delivery's ledger still owes (held and not yet acked): that line's own drain posts it to the new incarnation when the session starts, or once the hold loop owes it nothing more, so the successor receives it once, not twice. It also stands down, acked since or not, for a line the ledger records as posted to an incarnation other than the one the carried post went to: the drain has already given that line to the later incarnation. Any other line acknowledged delivery has acked, which its drain never posts again, stays with the carry. A line that a tool hook gave to a conversation on its way out is acked off the transcript only when that conversation finishes a turn after it. Until then the ledger keeps its copy and does not post it beside that one, and the next conversation gets it, half an hour after the first post when gc had kept that one for the session's next tool call. That one copy is the ledger's, whether the incarnation changes over the handoff or not, and the carry stands down for it. When the ledger has a copy for the same incarnation on record, it posts this one to the target session alone, so a room's other sessions get no second copy. The ledger looks for its open lines every few seconds. A line that came and went between two looks it finds in that conversation's own file, and without an answer there the next one gets it. When none of its looks saw that conversation at all, it does not know who took the line along, and only a new incarnation gets it again. The session's own reaction or reply acks it as before when it names its incarnation. A reply of the pack's commands names none. The line is then acked when the session's reply in the line's thread is on record from after the conversation on its way out was given the line and before the next one began, or when that conversation's own file shows an answer (above, "A session can answer a line and hand off between two looks"). A reaction without an incarnation answers nothing. One order is left open, for Claude Code's own queue: acknowledged delivery's poll acks a line off an ending conversation's queued command by its plain per-line proof. There, if the ledger recorded no attempt for the live post (an unconfirmed receipt), the successor can receive the line twice; if the drained paste is acked off a first conversation of the new incarnation that also ends, the next conversation receives it from neither road, and the observer's ingestion alert fires. It closes when that poll takes the observer's transcript-level proof (pull request 164).

These posts use `chat.postMessage`/`chat.update` outside the session act
journal. They cannot count as session acknowledgement or own-thread evidence.
The hourglass is removed on HOLD and restored after confirmed recovery of an
eligible line. A reply cancels that restoration durably, including replies that
arrive before the pending receipt settles or while a replacement POST runs.
When a new targeted line enters HOLD, an unanswered predecessor keeps its mark.
This also applies when a handle is delivered through its existing channel
binding. Slack's duplicate message/app-mention events do not re-add a mark while
that destination still has an outstanding recovery entry.
Recovery waits for the HOLD's in-flight hourglass removal before restoring its
mark, so delayed Slack cleanup cannot erase a newly confirmed busy indicator.
HOLD cleanup retains the registry's merged add-completion channels, so a
concurrent message/app-mention twin cannot add a stale hourglass after removal.

Dead letters within the configured age limit replay at startup, on a vouched
delivery to their target, or through
`gc slack inbound-redrive --conversation-id C…`. A marked line is also offered
every 60 seconds until the replay age ends. An explicit redrive that still
finds a held composer can trigger one earlier retry. The bare verb prints how many
records it skips for age and the oldest skipped timestamp. To deliberately
replay older history, use `--include-older`; the CLI previews and flushes the
eligible count before requesting replay. The service log records the flag and
counts. Refused, unpollable and incomplete records remain excluded even with
this flag. History is never deleted. Trigger logs count records left unreplayed
for age and name the oldest timestamp. The admin route's 202
means the replay permission and deadline are durably queued, including when an
earlier pending receipt delays the attempt. Preview and queue acceptance do not
wait for recovery HTTP calls. A persisted request generation prevents an older
in-flight attempt from overwriting newer age permission or its queued deadline.
Replays preserve ordering and message-ID dedup, carry the mark of a late line,
and append a `replayed_at` history record on completion. Alias replay resolves the handle's current session,
logging both destinations and removing the departing destination's provisional
routing record on every change. A pending alias first polls its saved
receipt; after proven loss, it refreshes the destination and FIFO before any
replacement send. Its mention-only routing record remains
provisional while held, is removed on refusal/dead-letter, and becomes confirmed
with a fresh timestamp after recovery, including after restart.

In supervised cities, `inbound-redrive`, `company-status`, `company-redrive`
and `company-redact` use the private Slack service through `GC_API_SOCKET`
or `GC_API_BASE_URL`. Explicit `GC_SERVICE_SOCKET` or `LISTEN_INTERNAL`
settings select the adapter directly. Standalone fallback is `127.0.0.1:8766`.

Use `gc slack inbound-redrive --conversation-id C… --acknowledge MESSAGE_TS`
after checking an outstanding line by hand. This appends `acknowledged_at`
records for its channel/alias copies and removes them from counts and FIFO
without claiming delivery or deleting history; the admin route returns 200.
Its notice closes as acknowledged by hand without claiming terminal delivery.
A late receipt from an in-flight reaction delivery cannot undo acknowledgement.
Acknowledgement persists without waiting for recovery network calls. An already
in-flight outcome retains the acknowledgement, and a poll concluding loss cannot
start a replacement send after the line has been acknowledged.
Recovery also rechecks acknowledgement after acquiring channel delivery ownership,
before creating alias routing records or sending a queued replacement.
History writes release the state lock, then merge acknowledgement into the latest
entry so concurrent history imports and newer receipt outcomes remain safe.
Liveness reports separate `held=N dead-lettered=N by-hand=N` counts. A human
line counts once even with multiple destinations; reactions and peer riders do
not count. The cumulative missed counter counts each standing line once per
process, rather than on every probe. Incomplete liveness records remain by-hand
items and never replay clipped text or unread-thread cursors.

Receipt requests still carry `X-GC-Original-Receipt-ID`. The journal row format
is unchanged; original receipt IDs and submitted batch identity are retained.
Torn journal lines are skipped while good target/receipt facts are recovered;
an incomplete scan never selects an uncertain outstanding receipt. Damaged
state starts from history with a LOSS log. Unsafe, unreadable or oversized
history records are skipped with a LOSS log naming the path; nonblocking opens
prevent FIFOs from hanging startup. If a history file cannot be opened safely or
its scan stops before EOF, its unresolved entries require a hand check; an
unreadable history directory makes all outstanding snapshot entries require one.
An unseen completion or acknowledgement
may follow the readable prefix, so neither automatic nor explicit redrive replays
that prefix. Fresh lines still flow. Retirement intent resumes failed appends
after restart. State-write failures retain in-memory ownership and retry
persistence, which cannot survive a process loss before storage recovers.

Optional additive fields use the same files and atomic writer. Base be225cc1
decoders accept them; absent/zero values preserve the previous stored facts.

| Location | Added fields | Meaning and zero default |
| --- | --- | --- |
| Entry and history | `replay_blocked_reason` | Empty leaves replay eligibility unchanged. A nonempty reason prevents replay and FIFO blocking. A live `queued_handoff` with the queue guard needs no hand check. Other blocked entries require verification. |
| Entry | `queued_handoff` | Tracks the observed sessions, any missed members, receipt polling and any journal write still due. Its `full` says that gc's answer to the post named every session; absent in older state, which then waits for gc's conclusion. Its `ended_at` is when gc's last word came after a quick answer; the wait for the proof runs from there. Its `served` are the sessions that gc's last word calls served, not only queued, and `served_at` is when that word came. Absent for ordinary holds. |
| Entry | `targets_listed` | True when a finished answer of gc listed every session that the line is for. Absent before that and in older state: then the sessions known of the channel count besides the named ones. |
| Entry | `conversations` | For each target session the conversation that it was in when the line was last looked for (`name`). When another one follows, the one named here is asked once whether it answered the line. A yes stays (`answered`, with the digest of the line's `text`) until every session that the line is for has it. Absent before the first look and in older state, which asks none. |
| Entry | `room_retry` | A direct retry to one missed room member, or a direct replay of acknowledged delivery's ledger. Absent for the original room delivery. |
| Entry | `copy_sha256` | The digest of the text of such a direct copy. It stays when the text goes. Absent for the original room delivery and in older state: then acknowledged delivery does not know that copy in a transcript. |
| Entry and history | `posted_copies` | The message, thread and text digest of each earlier copy that gc answered and that had another text, and of the first post of a line that went out at once and got no answer. Only the look that asks every session of the channel takes them, and not for a message that its sender deleted. Absent when there is no such copy, and in older state |
| Entry and history | `acknowledged_at` | Zero means unacknowledged; nonzero removes outstanding counts and replay eligibility |
| Entry and history | `busy_reaction` | False adds no recovery hourglass; true restores the cancelled eligible affordance; reply completion clears the state intent durably |
| Entry and history | `busy_bots` | The bot apps that the message mentions, for the hourglass. Empty for a message to a handle, which needs none. Empty in older state too: then an answer to a later mention of the bot does not count for this line |
| Entry and history | `reaction_receipt_generation` | Zero is the initial/legacy receipt; increases when a buffered reaction acquires a new receipt so older history writes cannot replace it |
| Entry and history | `alias_original_session_id` | Empty uses the existing alias ID as identity; otherwise preserves dedup identity after retargeting |
| Entry | `last_attempt_at` | Zero means no recorded recovery send; otherwise its latest time |
| Entry | `last_held_answer_at` | Time of the latest qualifying held answer. Absent before each POST, after other answers, in older state and in history. |
| Entry | `replay_include_older` | False enforces the age horizon; true preserves a deliberately queued older replay through ordering and pending receipt checks, then clears on a failed concluded attempt |
| Entry | `replay_request_generation` | Zero means no accepted redrive command; each selected command increments it so an older attempt preserves newer queue permission and scheduling |
| Entry | `last_vouch_at` | Zero means no vouch acceleration; otherwise limits those accelerations to one per minute |
| Entry | `pending_since`, `next_poll_at` | Zero uses held time / an immediately due receipt check; otherwise the separate pending clock |
| Entry | `retry_step` | Zero uses the existing attempt count when loading old state, otherwise starts at the first rung; advances scheduled repost/follower wake rungs without charging receipt polls |
| Notice | `next_attempt_at`, `failures`, `last_error` | Zero/empty means no prior notice failure; otherwise persisted backoff and distinct-error logging |
| Notice | `logged_errors` | Empty inherits the last recorded error; otherwise suppresses repeated errors throughout the incident, including after restart |
| Notice | `ended` | False leaves the incident eligible; true stops notice requests after a permanent Slack error |
| Notice | `previous_ts` | Empty means no older notices recorded; otherwise excludes prior incident posts from own-thread scans |
| Notice | `stall_told` | True when the hold report was left out, because a stall mail had spoken for every line held then. A line that joins later gets the report, which clears it. Absent otherwise, and in older state |

Look for `inbound HOLD attempt:`, `inbound HOLD settled:`,
`inbound HOLD: LOSS` and `inbound replay: trigger=` in the service log.
Completed state compacts payloads but retains dedup and timestamps. History
retains original records. Delivery remains at least once: a crash after gc
vouches but before durable completion can repeat a notification. This work
changes only `slack-full`; other adapters need their own assessment.

After dead-lettering, the adapter offers a session's oldest composer-held
line once a minute for up to 24 hours by default.
Each such post costs gc up to 30 seconds of waiting for the session and one read
of its pane, and costs the adapter one log line, one journal row and two saves
of its state file. A line that has its 30 minute row and is still marked keeps
the younger lines of its session waiting behind it. The gc premises are
UNPROVEN P3 (held means zero pastes), UNPROVEN P4 (a retry is claimed again
after held and deduplicated after delivery), UNPROVEN P5 (cost per offer) and
UNPROVEN P6 (a later offer can submit gc's own stalled paste).

### Socket Mode inbound transport + inbound-liveness watchdog

Two hardening layers added after the 2026-08-19 Events API outage (~26
minutes of silent inbound loss while the Request URL showed
On/Verified; gp-3og / ci-mk4qj):

**Socket Mode** (`SLACK_APP_TOKEN`, `SLACK_SOCKET_MODE`): with an
`xapp-…` app-level token (`connections:write`), the adapter dials OUT
to Slack over a WebSocket (slack-go `socketmode`) instead of waiting
for POSTs to a public Request URL — no funnel, no tunnel, no inbound
HMAC surface. Every envelope (events, slash commands, interactive
payloads) is translated into the SAME in-process HTTP request the
public listener would have received and runs through the SAME handlers,
so routing, event_id dedup, company-room admission, busy reactions, and
load-shedding are byte-for-byte identical; the only skipped step is the
HTTP signature check, replaced by a context-scoped trusted-transport
marker no network request can forge. Ack policy: 2xx handler outcomes
ack the envelope (well under Slack's 3s budget — the ack fires as soon
as the handler returns, and the handlers ack-then-process); 5xx leaves
the envelope un-acked so Slack redelivers (the socket twin of the
company gateway's 503 retry contract). Slash-command ephemerals and
`response_action` bodies ride back as the ack payload. The client
reconnects automatically (Slack-requested disconnects, ping timeouts,
network errors) with exponential backoff, and each (re)connect triggers
a history backfill of the gap. **Cutover is a Slack-app UI flip**:
enabling Socket Mode in the app config stops Request-URL delivery,
disabling it restores the URL path — the adapter keeps both transports
wired, so rollback is the same flip back (`SLACK_SOCKET_MODE=off` is
the adapter-side lever).

**Inbound-liveness watchdog** (`SLACK_LIVENESS_*`,
`SLACK_BACKFILL_MAX_WINDOW`): the failure that made the outage silent
is that a dead inbound transport looks exactly like a quiet workspace.
The watchdog tracks the last inbound event and a per-channel watermark
(persisted across restarts); when nothing has arrived for
`SLACK_LIVENESS_STALL_AFTER` it reads the watched channels'
`conversations.history` with the bot token and compares against the
watermarks. New human, dispatch-eligible messages the adapter never
received ⇒ a loud `INBOUND LIVENESS ALARM` log line, `/healthz` flips
to `inbound_liveness=stalled`, an optional Slack alarm to
`SLACK_LIVENESS_ALERT_CHANNEL` (outbound still works when inbound is
dead — that's the point), and the missed messages are replayed through
the normal pipeline as `backfill:<channel>:<ts>` envelopes so bound
sessions get them late instead of never. Dedup is bidirectional: the
probe skips origins already seen live, and a late live copy of a
backfilled message is dropped. `/healthz` carries both surfaces:
`socket_mode=connected|connecting|disconnected|disabled` with
connection/ack counters, and `inbound_liveness=ok|stalled|watchdog_off`
with probe/missed/backfill counters. A further line reports the install
check (see "Install check" below): `install_check=observe|enforce|not-armed
install_check_refused_total=N install_check_would_refuse_total=N
install_check_own_by_envelope_total=N`.

**Rooms without a watermark.** A room gets its watermark with its first
live line, as long as fewer than 50 rooms have one. After a start and after
a socket reconnect the adapter also asks Slack which rooms the bot is in,
and reads those without a watermark from the last event it took in, at most
`SLACK_BACKFILL_MAX_WINDOW` back. So the first line ever written in a room
is delivered late when it was written while the adapter was down. A room
found beyond the 50 is watched until its lines are delivered and a live
line comes in from a room that is not watched. Which rooms Slack lists
depends on the app's scopes: public channels need `channels:read` and
private channels `groups:read`, which the pack's manifest asks for; direct
chats need `im:read`, which it does not. Without `im:read` the first line
of a new direct chat is not caught up, and the log says so once per start.
To get it, add the scope to the app and install the app again. Never caught
up: group direct chats without a watermark, a reply in a thread whose first
message is older than the gap, all but the newest 200 messages of one room,
rooms still to be read when the adapter starts again and an event came in
meanwhile, and anything on a first start or after the state file was lost.
Lines from before the bot was added to a channel are left out by its "has
joined the channel" line; where a workspace hides those lines, lines
written between the last event and the invitation are delivered too. The
adapter reads one room every two seconds, the newest first, so 200 rooms
take about seven minutes, longer where a room needs more than one page; it
does so beside the other work, and asks four times in all, a minute apart,
for what Slack refuses (once for a missing scope). When the bot token
belongs to another workspace than `SLACK_WORKSPACE_ID`, no room is listed,
and the log says so once per start.

**Threads a session took part in** (gp-y1sa): the probe's thread
listing finds a thread by its parent's `latest_reply` on the history it
reads: one page, the newest 200 top-level messages of the last 24 hours,
agents' own posts included. A reply written during an outage under an
older parent is not on it. So the adapter remembers each thread a session
took part in — a delivered `/publish` or `/publish-file` post into it (a
top-level `/publish` post roots one), a human reply in it seen live or
replayed, and on start the own-thread registry's threads posted in during
the last seven days — with a cursor below which every reply was delivered,
seen live, or is not for gc. At most 500 are kept, the least recently active forgotten
first, each for seven days after the last message in it while it owes
nothing (an owed thread is kept until it is read, or until ten failed reads
end its debt, below, also when that takes the list past 500; past 1,000 the
least recently active one is forgotten unread, and named in the notice and the
dead letter); they ride the liveness state file (210 to 245 bytes
each, about 120 KB at 500). A session's own post or file post never
moves a thread's cursor: Slack accepting it proves that outbound works, not
inbound.

When they are read, and what that costs: a probe that covers a gap — a
socket reconnect, the startup probe, a watchdog probe while a stall is
confirmed (after its alarm) — and live delivery's return after a confirmed
stall mark every remembered thread owed one read. A probe reads at most 20
owed threads across all channels (one `conversations.replies` call each),
the least recently read first; a thread whose parent is on the page read
with nothing past its cursor costs nothing, and one the listing or the
pending set reads anyway is read once. Its replies above the cursor go
through the backfill: once, in order, and a late live copy is dropped. A
quiet watchdog probe (nothing missed, no alarm) marks nothing, so a quiet
day pays no read. One city's adapter log over 30 days counted about 5
socket reconnects and 0.5 starts a day: at most about 550 replies calls a
day at 100 remembered threads and 2,750 at 500, and none between. The
reads after the gap's own probe are retry probes, ceil(N/20) − 1 per gap,
and each retry probe also reads the newest history page of every watched
channel, as a watchdog probe does: about 22 retry probes a day at 100
threads and 132 at 500, so with 30 watched channels about 660 and 4,000
`conversations.history` calls a day more.

The bound, from the code: once owed, every remembered thread is read
within ceil(N/20) probes, and while any is owed a probe starts 2 to 2.5
minutes after the last one started (the two-minute probe interval, the
30-second tick), or when a longer one ends — at the 500 cap, 25 probes,
within an hour of the first when none runs long. Those retry probes run on
the watchdog's tick: with the watchdog off (`SLACK_LIVENESS_STALL_AFTER=0`)
no retry probe runs, and the threads the first probe leaves owed wait for
the next reconnect or start.

An owed thread has an end. A read that fails — the thread's first message
was deleted, the bot was removed from its channel (its history read fails,
and every thread picked on it fails with it), a rate limit — sends the
thread to the back of the queue, so no failing channel holds back another;
after ten failed reads in a row the thread stops being owed, is named once
in the notice and the dead letter (its replies from its cursor to that
probe's start are unread), and the retry probes for it stop. With 20 or
fewer owed that is ten probes, 20 to 25 minutes after the first failure;
with N owed of which at most 20 keep failing, within ceil(N/20) + 9 probes.
A read that goes through resets the count. A gap mark that lands while a
probe is in flight (live delivery returning, a socket reconnect) stands:
that probe clears no debt.

The gap: an outage no alarm confirms. If live delivery stops and nobody
writes anything the probe can see (no top-level message, no reply under a
parent on the page), no alarm fires and no remembered thread is read; a
reply written meanwhile under an older parent waits for the next socket
reconnect or start, which owes every remembered thread a read. The code
does not bound when that comes: it is Slack's socket refresh (3 to 7 a day
on the log above) or a restart. At that read, replies within the backfill
window are delivered; older ones (with the default one-hour window, any
that waited longer than an hour) are named in the notice and the dead
letter, not replayed. The reply is lost silently only if, before that
read, a live reply in the same thread moves its cursor past it (a thread
that owes nothing takes a live reply as proof that live delivery reached
it; a session's own post or file post never moves it), or the thread is
forgotten while it owes nothing (seven days after its last message, by any
probe, a quiet one in that same outage included; or by the cap). A
conversation does not leave the 50 watched channels: a 51st is refused, so
a thread in it is never remembered (one found by the read above is, until
the room goes again).

What cannot be recovered is said: one alert per probe names the channels
and the stretches of time it left unread — a remembered thread's replies
older than the backfill window, an owed thread the cap forgot, an owed
thread whose reads failed ten times (all three also to the inbound dead
letter, whose own alert and operator mail follow for each record), and a
channel's history older than the window that no delivery or read covered.
The stall alarm and the recovery line name the two kinds of reply no probe
recovers: replies in threads no session took part in under parents beyond
the page, and replies in threads idle longer than seven days. A reply that
arrived live in a thread still owed a read is known by its origin for three
hours; a read later than that no longer knows gc has it. With the default
one-hour window that reply is then older than the window, so it is NAMED as
not replayed: a notice line and a dead letter for a reply gc already has.
With a window longer than three hours it may be replayed once more.

**Service-health integration** (gp-rol): both signals also reach the gc
service health model. `/healthz` stays 200 — a non-2xx would make gc
stop routing `/svc/slack/*`, killing the outbound `/publish` path that
keeps working (and carries the alarm) during an inbound-only outage —
but the response carries advisory `X-GC-Health: degraded` +
`X-GC-Health-Reason` headers whenever the watchdog has a confirmed
stall or the socket transport has been down for over two minutes
(including a never-connected start, e.g. a rejected `SLACK_APP_TOKEN`,
or the app's Socket Mode toggle off while `SLACK_APP_TOKEN` is set), and
while `SLACK_INSTALL_CHECK=enforce` is set but not armed (reason
`install_check=not-armed (…)`, naming the `auth.test` failure or mismatch). A
gc with proxy_process advisory-health support renders that as
`State=degraded` on `gc service list` and the dashboard (the reason on
`gc service show slack`), while `LocalState` stays `ready` and traffic
keeps flowing;
older gc binaries ignore the headers. `state=ready` therefore now means
the inbound stream is actually believed live, not merely that the
process answers health checks.

### Install check (legacy events)

Before the adapter handles an event on the legacy (non-company) path, it
checks which installation of the Slack app Slack sent the event for
(gp-zquq, gp-331c). The check runs after signature verification,
`url_verification`, redaction and the company gateway. It runs before the
legacy 200, the event-id claim, the dispatch slot and the burst buffer, on
both transports. It reads the envelope's `authorizations` against
`SLACK_WORKSPACE_ID` and gives one verdict:

| Verdict | When | Under armed enforce |
|---|---|---|
| `OWN` | an authorization's `team_id` is `SLACK_WORKSPACE_ID` | delivered |
| `OWN-ORG` | `SLACK_ENTERPRISE_ID` is set and an authorization's `enterprise_id` equals it | delivered |
| `OWN-REPLAY` | the backfill's own in-process replay (never anything a request carries) | delivered |
| `OWN-BY-ENVELOPE` | no authorization names a team or an org install, and the envelope's `team_id` is `SLACK_WORKSPACE_ID` | delivered and counted |
| `FOREIGN` | an authorization names another team, or an org install of an org `SLACK_ENTERPRISE_ID` does not name (even when the envelope's team is this workspace) | refused |
| `UNPROVEN` | none of the above, or an authorization field in a JSON type Slack does not document | refused |

**Modes.** `SLACK_INSTALL_CHECK=observe` is the default. Observe refuses
nothing. An event that enforce would refuse logs a `slack install check:
WOULD REFUSE …` line and is delivered as before. `SLACK_INSTALL_CHECK=enforce`
refuses only once it is **armed**: at start the adapter calls `auth.test` with
`SLACK_BOT_TOKEN` once and arms only when the answer's `team_id` is
`SLACK_WORKSPACE_ID`. A failed call is retried from
`SLACK_INSTALL_CHECK_ARM_RETRY` (default `5s`), doubling up to a minute. A
different team is not retried until a restart. Until it is armed the adapter
delivers everything, as in observe. **A value other than `observe` or `enforce`
(`enforced`, for example), or an arm retry that is not a positive duration,
stops the adapter at start** like any other invalid setting. Every Slack
message then stops until the value is fixed.

**What a refusal does.** The event is answered 200 with an empty body (acked
over Socket Mode), so Slack does not retry it. It takes no event-id claim and
no dispatch slot, and nothing is posted to gc. The refusal leaves four traces:

- one fields-only log line, `slack install check: REFUSED verdict=… event_id=…
  channel=… ts=… auth_team=… auth_enterprise=… enterprise_install=… team_id=…
  …`, in full the first time per (verdict, authorization team, envelope team,
  app) and then as at most one counting line a minute;
- a counter on `/healthz` (above);
- one record line in `<GC_CITY_PATH>/.gc/slack/install-check/YYYYMMDD.jsonl`
  (`SLACK_INSTALL_CHECK_DIR` overrides the folder; `/tmp/gc-slack-adapter/install-check/`
  without `GC_CITY_PATH`), 0600 in a 0700 folder. It holds the log line's
  fields and the body's `payload_sha256`, never the message text. It is
  written and synced before the 200. Files older than the last
  `SLACK_INSTALL_CHECK_RETENTION_DAYS` UTC days, today counted, are deleted at
  start and at each day's first record (default 30: a file dated 30 days ago
  is deleted). Only files named `YYYYMMDD.jsonl` are deleted;
- operator mail to the city's mayor, and also to `NEVER_SILENT_OPERATOR_AGENT`
  in `NEVER_SILENT_OPERATOR_CONTEXT` when that is set. `UNPROVEN` mails at
  most once an hour per channel ("read channel C at ts T in Slack by hand").
  `FOREIGN` mails at most once a day per authorization team. No more than six
  install-check mails go out in any hour; the sixth says so. One mail is sent
  at a time. The limits, and every mail decided but not yet sent, are kept in
  `mail-limits.json` in the record folder. A restart neither mails a key again
  inside its hour or day nor drops a mail still waiting; it sends those first.
  A mail whose send was cut off can go twice, and the local road's `--dedup`
  drops the copy.

**Fields Slack does not document.** The check reads its five fields
(`authorizations[].team_id`, `enterprise_id`, `is_enterprise_install`, and the
envelope's `is_ext_shared_channel` and `context_team_id`) apart from the rest
of the envelope. A field in a JSON type Slack does not document never fails
the event. In an authorization it makes the verdict `UNPROVEN`. Elsewhere it
reads as absent. The log line, the record and the mail name it as
`malformed`.

**Enterprise Grid.** Set `SLACK_ENTERPRISE_ID` to the org's `E…` id only when
every installation of this app inside that org is this adapter's. With it
set, an event for an org-wide install, or for a workspace-level install on
any workspace of the org, is `OWN-ORG`. Without it, an authorization that
names an org install, or another workspace of the org, is `FOREIGN`. The
`FOREIGN` mail for such an authorization names the setting that would admit
it.

**Rollout.** Run in observe first and read the lines. Expect `OWN via
authorization` lines (ext_shared=true) from Slack Connect rooms and no `WOULD
REFUSE` for the city's own traffic. Set `enforce` only after that.

## Company seats compose slack-v0

A company seat is an agent bound in `company_bindings.json` or
`dm_bindings.json`. Its turns arrive in the compact company reminder
(docs/company-rooms.md, Reminder Form). That reminder no longer carries the
turn rules (when to answer an ambient line, answer only through the turn's
Reply command, no name prefix) on every turn. It carries them once per
session per adapter run, and the `slack-v0` fragment carries them for good.
Before a city takes that reminder, it composes the fragment into every
company seat's prompt, for every agent:

```toml
[agent_defaults]
append_fragments = ["slack-v0"]
```

or for one seat with a patch:

```toml
[[patches.agent]]
name = "<seat>"
inject_fragments_append = ["slack-v0"]
```

Keep any existing entries in that list. The seat's prompt must be a
`.template.md` template so gc renders fragments: a plain `.md` prompt takes
the line and composes nothing. A seat without the fragment has the rules only
from the once-per-run copy and loses them at a context compaction until the
next adapter start.

Every agent a Slack channel reaches (a channel bound with `bind-room`, a DM,
or the city's `[[extmsg.default_route]]` for Slack) composes the fragment the
same way, with the `[agent_defaults]` line above. The once-per-channel reply
line no longer explains `--reply-to <ts>` (it answers in that message's
thread; a top-level message's own ts starts its thread) or `--no-thread`
(it forces a top-level post): the fragment's "How to reply" section does.
The compact per-message line (`SLACK_REPLY_INSTRUCTIONS=compact`) relies on
the fragment's command; `gc slack status --reply-check` lists each agent the
adapter checked.

## Install

Import the pack into your city:

```sh
gc import add https://github.com/gastownhall/gascity-packs.git//slack-full
```

That writes the import and pins the release in `packs.lock`. The same import
by hand in `pack.toml`, followed by `gc import install`:

```toml
[imports.slack-full]
source = "https://github.com/gastownhall/gascity-packs.git//slack-full"
```

`gc pack registry show slack-full` prints the registry entry and its releases.
To work on the pack from a local checkout, point `source` at the path
instead:

```toml
[imports.slack-full]
source = "/path/to/gascity-packs/slack-full"
```

Then `gc reload` (or wait for the supervisor to pick up the change).
Verify the commands appear:

```
gc slack --help
gc slack bind-dm --help
gc slack reply-current --help
```

## Linux

The 2026-10-27 proof used Debian 12 on Linux ARM64, Go 1.26.5 and
Python 3.11.2. Go must satisfy `adapter/go.mod` and `cli/go.mod`; Bash,
Git, Python 3.11+, and a working `gc` installation are required. Run the
adapter and its permission tests as the city's ordinary user.

From an initialized city, import the reviewed revision (replace the SHA):

```sh
PACKS_REV=<reviewed-commit-sha>
gc import add https://github.com/aphexcx/gascity-packs-prs/tree/main/slack-full \
  --name slack --version "sha:$PACKS_REV"
gc import install
gc import list
```

`gc pack fetch` is the older named-pack fetch surface; for these v2
`[imports]`, `gc import install` materializes the pinned source. Find the
materialized `slack-full` directory in the user's gc repository cache
(`~/.gc/cache/repos/`); use that directory as `SLACK_PACK` below.

Create a private env file using the [env contract](#adapter-env-contract),
then set `GC_SLACK_ADAPTER_ENV` to its absolute path in the supervisor's
environment. The doctor now honors this same override. Set `GC_API_BASE_URL`
to the Dashboard/API address printed by `gc start` (8372 in the proof), and
`GC_CITY_NAME` to this city's name. Build before starting the service so a
cold Go compile does not consume the supervisor's readiness window:

```sh
(cd "$SLACK_PACK/adapter" && go build -o gc-slack-adapter .)
(cd "$SLACK_PACK/cli" && go build -o gc-slack-cli .)
gc start
gc service list
GC_SLACK_ADAPTER_ENV=/absolute/path/slack.env gc doctor --verbose
curl --fail http://127.0.0.1:8372/v0/city/YOUR_CITY/svc/slack/healthz
```

For an always-on Linux city, `gc supervisor install` installs the systemd
user service. An equivalent hand-managed unit at
`~/.config/systemd/user/gc-linux-city.service` is shown below; replace the
binary and env-file paths. Use one supervisor service per OS user.

```ini
[Unit]
Description=Gas City supervisor with Slack adapter
After=network-online.target

[Service]
Type=simple
Environment=PATH=/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin
Environment=GC_SLACK_ADAPTER_ENV=/absolute/path/slack.env
ExecStart=/absolute/path/gc supervisor run
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
```

```sh
systemctl --user daemon-reload
systemctl --user enable --now gc-linux-city.service
journalctl --user -u gc-linux-city.service -f
```

An administrator can enable lingering for the city user to keep it running
after logout. The proof container had no running systemd user manager, so
it exercised gc's detached supervisor; the unit was validated separately.
The standalone adapter unit is in [SETUP.md](adapter/SETUP.md#running-the-adapter-as-a-service).

Local health does not prove Slack authentication or message delivery. The
pack has HTTP fixture tests, but no runtime dry mode. The Linux proof's live
round trip awaits a dedicated test workspace: import `manifest/app.json`,
install the app, and supply its bot token, signing secret, and workspace ID
in the env file. For Socket Mode also supply the app-level token; otherwise
configure the Events API Request URL. See the
[dated proof](../docs/plans/linux-proof-slack-wecom-20261027.md) for measured
commands, failures, fixes, and the exact credential-free coverage.

## Verify

Assuming the adapter is up and the four must-set vars
(`SLACK_WORKSPACE_ID`, `SLACK_BOT_TOKEN`, `SLACK_SIGNING_SECRET`,
`GC_CITY_NAME`) are exported (sourced from
`${XDG_CONFIG_HOME:-$HOME/.config}/gc-slack-adapter/env` — see
"Adapter env contract" below):

```
# Bind a DM channel to a session. Replace D0XXXXXXXXX with the DM
# channel ID Slack assigned to your bot's IM with the human user.
gc slack bind-dm D0XXXXXXXXX my-session.cos

# From inside that session (or any session that has seen recent
# extmsg.inbound on a slack conversation):
echo "*my-session.cos:* ack via slack pack" > /tmp/reply.txt
gc slack reply-current --body-file /tmp/reply.txt
```

The reply should land in your Slack DM.

To bind a room (public or private channel) to multiple sessions so
that two or more agents are visible peers and a human can join the
conversation:

```
gc slack bind-room C0XXXXXXXXX \
    my-pack.session-a my-pack.session-b \
    --enable-peer-fanout \
    --binding-owner my-pack.session-b
```

Both sessions then receive an inbound system reminder for every human
message in the channel; `extmsg.inbound` events list both as
conversation members. When the publishing session calls
`gc slack reply-current` (default `--via gc`), gc records the publish
in the conversation transcript and fans out a peer-publication
reminder to the other bound sessions so they see what their peer just
said.

#### A line that names a seat

When a person's line names a seat, the seat gets the line as a targeted turn, in
every channel the adapter reads, also where nothing binds the seat to it. A line
names a seat in one of three ways:

| In the line | Counts |
| --- | --- |
| The mention of the seat's own Slack app | anywhere in the line, whichever app brings it |
| The display name the seat posts under (`gc slack identity`) | anywhere, with or without `@`. Of `Robin, Front Desk Lead` the name `Robin` alone counts too |
| Its handle: a `gc slack handle-alias`, the handle of a mention-only binding, or the agent's name in the company directory | anywhere, only with `@`. Handles are ordinary words such as `ops` |

- A name is a word of its own: `Robinson`, `Robin's` and `desk@robin.example` name
  nobody. After an `@` the case of the letters does not matter; without one the name
  is written as registered. The comma before a title may be left out. Every other
  sign of a registered name counts, also at the ends: `R&D Desk` and `R D Desk` are two
  names, and so are `C++` and `C`, or `Desk!` and `Desk`. Behind a name that is
  registered without one, a period, a comma, an exclamation mark or a question mark is
  the sentence's. No name goes on across a mention, a link, the end of a line or another
  `@`: `@ops @desk` names two seats, also where a third one is called `Ops Desk`.
- When several registrations fit the same words, the longest match decides (`Robin, Back
  Office Lead`). Of two as long, the one whose signs stand there as registered comes
  first; then, behind an `@`, one that is registered with an `@` of its own; then the one
  with the same small and capital letters. Those that are still equal are all meant: for
  `Robin` alone all of them get the line, except one that only posts through another
  seat's app (a posts-only row). A worker that posts under a seat's name leaves the line
  to the seat.
- The seat gets one copy, in the form of a mention-only delivery (below), with the
  whole line and the note `Targeted: this message names you.` Everybody else gets the
  line as before. A seat that the line reaches anyway, as a reader of the room, as a
  listener or by the handle that the line opens with, gets no second copy. The room's
  own copy says whom the line names (`[Targeted: this message names @planner]`).
- In a company room a member that is named is woken as `targeted` in the session that
  the room's row names, if the room's `mention_wake` lists it; the ambient readers keep
  their wake. The line goes to no other session of that member. When the room has no row
  for it, the receipt has a failed target, the line gets its ⚠️ and a mail goes out:
  repair the row and run `gc slack company-redrive`. A seat that is no member gets a copy
  of its own. A mention of an app keeps
  the company room's rules
  ([docs/company-rooms.md](docs/company-rooms.md#routing-contract)).
- A direct message reaches nobody else. Nor does a group direct message that a
  seat's own app is in: there the mention of an app wakes its seat, as before. In one
  with the main app alone a mention counts, and a typed name only with `@`. While the
  adapter has no record of what a conversation is, no copy goes out, for a day at most.
  Nor does one while Slack has not said of every registered app whether it is in the
  group. An app whose sign-in cannot be read counts as one of which nobody has said it.
  The adapter does not ask Slack for a name's sake.
- A seat that lives in another city (its `bind-company-dm` names one) is not reached,
  except as a member of a company room.

**The copy is owed to one session.** Before Slack has its answer, the adapter puts on
record which words of the line can name a seat: their places in the text, and no name.
Then it reads the words and its registrations as they stand, and asks gc whose each name
is at that moment. From gc's answer on the copy is owed to that session, by its id, and
nobody asks about that word again. Until then every try begins anew: when a handle moves
to another session meanwhile, the line goes to the session that has it when gc answers.
No text goes out to a name.

- The copy counts as delivered when the session's own transcript shows the line, and
  not when gc says that it typed it. A message that quotes the line does not count.
- When the session ends first, the adapter looks into its transcript once more. Without
  the line there, the copy goes to the live session of the same configured seat, by the
  name in gc's own record of the ended one. When nobody has the seat, gc is asked to
  start it, with no word of the line. A worker has no such successor. While gc does not
  serve that transcript, the copy waits ten minutes at most. The next session is then
  told that the one before may have read the line.
- After a restart the adapter posts only a copy that never went out, or that gc refused.
  It looks for one that gc typed, or whose end is unknown, and does not post it again.
  Such a copy ends when the session shows the line, when the session ends, or after a day.
  It also looks first when the handle that the line opens with, or a listener, can have
  brought the line before the restart.
- Everything else sets the copy aside with its reason. When the session ended without a
  successor, no registration fits the word any more, a day passed or gc refused the line
  for good, the line has its ⚠️ and a mail goes out. When a person ended the copy, or the
  name did not mean the seat after all, the receipt alone says so.

**"Cannot tell" is an answer of its own.** The adapter never takes it for a yes or a no.
It cannot tell while gc does not answer, while a list of registrations (the company
directory, the bindings) is there and cannot be read, while the line cannot be read again
from Slack, or while its own record cannot be read. Then the line goes to no seat, and
the adapter goes on asking, for a day at most. The room's own copy goes out as always.

- After five minutes the line has its ⚠️; after ten while it is on its way to the session
  by another road. A mail goes out with it, and names the lines that wait. There is one
  mail for one cause while the cause lasts, whatever number of lines it holds. A session
  that takes or reads none of its lines is such a cause too. A line that is set aside after
  that day has its ⚠️ and no second mail. What is older than a day when the adapter starts
  is set aside, with one mail for all those that nobody was told about.
- The seat's newer lines wait behind such a line for five minutes at most, in company
  rooms too, when it can be for the same seat. They wait the same way behind an older copy
  that did not go out yet, or that the seat's next conversation or next session has to get
  first. A copy waits like that behind an older line that a company room still has for the
  seat.
- When a batch of lines went into a room as one text, only the adapter's own note says
  that a line was in it. A message that quotes a batch proves nothing.

**An edited line is another line.** When the sender changes or deletes the line in Slack,
a copy that did not go out yet is set aside, and the names of the new text are asked like
those of a new line. A copy that went out is looked for as before, and its words are not
posted again: when the new text names the same seat, and the older copy was refused or
never read, the seat gets the new words.
The adapter reads Slack's notice of an edit for a line that still has a word asked or a
copy that no session is known to have, and for no other. When the notice lacks the text or
a well formed time of the edit, the line is read again from Slack. In a company room the
text stays as it was admitted.

For each notice that it reads, the adapter logs which of the two were there, and never a
word of the text: `named seat: edit notice chan=<channel> ts=<line> text=<yes or no>
edited_ts=<yes or no>`.

**An answer follows a delivery by id.** `gc slack reply-current`, `react` and `upload
--thread-current` answer the session's newest line when no conversation is named. A line
counts as the session's own when gc's record of it, or the adapter's note of the delivery,
has the session's id. A name counts only when it is the lasting name of the session's seat
in gc's own record (`teams.it` and `teams__it`, as gc runs it, are one name): a handle alias
or a worker's alias can be another session's by now.
When the newest line is known by such a name alone, the command sends nothing, not to an
older line either, and asks for `--conversation-id`. The notes are in memory: after a
restart of the adapter this lasts until the next line comes.

Three more rules:

- A seat that reads a channel in digest mode gets the line with the digest. Its own copy
  goes out only when the digest is ten minutes overdue without the line.
- gc gives a new channel to the city's default seat with the first line it gets there.
  So the copy for a seat that this line names waits for the room's own copy, ten minutes
  at most, and goes out only when gc did not give the channel to that seat.
- When a seat is given up, take its name away (`gc slack identity --session ID
  --remove`): else each line that has the name is marked ⚠️, because it cannot be
  delivered.

`gc slack seat-copies` lists what is owed, and with `--set-aside` what was not delivered
and why. `--end` ends one copy or one word, never more
([help](commands/seat-copies/help.md)). The records are receipts in the ingress folder
(`SLACK_COMPANY_INGRESS_DIR`), in every room: `seat_asked` has the places of the words
that are asked, `seat_rows` the open copies and `seat_rows_done` the ended ones. Outside
company rooms such a receipt has the kind `seats` and none of the line's text: a
fingerprint of it stands in `seat_text`, and Slack's time of the last edit in
`seat_edited`. After a restart the adapter reads the line again from Slack. Where it has
no road for missed lines it cannot do that, and the line is set aside after a day.

A receipt stays while it owes a copy or asks a word, and seven days after the last one
ended. An older adapter does not know these fields: it posts none of the open copies, and
it takes the receipt away seven days after the line. So run `gc slack seat-copies` before
you go back to one, and tell the seats yourself.

#### Mention-only rooms

A room that is mostly someone else's lane should not wake a session on
every message, but an UNBOUND room delivers nothing to it — not even
@mentions of its own bot user. `--mentions-only` is the middle ground:

```
gc slack bind-room C0EXAMPLE2 mayor --mentions-only
```

When there are no ambient gc participants or explicit bindings, this also
holds the room in a **zero-participant conversation group** and removes the
sticky agent binding made by the city's `extmsg.default_route`. gc checks a
direct binding before group routing, and never applies a default route to a
grouped room (`internal/config/extmsg.go` and `internal/extmsg/inbound.go` in
gc). Removing only the binding would let the next line recreate it. The
command checks live gc records, preserves ambient routes, and reports
`group_held` plus `unbound_bindings`; `gc slack status` shows the live hold
state or an unreadable-state diagnostic. `--no-group-hold` keeps registration
alone and leaves any existing hold untouched. Restore ambient routing with
`bind-room ROOM SESSION --group-only` or `--binding-owner SESSION`; this adds
a participant and clears the hold. Remove that session's mention-only
registration first if it has one (DELETE endpoint below). While held, ambient
lines wake no gc session; read them with `gc slack read --conversation-id ROOM`.

The pack serializes its own `bind-room` commands, verifies the group before
removing a binding, and aborts with exit 1 and a partial hold result if a
fresh inspection detects a changed binding. Results and config name the
`unbind_filter` used. gc has no atomic binding-ID/caller-provenance delete,
so an external same-agent rebind can still race the final unbind; serialize
external routing edits until the gc-side conditional-unbind follow-up lands.
See [bind-room help](commands/bind-room/help.md) for the lock scope and API
limitations. Unreadable hold diagnostics make `gc slack status` exit 2.

The session is registered with the adapter (`POST
…/svc/slack/mention-only`) and NOT added as a gc participant, so gc's
every-message fan-out never reaches it. The adapter instead injects a
`Slack mention-only room delivery` reminder into the session only when
a message

- @mentions the adapter's bot user (or arrives as `app_mention`), or
  addresses the session's handle (`@handle: …`, a User Group mention
  mapped to it, or a thread-sticky handle); or
- is a reply in a thread whose root or an earlier reply the session
  posted through this adapter (own-thread registry fed by `/publish`
  and `/publish-file`; threads that predate the registry fall back to a
  scan of the thread for the bot's own user).

Everything else in the room is dropped for that session (still
readable via `gc slack read --conversation-id C…`). Ambient
participants of the same room, the room's channel copy to gc, and the
`@handle:` alias dispatcher are unchanged; a message the alias
dispatcher already injects into the same session is not delivered
twice. Slack's message/app_mention twin pair collapses to one
injection. `gc slack reply-current --thread-current`, `gc slack react`,
and `gc slack upload --thread-current` resolve mention-only deliveries
through the adapter's delivery log (`GET
…/svc/slack/mention-only/deliveries?session_id=…`) and publish via the
adapter, because the session holds no gc binding for the room. A delivery
stays *provisional* in that log until gc establishes it: a confirmed
delivered result, or a `pending` receipt the adapter follows to gc's
conclusion. A provisional delivery never outranks a confirmed one, a gc
inbound or a company pointer (it is used only when the session has no other
delivery), so a session answering another conversation cannot send a
`--thread-current` upload into a room whose injection gc has not delivered. A `no_route` receipt, or a held injection gc
concludes lost, removes the delivery and marks the message ⚠️. An
injection whose end the adapter does not know is looked for in the session
([above](#lines-for-seats-and-mention-only-sessions)); given up, it
stays provisional, with ⚠️ (gp-00be). The
reminder itself prescribes the bindingless
`gc slack publish-to-channel --conversation-id C… --thread-ts <root>`
form, which no company-room pointer can divert. `reply-current` consults
the mention-only delivery log *before* its company-room/DM dispatch: a
mention-only delivery newer than the session's company current-turn
pointer (or the one `--turn-ts` names) is answered through the adapter;
an explicit `--turn-ref`, `--origin-ts` or `--kind room|dm|mpim` still
pins the company turn. Inspect bindings with `gc slack status`, the registry file
(`SLACK_MENTION_ONLY_BINDINGS_FILE`), or `GET …/svc/slack/mention-only`;
remove one with `DELETE …/svc/slack/mention-only?channel_id=&session_id=`.

Imported company rooms are covered as well: their events are consumed
by the company gateway (which delivers to the room's company members),
and the gateway runs the mention-only lane for every registered session
outside company membership — once per admitted message, human-authored
only, same selection rules. A mention-only binding for a session that
is a company member of the room is skipped (its gateway delivery is the
copy). A session bound ambiently to the room is refused for
`--mentions-only`; after its gc-side membership is removed, re-run with
`--replace-ambient` to drop the stale entry from the pack config's
record, which is what the conflict check reads (it compares the
session's gc id, alias and session name alike). In a company room "the
bot was @mentioned" means the SWITCHBOARD's bot user. The manifests
assume only the switchboard app subscribes `app_mention`; set
`SLACK_APP_ID` (and ideally `SLACK_SWITCHBOARD_BOT_USER_ID`) so a persona
app's copy of an event is never read as a switchboard mention — with
`SLACK_APP_ID` unset, every delivering app's `app_mention` and bot user
id are taken as the switchboard's. Delivery is at-least-once: the
sessions the lane reached are recorded on the durable ingress receipt,
so Slack redeliveries after a restart are not injected again.

`--binding-owner SESSION` is what makes outbound publishes (and
therefore `gc slack reply-current --via gc`) actually work: without a
direct binding, `/extmsg/outbound` has no `SessionBindingRecord` to
resolve the conversation through and the publish is rejected, even
though peer fanout still fires on inbound. The owner must be one of
the participants — prefer the session that "owns" the room from gc's
perspective. Pass the gc session id (e.g. `gc-77139`) when alias
resolution semantics matter; for stable named sessions, the alias
works too.

Every run must declare which of the two shapes it wants: pass
`--binding-owner SESSION` for a room with an outbound publisher, or
`--group-only` for a purely group-routed room. `--group-only` removes
*every* active direct binding for the conversation — including ones
created by other tooling — so that none can shadow the group route,
and it prints each removed binding to stderr. Because that removal is
destructive, it is never the default: a run with neither flag is
rejected before any API call rather than quietly sweeping the room's
publisher. Re-running `bind-room` on an owned room therefore has to
name the owner again.

### Threaded replies

Text publishes report Slack acceptance separately from readback confirmation.
Receipts with a message timestamp remain successful; readback uncertainty is
visible in metadata and CLI stderr. See the [delivery-evidence contract](docs/delivery-evidence.md)
for receipt fields, retry behavior, and durable receipt lookup.

When a human replies inside a Slack thread, the text the session
receives starts with a `[reply in thread …]` anchor line naming the thread
root's ts and, on the first reply of the thread this context sees, the
parent's first line; gc's `ts=<ts> (thread=<root ts>)` line repeats the
root at the end. The parent line is left out when the context below quotes
the parent. (Earlier versions also
sent a `[slack thread_ts=<root ts>]` marker line; it carried the same ts
a third time and was dropped.) After the anchor comes the earlier
thread context: the root
message's text, even when a bot posted it (shown as
`[bot <bot id>]: ...`), plus any human messages newer than the last
reply this session already received. Messages the session already had
(its own turns, the root once quoted, its own posts) are counted, not
quoted, and a thread with nothing new carries no context line. That
record follows the session's context: after a handoff, a reset, a
compaction (a fall in `context_pct`) or `gc slack context-reset`, the
next reply quotes the thread whole once. Other bot messages, and messages
with no text (a file-only root, for example), are left out. If the adapter cannot fetch the thread from Slack, the
anchor is followed by `Thread parent could not be fetched.`
instead of the context. `gc slack reply-current` already answers in
the thread; with `gc slack publish-to-channel`, pass the root ts as
`--thread-ts`. Messages outside a thread arrive without the anchor.

## Adapter as a proxy_process service

Phase A of the in-pack adapter (tracked as bd `gc-5rz`) lets gc
supervise the adapter as part of the city's services. The adapter
binds a Unix domain socket for the `/publish` endpoint that gc reaches
via the extmsg HTTP adapter, and gc reverse-proxies `/svc/slack/*` to
that UDS. The public Slack webhook (`/slack/events`) still terminates
at the adapter's TCP `:8775` so Tailscale Funnel and Slack's signing
secret verification are unchanged. The same binary runs in both modes
— the legacy `nohup ./run.sh` deployment is preserved as a rollback
target.

### What gc injects vs. what stays in the env file

`proxy_process` injects the controller-managed env at start time:

- `GC_SERVICE_NAME=slack`
- `GC_SERVICE_SOCKET=/tmp/gcsvc-<uid>/<hash>/slack-*.sock`
- `GC_SERVICE_URL_PREFIX=/svc/slack`
- `GC_SERVICE_STATE_ROOT=.../.gc/services/slack`
- `GC_SERVICE_RUN_ROOT=.../.gc/services/slack/run`

Note: `GC_API_BASE_URL` and `GC_CITY_NAME` are NOT injected by the
controller for `proxy_process` services — they must be present in the
env file you source before `gc start`, so the supervisor inherits them
and passes them down to the spawned adapter.

When `GC_SERVICE_SOCKET` is set, the adapter:
- skips its `LISTEN_INTERNAL` TCP listener and binds the UDS instead;
- computes its self-registration `CallbackURL` as
  `$GC_API_BASE_URL + $GC_SERVICE_URL_PREFIX` (gc's extmsg HTTP adapter
  appends `/publish` itself when calling out, so the registered base
  URL must NOT include `/publish`);
- still binds public TCP for `/slack/events`;
- still serves `/healthz` on the UDS so the controller's `health_path`
  probe succeeds.

### Adapter env contract

The full adapter env contract — what the binary at
`slack-full/adapter/main.go` reads — is enumerated in the
package docstring at the top of that file. Summary:

**Must-set** (no default; adapter exits at startup if missing):

| Var                    | Purpose                                                            |
| ---------------------- | ------------------------------------------------------------------ |
| `SLACK_WORKSPACE_ID`   | Slack team id (e.g. `T0XXXXXXXXX`).                                |
| `SLACK_BOT_TOKEN`      | `xoxb-…` token. Scopes: `chat:write`, `reactions:write`, `files:write`, and `chat:write.customize` for per-session identity overrides. |
| `SLACK_SIGNING_SECRET` | Used to verify HMAC signatures on `/slack/events` requests.        |
| `GC_CITY_NAME`         | gc city the adapter posts inbound + session-message traffic to. Matches `[workspace].name` in `city.toml`. No fallback default — the adapter fails fast rather than silently route to a wrong city. |

**Optional override** (sane default; set to override):

| Var                            | Default                                          | Purpose                                                                         |
| ------------------------------ | ------------------------------------------------ | ------------------------------------------------------------------------------- |
| `LISTEN_PUBLIC`                | `:8765`                                          | Public listener for `/slack/events` (bind `0.0.0.0` if fronted by a tunnel).    |
| `LISTEN_INTERNAL`              | `127.0.0.1:8766`                                 | Loopback listener for `/publish`. Ignored under proxy_process mode.             |
| `INTERNAL_CALLBACK_URL`        | `http://127.0.0.1:8766`                          | URL advertised to gc at self-registration. Ignored under proxy_process mode.    |
| `GC_API_BASE_URL`              | `http://127.0.0.1:9443`                          | Base URL for gc's HTTP API.                                                     |
| `ADAPTER_PROVIDER`             | `slack`                                          | Provider name in conversation refs + adapter registration.                      |
| `REGISTER_ON_START`            | `true`                                           | Set `false` to skip `/extmsg/adapters` registration (tests, diagnostics).       |
| `HANDLE_PREFIX`                | `@`                                              | Leading address token for keyword routing. Empty disables routing.              |
| `IDENTITY_STORE_PATH`          | `<GC_CITY_PATH>/.gc/slack/identities.json` (or `/tmp/gc-slack-adapter/identities.json`) | JSON file backing the per-session `chat:write.customize` identity registry. See "The move from `/tmp`" below. |
| `HANDLE_ALIAS_STORE_PATH`      | `<GC_CITY_PATH>/.gc/slack/handle-aliases.json` (or `/tmp/gc-slack-adapter/handle-aliases.json`) | JSON file backing the cross-channel handle → session-id alias registry. See "The move from `/tmp`" below. |
| `SLACK_MENTION_ONLY_BINDINGS_FILE` | `<GC_CITY_PATH>/.gc/slack/mention_only_bindings.json` (or `/tmp/gc-slack-adapter/mention_only_bindings.json`) | JSON registry of mention-only room bindings written by `gc slack bind-room --mentions-only` (`POST`/`DELETE …/mention-only`): channel id → sessions woken only by bot @mentions, handle addresses, and replies in threads they posted in (jg-vobf70). Persisted; survives restarts. |
| `SLACK_OWN_THREADS_FILE`       | `<GC_CITY_PATH>/.gc/slack/own_threads.json` (or `/tmp/gc-slack-adapter/own_threads.json`) | JSON registry of (channel, thread root) → sessions that posted there via `/publish` / `/publish-file`; read by the mention-only lane for thread follow-ups. Bounded (oldest-updated evicted); a miss falls back to scanning the thread for the bot's own user. |
| `SLACK_SUBTEAM_ALIAS_FILE`     | `<GC_CITY_PATH>/.gc/slack/subteam-aliases.json` (or `/tmp/gc-slack-adapter/subteam-aliases.json`) | JSON map of Slack User Group ("subteam") IDs → gc handles, hand-edited or written by `gc slack sync-subteam-aliases`. Required to route the unlabeled `<!subteam^Sxxx>` mention shape; the labeled `<!subteam^Sxxx\|@handle>` / `<!subteam^Sxxx\|handle>` shape is gated by `HANDLE_ALIAS_STORE_PATH` instead. Read-only at runtime; SIGHUP or restart to reload. |
| `SLACK_USER_ALIAS_FILE`        | `<GC_CITY_PATH>/.gc/slack/slack-user-aliases.json` (or `/tmp/gc-slack-adapter/slack-user-aliases.json`) | JSON map of bare gc handle → raw Slack target ID — a user (`Uxxxx`/`Wxxxx`) or User Group (`Sxxxx`). The **outbound** inverse of `SLACK_SUBTEAM_ALIAS_FILE`: `/publish` and the company-room commands rewrite `@handle` body tokens to Slack mention syntax (`<@Uxxxx>` / `<!subteam^Sxxxx>`) so they render as clickable, notifying mentions instead of literal text. Only handles present in the map are rewritten — unmapped handles stay literal (fail-safe, no surprise pings). The `@` is only treated as a mention at a left word boundary, so email-like `user@host` strings are left intact. Hand-edited (operator-curated allowlist); read-only at runtime, SIGHUP or restart to reload. |
| `INBOUND_FILE_STORE`           | `/tmp/gc-slack-adapter/inbound`                  | Directory for downloaded inbound Slack file attachments.                        |
| `INBOUND_FILE_TTL`             | `168h` (7 days)                                  | Janitor retention. `0` disables sweeping.                                       |
| `INBOUND_FILE_SWEEP_INTERVAL`  | `1h`                                             | Janitor scan period. `0` disables sweeping.                                     |
| `SLACK_DISPATCH_CONCURRENCY`   | `50`                                             | Cap on in-flight inbound-dispatch goroutines (slash-command, slack-event, alias-resolved). On saturation the adapter drops the dispatch with a `dispatch queue full` log line; the inbound POST itself is not affected. Must be a positive integer; 0/negative/non-numeric values fail at startup. (sec-S-04) |
| `SLACK_UNLISTED_BOT_TAGS_PER_HOUR` | `6`                                          | How many native tags of the adapter's bot user one bot outside `peer_bots.json` may deliver an hour, marked as an outside party's words. Over it, tags are held for the channel's next delivery and alarmed to the mayor. `0` delivers none. Negative or non-numeric values fail at startup. See [Peer posts](adapter/SETUP.md#peer-posts). (gp-expz) |
| `SLACK_PEER_BOT_TAG_STATE_PATH` | `<GC_CITY_PATH>/.gc/slack/peer_bot_tag_alarms.json` | Where each bot's tag-alarm quiet hour, held tags and outstanding alarm key survive a restart, so a restart neither alarms again inside the hour nor sends one alarm twice. Set but empty keeps them in memory only. (gp-00be) |
| `SLACK_APP_TOKEN`              | unset                                            | `xapp-…` app-level token (`connections:write`). Enables the **Socket Mode** inbound transport: the adapter dials out to Slack over a WebSocket and receives events/slash-commands/interactions with no public Request URL (gp-3og). Unset = HTTP Events API only. |
| `SLACK_SOCKET_MODE`            | `auto`                                           | Socket Mode policy: `auto` (connect iff `SLACK_APP_TOKEN` is set), `on` (require the token; fail startup without it), `off` (never connect — rollback lever). |
| `SLACK_LIVENESS_STALL_AFTER`   | `10m`                                            | Inbound-liveness watchdog: with zero inbound events for this long, probe watched channels' history (`conversations.history` via the bot token) for human messages the adapter never received, and **alarm** if any exist. `0` disables the watchdog. |
| `SLACK_LIVENESS_CHANNELS`      | unset                                            | Comma-separated channel ids the watchdog always probes. Channels seen in live traffic are learned automatically; pin the critical ones so an outage present from boot is still detected. |
| `SLACK_LIVENESS_ALERT_CHANNEL` | unset                                            | Channel id that receives a `chat.postMessage` alarm when a stall is confirmed (outbound is independent of the dead inbound path) and a note when a backfill replays recovered messages. Unset = log-only. |
| `SLACK_LIVENESS_STATE_PATH`    | `<GC_CITY_PATH>/.gc/slack/inbound_liveness.json` (or `/tmp/gc-slack-adapter/inbound_liveness.json`) | Persists per-channel watermarks + last-inbound so a restart backfills the downtime gap. Set-but-empty (`SLACK_LIVENESS_STATE_PATH=`) disables persistence. |
| `SLACK_BACKFILL_MAX_WINDOW`    | `1h`                                             | How far back a reconnect / restart / watchdog backfill reads channel history when replaying missed messages through the normal inbound pipeline. `0` disables replay (watchdog alarms only). |
| `SLACK_INSTALL_CHECK`          | `observe`                                        | Install check on the legacy path (see "Install check"): `observe` logs and counts what it would refuse; `enforce` refuses `FOREIGN` and `UNPROVEN` events once `auth.test` arms it. Any other value stops the adapter at start. |
| `SLACK_ENTERPRISE_ID`          | unset                                            | Enterprise Grid org id (`E…`). Set only when every installation of this app inside that org is this adapter's: events for any of them are then `OWN-ORG`. |
| `SLACK_INSTALL_CHECK_DIR`      | `<GC_CITY_PATH>/.gc/slack/install-check` (or `/tmp/gc-slack-adapter/install-check`) | Folder of the refusal records (`YYYYMMDD.jsonl`, fields only) and `mail-limits.json`. |
| `SLACK_INSTALL_CHECK_RETENTION_DAYS` | `30`                                       | UTC days of refusal records kept (1..365; anything else stops the adapter at start). |
| `SLACK_INSTALL_CHECK_ARM_RETRY` | `5s`                                            | First wait before retrying a failed `auth.test` under `enforce`, doubling to one minute. Must be a positive duration; anything else stops the adapter at start. |
| `SLACK_DELIVERY_RECEIPT_GATE` | `on` | Require complete delivery evidence before concluding a same-message claim. Channel, DM and alias failures use the durable hold policy above; mention-only sends retain their separate follow-up policy. Pending receipts are polled before any repost. Fresh traffic without receipts keeps legacy commit-on-2xx behavior; outstanding recovery holds without proof require a hand check. `off` disables receipt gating. |

**Permissions:** `IDENTITY_STORE_PATH`, `HANDLE_ALIAS_STORE_PATH`, and
`INBOUND_FILE_STORE` are written with `0o700` directories and `0o600`
files so contents are readable only by the adapter's UID. On startup
the adapter additionally tightens any pre-existing files/directories
that are looser (one-shot migration for legacy `/tmp/gc-slack-adapter/`
trees from earlier versions). Operators using a custom-mode parent
(e.g. setgid for shared-group access) should set the perms before
adapter start; the tightener preserves setuid/setgid/sticky bits and
never loosens an operator-tighter mode. For multi-tenant hosts,
override these paths to a host-private location explicitly created
with `0o700`. The proxy_process Unix domain socket
(`GC_SERVICE_SOCKET`) is also chmod'd to `0o600` after bind as
defense-in-depth on top of its `0o700` controller-managed parent
directory at `/tmp/gcsvc-<uid>/<hash>/`.

**The move from `/tmp`** (gp-s7ava): older versions kept the identity and
handle-alias stores in `/tmp/gc-slack-adapter/` in a city too, where a
reboot deletes them. A start with `GC_CITY_PATH` set and no path given
copies each old file into the city, once: only while the city has no
such file yet. The old file stays where it is. The log says `took over
the records of …`, or why that failed; the adapter starts either way.
To move from another folder, copy the files by hand before the start.

**Controller-injected** (proxy_process mode only — gc sets these when
the adapter runs as a `[[service]]`; do not set them by hand):
`GC_SERVICE_NAME`, `GC_SERVICE_SOCKET`, `GC_SERVICE_URL_PREFIX`,
`GC_SERVICE_STATE_ROOT`, `GC_SERVICE_RUN_ROOT`. See
"What gc injects vs. what stays in the env file" above.

### SIGHUP-driven reload

Five of the adapter's registries are written by `gc slack` CLI
commands and read by the adapter at startup:

| Registry             | File                          | CLI writer                      |
| -------------------- | ----------------------------- | ------------------------------- |
| Apps                 | `apps.json`                   | `gc slack import-app`           |
| Channel mappings     | `channel_mappings.json`       | `gc slack map-channel`          |
| Rig mappings         | `rig_mappings.json`           | `gc slack map-rig`              |
| Room launch mappings | `room_launch_mappings.json`   | `gc slack enable-room-launch`   |
| Subteam aliases      | `subteam-aliases.json`        | `gc slack sync-subteam-aliases` |

Send `SIGHUP` to the running adapter to pick up CLI-driven changes
without a full restart:

```
pkill -HUP gc-slack-adapter
```

Reload is all-or-nothing across the five files — a single parse
failure (corrupt JSON, unknown `target_kind`, missing required field,
file >10 MiB) aborts the cycle with the live in-memory state
untouched. Errors are logged at WARN; the adapter keeps serving.

A missing file is a **no-op** (live state is preserved). To clear a
registry, write an empty JSON object instead of removing the file:

```
echo '{}' > <city>/.gc/slack/channel_mappings.json
pkill -HUP gc-slack-adapter
```

The other three registries — `IDENTITY_STORE_PATH`,
`HANDLE_ALIAS_STORE_PATH`, and the thread-session store — are
**adapter-owned**: written in-process by the adapter itself (via
`/identity`, `/handle-alias`, and the launcher), not by the CLI, so
they do not participate in SIGHUP reload. Do not hand-edit them while
the adapter is running — it rewrites them from its in-memory state at
will, so manual edits are silently overwritten. The five files in the
table above are the operator-editable surface; everything else under
the store paths belongs to the adapter.

`apps.json` is the one file written from **both** sides (the CLI's
`import-app` and the adapter's OAuth callback). The adapter
generation-stamps its reload snapshots so a SIGHUP racing an OAuth
callback re-stages instead of rolling the in-memory view back to the
pre-callback state; if the log shows `apps registry commit skipped`,
re-send the SIGHUP.

**Reserved state filenames**

Acknowledged delivery reserves names beginning with `.acked-` in both
`<city>/.gc/slack/acked-delivery/` and `<city>/.gc/slack/`. At startup
the adapter treats every regular file named `.acked-<suffix>` as an
interrupted save and removes it, even if another tool created it. It skips
both directories if it cannot lock the ledger directory exclusively.
Choose a different prefix for other files in these directories, including
any custom `SLACK_PEER_BOT_TAG_STATE_PATH`.

**Consumer-specific** (referenced by deployment scripts and prompts in
sibling tooling, not by the adapter binary): variables consumed by
`deliver-rollup.sh`, `resolve_rig_channel.py`, etc., live with the
consumer pack and are documented there. The adapter has no opinion on
what handles map to which sessions — that's `/handle-alias` registry
content, set by the consumer at deploy time.

### Slack secrets — placement

Recommended placement for the four must-set vars (and any overrides):
`${XDG_CONFIG_HOME:-$HOME/.config}/gc-slack-adapter/env` (`0600`
perms). Source the file before `gc start` so the adapter inherits
the env via `os.Environ()`. Under systemd-managed deployments, drop a
unit override that points
`EnvironmentFile=-…/gc-slack-adapter/env` at the same path so the
supervisor passes the env to its `proxy_process` children. Phase B
will move the env-file path into pack config; not yet wired.

```
SLACK_WORKSPACE_ID=T0XXXXXXXXX
SLACK_BOT_TOKEN=xoxb-...
SLACK_SIGNING_SECRET=...
GC_CITY_NAME=<your-city-name>
```

Keep the file to comments and plain `NAME=value` lines, with or without
`export`, and put single quotes around a value that holds spaces or shell
characters. The adapter sources the file, but the `gc slack` commands only
read it. If any line needs a shell (an `if`, a function, a second command,
`$NAME`, `$(...)`, `~`), the commands use nothing from the file, as if it
were missing, and say so in one line on stderr that names the file.

### Cutover sequence

```
# 1. Build the adapter binary in place (source colocated with the pack).
#    Optional: the [[service]] command is adapter/run.sh, which rebuilds
#    gc-slack-adapter itself when the binary is missing (e.g. after
#    `gc import install` re-materialized the pack cache git-only).
( cd slack-full/adapter && go build -o gc-slack-adapter )

# 2. Source the secrets so the supervisor inherits them.
#    Optional: run.sh sources this same file itself at service start
#    (override the path with GC_SLACK_ADAPTER_ENV — if you set it, the
#    file must exist: run.sh refuses to start on ambient credentials
#    rather than post to whatever workspace is in the environment).
set -a; source "${XDG_CONFIG_HOME:-$HOME/.config}/gc-slack-adapter/env"; set +a

# 3. Stop any manually-managed adapter that may still be running
pkill -f gc-slack-adapter || true

# 4. Reload the city so the [[service]] block from slack-full registers
gc reload   # or: gc supervisor reload

# 5. Verify the service is ready
gc service list                            # expect: slack proxy_process ready
curl --unix-socket "$(gc service show slack --json | jq -r .socket)" \
     http://x/healthz                      # expect: 200, first line "ok",
                                           # then dispatch_dropped_total=N
                                           # (inbound events dropped because
                                           # the dispatch pool was saturated;
                                           # a growing N means raise
                                           # SLACK_DISPATCH_CONCURRENCY)

# 6. Verify outbound publish through gc (replace the placeholders).
#    GC_API_BASE_URL defaults to http://127.0.0.1:8372 on a single-host
#    deployment; GC_CITY_NAME is the directory-name of your city.
curl -s -X POST -H "Content-Type: application/json" -H "X-GC-Request: cutover" \
  -d '{"session_id":"<bound-session>","conversation":{"scope_id":"<city>","provider":"slack","account_id":"T0XXXXXXXXX","conversation_id":"D0XXXXXXXXX","kind":"dm"},"text":"*cutover:* hello"}' \
  "${GC_API_BASE_URL:-http://127.0.0.1:8372}/v0/city/${GC_CITY_NAME:-<city>}/extmsg/outbound" \
  | jq '.Receipt.Delivered'                # expect: true

# 7. Verify inbound — send a Slack DM to the bot, then:
gc events --city "${GC_CITY_NAME:-<city>}" --type extmsg.inbound --since 2m
```

**Rolling back the adapter binary**

> after a rollback, a 'did not reach the session' mail for a line queued before it is expected: read the room before acting on it

Rolling back to PR #192 while a split room delivery is active can repost
the whole room and also send the saved direct retry, causing duplicates.

Before switching to a version from
before PR #192, check for live `queued_handoff` entries. If possible, let
them settle first. Older adapters honor the no-replay guard but count each
such line as a hand check. Their dead-letter alarm can mail “a message did
not reach the session” while gc still has the line queued. The version from
PR #188 also leaves the line blocked if gc later reports failure. Check the
session transcript and receipt before acknowledging a delivered line or
recovering a confirmed loss. The alarm alone is no reason to resend.

To roll back the service configuration, remove (or comment out) the `[[service]]` block in
`pack.toml`, `gc reload`, then restart the manual adapter via the
legacy script:

```
( cd slack-full/adapter \
    && nohup ./run.sh > /tmp/gc-slack-adapter/run.log 2>&1 & disown )
```

The adapter ignores `$GC_SERVICE_SOCKET` when unset and falls back to
TCP-only mode, so the same binary serves both deployments.

### Known foot-guns

- **Two adapters running.** If you forget step 3 and the manual
  adapter stays up while gc starts the proxy_process one, the second
  one waits for the port or the spool lock of the first. Symptom: the
  service stays at `starting`, its log says that the port or the lock
  file `is taken`, and after three minutes it exits and gc starts it
  again. Slack still goes through the manual one. Stop that one; the
  service takes over by itself. Both run only when their ports differ
  and they do not share a spool: then both register with
  `/extmsg/adapters`, and outbound publishes go through whichever one
  registered last.
- **Slack signing key missing.** The adapter Fatals at start with
  `missing required env vars: SLACK_SIGNING_SECRET`. Under
  proxy_process this shows up as the service stuck in `degraded`
  state with the env-var name in the reason field. Source the env
  file in the supervisor's launching shell.
- **Funnel rule out-of-band.** Tailscale Funnel `:443 → :8775` is not
  declared in the city. If you reboot the host or `tailscale funnel
reset`, traffic stops landing at the adapter. Re-add the rule
  manually until Phase C lands.

## Where the work that's still missing comes from

The discord pack ships ~350K LOC of Python service code; the bulk of
that is provider-agnostic state-machine logic for room peer fanout,
launcher mode, slash-command intake, and workflow status projection.
A meaningful chunk should eventually become a shared `extmsg-pack-lib`
or similar so slack/discord/teams/etc. don't all reimplement it.

For now we're porting feature-by-feature, against real usage from the
oversight-rig pack.
