# line

**DRAFT.** LINE as a door into a city's mayor: the people of a business write
to a LINE Official Account, one-to-one or in a group it has joined, and the
mayor answers there. Every test in this pack runs on stand-ins; nothing here
has met a real LINE account yet (see [What is not proven](#what-is-not-proven)).

The pack is modeled on `whatsapp/`: the same service shape, the same reminder
contract for the mayor, the same journal, dead letters, never-silent piece,
verbs and doctor rows. What differs comes from LINE:

- LINE delivers by a **signed webhook to a public HTTPS address**. The adapter
  takes that webhook on the box itself and checks the signature there.
- LINE gives a bot **no reaction** on a message. The arrival signal is the
  read mark; a finished fact is one fixed line.
- A **reply** inside about a minute is free and a later **push** is counted,
  so the adapter replies when it can, pushes when it must, and holds an
  answer when a push is refused.

LINE's facts below were read on LINE's own pages on 2026-12-08:
the [Messaging API reference](https://developers.line.biz/en/reference/messaging-api/),
[Receive messages (webhook)](https://developers.line.biz/en/docs/messaging-api/receiving-messages/),
[Verify webhook signature](https://developers.line.biz/en/docs/messaging-api/verify-webhook-signature/),
[Messaging API pricing](https://developers.line.biz/en/docs/messaging-api/pricing/),
[Group chats and multi-person chats](https://developers.line.biz/en/docs/messaging-api/group-chats/),
[Character counting in a text](https://developers.line.biz/en/docs/messaging-api/text-character-count/),
[Mark messages as read](https://developers.line.biz/en/docs/messaging-api/mark-as-read/),
[Display a loading animation](https://developers.line.biz/en/docs/messaging-api/use-loading-indicator/),
[Get quote tokens](https://developers.line.biz/en/docs/messaging-api/get-quote-tokens/) and
[Check webhook error causes and statistics](https://developers.line.biz/en/docs/messaging-api/check-webhook-error-statistics/).

## What the mayor gets

The same contract as on Slack, Google Chat and WhatsApp:

- **A reminder for each inbound message** that names the sender (their LINE
  display name), the conversation and the message. A one-to-one chat is the
  conversation `line/<user id>` (kind `dm`); a group or an old multi-person
  chat is `line/<group id>` or `line/<room id>` (kind `room`), the sender is
  the member who spoke, and the first line says whether the message names
  the account.
- **A reply command** under each message:
  `gc line publish --to <conversation_id> --reply-to <message_id> --text-file <path>`.
- **The reactions' fixed meanings**, carried the way LINE allows (next section).

The mayor's rules are in `template-fragments/line-v0.template.md` (the short
form for the prompt) and `skills/line/SKILL.md` (the page it loads before it
answers).

## What stands in for reactions

`reactions.json` is a byte copy of the catalog the other channel packs carry
(`gchat/reactions.json`): each reaction and its one fixed meaning. LINE's
Messaging API has no reaction a bot can place, so:

| The owner must learn | On the other channels | On LINE |
| --- | --- | --- |
| at once, that the message arrived | 👀 placed by the adapter | the message is marked **read** by the adapter, after the event is in its journal; in a one-to-one chat the **loading animation** shows for up to a minute |
| later, that the work is done | ✅ and the other finished-fact reactions, placed by the mayor | the mark and its **fixed line**, sent as one short message that quotes the owner's message: `gc line signal --to … --message … --emoji ✅` |
| that the box cannot answer | never-silent's fixed line | the same, in Japanese or English |

`signals.json` holds one line per catalog row, in Japanese and in English
(the English is the catalog's meaning, word for word). A row that states a
finished fact is the mayor's to send, and only once the fact is true, as on
every other channel.

Two limits to know:

- The read mark means "the box has your message" only when **Chat is on** in
  the account's response settings. With Chat off LINE marks every message
  read by itself.
- The loading animation exists only in one-to-one chats, and shows only
  while the person has the chat open.

## Who can reach the mayor

Anyone on LINE who learns an official account's id can add it and write to
it. So the adapter keeps its own list (`<state>/access.json`):

- **An owner** is a LINE user who sent a live invite code in their
  one-to-one chat. `gc line invite` mints a 6-digit code, good for 24 hours
  and one use. Digits typed full-width count.
- **A group** is admitted when an owner writes in it. Before that the
  adapter passes nothing on and says nothing there. After that every
  member's message reaches the mayor. LINE allows one official account in a
  group.
- **A stranger** gets one fixed line a day asking for the code, by the free
  reply, and reaches nobody. A publish to an id that is neither an owner nor
  an admitted group is refused `unknown_conversation`.

LINE sends the account every message of a group it has joined. Tell the
group's people so.

## Inbound: the gate, the journal, then gc

```
LINE ──HTTPS──▶ the host's edge (TLS) ──▶ adapter: POST <LINE_WEBHOOK_PATH>
                                            1. body ≤ 1 MiB
                                            2. x-line-signature checked over the raw bytes
                                            3. each event journaled, fsynced
                                            4. 200
                                          then, from the journal:
                                            who may reach the mayor · read mark · name · file · gc extmsg
```

- **The public listener serves one route.** `POST <LINE_WEBHOOK_PATH>` and
  nothing else: every other path and method is 404. The request target is
  compared as it came, never parsed, and nothing a caller sends can throw
  out of the handler. The publish and status
  routes live on the private socket behind gc's `/svc/line` proxy and are
  not reachable from the public listener.
- **The signature is the gate.** `x-line-signature` is the Base64 of
  HMAC-SHA256 over the request body with the channel secret as key. It is
  checked in constant time over the bytes as they arrived, before anything
  is parsed. A wrong or missing one is answered 401. LINE publishes no IP
  list and asks that none be used.
- **Journal before 200.** Each event is written to
  `<state>/inbound_journal.jsonl` and fsynced before LINE gets its 200. LINE
  counts a webhook failed when no answer comes within 2 seconds, so nothing
  slow happens before the 200. If the box dies first, LINE has no 200 and,
  with webhook redelivery on, sends the event again.
- **Once.** An event is known by its `webhookEventId`, the same on a
  redelivery: a second copy is dropped. A finished event keeps its id for a
  week and loses its body at the next start.
- **gc's answer decides the rest.** Delivered ends the event. A failure or
  no answer is tried again (after 1 s, 5 s, 15 s, then every minute) for a
  day: LINE keeps no copy a bot can fetch again, so a gc that is down for an
  hour must not cost a message. No route, a refusal, or a day of failures
  ends in the **inbound dead letter**
  (`<state>/inbound_dead_letter/<conversation>.jsonl`) with the whole
  envelope. A repeat is safe: gc keeps one record per `dedup_key`.
- **Other events.** An unsend reaches the mayor as
  `[unsent <id>: …]` and removes the file saved for that message. An edit
  (groups only) reaches the mayor as `[edited <id>: …]` and the new text.
  Leaving a group forgets it. An event in `standby` mode is never answered.
  Event types the adapter does not know are journaled and dropped.

## Outbound: reply, push and hold

- **Reply.** Each message a person sends carries a reply token: usable once,
  and LINE says within one minute, without promising it. The adapter keeps
  each for 50 seconds from the moment it took the webhook. A request (at
  most five messages) goes by the conversation's newest live token. A reply
  is not counted against the account's monthly messages.
- **Push.** With no live token, or when LINE refuses the token, the request
  goes by push. A push is counted, once for every person it reaches. Each
  push carries `X-Line-Retry-Key`, a UUID made from the publish's
  idempotency key, so a retry cannot arrive twice.
- **Hold.** When LINE refuses a push with "You have reached your monthly
  limit.", or the city runs with `LINE_PUSH=off`, the answer is kept in
  `<state>/held_outbound.json` and the publish answers
  `held_monthly_limit` or `held_push_off`. When that conversation next sends
  a message, the held answers go out free on a reply token, oldest first:
  in the same request as the mayor's answer to that message when the mayor
  answers while the token lives; else by themselves, ten seconds before the
  token would lapse; and at once, on the older token, when two messages came
  in a row. So a held answer never takes the token a quick answer needs. A
  held answer older than a day goes to the **outbound dead letter** and the
  mayor gets mail that names the file, not the text. It is never sent late
  by itself. LINE can give the monthly-limit refusal for a moment while
  another delivery is being counted; the adapter holds then too.
- **In doubt.** A reply has no retry key. When LINE gives no answer to a
  reply, the adapter does not know whether it arrived and never repeats it:
  the publish answers `outcome_unknown`. A held answer that rode such a
  reply goes to the outbound dead letter under the same reason, and the
  mayor gets mail.
- **Refused.** Any other refusal by LINE is answered as a permanent failure
  with LINE's status, and the unsent messages go to the outbound dead letter.
- **Length.** A text message holds 5,000 characters, which LINE counts in
  UTF-16 code units (an emoji or a kanji outside the basic plane counts
  two). Longer text is cut into several messages, preferring a line break
  and never inside a character: a surrogate pair, a joined emoji and a kana
  with its combining mark each stay whole. Text is UTF-8 from the file the
  mayor writes to the request LINE receives; nothing trims or re-encodes it.
- **Quote.** `--reply-to` quotes the owner's message on the first message of
  the answer, by the quote token that message brought. Only text, sticker,
  image and video messages bring one.

## Files

A file, image, video or voice message is fetched from LINE when it arrives
(LINE deletes it after a period it does not state) and saved under
`<city>/.gc/line-media/inbound/<conversation>/`, up to `LINE_MEDIA_MAX_BYTES`.
The reminder says where: `[file <name>, <n> bytes; saved at <path>]`. A file
that cannot be saved still reaches the mayor, with the reason.

The mayor cannot send a file: LINE's Messaging API has no file message for a
bot, and an image must be a public HTTPS URL. Neither is in this draft.

## Never silent (opt-in)

`NEVER_SILENT=on` enables the WhatsApp pack's never-silent piece with LINE's
lines: when a message cannot be given to the mayor for three minutes, or the
mayor's session cannot answer (a health file says so), its sender gets one
fixed line, at most once in six hours per conversation, in `LINE_LANGUAGE`.
The operator gets mail with counts and no customer text. The state machine
is the WhatsApp module's, unchanged; see `whatsapp/README.md`, "Never silent".

## Components

| Path | What it is |
| --- | --- |
| `pack.toml` | one `proxy_process` service, `line`, private, `./adapter/run.sh`, health `/healthz` |
| `city-fragment.toml` | `[[extmsg.default_route]] provider "line" agent "mayor"` |
| `adapter/` | Node 20+, plain `fetch`, no package dependency |
| `adapter/src/signature.js` | the webhook's signature check |
| `adapter/src/events.js`, `render.js` | LINE's events to the mayor's reminder |
| `adapter/src/inbound.js`, `journal.js`, `access.js` | the gate, the journal, who may reach the mayor, the arrival signals |
| `adapter/src/outbound.js`, `tokens.js`, `count.js` | reply, push and hold; the reply-token window; length as LINE counts it |
| `adapter/src/signals.js`, `signals.json`, `reactions.json` | the reactions' fixed meanings as lines |
| `adapter/src/deadletter.js`, `never-silent.js`, `media.js`, `lineapi.js` | dead letters, never-silent, files in, the calls to LINE |
| `commands/` | `gc line publish`, `signal`, `invite`, `status` |
| `doctor/` | three rows: env, dependencies, runtime |
| `skills/line/SKILL.md`, `template-fragments/line-v0.template.md` | the mayor's page and prompt fragment |
| `docs/owner-setup-ja.md` | the set-up steps for an account's owner, in Japanese |
| `tests/test_pack.py` | discovery, the doctor rows, the verbs against a fake adapter, the catalog copy |

## Env (names only; values live in the env file)

`adapter/run.sh` sources `$GC_LINE_ADAPTER_ENV`, else
`$GC_SERVICE_SECRETS_DIR/env` (supervised), else
`$GC_CITY_PATH/.gc/services/line/secrets/env`, else
`~/.config/gc-line-adapter/env`. The file holds the channel secret: mode 0600.

| Name | Meaning |
| --- | --- |
| `LINE_CHANNEL_ID`, `LINE_CHANNEL_SECRET` | the Messaging API channel's two values. The secret checks every webhook; the two together mint the adapter's 15-minute access tokens, so no long-lived token is stored |
| `LINE_CHANNEL_ACCESS_TOKEN` | optional: a token used as it is, instead of minting |
| `LINE_WEBHOOK_LISTEN` | `host:port` of the public listener |
| `LINE_WEBHOOK_PATH` | its one route: `/line/webhook/` and 16 or more random letters and digits. The path is not a secret that protects anything (the signature does); it keeps scanners off the route |
| `GC_CITY_NAME`, `GC_API_BASE_URL` | the city and its API |
| `LINE_PUSH` | `on` (default) or `off`. Off: no push is ever sent, and a late answer waits for the conversation's next message. Any other value is refused at start |
| `LINE_LANGUAGE` | the language of the adapter's own fixed lines: `ja` (default) or `en` |
| `LINE_ACCOUNT_ID` | gc's account id for this official account, default `main` |
| `LINE_REPLY_WINDOW_MS` | how long a reply token is used, default 50000, at most 60000 |
| `LINE_HELD_MAX_AGE_MS` | how long an answer is held, default one day |
| `LINE_INBOUND_MAX_AGE_MS` | how long a message gc will not take is tried again, default one day |
| `LINE_MEDIA_DIR`, `LINE_MEDIA_MAX_BYTES` | the inbound file store and its per-file cap (default 25 MiB) |
| `NEVER_SILENT`, `MAYOR_HEALTH_FILE`, `NEVER_SILENT_OPERATOR_CONTEXT`, `NEVER_SILENT_OPERATOR_AGENT` | never-silent, as in the WhatsApp pack |

`LINE_API_BASE_URL` and `LINE_DATA_API_BASE_URL` are test-only and accept
nothing but `http` on loopback: an env value cannot send the channel secret
to another host.

## Setup for a city

The pack takes **one LINE Official Account for the city**, with its
Messaging API channel. Opening the account and its console steps are the
account holder's; `docs/owner-setup-ja.md` lists them in Japanese.

1. Give the box a public HTTPS address for one port, with a certificate from
   a public authority (LINE refuses a self-signed one; TLS 1.2 or 1.3). Any
   HTTPS edge that passes the request body through unchanged will do. The
   signature is checked over the raw body, so the edge must not rewrite it.
2. `gc import add` the pack from this repo; add `line/city-fragment.toml` to
   `city.toml`'s `include` list; create the per-city env file (0600) with the
   six required names.
3. Pre-warm: `(cd line/adapter && ./run.sh --deps-only)`. Start the `line`
   service.
4. In the LINE Developers Console set the channel's webhook URL to
   `https://<the public address><LINE_WEBHOOK_PATH>`, press Verify, turn on
   "Use webhook" and "Webhook redelivery". In the account's response
   settings turn Chat on and the greeting and auto-reply messages off. To
   use a group, turn on "Allow bot to join group chats".
5. `gc line invite`, and give the person the two printed lines.
   `gc line status` and the doctor rows show the door.

## Tests

```
cd line/adapter && node --test test/*.test.js
env -u GC_TEMPLATE python3 -m pytest line/tests -q
```

The node suite runs the adapter against a fake LINE Platform and a fake gc on
loopback (`adapter/test/fakes.js`), with a clock the tests move by hand. The
fixtures (`adapter/test/fixtures/`) are LINE's documented event shapes,
written by hand with invented ids; `SOURCES.md` names the page each shape
comes from. A guard fails the run if any test tries to reach a host that is
not loopback.

## What is not proven

Nothing in this pack has run against LINE. Before a first city uses it, a
proof on a real account must settle at least:

- that the read mark and the response settings behave as the pages say, in a
  one-to-one chat and in a group (the pages show a read token on a group
  message and do not say more);
- how long a reply token really lives, and that the 50-second window is safe;
- how a push to a group is counted;
- that the host's edge passes the webhook body through byte for byte;
- the set-up steps of `docs/owner-setup-ja.md` on the real screens, and the
  Japanese lines in `signals.json`, `never-silent.js` and `inbound.js`, read
  by a native reader.

Not in this draft: a road for a machine with no public address (the intake
takes raw bytes and a signature from any source, so a pull from a relay can
feed the same code); files and images out; voice messages transcribed;
setting the webhook URL through LINE's API; a verb to send a dead letter
again; the redaction and the arrival-choice piece the other channel packs
carry.
