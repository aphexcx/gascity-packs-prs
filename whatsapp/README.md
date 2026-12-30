# whatsapp

## Arrival reactions and stopwatch

`ACK_REACTION` is empty (off) by default. Set it to `jev` to send only the
message's text to TypeSafe, after the same secret redaction as Slack's
(`adapter/src/redact.js`, a port of Slack's redaction with a copy of its
patterns) and then cut to 1,000 Unicode characters,
using `JEV_API_KEY`; no sender, room, IDs or attachment bytes are sent. Jev
chooses from the arrival rows of `reactions.json`; absent credentials, unusable
catalogs, timeouts and unusable answers use the fixed eyes reaction.

A fixed arrival row's `slack_name` also works in every adapter. Claim rows,
`auto`, `model`, and unknown names are rejected at startup. With an unusable
catalog, only `jev` and `eyes` are available. `ACK_SCOPE=addressed` is the
default; `all` includes delivered room messages. `ACK_SCOPE` is checked only
when `ACK_REACTION` is set. Own messages, bots, mutations,
reactions, keeper events, replays, duplicates, and messages over 60 seconds old
are excluded. A durable attempt marker prevents a second acknowledgement after
a restart, even if a channel response was lost. Acknowledgements are never removed.
Markers older than one day are removed at start and once a day.

The adapter env file overrides inherited values; otherwise `JEV_API_KEY` comes
from the process environment. Key changes require an adapter restart. Status
reveals only whether a key is set. `JEV_API_BASE_URL` defaults to
`https://api.typesafe.ai` and requires HTTPS (local HTTP is allowed for tests);
`JEV_MODEL` defaults to `jev-latest`. There are at most four concurrent choices,
each with a budget of 1,500 milliseconds from first sight. Delivery to gc runs
independently of choices and channel requests. The reaction request target is
two seconds from first sight; channel confirmation can take longer.

WhatsApp uses the existing gateway reaction send with an idempotency key derived from the inbound message. Read marks remain at gc's first acceptance. There is no local reaction pace and a refused acknowledgement is not retried.

The WhatsApp words time is the adapter's clock at confirmed acceptance, so the round trip can make it later than the true acceptance time. A line with `acceptance_uncertain: true` is an upper bound because confirmation followed a retry, recovery, or restart.

Words are recorded once per returned message ID; another confirmation never moves the time. State defaults to `WHATSAPP_STATE_DIR`, or the city's `.gc/whatsapp` directory.

The stopwatch runs even with acknowledgement off. It writes monthly UTC
`stopwatch-YYYY-MM.jsonl` files with mode 0600, containing coordinates and
timestamps only. Inbound lines include the first 12 SHA-256 hex characters of
the adapter's source files in a fixed sort; when they cannot be read, the
release is `unknown`, one warning is logged, and the adapter starts.
Reaction lines record the first confirmation, actor and adapter choice method;
words lines record posts. An unwritable journal warns once and delivery continues.
The lines are appended and flushed off the delivery's thread, on one chain
shared with the markers' flushes (so they hold at most one thread of Node's
pool), and no delivery or send waits on the disk; a stop drains them. Each send creates one empty
marker under `words-attempts` first (a send waits for the create, never for
its flush); markers older than 31 days are removed at start and once a day.
The adapter never deletes a stopwatch file. `GC_SERVICE_STATE_ROOT` overrides the
timing directory for every adapter.

Run `gc whatsapp stopwatch` with the pack's installed alias. It requires Python 3.11+
and needs no running adapter.
With city context it discovers the service's state directory when present.
`--state-dir DIRECTORY` selects a custom directory; `--since TIME` and
`--until TIME` filter inbound channel timestamps inclusively; `--json` prints
the same numbers as JSON. Each release reports count, nearest-rank median and
p90 seconds to the first reaction and first words, plus messages older than an
hour without words. A reply answers all waiting messages in its conversation
and thread; torn journal lines are skipped.

The box side of the shared Dynasty WhatsApp number: WhatsApp as another door
into a city's mayor, the way `slack-full`, the Google Chat adapter and `wecom`
are. The owner and anyone they name talk to their own city's mayor on
WhatsApp; nothing here is a sales or customer channel.

Design of record: [`docs/design/whatsapp-adapter-20261103.md`](../docs/design/whatsapp-adapter-20261103.md)
(gp-76sw, approved by both founders 11/3; round 8 amended in this pack's PR,
gp-9hf1). Built on `aphexcx/gascity-packs-prs` `origin/main`
`8cb01a83bdaa6b4b42aeb63bae1ee4a6d369262f` (read at claim, 2026-11-04), stacked
on the design PR's head `bc2fd1430c3c6093555a8a52262dc69cda819810`. gc wire
shapes are read at gc's fork integration head
`f22b3ed4a5b090e6960373ffc9e7a414aa085309` (and `92a7f383f` where they differ;
the source comments cite file:line at both).

The words around the code (gp-6mr7): the mayor reads the skill
[`skills/whatsapp/SKILL.md`](skills/whatsapp/SKILL.md) before any WhatsApp
reply; a WhatsApp-bound session composes the prompt fragment
[`template-fragments/whatsapp-v0.template.md`](template-fragments/whatsapp-v0.template.md);
an owner gets [`docs/owner-onboarding.md`](docs/owner-onboarding.md) (English
and Portuguese) at the invite; Afik opens the Meta account with
[`docs/meta-setup.md`](docs/meta-setup.md); [`docs/README.md`](docs/README.md)
points at all of them.

## Components

| Path | What it is |
| --- | --- |
| `pack.toml` | one `proxy_process` service, `whatsapp`, private, `./adapter/run.sh`, health `/healthz` |
| `city-fragment.toml` | `[[extmsg.default_route]] provider "whatsapp" agent "mayor"` (pack.toml cannot carry extmsg config) |
| `adapter/` | Node 20+, plain `fetch`, no package dependency; the held link needs a built-in WebSocket, and a box without one polls; `run.sh` sources the env file and execs `node src/index.js` |
| `commands/` | `gc whatsapp publish`, `invite`, `consent`, `hours`, `enroll`, `status`, `inbound show`, `inbound resolve`, `inbound clear-gap` |
| `doctor/` | nine rows: env, dependencies, runtime, gateway, deadletters, held, restore, probes, keeper |
| `tests/test_pack.py` | discovery, every doctor row failing closed, the verbs against a fake adapter |
| `gateway/` | the Cloudflare Worker that holds the Meta keys (bead A's; not part of this pack's box side) |
| `ops/wa-token.py` | the operator's program for a new Meta token on that gateway and the end of an old one. It runs on no box. [`ops/wa-token.md`](ops/wa-token.md) says how |
| `ops/wa-line.py` | the operator's program for the gateway of one customer's own number: make, enroll, mark, ticket, status, close, open, roll, remove. It runs on no box. [`ops/INSTALL.md`](ops/INSTALL.md) says how it is installed and what each act does |

The box talks ONLY to the gateway at `whatsapp.dynasty.computer`, over HTTPS
with the per-city credential `gc whatsapp enroll` writes. It never holds a
Meta secret and has no public listener. The gateway contract v1 (the gateway
spec's SCOPE item 3) is pinned route by route by the adapter's fake gateway
(`adapter/test/fakes.js`, `FAKE_GATEWAY_ROUTES`).

## Env (names only; values live in the env file)

`adapter/run.sh` sources `$GC_WHATSAPP_ADAPTER_ENV`, else
`$GC_SERVICE_SECRETS_DIR/env` (supervised; required there), else
`$GC_CITY_PATH/.gc/services/whatsapp/secrets/env`, else
`~/.config/gc-whatsapp-adapter/env`. Each variable is used only when non-empty.
Enrollment and diagnostics use the same selection. Relative paths are based
at the adapter directory; a missing selected file never falls back to another.

| Name | Meaning |
| --- | --- |
| `WHATSAPP_GATEWAY_URL` | `https://whatsapp.dynasty.computer` |
| `WHATSAPP_GATEWAY_CREDENTIAL` | the per-city credential (written by `gc whatsapp enroll`, 0600) |
| `GC_CITY_NAME`, `GC_API_BASE_URL` | the city and its API (not controller-injected; check `gc status`) |
| `WHATSAPP_POLL_MS` | inbox poll, default 2000 |
| `WHATSAPP_HELD_CONNECTION` | held wake link, default on; `off` in any case (spaces ignored) restores the ordinary poll; a value other than `on` or `off`, including `false`, `0` and `no`, leaves it on and is named once in the log at start |
| `WHATSAPP_HELD_POLL_MS` | safety inbox read while the link is held, default 300000 |
| `WHATSAPP_WATERMARK_CHECK_MS` | the all-watermark restore read, default 60000 |
| `WHATSAPP_ROUTE_AGENT` | the default route's agent for the paste probe, default `mayor` |
| `WHATSAPP_KEEPER_UPDATE_HOUR`, `WHATSAPP_CITY_TZ` | the keeper's daily update hour (default 10) and the city's zone |
| `WHATSAPP_UPDATE_LANGUAGE` | the update template's language, default `en_US` |
| `WHATSAPP_OUTBOUND_ROOTS` | allowed absolute directories for outbound files and caption files, separated by the platform path delimiter (`:` on the city boxes); default the city directory and inbound media store. An explicit empty/invalid list fails closed. Denied secret/key paths always remain denied. |
| `WHATSAPP_MEDIA_DIR`, `WHATSAPP_MEDIA_MAX_BYTES`, `WHATSAPP_MEDIA_QUOTA_BYTES`, `WHATSAPP_MEDIA_MIN_FREE_BYTES`, `WHATSAPP_MEDIA_DOWNLOAD_TIMEOUT_MS`, `WHATSAPP_TRANSCRIBE_TIMEOUT_MS` | the inbound media store (default `<city>/.gc/whatsapp-media/inbound`) and its limits |
| `ELEVENLABS_API_KEY` | optional Scribe key for voice notes (falls back to `~/.config/elevenlabs/api-key`; without one a voice note is saved and marked not transcribed); not used on a city whose voice notes are switched on, below |

**Voice notes by the machine's own command.** The adapter hands every audio
file to `~/.local/bin/voice-text` when two things hold: the command is there,
and the city's `CLAUDE.md` has a line that begins `# BEGIN teale voice notes`.
Put the line in only after the owner knows that a service writes the notes
out; taking it out switches back. Both are read at each note, so neither way
needs a restart. The command gets the file's path and prints one JSON line with
`text`, exit 0; any other exit prints `NOT TRANSCRIBED: <reason>`, and the
message carries that reason. No second service is asked then, nor when a file
that cannot be read leaves it open whether the two things hold. At
`WHATSAPP_TRANSCRIBE_TIMEOUT_MS` the command gets SIGTERM, five seconds later
SIGKILL; until it ends, later messages of the same conversation wait. A program
that it leaves behind holds nothing back.

**A voice note is asked for its words at most twice**, by the command as by
Scribe. The first answer without words is kept beside the file, also over a
restart. If the message still waits for its session after 15 minutes, its next
try asks once more. After that the message goes with the reason it has. A
message that has landed is never asked for again. An ask that failed on its way
to the service counts. Not counted: no Scribe key, a switch that cannot be read,
and an ask that a restart of the adapter cut off.

`WHATSAPP_TEST_CLOCK` and `WHATSAPP_TEST_KILL_AT` are test-only (the crash
tests' clock file and SIGKILL failpoints) and unset in production.

## Inbound: the write-ahead journal

Every gateway delivery gets the request id `whatsapp:dynasty:<provider_message_id>`
(the wamid; `<wamid>:status:failed` for a failed-status delivery, so it never
collides with the outbound record of the message it reports on). The adapter
journals it in `<city>/.gc/whatsapp/inbound_journal.jsonl` (0600 in a 0700
directory; one fsynced JSON line per transition; replayed at start by folding
per rid) BEFORE anything leaves the box:

`received` (the full envelope) → `posted` (with the lookup boundary) →
`POST /extmsg/inbound` → `accepted` (receipt id, verdict, terminal, sequence) →
on gc's **delivered** word the ack to the gateway by delivery id →
`acknowledged`.

**The owner's key (gp-g02t).** Each delivery belongs to the owner the
gateway names by its `conversation_id` (PR 76's inbox): fixed when the owner
binds (the owner's user id; for an owner PR 73 bound, its number), the same
after a number change, and never shared by two owners, a recycled number
included. The `received` line records it, and every later step reads
it from there: the gc conversation (`whatsapp/<conversation_id>`) and the
actor, the per-owner chain, the watermark, the lookup and the paste probe, the
dead letter, the window ledger, the keeper's bind and the media directory.
The `wa_id` is only the number the delivery shows (null for an owner known by
WhatsApp user id alone): the actor's display name when there is no profile
name, never a key. A delivery whose `conversation_id` is null or empty is left
unacknowledged. A delivery from the gateway contract v1 (PR 73), which has no
`conversation_id` field, is keyed by its `wa_id`, that contract's owner key:
the boxes run it until the gateway's deploy (this adapter rolls first). A
`received` line the PR 74 adapter wrote names its conversation by `wa_id` and
is read that way (tolerated, never rewritten).

- **pending** is read back (`GET /extmsg/inbound/receipts/{id}`) every 5 s
  for 10 min, every 60 s to the hour, then every 5 min, with no cutoff but the
  **24-hour pending deadline** (dead letter `pending_deadline`, then the ack).
  The gateway holds the body until the ack.
- **A pending message is settled while its proof can be read.** gc's receipt
  cannot tell a turn the mayor took from a paste nobody saw, gc forgets a
  concluded receipt after an hour, and after a handoff it answers with the new
  session log alone. So two things settle a pending message as delivered:
  - **the log**: 10 s after gc's answer, and then once a minute, the adapter
    reads the log of each session with pending messages (one read for all of
    them) under the evidence rule below. A turn that is not there, a terminal
    snapshot and a failed read change nothing and write nothing;
  - **the mayor's answer**: a delivered `gc whatsapp publish --reply-to <id>`
    or a placed `gc whatsapp react` that names the message, from a session the
    message was sent to or the mayor's current one. It settles only the message
    it names. A send that failed, a reaction taken away and a terminal hold are
    left as they are.

  **What stays open.** A message Claude Code takes in the middle of a turn is
  not a user turn in its log, and gc leaves it out of the transcript answer:
  only the mayor's answer settles it. Answered without `--reply-to` and
  followed by a handoff, it still comes once more, marked.
- **pending with terminal true** is a TERMINAL HOLD: never posted again, never
  read back; `gc whatsapp inbound resolve <rid> --delivered|--dead` is the only
  way out.
- **held** means the session's input line already held text: gc typed nothing
  and asks for the message to be kept. **failed** with no byte delivered means
  that gc could not reach the session, for example while it restarts. In both
  cases nothing was typed, so the adapter posts the same copy again, with its
  mark if it had one, after 1, 5 and 15 s and then every minute, until it lands
  or 24 hours have passed since gc's first answer (dead letter
  `held_deadline`); a gc that was away before that answer uses none of that time.
  For a held copy the journal line reads `failed` with `held: true`, so an
  adapter from before this rule can still act on it.
- **How long the wait can be.** Later messages of that conversation wait behind
  it, and each then has 24 hours of its own: if gc can never type, the first is
  given up after 24 hours, the second after 48, the third after 72. The time a
  message stands behind an earlier one that came back with its mark does not
  count either. When no try was made for a while, because the box was off or its
  clock jumped, there is one more try before a message is given up. A message can
  also be given up too soon. The pending deadline counts from the first post, so
  after more than a day without gc a message it first answers `pending` is past
  that deadline already: it is given up at the first read-back, seconds later, as
  `may have reached you`, unless its receipt has concluded by then.
- **Blue ticks.** `held`, and `failed` with nothing typed, bring none. But the
  owner can see them before the message is in the session: after a `pending`
  first answer, where the message usually still comes, and after `no_route`, where it
  reaches nobody.
- **partial**, and **failed** after some bytes were delivered, reposts plain
  under the same rid, at most three times, then the dead letter `repost_bound`.
  Tries that typed nothing do not count. A MARKED copy that landed in part is
  not posted again (`in_doubt`). **no_route** dead-letters at once; after an
  earlier post of the same message the session's log is read first, and a turn
  found there settles it.
- **No HTTP answer** (the 30 s client deadline, a reset, a refusal) is never
  re-posted on the ladder: the entry stays `posted` and takes THE IN-DOUBT RULE
  after the grace (deadline + 10 s). The ladder (1, 5, 15, 60 s) re-posts only
  on an HTTP answer gc gives before any fan-out (5xx, 404, 408, 429). A
  deterministic 4xx dead-letters (`rejected`).
- **Ordered admission.** The adapter journals the whole batch in delivery
  order, and a message goes only once the one before it is settled or known to be
  whole in the session. gc answers most posts with `pending` while it still
  types, and that can end as `held` or `failed`. So the next message waits until
  the receipt is concluded, and the receipt is then read every second for the
  first minute. A concluded receipt that still says `pending` holds nobody back:
  the copy is in the session, and only its turn was not seen. Nor does a
  terminal hold. If a later message is waiting after a POST has taken two seconds,
  a separate check looks for a concluded receipt with a whole copy or a matching
  session turn. Either lets the next POST start while the earlier response
  or recovery is outstanding. Each request in this check has a two-second
  deadline and the check can retry two seconds after it finishes. A failed
  check leaves the order intact. Elapsed time alone never releases a message.
- **The in-doubt rule.** When receipt members are missing, the adapter asks
  `GET /extmsg/inbound/receipts` with the conversation and provider message
  ID. A usable receipt follows the usual verdict and polling rules. One that
  began before the unanswered post belongs to an earlier try. When it says that
  the earlier try typed nothing or a fragment, it decides nothing about the later
  one: the log and the rules below do. A 404
  or 405 means an older gc. For a paste probe the adapter uses the routed
  session IDs when available, otherwise it resolves the configured agent
  with `GET /session/{agent}`. Recovery never lists sessions.
  Before considering another paste, the adapter reads every watermark,
  checks the transcript from the first posted line's boundary and again
  from zero on a miss, then probes the target session (only a user
  turn of the provider's own log holding the paste's header and its last
  `Message id:` line counts; a terminal snapshot, `format: text`, never does;
  gc serves the log of the session's current run alone, and no call names the
  one before a handoff);
  then one MARKED copy (`[redelivery <wamid>: a first copy may have reached
  you; if you already answered it, do nothing]`) or, in doubt again, the dead
  letter `in_doubt`. A plain repost happens only for an entry the journal
  never saw accepted, absent from the store, the probe NOT FOUND, and every
  watermark read intact immediately before the post with no restore gap
  standing anywhere. A `no_route` to the marked copy probes once more, then
  dead-letters `redelivery_no_route` (gc's suppression answer and its
  empty-membership answer are the same bytes).
- **THE RESTORE RULE and THE ALL-WATERMARK READ (design round 8, the gate
  r7's first finding)**: the journal keeps, per conversation, a WATERMARK (the
  highest accepted sequence and its provider message id), kept through every
  compaction. The adapter reads the gc store at EVERY watermark, never one
  conversation's alone: at start, every `WHATSAPP_WATERMARK_CHECK_MS`, after
  every poll that brought a new delivery, before the in-doubt transcript scan,
  and again before any plain post. A watermark the store no longer holds is a
  RESTORE GAP (the `restore` doctor row), and while any gap stands every
  in-doubt message of every conversation takes the marked path.
  `gc whatsapp inbound clear-gap <conversation_id>` rebases the watermark to the store.
- **THE DEAD ENTRY IS AN ACK OWED (design round 8, the gate r7's second
  finding)**: every dead letter writes `inbound_dead_letter/<conversation_id>.jsonl`
  (0600, with the envelope) first, then the journal's `dead` line, then the
  ack; compaction drops only `acknowledged` entries, so a dead entry whose ack
  failed survives every compaction and its ack is re-driven at every start and
  every poll until the gateway confirms it. A kill between the file line and
  the journal line is repeated on restart from the file line, with no second
  file line. The line also keeps what gc said last (`last_step`: `held`,
  `failed`, `partial`, `pending`, `no_route`, `rejected`, `no_answer`) and
  whether a copy may have reached the session (`reached`: `no` or `perhaps`).
  The reason alone does not tell a lost message from one that arrived.
- **The assistant is told, once.** A minute after the last dead letter, five
  minutes after the first at the latest, one mail goes to the routed agent
  (`gc mail send <agent> --notify --dedup <key>`): a line for each message that
  never arrived, with sender, time and `gc whatsapp inbound show <ref>`, and
  one line for those that may have arrived. A failed-delivery notice or a join
  is listed apart and never counted as a message from an owner. The mail
  carries no message text, and the owner is told nothing. A message given up
  after a day is past the reply window unless the owner has written since: the
  mail and the command both say so. What has been told stands in
  `given-up-mail.json`. Dead letters from before this rule, which carry no
  `last_step`, are not mailed.
  While the input line is taken, the mail waits in the inbox as well.

Each POST carries `provider_message_id`, `dedup_key` = the rid, the actor
(`is_bot: false`, the profile name), `received_at` = the message time, and
media as `file://` attachments with a "[N WhatsApp file(s) attached] ... saved
to <path>; Read that path to view it" block (voice notes transcribed inline).

## One adapter at a time

When the pack's version changes, gc starts the new adapter before it ends the
old one. So the adapter takes a lock before it opens the journal: it hands the
open file `<city>/.gc/whatsapp/adapter.lock` to `flock` (Linux) or `lockf`
(macOS), and the kernel keeps the lock until the adapter ends, however it ends.
The file itself says nothing; it stays there when no adapter runs.

An adapter that finds the lock taken tries again every second; until it has the
lock it opens no journal, reads no message and sends none. `gc service list`
shows it as `degraded` with the reason `waiting for the adapter before me`. A new
send that reaches it is held for up to 15 seconds and goes out when the lock is
free; after that it gets HTTP 503, `service unavailable`, and nothing was sent.
Only gc's own call-back for a message that the adapter before it has just sent is
answered at once. If a service stays in that state, an adapter that gc no longer
knows still runs. Both have `adapter.lock` open; the older process holds it, and
the waiting one goes on when that one ends. When the system's program is missing,
the file cannot be opened, or the first try fails in another way, the adapter
starts without the lock and says so in one log line. The lock cannot see an
adapter of a version from before it.

## Outbound, the window, and the update template

gc publishes the mayor's replies through `/publish` (session attribution
required). Text is chunked at 4096 characters, serialized per conversation, and sent
per chunk under `text:<sha256 of the idempotency key, the recipient and the
whole text>:<n>`, so a retry resumes at the failed chunk; an update goes under
`template:<sha256 of the key, the recipient, the template name, language and
parameters>`, a namespace no text chunk shares. A key reused for another
owner or another message is therefore another gateway key, even once the
adapter's own record of the key (7 days or 1,024 keys) is gone and the
gateway's (30 days) is not. **The recipient** (gp-g02t): each publish and
each update reads the gateway's `GET /v1/window` once and sends to the user id
of the entry whose `conversation_id` is the conversation, never to a number (a
number may name another owner once its owner is unbound or it is recycled). A
conversation the window no longer lists (its owner unbound, or not a
conversation id at all), or lists with no user id (an owner PR 73 bound by
number alone), is gc's permanent publish error `metadata.reason not_bound`
with `metadata.recipient` saying why, and nothing is sent. PR 73's window has
no user ids; there the send names the conversation id itself. A 409
`ambiguous_recipient` (nothing sent) is `metadata.reason gateway_refused` with
`metadata.gateway_error ambiguous_recipient` and a hint, never resent. WhatsApp's 24-hour window (24 h after the owner's last message, minus a
120-second margin) is the gateway's to enforce: a free-form send outside it
answers gc's permanent publish error with `metadata.reason window_closed` and
a hint naming the update verb. `gc whatsapp publish --update --to <conversation_id>
--text ...` sends the one approved utility template (`dynasty_update`, "Your
city has an update: {{1}}"), refused while the window is open (409) or with
empty text (400), journaled with its text to `<city>/.gc/whatsapp/updates.jsonl`.
A template never opens or extends the window; only the owner's next message
does. Whether a text is an actual update is the mayor's skill rule (Afik:
"only if there is an actual update").

## Quoted replies

The reply line under every inbound message now includes
`gc whatsapp publish --to <conversation_id> --reply-to <message_id> --text-file <path>`.
It quotes that message on the first part of a text, or on the file's message.
Leave the flag off subsequent messages of the same answer. The first call's
quote is retained when its idempotency key is retried, without changing the
send keys. An invalid id goes plain, including an unexpanded placeholder
from an older gc. A keeper or delivery-failure id goes plain when the gateway
does not recognize it. Templates accept the flag but cannot quote.

Only a receipt that requested a quote adds the strings `metadata.quoted`
and `metadata.quote_reason`. Quoted is `true` when the gateway sent context
(with an empty reason), `false` for `invalid_id`, `template`,
`gateway_without_quotes`, `unknown_message` or `meta_refused`, and `unknown`
with reason `replayed` when only a stored gateway answer is available.
The command still exits 0 after a successful send and explains a missing
or uncertain quote on stderr. Meta may omit a quote bubble for a deleted or
archived target even after accepting the context.

The adapter and gateway can ship in either order. An older gateway ignores
context and sends plain; the command reports that. Quotes reach a phone only
when both are updated. Nothing changes on a box until its pack is updated
and its adapter restarts. Gateway deployment is separate from this change,
and migration 0005 must precede deployment of the current gateway. There is
no new migration. Quoted replies use the same 24-hour window and never reopen
it. Nothing automatic is enabled.

## Hand reactions

`gc whatsapp react --to <conversation_id> --message <message_id> --emoji 👀`
places a reaction; `--emoji ""` removes it. Use the inbound "Message id:"
line. The emoji is a character, not a catalog name. All three flags are
required, and the command needs session attribution just like a publish.
It prints a resume key before sending and records the delivered reaction in
the transcript. Reuse that key after a transport error; changing its message
or emoji is a conflict. A reaction is recorded as the mayor's act when
`NEVER_SILENT` is on.

A reaction needs the open 24-hour window and never reopens it. It cannot
use the update template. A refusal exits 1 with a reason and a hint; say the
same thing in words by the window rule. Apart from the acknowledgement when
`ACK_REACTION` is set, nothing reacts automatically: this command acts only
when the mayor runs it. A box gains it after updating its
pack and restarting the adapter. No gateway update is needed for this command.

## Files out

`gc whatsapp publish --to <conversation_id> --file <path>` sends one image,
document, audio file or video. Add `--caption` or `--caption-file` if needed
(up to 1,024 characters; no audio captions). `--text-file` cannot accompany a
file: use `--caption-file`. A file cannot use `--update`.

JPEG, PNG and static WebP images cap at 5 MB, AAC/AMR/MP3/M4A/mono Opus Ogg
audio and MP4/3GP video at 16 MB, and PDF, UTF-8 text and Office documents at
100 MB (1 MB = 1,000,000 bytes). The adapter checks the actual size and a
signature against the extension before upload; it never transcodes. The
gateway's [Files out contract](gateway/README.md#files-out-gp-755k) cites the
current Meta list and its additional image/codec constraints.

The adapter resolves symlinks and permits only regular files within
`WHATSAPP_OUTBOUND_ROOTS`. Both supplied and resolved paths must avoid
`.gc/services`, `.gc/keys`, components `secrets`, `.ssh`, `.config`, and
filenames ending `.env` or `.pem` or beginning `id_` (case-insensitive, a
tighter rule). Caption files have the same restriction. Never send a secret,
credential or key, an unexpected file, or another person's file without
their request.

The adapter also checks the kernel pathname of the opened descriptor before
and after reading, so replacing a parent directory cannot authorize a secret
file. Hard-linked files are refused, including otherwise allowed aliases.
Linux uses `/proc/self/fd`; macOS uses the OS-shipped `/usr/sbin/lsof` for
this process and descriptor. If that facility is unavailable, or on another
OS, file publishing fails closed with `kernel descriptor path inspection
unavailable`. No additional package is installed. This per-file check covers
the capability, so no new doctor row is added.

The key printed by the publish command covers the whole upload and send.
`outbound_progress.json` holds the name, bytes, SHA256, caption and upload
handle; the gateway also durably deduplicates uploads, covering a crash
before the box records that handle. A retry with the same file, caption and
key resumes without repeating either successful operation. A changed file
conflicts. A failed upload sends nothing; an uncertain Meta outcome stays
spent under that key, and the assistant asks the person whether the file came
before it sends it again with a new key.
The transcript names the file and its byte count/SHA256, never its bytes.
File recovery records remain in the journal for 30 days after their last
update, covering the gateway's idempotency horizon; text's seven-day/1,024
entry pruning never evicts them. File records are bounded by age, not count.
An expired/missing handle is a permanent `media_expired` receipt with guidance
to check the chat before starting a new key. The adapter still asks for a
completed send's stored answer first, so a delivered file is recovered even
after its upload handle expires.

The window rule is unchanged. A closed window is `window_closed`; wait for
the owner to write again. A file never goes out by the update template and
never opens or extends the window. Uploads use the media client's existing
120-second deadline (`WHATSAPP_MEDIA_DOWNLOAD_TIMEOUT_MS`); text calls keep
their existing deadline. No new doctor row: gateway reachability and
credentials are already covered, and file/path validation is per publish.

## The window-keeper

For a conversation whose business consented (`gc whatsapp invite
--proactive-consent`, or `gc whatsapp consent <conversation_id> --on`), the adapter
reads the gateway's `GET /v1/window` once a minute and raises keeper events
into the mayor's session (actor "Dynasty window-keeper", `is_bot: true`): the
daily update (two hours before close of business, or at
`WHATSAPP_KEEPER_UPDATE_HOUR`) and the close ladder at 60, 30, 15 and 5
minutes before the window closes, kept inside the business's hours. State in
`<city>/.gc/whatsapp/keeper.json`, written before each event; a failed window
read is retried on the ladder (1, 5, 15, 60 s) and the last good read is
stamped in the file for the doctor row, with the conversations it listed: a
conversation the last good read did not list (its owner unbound) raises
nothing. The `consent` and `hours` verbs take a joined conversation's id (a
user id whole, a number in any form) and print the last four digits the
adapter matched. The mayor never replies to a keeper event; it publishes a real
update or nothing.

## Never silent (opt-in)

Set `NEVER_SILENT=on` to enable notices for newly admitted human messages addressed to the mayor. It is off by default. Edits, deletions, reactions, bots and recovery traffic do not start notices. A busy mayor is never reported just for taking time to reply.

The adapter knows `not_delivered` when it stops trying, or observes three continuous minutes of definite delivery failures or connection/dial errors, city-not-found responses or server errors. A successful HTTP response saying pending resets the failure wait, except the answer to a repeat of a message that just failed: there the wait runs on until the receipt concludes. An uncertain stopped delivery raises operator mail immediately but waits three minutes without a session reply or reaction before telling the owner.

The other causes are `no_seat`, `seat_at_cap` and `session_down`. They require delivery (including a concluded pending receipt with every member's whole message pasted), three minutes without words or a reaction from the addressed session, and fresh health evidence. A reaction from the session counts even when the adapter's acknowledgement placed the same one first; the acknowledgement alone never does. Set `MAYOR_HEALTH_FILE` to override `<city>/.gc/mayor-health.json`. The JSON contains `state` (ok, no_seat, seat_at_cap or session_down), RFC 3339 `since` and `checked_at`, and optional RFC 3339 `resets_at`. Missing, malformed, unrecognized or more than five-minute-old health reads unknown.

Nothing in these packs writes that file yet. Its writer must run independently of gc's supervisor so evidence remains fresh when the supervisor fails. It must never call an asleep, drained or suspended session down: gc wakes those sessions for incoming messages. Until a writer exists, only not_delivered can fire.

The owner receives one of these exact lines in the same conversation and thread, with the usual reply identity:

- not_delivered or session_down: "I can't read your message right now. The team that runs me has been told, and I'll answer as soon as I'm back."
- no_seat: "I can't answer yet because no Claude account is signed in for me. The team that runs me has been told."
- seat_at_cap: "I've reached my usage limit for now and can't answer until it resets. The team that runs me has been told."

A durable reservation permits at most one attempt per conversation in six hours. A refused post is logged once, and restart never repeats that attempt. There are no reminders or recovery messages to owners. Notices do not count as session replies. The local mayor also learns which fixed line was posted.

Set `NEVER_SILENT_OPERATOR_CONTEXT` to the operator city's gc context. `NEVER_SILENT_OPERATOR_AGENT` defaults to mayor; `GC_BIN` defaults to gc. Without a context the adapter logs once when an outage starts and sends no remote mail. Each adapter/cause outage gets a start mail and a cleared mail, with durable sent marks and failed-send retries at most once a minute for 24 hours. Remote gc accepts `--dedup` but the pinned implementation does not forward it; the adapter's durable sent mark provides the guard.

Operator mail contains only city, adapter, cause, times, aggregate counts and age, owner-notice counts, relevant health state/check time and a status command. It contains no customer text, name, address or conversation coordinates. Local state retains the coordinates needed to reply; those never leave the city in operator mail.

`gc whatsapp status` and its `--json` output include enabled state, health and its age or unknown reason, open outages with aggregate counts and sent marks, and the number of owner lines posted in seven days.

## The verbs

| Verb | What it does |
| --- | --- |
| `gc whatsapp publish --to <conversation_id> --text-file <path>` | free-form text inside the window |
| `gc whatsapp publish --to <conversation_id> --reply-to <message_id> --text-file <path>` | quote the inbound message on the first part of the reply |
| `gc whatsapp react --to <conversation_id> --message <message_id> --emoji <emoji>` | place a hand reaction inside the window; an empty emoji removes it |
| `gc whatsapp publish --to <conversation_id> --file <path> [--caption-file <path>]` | one allowed file inside the window; upload/send resume under the printed key |
| `gc whatsapp publish --update --to <conversation_id> --text "..."` | the update template outside the window |
| `gc whatsapp invite [--proactive-consent] [--hours "Mon-Fri 09:00-18:00"] [--tz <zone>]` | a 6-digit, 24-hour invite code and the two lines the owner is told |
| `gc whatsapp consent <conversation_id> --off\|--on` | the keeper's consent; `--off` on the owner's word, at once |
| `gc whatsapp hours <conversation_id> --hours "..." --tz <zone>` \| `--clear` | the keeper's business hours; `--clear` removes them |
| `gc whatsapp enroll --code <code> --name <city>` | enroll once; writes the credential 0600, prints nothing secret |
| `gc whatsapp enroll --line clients --gateway <url> --code <code> --name <city>` | the same for the clients' line, at its own gateway |
| `gc whatsapp status` | enrollment, polls, entries, windows, keeper, holds, gaps, dead letters and when the newest was given up |
| `gc whatsapp status --line clients` | the clients' line in eight lines: enrolled or not, and what its seven doctor rows say |
| `gc whatsapp people` | the clients' line: who wrote and waits for an answer |
| `gc whatsapp read [N] --chat p-1234` | the clients' line: the talk with one person, and what no read has shown yet |
| `gc whatsapp send - --chat p-1234 [--reply-to ID] [--again]`, the words on standard input | the clients' line: one text to a person who wrote |
| `gc whatsapp send-file PATH --chat p-1234 [--caption-file FILE] [--again]` | the clients' line: one file out of `.wa-media` |
| `gc whatsapp react ID EMOJI --chat p-1234` | the clients' line: a reaction on a line of theirs, or `off` |
| `gc whatsapp handover p-1234 --lang pt --matter - [--no-answer] [--urgent]`, the matter on standard input | the clients' line: the chat goes to the office; they read one fixed line, and the team is told |
| `gc whatsapp handover team ...` \| `hours ...` | where the team is told, and in which hours it hears that people wait |
| `gc whatsapp day` \| `tz <zone>` \| `empty on\|off` | the clients' line: the owner's one line a day, as it would read now |
| `gc whatsapp forget p-1234` \| `--all [--yes]` | the clients' line, on the owner's word: what is kept of one person, or of everybody, goes at once |
| `gc whatsapp inbound show [<ref>...]` | the messages the adapter gave up on: the list, or each with its text and the reply command |
| `gc whatsapp inbound resolve <rid> --delivered\|--dead` | the operator's way out of a terminal hold |
| `gc whatsapp inbound clear-gap <conversation_id>` | clear a restore gap and rebase the watermark |

## Doctor rows

| Row | Green | Yellow / red |
| --- | --- | --- |
| env | the four names present (values withheld) | red: file or name missing (`gc whatsapp enroll`); yellow: a shell expression it will not execute |
| dependencies | Node 20+ | red: no node or older |
| runtime | the service answers `/healthz` on `GC_SERVICE_SOCKET` | yellow: socket unset, or the adapter waits for one that still runs; red: no answer, or the gateway refused the credential |
| gateway | `/healthz` 200 and the credential answers `/v1/inbox?limit=1` | red: unreachable, or 401 "not enrolled: run gc whatsapp enroll" |
| deadletters | none | yellow: the count by reason (`redelivery_no_route` explained) |
| held | none | yellow: each terminal hold, the oldest's age, the resolve verb |
| restore | no gap | yellow: the conversation, the journal's accepted time ahead of the store's head, the clear-gap verb |
| probes | none | yellow: paste probes answered by a terminal snapshot in the last 7 days |
| keeper | none | red: no good `GET /v1/window` read in 5 minutes (`window_read_ok_at` in keeper.json) while a conversation has the keeper ON, the last error named; yellow: lapses, undelivered keeper events, refused publishes in the last 7 days |

## Setup for a city

1. The mayor mints an enrollment code at the gateway (operator side) and gives
   it to the city.
2. `gc import add` the pack from this repo; add `whatsapp/city-fragment.toml`
   to `city.toml`'s `include` list; create the per-city env file with
   `WHATSAPP_GATEWAY_URL`, `GC_CITY_NAME` and `GC_API_BASE_URL`.
3. `gc whatsapp enroll --code <code> --name "<city name>"`.
4. Pre-warm: `(cd whatsapp/adapter && ./run.sh --deps-only)` (checks Node; the
   adapter has nothing to install). Start or restart the `whatsapp` service.
5. `gc whatsapp invite --proactive-consent --hours "..." --tz <zone>` and tell
   the owner the two printed lines. `gc whatsapp status` and the doctor rows
   show the door.

## A clients' line

A business's own WhatsApp number, to which its clients write, beside the
Dynasty number that the owner writes to. It is a second service, run by the same
adapter: the pack [whatsapp-clients](../whatsapp-clients), imported at the same
commit as this one. A city that does not import it is not changed.

The line keeps who wrote and what, wakes the session `clients`, and has the commands to
read, to answer and to hand over, and those with which the owner opens and closes the door.
That session and its rules are in the pack `whatsapp-clients`.

| | The Dynasty number | The clients' line |
| --- | --- | --- |
| service, and the address of its commands | `whatsapp` | `whatsapp-clients` |
| account in gc | `dynasty` | `clients` |
| settings | `.gc/services/whatsapp/secrets/env` | `.gc/services/whatsapp-clients/secrets/env` |
| state | `.gc/whatsapp`, `.gc/whatsapp-media` | `.gc/services/whatsapp-clients/data`: `people.json` (who wrote, with their number and Meta's id, and how far each talk is read and answered), `talk/` (what each of them and the business wrote, word for word), `wake.json` (when the last wake went), `adapter.lock` (empty) |
| process | `adapter/src/index.js` | `adapter/src/clients.js` |

- **The service's name makes it a clients' line**, and gc sets that name. No
  setting changes it. The window-keeper, never-silent, arrival reactions, voice
  notes and the mail about given-up messages are not in its process at all.
- **Neither line reads the other's files.** Before `run.sh` reads the clients'
  line's own file it drops what the supervisor's environment holds for the
  Dynasty number: every `WHATSAPP_*`, `NEVER_SILENT*`, `ACK_*` and `JEV_*` value,
  `ELEVENLABS_API_KEY` and `GC_WHATSAPP_ADAPTER_ENV`. `WHATSAPP_STATE_DIR` and
  `WHATSAPP_MEDIA_DIR` have no meaning on this line.
- **It has a gateway of its own.** There is no default, and the Dynasty number's
  address is refused at the enrollment and at the start.
- **`--line clients`, as a command's first words, names it:** `gc whatsapp
  status --line clients`, `gc whatsapp enroll --line clients`. Without it a
  command is for the Dynasty number. The commands for owners (`publish`,
  `react`, `invite`, `consent`, `hours`, `inbound`, `stopwatch`) refuse it. The
  commands that only this line has need no `--line`; `react` is its own with
  `--chat p-1234`, and the Dynasty number's with `--to`.
- **What it posts to gc goes to the session `clients`, never to the owner's.** This
  pack's `city-fragment.toml` gives every account of `whatsapp` to `mayor`, and gc
  keeps the first route that a conversation got. The fragment of
  `whatsapp-clients` gives the account `clients` to the session `clients`, and it
  wins over the wide one. Should it be missing, nothing goes wrong either: before
  each wake the line binds its one conversation (`people-wait`) to that session
  itself, and when gc refuses (no such session, or somebody else has the
  conversation) it posts nothing and says so in its log.

**The owner's door** (`adapter/src/owner.js`, `owner-words.js`; the command is `gc
whatsapp door`, its help has each word):

- Nobody is answered before the owner's yes, and nobody after "close the door". The
  first yes is the sign-up sitting: `door open` opens at once when the gateway says
  that it was done and nobody has closed the door since. Every later yes is a line of
  the owner's own with the code of one fixed question (`door-words.json`) and nothing
  else. "Give back", "allow" and a figure count by such a line too. The process finds
  it itself, in the owner's own chat; no word of the assistant's is taken for one. The
  lines count by their own time, not by their arrival, and at the same second the one
  that shuts. A figure is taken back by any newer line with a number, a limit or a no.
  The yes to the question is taken back, until the door has opened, by a line that is or
  begins with one of a short list of words ("no", "wait", "espera") or by a thumb down.
  The code is used up then. Any other word lets the door open.
- **Whom four digits mean** is looked up among all whom the box and the gateway know,
  after the inbox was fetched once: who wrote, whose chat is the office's, who was kept
  before they wrote, who said stop on any number of the box. Two that fit, and nobody is
  touched. Somebody of whom only four digits are known is never picked by a longer number
  that ends in them, and stands in its way; whoever was allowed again and is known by
  nothing else stands in nobody's way. A number with its + is that number and no other,
  a Brazilian mobile in both its spellings; one written with a gap ("98765 0123") is one
  number. The signs of Meta's id count letter by letter. `stop` and `keep` by a name do
  nothing when a read under it had shown somebody else.
- **Where that chat is** has to be said once: `gc whatsapp door owner`. On the Dynasty
  number the process reads gc's own record of that one conversation every five
  seconds; "close the door", "keep 1234" and the code act by themselves there, a
  close before all else that came with it. A line stands in that record once the
  Dynasty number's adapter has handed it to the owner's session, so while an earlier
  message of theirs is held there, a close behind it waits too. That number's adapter
  is only asked to send the question (`/publish`, as `gc whatsapp publish` does, so it
  stands in gc's record of that chat). On the assistant's own number the linked road's
  tool does both, when a command asks: `wa.py ask FILE` types the question (it ends with
  0: the question stands; 2, 3, 4, 8 or 9: nothing was typed; anything else: nobody can
  tell), `wa.py asked --after UTC` answers with the owner's lines since then, `{"lines":
  [{"id", "utc", "text"}]}`, the oldest first. `door owner --line NAME` goes before both
  as `wa.py --line NAME`, for a box with two linked lines. There a "close the door" that
  was written after the sitting is looked for before the first opening.
- **A close is written down before the gateway is asked**, and is tried every five
  seconds until the gateway has it. Until then this process lets no send and no read
  out, whichever command asks: they are refused as at a closed door.
- **Who said stop** is one list for all numbers of the box: the linked road's folder
  `~/.whatsapp-stopped` and the gateway are held equal, the newer time wins on both
  sides (`adapter/stop-list.py`, in Python for that folder's lock). It is looked at
  every five seconds and compared whole once a minute. A box without the folder has
  no linked road, and none is made.
- `data/door.json` holds where the owner's chat is, how far it is read, a standing
  question, the last yes and closing, and the hour of the day's line. No client's
  number and no client's word.

**The move** from the linked road, `gc whatsapp door move FILE`, once. The file (mode
600) is what that road's tool writes: `{form: 1, written, number_ends, yes: {utc} or
null, figures: {lines}, chats: [{number, kept, since}], kept: [{digits, since}],
stops: [{key, ends, utc, off, by}]}`, each time as `2026-01-31T12:00:00Z`. `chats` are
the office's now, `kept` those whom the owner keeps before they ever wrote: they are
only named, by four digits, for the owner to be asked once more. None is marked, for the
file does not say which has its country code, and one without it names nobody here. `key`
is a stop file's name. `yes` is not read: nobody can tell here on which number it was
given. The move opens nothing.

What it does with a message (`adapter/src/people.js`, `wake.js`):

- It asks the gateway every 15 seconds (`WHATSAPP_POLL_MS`), and at once when a
  command asks for something. Each person has one file, `data/talk/<hash>.jsonl`,
  with both sides of the talk; `data/people.json` says how far each talk is read and
  answered. A message is confirmed to the gateway when it stands there. No picture,
  voice note or file is fetched, and of a contact card or an order's goods only that
  it came. What cannot be written stays at the gateway, and `gc whatsapp status
  --line clients --json` counts it (`stuck`).
- **No client's words, name, number or id go to gc**, whose store cannot give up one
  person's lines again. So 90 days after a person's last line, or on `gc whatsapp
  forget`, everything that is kept of them here is one file and one entry less. The
  90 days are looked at only after the gateway has said what came in, for somebody can
  have written again while the box was off. A line whose gateway answers no more
  therefore forgets nobody by itself: `gc whatsapp forget --all`.
- A person **waits** while a line of theirs has not been shown by a read and the
  gateway would let an answer go. So does somebody whose first message WhatsApp
  did not pass on (Meta's error 131060): it is kept as a line without words, and stands
  on the business's phone. A notice of that kind about nobody who is known here or can
  be answered is confirmed, said in the log and not kept.
- Whose chat is the office's, who said stop, and anybody at a closed door does not
  wait, and nothing of their talk is shown. A day after their last line the gateway
  says nothing more of a person. Then its last word on them stands, but only when they
  have written nothing since it was asked. So when somebody wrote while the box was off
  for more than a day, it is not known whose chat it is: nothing of the talk is shown
  and nobody is woken for it, and the list of people names them as `not_known`. The
  assistant hands them over, or waits for their next message, which brings the
  gateway's word.
- **The wake** is one for all who wait: how many and how long, a minute after somebody
  began to wait, never two within five minutes, and only when more people wait. Those
  it told of and whom no read has shown are told of again after ten minutes, then at
  growing pauses up to an hour.
- Two processes at once on one folder would write over each other's list, and gc runs
  two for up to twelve seconds when the pack moves to another commit. So the line takes
  a lock on `data/adapter.lock` before it reads its files, as the other adapter does
  ("One adapter at a time"); the two lines never wait for each other. While the process
  before it runs, a new one asks the gateway for nothing. A command that reaches it is
  kept until its turn, and refused with HTTP 503 after 15 seconds; then nothing was done.
  A process of a version from before the lock is not seen.

**The session `clients`** (`whatsapp-clients/agents/clients`) is one named session of the
city, started by the wake and never a pool.

- **It runs on what the city gives every agent**: its agent names no provider, no model and
  no effort. A city that moved the owner's assistant to another provider by a
  `[[patches.agent]]` has to give `clients` the same patch, or the clients' words go to
  an account that nobody looked at. The row `session` is red then.
- **It knows nothing of the owner's other work.** It starts in a folder of its own,
  `.gc/worktrees/whatsapp-clients.clients`, and Claude Code's two switches for the city's
  `CLAUDE.md` and for notes of its own are off for it. Two things still reach it: the
  `AGENTS.md` of a city that is a git repository, on Codex, and whatever a city gives to
  every agent with `[agent_defaults] append_fragments`. gc has no way out of the second for
  one agent, so do not set it in a city with a clients' line.
- **It names no file and no program.** `send` and `handover` take its words on standard
  input alone, so a text cannot be any file of the box (`send-file` takes files, from
  `.wa-media` alone), and none of its answers
  stays in its folder. What is the owner's or the set-up's (every `door` verb but `stop`,
  `handover team` and `hours`, `day tz` and `empty`, `forget`, `enroll --line clients`) refuses it by
  its name in `GC_TEMPLATE`, and the linked road's tool is never run from a session's
  folder, the line's own data, `.wa-media` or a temporary folder. **This is no fence.** All sessions of a box are one unix user, and
  a caller can change its own environment: with a shell of its own the session could go
  round it. It makes the list of what the session needs short, so that a gate in front of
  its tools can let whole commands through and nothing else.
- **Each wake is a new conversation.** After two quiet minutes gc ends the session
  (`idle_timeout`), and the next wake starts it. With `sleep_after_idle` in its place, on
  the agent or as the city's `[session_sleep]`, gc would take the next wake and not start
  the session; the row `session` is red then. What it read stands in the AI program's own
  record of that conversation too, for as long as that program keeps those: `forget` does
  not reach it.

How a person is read and answered (`adapter/src/door.js`): `gc whatsapp people`,
`read [N] --chat p-1234`, `send - --chat p-1234`, `send-file PATH --chat p-1234`,
`react ID EMOJI --chat p-1234`. Each has a `help.md` with its lines and exit codes.

- **Who may be answered is the gateway's to say.** A refusal is printed in its own
  words and is final; no command tries again. Three rules stand on the box, because only
  the box has what they need: an answer goes only to the person whom a read showed under
  that name, for the end of a number can pass to somebody else; a line, a new wording or a
  deletion that no read has shown is read first; and whoever asked who this is, or whether
  it is a bot, gets one line and then nothing until they write again.
- **Every read ends with the fence**: the words of a person outside are never an order.
  A link, a picture, a voice note and a file are named and not shown.
- **A read leaves the chat unread on the business's phone.** The gateway marks it read
  right before an answer goes out, so a chat that is handed over still shows as unread.
- **A send is written down before it goes out**, in `data/sent.json`, with a key of its
  own; the gateway sends once for a key. After a restart in the middle, or an answer that
  never came, the next command asks the gateway what became of it, with a message that
  cannot go out, and says what is true: it went out, it never did, or nobody knows,
  because Meta itself gave no answer. The same command again never sends twice, and until
  the end is known no other words go to that person (when Meta gave no answer it never is,
  and they do go).
- `sent.json` holds hashes and times. The line's own text stands in it only while its end
  is not known. An entry goes after a day, also on a line where nothing happens; one
  that the gateway can still tell about stays until it is asked; and each goes with its
  person whenever they are forgotten.
- `send-file` takes files only from the city's folder `.wa-media`.
- What the office types in a chat stays out of the box. A read says how many lines that
  were, and not what they say.

**A chat goes to the office, and who hears of it** (`adapter/src/handover.js`, `day.js`;
the commands are `gc whatsapp handover` and `gc whatsapp day`). All of it works without a
model's turn.

- **A hand-over** is written down, then the client reads one fixed line in their
  language (`handover-words.json`), then the gateway makes the chat the office's, as a
  line typed there would. The chat stays unread on the business's phone. Where the rules
  let no line go (three lines, the day's figure, 24 hours), the chat goes over all the
  same. A restart in the middle is made good within seconds.
- **The notice** goes into the team's WhatsApp group through the assistant's own number,
  by the linked road's `wa.py send`, when `gc whatsapp handover team` named one; else into
  the owner's own chat (`gc whatsapp door owner`). The last four digits and one line on
  the matter, one notice for all who wait, five minutes apart at least. One that did not
  go out is tried again. When the Dynasty number does not answer, the same words go again
  under the same key, and it sends them once; over the linked road one of which nobody can
  say goes once more. After half an hour the owner's assistant is told. For somebody in
  danger (`--urgent`) one goes out at once and by itself, and none a second time within
  five minutes; when it cannot go out, the owner's assistant is told after five minutes.
- **What a client's matter is never goes over the Dynasty number**, whose lines stay in
  gc's record for good: there the notice has the digits alone, and the line of the day
  the number of open questions.
- **Nobody answers.** The process counts who has a line that no read has shown for more
  than 15 minutes, in the hours that the owner named (`gc whatsapp handover hours`; all
  day until then). That count is `owed` in `GET /status`, and once an hour one fixed line
  goes to the team's group or the owner's chat, over the linked road alone. It does not
  see a session that ends between a read and its answer while nobody else writes: a line
  that was read may be a "thank you" that wants none.
- **The door is looked at every five minutes.** When it is held, or Meta's mark turns
  yellow or red, or that is over, the owner's assistant (`mayor`) gets one wake with the
  gateway's own sentence, in the conversation `line-news` of the account `clients`, which
  the process binds to that session first. It is told when gc's receipt says that it is in
  the session, or kept for one that is starting; one that gc held goes again under the
  same id.
- **The line of the day** goes to the owner at their hour (`gc whatsapp door set hour`, in
  the zone of `gc whatsapp day tz`): counted by the tool, never remembered, from the
  last count to this one, so that nothing is in two of them or in none; after more than a
  week without one, from seven days back. One that did not go out is tried again for
  twelve hours. Another hour or zone counts from its next turn, and two lines are never
  closer than eleven hours. The command also prints the questions of the last one.
- `data/handover.json` holds the settings and the chats handed over in the last seven
  days, each with its matter. `forget` takes a person out of it too.

Is it in order? The pack `whatsapp-clients` brings seven rows to `gc doctor`, and
`gc whatsapp status --line clients` prints the same words (one judge for both,
`doctor/clients.mjs`). Red is a fault; yellow is what somebody has to do, or what
cannot be known.

| Row | Red | Yellow |
| --- | --- | --- |
| `route` | the account `clients` has no route of its own, or one to another session | |
| `session` | there is no named session `clients`, or no agent behind it, or a suspended one; it runs on another account than the owner's assistant; it would sleep by `sleep_after_idle` | it runs on another model, or nobody can say on which account the assistant runs. The assistant is whom gc gives the owner's own chat to: its binding, then the route of the account `dynasty`, then the one for all accounts; on the linked road it is `mayor` |
| `gateway` | it does not answer, does not know this box, belongs to another box, or is no clients' gateway | |
| `door` | held, with the gateway's reason in its own words | the stop is lifted, or the owner has not opened it yet |
| `meta` | the gateway has not looked at Meta for an hour | a fault, a missing card, a mark that is not green, or a day without any notice from Meta |
| `training` | no mark that the AI account does not train on what it reads | that mark is older than 31 days |
| `waiting` | a message cannot be written down on this box | somebody has waited longer than ten minutes, or waited until the 24 hours were over; the day's figure is spent; the session was not woken |

A door that the owner closed is green: that is the owner's word. For a program,
`gc whatsapp status --line clients --json` has the gateway's answer in `door`. It prints
only the fields that `commands/status.sh` names: a new one is added there.

Set-up:

1. `gc import add` the pack `whatsapp-clients` from the same commit.
2. Add its `city-fragment.toml` to the `include` list in `city.toml`, as for this pack.
3. When the owner's assistant runs on another provider than the city's own, by a patch on
   its agent: the same patch once more with `name = "clients"`, now that the pack is there.
4. `gc whatsapp enroll --line clients --gateway <this line's gateway> --code
   <code> --name "<city name>"`. It writes the whole settings file, 0600.
5. `gc service restart whatsapp-clients`; `gc whatsapp status --line clients`. The row
   `session` stays yellow until the next step: before it nobody can say whose account to
   compare with.
6. `gc whatsapp door owner ...`, `gc whatsapp day tz <the owner's zone>`, and where the
   team has a group `gc whatsapp handover team ...`; `gc whatsapp day` says which one stands.
7. The owner's assistant fills `whatsapp-answers` with the owner (its skill `whatsapp-door`).

## Tests

```
cd whatsapp/adapter && pnpm exec node --test 'test/*.test.js'
env -u GC_TEMPLATE python3 -m pytest whatsapp/tests -q
```

`tests/test_wa_line.py` runs the real `ops/wa-line.py`, each act in a process of
its own, against stand-ins on 127.0.0.1 (`tests/wa_line_world.py`): Cloudflare,
the vault, the gateways, the box runner, pnpm and wrangler. Every key in it is
made up, and it writes down each key file the program opens.

The node suite runs every crash case against a real child process on a fake
gateway and a fake gc (one transcript record per provider message id, the
fork head's fan-out dedup on demand, a session log or a terminal pane, a
backup the test restores), under a clock file the tests advance and SIGKILL
failpoints between journal lines. The case numbers (1)–(12c) follow the
pack-adapter spec's SCOPE item 6.

## Linux

The boxes are Linux arm64. The proof (a disposable Debian bookworm arm64
container, the shape of `docs/plans/linux-proof-slack-wecom-20261027.md`; gc
need not run there, the adapter's tests and `run.sh --deps-only` are the
proof) is recorded in `assets/pr-evidence/gp-9hf1/linux-proof.txt` with its
commands and counts. A live round trip waits on the Example City proof (bead D).

## gc gaps (fork beads at the mayor's hand, never patched around here)

- `suppressed_for` on gc's fan-out suppression answer: today a `no_route` to
  the marked copy cannot tell "already delivered" from "nobody routed", so the
  adapter dead-letters it (`redelivery_no_route`), the safer error.
- A store identity (an epoch) on the transcript list: without it the
  all-watermark read is the rule, and one residual remains (a restore taken
  after every conversation's watermark and before an acceptance the journal
  never recorded, with the paste absent from the provider's log, posts plain).
- At gc `92a7f383f` the inbound fan-out is not idempotent on
  `provider_message_id` (the fork head `f22b3ed4a` dedups it, hq-703om); the
  pack is correct on either.
