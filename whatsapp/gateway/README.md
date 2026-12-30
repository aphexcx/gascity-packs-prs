# whatsapp-gateway

The key holder and router for the one Dynasty WhatsApp number. It is a Cloudflare Worker with D1
at **https://whatsapp.dynasty.computer**, in the **Houmanoids** Cloudflare account, and runs
nowhere else.

Meta delivers inbound WhatsApp messages only by webhook to a public HTTPS address, and a city box
has none. The Meta access token must also live in exactly one place. So this Worker does five jobs:

- It holds the number's Meta keys and receives Meta's webhook.
- It verifies Meta's signature over the raw bytes.
- It maps each registered owner's phone to that owner's city.
- It holds each city's deliveries until the city acknowledges them by id.
- It sends each city's replies for it, with WhatsApp's 24-hour window enforced.

A city box never holds a Meta secret. It holds one gateway credential, minted at enrollment.

- Design of record: `docs/design/whatsapp-adapter-20261103.md` (packs PR 71 at
  bc2fd1430c3c6093555a8a52262dc69cda819810), "The path" and "The window-keeper".
- Built by bead gp-nn90 on the base aphexcx/gascity-packs-prs main
  8cb01a83bdaa6b4b42aeb63bae1ee4a6d369262f. The box side is the `whatsapp` pack's adapter
  (`whatsapp/adapter/`, bead gp-9hf1), which implements the other half of the contract below.
- A hosting partner's whatsapp-ingress Worker was read as a reference for the relay
  contract it proved. Nothing was copied from it, and nothing here talks to it.

## Layout

| Path | What |
|---|---|
| `wrangler.toml` | The Worker: name, custom domain, the D1 binding `DB`, the daily cron, the vars. It names no account id and no database id. |
| `migrations/0001_init.sql` | The schema: cities, credentials, enroll_codes, invite_codes, phones, deliveries, media, sends, orphan_statuses, unknown_senders, stats. |
| `migrations/0002_bsuid.sql` | Business-scoped user ids (gp-ac0u): phones keyed by `conversation_id` with `wa_id`, `user_id` and `username`; the ids on deliveries, sends and orphan statuses; strangers keyed by `sender_key`. |
| `migrations/0003_retries.sql` | Meta's retries (gp-0g2s; re-cut in place by gp-lv49 to the design of record): the deliveries dedup key without the city; `phones.bound_stamp`; `links` (each number change, old user id to new), `unbinds` (the user ids an unbind recorded) and `marks` (each number's newest pairing with a user id); `code_attempt_wamids` (every counted wrong-code text, seeded from `unknown_senders.last_code_wamid`, gp-w376). |
| `migrations/0005_send_attempt.sql` | Nullable opaque attempt identity on sends, for original activity attribution after a lost answer. |
| `migrations/0007_clients.sql` | The clients' mode (gp-qet27): `door` (one row: its state and the owner's figures) and `chats` (whose chat it is), and two indexes on sends. Additive; the Dynasty number's gateway never reads the two tables. |
| `migrations/0008_stops.sql` | Who said stop on a customer's number (gp-gmlvx): `stops`, and `marks.stop_key`. Additive; the Dynasty number's gateway never writes or reads them. |
| `migrations/0009_signup.sql` | The sign-up of a customer's own number (gp-2drmu): `signup`, one row with the ticket's SHA-256, the sealed key and how far it has got. Additive; the Dynasty number's gateway never reads it. |
| `migrations/0010_health.sql` | The check of a clients' line (gp-tbnkv): `health`, one row with what the last check found. Additive; the Dynasty number's gateway never reads it. |
| `migrations/0011_office.sql` | The office's own lines (gp-wotjw): `door.quiet_days`, and `chats` with one row for each id and kind (0007's rows are copied over). The Dynasty number's gateway never reads either. |
| `migrations/0012_own_lines.sql` | The gateway's own lines (gp-8ks0n): `own_lines`, one row for each that Meta took or refused. Additive; a clients' gateway writes none, and so its table stays empty. |
| `src/index.ts` | The Worker entry: env to gateway, the cron to `maintain()` and, on a clients' line, to an unfinished sign-up and to `check()`. |
| `src/gateway.ts` | The routes, the webhook plan and its one D1 transaction, enrollment, the inbox and ack, send, read, window, media, the operator routes, the cron. |
| `src/clients.ts` | The clients' mode ("The clients' mode"): the door, whose chat it is, and the one expression that holds back a send. |
| `src/echoes.ts` | The clients' mode: the lines the office types in the WhatsApp Business app, and the owner's quiet days. |
| `src/stops.ts` | Who said stop on a customer's number ("Who said stop"): the words, and the list that is one with the box's own. |
| `src/signup.ts` | The clients' mode: the sign-up, the seal on the customer's key, and the way out. |
| `src/forget.ts` | The clients' mode: a person is forgotten after 90 days. |
| `src/health.ts` | The check of a clients' line every 15 minutes, and our own switch ("The check and the switch"). |
| `src/meta.ts` | The Cloud API wire: the signature, the payload parse, the send bodies, the Graph calls. |
| `src/window.ts` | The 24-hour window: its arithmetic and which inbound types move it. |
| `src/wake.ts` | `CityWake`: one hibernating Durable Object per city, holding wake-only sockets without storage, timers or alarms. |
| `src/wake-client.ts` | The binding client and bounded post-commit wake or rollback close; committed deliveries and live credential hashes select recipients. |
| `test/` | vitest on `@cloudflare/vitest-plugin` (a real D1 in workerd) with a fake Graph API. `fixtures/` holds Meta's own example payloads; `fixtures/SOURCES.md` says where each came from. |

## The contract (v1)

This section is the contract **verbatim** from the bead spec of record,
`/Users/example-user/city/assets/ops/beads/whatsapp-gateway-20261103.md` (SCOPE item 3). It is frozen.
A change to it is a bead comment on BOTH the gateway bead (gp-nn90) and the adapter bead (gp-9hf1),
never a silent edit. The text below is unchanged. The fields bead gp-ac0u added for Meta's
business-scoped user ids are additive, and are listed under "Business-scoped user ids" below. They
were posted on both beads.

- Meta side: GET /meta/webhook answers hub.challenge only when hub.verify_token equals META_VERIFY_TOKEN (403 otherwise); POST /meta/webhook verifies X-Hub-Signature-256 over the raw body with META_APP_SECRET (401 and nothing stored on a mismatch or a missing header), accepts only payloads whose metadata.phone_number_id equals META_PHONE_NUMBER_ID (others counted and dropped), and for each messages[] entry: a sender in phones is appended to that city's deliveries (dedup by wamid), a sender not in phones whose text is a live invite code binds that phone to the code's city, marks the code used and appends a synthetic "owner joined" delivery to the city (carrying the invite text's wamid, so a redelivery is one row), the three writes one D1 batch committed before anything else, then sends the owner one text "You're connected to <city name>'s mayor. Say hi." (a failed welcome send is counted, never a 5xx to Meta, so a redelivery never re-binds or lands the code as a message); any other unknown sender gets ONE text "This number serves Dynasty cities. Ask your city for an invite code." at most once per 7 days per phone and is otherwise ignored; statuses[] for the city's sends are appended as kind status; then 200, answered only after every D1 append for the payload has committed: a failed write answers 500 with nothing acknowledged and Meta redelivers, and the wamid UNIQUE constraint makes the redelivery one row (the Worker keeps nothing between requests; the D1 row is Meta's acknowledgement). Over 5,000 pending for one city: 503 (Meta retries). Bodies over 1.9 MB: 413.
- City side, all under Authorization: Bearer <credential> (401 on unknown or revoked; the credential is compared by sha256): POST /v1/enroll {code, name} with NO bearer mints a city and ONE credential for a live enrollment code and returns {city_id, credential} once (the code is then used); POST /v1/invites returns {code, expires_at} (6 digits, 24 hours, one live code per city at a time); GET /v1/inbox?after=<id>&limit=<1..200> returns the city's unacknowledged deliveries with id greater than after, oldest first, as {deliveries:[{id, received_at, kind: message|status|joined, wa_id, profile_name, message}], cursor} with cursor the last id in the page (after omitted returns the oldest unacknowledged, so a restarted box re-reads everything it never acknowledged; within one process the box skips ids it already holds in flight); POST /v1/inbox/ack {ids:[...]} deletes exactly the listed deliveries' bodies and no other, never a cumulative position, because the box delivers on independent per-sender chains and one sender's later delivery can be confirmed before another sender's earlier one (the city acks an id only on terminal success, gc's delivered receipt on the first response or read back later, or on the box's dead-letter transition, a repost bound reached, no_route (the marked copy's included), a second doubt or bead B's 24-hour pending deadline, the envelope then on the box's disk, or on the operator's resolution of a terminal hold (gc's pending with terminal true, which bead B never replays and never acks on its own: that delivery stays held here, returned by every poll, until the resolution's ack or this retention); never on a pending receipt before that deadline, bead B's rule; until then the gateway holds the delivery and every poll returns it again; bead B's deadline runs from its first post and this retention from receipt, so on an ordinary day the body is still here when that ack arrives, and an ack for an id the cron already deleted is a no-op, never an error); POST /v1/send {to, idempotency_key, type: text|reaction|template, text?, reaction?{message_id, emoji}, template?{name, language, params[]}} sends through Meta's Graph API only when `to` is bound to THIS city (403 otherwise), answers {message_id} and the SAME answer again for a repeated idempotency_key without a second Meta call, refuses a text or reaction outside the phone's window with 422 {error: window_closed}, and never refuses a template on the window (a template is the only send allowed outside it and does not open or extend it); POST /v1/read {message_id} marks read with the typing indicator; GET /v1/window returns {windows:[{conversation_id, last_inbound_at, window_closes_at}]} for every phone bound to THIS city (conversation_id the wa_id; a group id when Groups land), window_closes_at = last_inbound_at + 24 hours - the 120-second margin, the same arithmetic window.ts applies to a send so the box and the gateway never disagree on whether a send will be refused, both null for a phone that has never written, no profile name and no body (the window-keeper of the design's section of that name reads it once a minute; only an inbound customer message moves it, never a send of any type); GET /v1/media/<media_id> streams the bytes with Meta's mime type for a media id that was delivered to THIS city (404 otherwise), minting the URL from Meta and fetching with the token; GET /healthz {ok, pending_total, last_webhook_at} with no body text and no numbers of phones.
- Operator side under Authorization: Bearer <ADMIN_TOKEN>: POST /v1/admin/enroll-codes {city_name} returns {code, expires_at} (the mayor's hand mints one per city); GET /v1/admin/cities lists cities with counts, never phone numbers in clear (last four digits only).

### Changed since: what the gateway says to a person (gp-s0eb8)

The contract above keeps the words it was agreed with. Three things in its first item read
differently now. No route and no field changed, and a box is handed a joined person's code as bare
digits, as before.

- **The welcome** is "You're connected to <city name>'s AI super employee. Say hi."
- **The canned line** is "This is Dynasty Computer. To connect, send the six-digit code from your
  page: press Get my code there." `DISPLAY_NAME` gives the first word of the name.
- **A code that did not join has an answer of its own**, in place of the canned line, and a code may
  be written with a space or a dash between its halves ("Beyond the contract", below).

### Readings of what the contract leaves unstated

These readings were posted as bead comments on gp-nn90 and gp-9hf1 on 2026-11-04 (the first
before the code, the second after the self-review, which changed items 4 and 7). None of them
changes a route or a field.

1. **Times.** Every time field is an integer of Unix epoch **seconds**: `received_at`,
   `expires_at`, `last_inbound_at`, `window_closes_at` and `last_webhook_at`. `last_inbound_at` is
   Meta's own timestamp of the owner's message, never the receive time, so a redelivery hours late
   does not stretch the window. A timestamp ahead of the gateway's clock is clamped to the clock.
2. **Inbox.** With no `after`, the inbox reads from `after=0`. `limit` defaults to 100 and accepts
   1..200; anything else answers 400. An empty page answers
   `{deliveries: [], cursor: <the after it was given>}`. `message` carries one thing per kind:
   - `message`: Meta's `messages[]` object exactly as received (its `id` is the wamid).
   - `status`: Meta's `statuses[]` object exactly as received (its `id` is the outbound wamid, and
     a failed status carries `errors[]`).
   - `joined`: the invite text's Meta `messages[]` object, its `text.body` the bare six digits
     however the person wrote them (gp-s0eb8): the box finds the invite's own settings by them.

   `profile_name` is null on a status.
3. **Ack.** `POST /v1/inbox/ack {ids: [1..500 positive integers]}` answers `200 {ok: true}`. It
   drops the listed bodies of THIS city and no other. Three kinds of id are each a no-op 200,
   never an error:
   - an id the cron already deleted;
   - an id an earlier ack already acknowledged (the **repeated ack**: the contract's deleted-id
     clause read for the ack's own deletion);
   - another city's id.

   A malformed body answers 400. A body-less row keeps each acknowledged wamid until the cron's
   eighth day, so Meta redelivering an acknowledged message is still one row, never a second
   delivery.
4. **Send.** A send answers `200 {message_id: <wamid>}`. Errors are `{error: <code>}`:

   | Status | Code | When |
   |---|---|---|
   | 400 | `bad_request` | A malformed send. |
   | 400 | `text_too_long` | Text over 4096 characters (code points); the box chunks. |
   | 403 | `not_bound` | `to` names no owner of this city, or one with no user_id ("Business-scoped user ids", rule 7). |
   | 409 | `ambiguous_recipient` (with `hint` and `owner_user_id`) | `to` names two owners of this city: one owner's `conversation_id`, a phone number (a PR 73 binding), and another owner who shows that number now (a recycled number). Nothing is sent and the key is not spent. Resend to `owner_user_id`: the current user_id of the owner whose `conversation_id` is `to`, or null when it has none (then `GET /v1/window`). Added by gp-0g2s, `owner_user_id` by gp-w376; see "Business-scoped user ids", rule 7. |
   | 422 | `window_closed` | A text or a reaction outside the window: the gateway's own check, or Meta's 131047. |
   | 409 | `in_flight` | Another request with the same `idempotency_key` is still at Meta (claimed under 60 s ago). Retry it. |
   | 502 | `meta_error` (with `meta_status`, `meta_code`) | Meta answered and refused (a 4xx). Nothing was sent, so a retry under the same key sends. |
   | 502 | `outcome_unknown` (with `meta_status`, `meta_code`) | No answer, a 5xx, or a 2xx without a message id: Meta may have sent it. The key is spent. |
   | 409 | `outcome_unknown` | A repeat of a key whose first call ended `outcome_unknown`, or whose claim was abandoned (the Worker died between the call and the record) over 60 s ago. No second Meta call is ever made for it. |

   The idempotency key is per city. A repeat answers the stored `{message_id}` with no Meta call,
   and this is checked **before** the window, so a retry after the close still gets the first
   answer. The contract's "the SAME answer again for a repeated idempotency_key without a second
   Meta call" is read strictly: once a call may have reached Meta, that key never calls again, and
   the box decides what an `outcome_unknown` reply means (a new key resends, at the risk of the
   owner reading it twice).
   Successful sends additionally carry `X-GC-Replayed: false` for a fresh Meta send and
   `X-GC-Replayed: true` for a stored answer. The JSON body remains identical on replay.
   This lets a box distinguish a replay from new words after the 30-day send-key retention
   ends. Older gateways omit the header; boxes must treat that absence as unknown.
   An optional request header `X-GC-Send-Attempt` supplies an opaque attempt ID. The gateway
   stores it with the claimed send and returns the accepted attempt's ID in that same response
   header, including on replay. It contains no session or conversation data. This disambiguates
   a fresh send after key cleanup whose own answer is also lost. Existing records and callers
   without an attempt ID retain their existing behavior and omit that response header.
5. **Read.** `POST /v1/read {message_id}` answers `200 {ok: true}`. It answers `404 not_found`
   when that wamid was never delivered to this city, and `502 meta_error` when Meta refuses it.
6. **Media.** `GET /v1/media/<id>` answers `404 not_found` for a media id not delivered to this
   city, or older than Meta's 7-day media lifetime.
7. **Window.** `window_closes_at = last_inbound_at + 86400 - 120`, and a free-form send is
   allowed while `now < window_closes_at`. The inbound types that move the window are text,
   reaction, image, audio, video, document, sticker, location, contacts, interactive, button and
   order. A system notice, an unsupported type and a type the gateway does not know are delivered
   but do not move it.
8. **Errors.** `401 {error: unauthorized}` answers a missing, unknown or revoked credential (or a
   wrong admin token). `404 {error: not_found}` answers an unknown route, and
   `405 {error: method_not_allowed}` a known route called with the wrong method.

### The window

The clock is each phone's `last_inbound_at`, and only an owner's message moves it. A send of any
type never moves it, a template included. The 120-second margin means the last second a
free-form send is allowed is **23 h 57 m 59 s** after the owner's message.

The bead's test line "a text at t0 plus 23h59 sends" cannot hold beside the frozen margin. The
tests therefore send at the close minus one second, and refuse at the close and at 24 h 01 m.

Meta's pages name only "messages or calls" as what opens the window, and say nothing of
reactions (developers.facebook.com/docs/whatsapp/pricing, read 2026-11-04). The gateway counts an
owner's **reaction** as the owner writing, so it moves the clock. Two reasons:
- A thumbs-up is how an owner most often answers the window-keeper's "reply ok so I can keep this
  line open". Refusing it would keep nudging an owner who had already answered.
- If Meta disagrees, its 131047 refusal reads `window_closed`, so the cost is one refused send,
  never a lost message.

**This is a judgment call for the founders.** One line in `src/window.ts` flips it.

## Late inbound messages

Public `GET /healthz` keeps `ok`, `pending_total` and `last_webhook_at`.
It adds four integers across all hosted boxes. Admin-only
`GET /v1/admin/cities` adds the same four integers to each city's row
for that city alone. Both reads cover first receipts in the preceding
hour, excluding the lower bound and including the current second.

| Field | Meaning |
| --- | --- |
| `late_count` | Number of inbound messages delayed more than 300 seconds by default |
| `worst_lag_seconds` | Longest delay among those late messages, or zero |
| `last_late_at` | Newest late receipt in Unix seconds, or zero |
| `missing_or_future_count` | Messages with no usable send time or a stamp more than five seconds ahead of receipt |

Invite texts (`joined`) and ordinary messages count once each, even after
acknowledgment. Status updates are excluded. No identity or content is
added to either response. The inbox and acknowledgment formats stay the same.

Apply `0006_sent_at.sql` before deploying the Worker. Older code ignores the
nullable column. The gateway stores Meta's original Unix seconds in
`deliveries.sent_at` alongside `received_at`, the Worker's clock after
signature verification and parsing. A retry cannot replace either value.
Missing or malformed stamps and rows written by older versions have a null
send time and count as missing while in the window. Stamps up to five seconds
ahead allow for small clock differences and never count as late.

The gateway owns `LATE_SECONDS` in `wrangler.toml` so both reads use one
threshold. The default of 300 seconds leaves room for clock noise and routine
network delay. In the available sample, fresh status updates arrived within
three seconds of the send request and two delayed inbound messages took over
6,600 seconds. Those observations give a scale, with too few inbound samples
to establish a normal range.

An alarm based on these numbers can fire **only after arrival**. A quiet line
and an upstream stall look alike until a message reaches the Worker. An offline
phone can also trigger the alarm. The interval precedes box delivery and
cannot identify where the delay occurred or measure acknowledgment time.

## When Meta refuses one of the gateway's own lines (gp-8ks0n)

The gateway writes three lines of its own: the welcome, the canned line to a stranger, and the answer
to a code that did not join. Meta can refuse one, at once or by a report a moment after it took the
line. One example is code 130497: Meta does not let the account write to people in that country.

**The person.** A stranger hears the canned line at most once in 7 days, and the gateway notes this
before it sends. When Meta refuses the line, that note holds for one hour in place of the 7 days: the
person's next text is answered, from an hour after the refused try. So a refusal that lasts costs at
most one call an hour for one person, however much they write. Meta's report and the person's next text
can come in one webhook: the report is taken in first, whatever their order. A report counts once, and
only for the line it names, so an old one that comes again shortens no newer wait. The gateway never
writes to them unasked: somebody who does not write again hears nothing. When Meta gives no answer, a
5xx, or a yes without the message's id, the line may have gone out, and the note holds for its 7 days:
never two lines. The welcome and a code's answer are not sent again.

**Us.** Public `GET /healthz` says how often it happened:

| Field | Meaning |
| --- | --- |
| `own_lines_refused` | How many of these lines Meta refused in the last 24 hours, or reported failed |
| `last_refused_code` | Meta's error code of the last one, or null when Meta gave none |
| `last_refused_at` | When Meta's refusal or its report of the last one came in, in Unix seconds |

The daily job forgets a line 8 days after it; with no refusal left they are 0, null and null. A line
that may have gone out is no refusal and is not counted here; the counters of `GET /v1/admin/cities`
have it. A city's own sends are not counted either: their refusal is the answer the box gets. The page
shows no number, no user id, no country and none of Meta's words. What a code means stands on Meta's
page of error codes. A clients' gateway shows the three fields too, always 0, null and null: it writes
no line of its own.

Apply `0012_own_lines.sql` before deploying the Worker. Without its table `/healthz` answers 500, and so
does a payload with a stranger's text or a failed status, and the daily job stops. Older code ignores
the table, so the way back is the older Worker, and the table stays; under the older Worker a refused
person waits the 7 days again. Whom Meta refused before that deploy stays without an answer until 7 days
after that line: nothing says which of the older notes were refusals.

## Quoted replies

`POST /v1/send` accepts optional `context: {message_id: string}` on text,
image, audio, video and document sends. The id has 1 to 256 UTF-16 units;
other context shapes return `400 bad_request`. Templates and reactions
ignore context. The frozen v1 contract above remains unchanged.

The gateway quotes only an id in this city's message/joined deliveries or
its own sends. An unknown id, including another city's id or an inbound
whose eight-day retention has ended, goes as plain text or media. A reaction
whose target is unknown is refused `422 unknown_message`, without spending
its key. Reaction targets older than the inbound retention are refused.

A known quote is sent to Meta as `context: {message_id}`. A definite Meta
4xx refusal, except HTTP 429 or window code 131047, retries once without
context under the same claimed key. That attempt's result stands. No
answer, a 5xx or success without an id remains `outcome_unknown` with no
second call. Window refusals and rate limits never trigger quote fallback.

The response body remains `{message_id}`. A successful request with context
has `x-gc-quoted: true|false|unknown`. False adds `x-gc-quote-reason:
unknown_message|meta_refused`. A stored-answer replay says unknown; the
gateway stores no quote result. Requests without context have neither
header. The adapter reports absent headers as `gateway_without_quotes`,
replay as `replayed`, invalid ids as `invalid_id`, and templates as `template`.
Only receipts for a requested quote gain the string fields `quoted` and
`quote_reason`; a sent quote has `quoted: "true"` and an empty reason.

The adapter and gateway may ship in either order: an older gateway ignores
context and sends plain, which the adapter reports. A quote reaches the
phone only when both are updated. The default reply line quotes its inbound
message, only on the first chunk. Nothing enables automatic reactions.
The 24-hour window still applies and neither a quote nor a reaction opens
it. Gateway deployment is separate; migration 0005 must precede deployment
of the current gateway. This change adds no migration or database column.

## Files out (gp-755k)

Additive to v1; the frozen text above is unchanged. Posted on gp-nn90 and
gp-9hf1 before implementation. Times remain integer Unix seconds.

`POST /v1/uploads`, under the city bearer, accepts one raw file body. Required
headers: `Content-Type` (one MIME below), `Content-Length` (the file bytes),
`X-Filename` (encodeURIComponent of a basename), `X-Content-SHA256` (the box's
64 lowercase hex digest), and `Idempotency-Key` (1..200 printable ASCII chars).
No Content-Encoding or Transfer-Encoding is accepted. Success is
`200 {media_id, expires_at}`: an opaque handle owned by this city, expiring
30 days from the upload claim. Only metadata and the Meta id are kept in D1;
the file is never buffered or stored by the gateway.

RULING 1 invariant: nothing goes to Meta for missing, zero, non-numeric or
chunked/unknown length, an off-list MIME, or a declared length over that kind's
cap. Accepted bodies stream through an exact-length limiter: Meta receives at
most the declared bytes. An understated body forwards exactly the declared
bytes then aborts; an overstated body aborts at EOF. Either mismatch returns
`400 media_length_mismatch`, yields no handle, and does not retry Meta under
that key. The adapter checks actual bytes, size and signature before upload.

Header failures are `400 bad_upload`, `411 length_required`,
`413 media_too_large`, or `415 unsupported_media_type`; none contacts Meta.
An upload key is per city and binds MIME, name, length and declared digest.
A repeated completed upload returns its original handle without another Meta
call; differing metadata returns `409 idempotency_conflict`. An active claim
returns `409 in_flight` for 180 seconds. A claim abandoned after that, a network
failure, Meta 5xx, or success without an id returns `outcome_unknown` and never
uploads again under that key. Meta's explicit 4xx refusal frees the claim and
returns `502 meta_error` with numeric `meta_status` and `meta_code`, as sends
do. Expired handles return `410 media_expired`; a new publish key is required.
Upload claims remain 30 days, including failed/unknown claims.

`POST /v1/send` additionally accepts `type: image|document|audio|video` and
`media: {id, caption?, filename?}`. `id` is this city's unexpired upload handle
of the same kind, never a URL or a raw Meta id. Unknown, expired, wrong-kind or
another city's handles return `404 media_not_found` before a new Meta send.
Only image/document/video allow a caption (at most 1024 Unicode code points);
only document allows a filename (a basename, at most 255 characters).
An Ogg/Opus file is sent as basic audio; no voice-specific option is added.
The window, send idempotency, errors and status delivery are the existing text
rules: `window_closed` outside the window, a repeated completed key still
answers its first id, and uncertain outcomes never resend automatically.
Files never use the update template and never open or extend a window.

Limits and MIME allow-list, read 2026-11-10 from Meta's page updated Oct 30,
2026: https://developers.facebook.com/documentation/business-messaging/whatsapp/business-phone-numbers/media
(the old Cloud API reference URL redirects there). MB is conservatively
enforced as 1,000,000 bytes on both sides.

| Kind | Cap | MIME types |
| --- | --- | --- |
| image | 5 MB | image/jpeg, image/png, image/webp (static) |
| audio | 16 MB | audio/aac, audio/amr, audio/mpeg, audio/mp4, audio/ogg (mono Opus) |
| video | 16 MB | video/mp4, video/3gpp (H.264; AAC audio if present) |
| document | 100 MB | text/plain, application/pdf, application/msword, application/vnd.ms-excel, application/vnd.ms-powerpoint, application/vnd.openxmlformats-officedocument.wordprocessingml.document, application/vnd.openxmlformats-officedocument.spreadsheetml.sheet, application/vnd.openxmlformats-officedocument.presentationml.presentation |

Meta additionally requires 8-bit RGB/RGBA images and static WebP at most 4096
pixels per edge; codec/decode rejection by Meta remains a refused upload/send.
The box checks signatures against extensions, including container member
names for Office files and media tracks for MP4, and refuses unrecognized
bytes. It does not transcode. Caption/filename and audio rules were read the
same day at the image-messages, document-messages, audio-messages and
video-messages pages under
https://developers.facebook.com/documentation/business-messaging/whatsapp/messages/ .

`gc whatsapp publish --to <conversation_id> --file <path>` takes optional
`--caption` or `--caption-file`; text/update flags cannot accompany a file.
The adapter resolves symlinks and permits files only inside
`WHATSAPP_OUTBOUND_ROOTS` (path-delimiter separated absolute directories;
default the city directory and inbound media directory). Explicit empty or
invalid roots fail closed. Both the supplied and resolved path must avoid
`.gc/services`, `.gc/keys`, components `secrets`, `.ssh`, `.config`, and
basenames ending `.env` or `.pem` or starting `id_`. These exclusions apply
even to configured roots. Caption files obey the same path rule.

The publish key binds the conversation, name, byte count, SHA256 and caption.
Its journal records the upload handle before sending, and deterministic
separate upload/send keys recover a lost response or a crash without a second
upload/send. A failed upload sends nothing. The transcript records the name,
byte count, SHA256 and caption, never file bytes. A changed file under a live
publish key is a conflict. Local failures do not contact the gateway.

Migration 0004 adds the upload metadata/claim table only. Old gateway code
ignores it during the deploy gap. Apply migrations, deploy the gateway, then
roll the pack per city; an old gateway refuses the new route, sending nothing.
Only the mayor deploys and runs the post-merge live proof (one image and one
PDF to the founder, inside the window); this lane tests exclusively on fakes.

## The held connection

The additive `GET /v1/wake` route was posted on the gateway and adapter
contract beads before implementation. The frozen v1 contract above is unchanged:
messages still live in D1, the adapter still reads the inbox, and acknowledgements
still name individual delivery ids. An adapter that only polls keeps working.

The request carries `Authorization: Bearer <credential>` and `Upgrade: websocket`.
The bearer is checked before upgrading: a missing, unknown or revoked credential
receives `401 unauthorized`; a live credential without the upgrade receives
`426 upgrade_required`. Success is `101`. Other methods receive `405`. With
`WAKE` set to `off` (in any case; spaces around it are ignored) or no
`CITY_WAKE` binding, the route returns `404 not_found`. Any other value of
`WAKE`, including `false`, `0` and `no`, quoted or not, leaves the link on, and
the gateway has no start at which to say so: this sentence is the guard.

The wire carries only three fixed words: the gateway sends text `wake` and
`pong`; the adapter sends text `ping`. Close codes are `4401` for a revoked
credential, `1008` for any client frame other than `ping` (also for the oldest
connection when a fifth opens), and `4503` when the gateway switch closes a
city's existing connections. No frame carries a message, identifier, number,
name or count. The Worker chooses the object from the authenticated city;
caller-supplied routing headers or query parameters cannot override it.

After a commit adds a delivery, the Worker looks up the cities holding rows
for that payload and their live credential hashes in one query. This includes
joined deliveries, ordinary messages, statuses, early statuses adopted by a
send, historical-link retries, and rows committed before a later batch fails.
Only sockets opened under a currently live hash receive a wake. Other sockets
close with `4401`. A wake failure is bounded at two seconds, logs only a fixed
event and count, and never changes the webhook's answer or removes a row.

`CityWake` accepts sockets through the hibernation API and automatically
answers `ping` with `pong` while asleep. It stores only a credential hash in
each socket's attachment, with no persistent storage, timer or alarm. At most
four sockets are open per city; the oldest closes when another connects.

The adapter opens the link with its runtime's built-in WebSocket, carrying
the credential in the header only. Each connect and wake requests an inbox
read; wakes during a read coalesce into one further read. A quiet healthy link
uses `WHATSAPP_HELD_POLL_MS` (default `300000`) for safety reads. Whenever the
link is down, disabled, unsupported by the runtime, or refused by an older
gateway, `WHATSAPP_POLL_MS` keeps its existing default of `2000`. So does a
link whose gateway side cannot wake the box: when a safety read finds a new
delivery that no wake announced (no wake or connect arrived while that read
ran), the box reads at `WHATSAPP_POLL_MS` until the next wake frame or
reconnect, then returns to the safety interval. A delivery the gateway returns
again is not new and does not count. Owed keeper binds retain that original
cadence even while the inbox link is held.

The adapter sends `ping` every 30 seconds and requires `pong` within 10 seconds.
Reconnect waits are 1, 5, 15, 60, then 300 seconds; they start over at 1 second
only once a connected link has received its first `pong`, so a socket closed
as soon as it opens climbs the ladder like a refused upgrade. Only the inbox's
`401` decides credential validity and stops reconnecting. `/status` includes
`inbound.link`: mode, state, since, last_wake_at, wakes, reconnects and reason;
`gc whatsapp status` prints it directly below enrollment. Mode `held` means the
socket is up and trusted. After an unannounced delivery the socket is still up
but the box reads at `WHATSAPP_POLL_MS`, so the link reads mode `poll`, state
`up`, reason `unannounced_delivery`, since the safety read that found it
(`poll (up; unannounced_delivery)` in `gc whatsapp status`).

This is never weaker than polling: the same bearer check and TLS protect the
link, every inbox read and ack authenticates again, and revocation is checked
before every wake. An offline box loses only hints; its unacknowledged rows
remain in D1. On reconnect it reads them from the start. The existing journal
deduplicates repeated reads, including across a crash; no cursor or second
message-delivery path is introduced.

Deploy the gateway first, then adapters one box at a time. There is no D1
migration. The deploy configuration must carry `CITY_WAKE`, the SQLite-backed
`CityWake` class declaration, and `WAKE`. A gateway without the binding offers
no link, so a box that never connected keeps polling. But it can neither wake
nor close a socket that a box already holds: that box finds its next message
only at its safety read, up to five minutes later at the default, and then
reads at `WHATSAPP_POLL_MS` until a wake or a reconnect (above). Never take the
binding out while boxes hold sockets.

Cloudflare does not allow a version rollback across the deployment that adds a
Durable Object class
([rollback rules](https://developers.cloudflare.com/workers/configuration/versions-and-deployments/rollbacks/),
read 2026-11-12). Roll back by forward deployments, in this order:

1. Deploy with `WAKE=off` (any case, as above). New connections receive `404`
   at once, and the Worker closes each city's existing sockets with `4503`
   where it would send a wake and on that city's inbox read. Each box returns
   to its ordinary poll at its next message or safety read, whichever is first.
2. Wait until every socket has closed. On each updated box, the state in the
   `Gateway link:` line of `gc whatsapp status` is no longer `up`. Without
   reading every box, wait the longest safety interval of any box since the
   deploy reached Cloudflare's edge (five minutes at the default), plus one
   read.
3. Deploy again without the `CITY_WAKE` binding; the class declaration stays.
   `WAKE=off` is a state to pass through, not to stay in: while it is off,
   every inbox read of every box calls that city's object (about 38,000 calls
   a day for one box polling every two seconds), and a failed call also counts
   `wake_failed`. Without the binding the gateway makes no object call, as
   before the held connection. Every box polls; an updated box also makes one
   refused upgrade at its longest reconnect wait, every 300 seconds (288 a
   day).

The per-box `WHATSAPP_HELD_CONNECTION=off` switch and adapter restart restore
polling immediately for that box. The class remains declared; D1 needs no
rollback.

## Business-scoped user ids (gp-ac0u)

Meta names a WhatsApp user by a **wa_id** (the phone number), a **user_id** (a business-scoped
user id, or BSUID), or both. A BSUID is the user's ISO 3166 alpha-2 country code, a period, then up
to 128 alphanumerics: `US.13491208655302741918`. Meta's page on them is
developers.facebook.com/documentation/business-messaging/whatsapp/business-scoped-user-ids; its
changelog's newest entry is October 23, 2026, and it was read 2026-11-04. Meta requires every
business to support BSUIDs.

What Meta sends:

- **Messages.** A message carries `from_user_id` beside `from`. A user who has a WhatsApp username
  is named by the user_id **alone**, with `from` and the contacts `wa_id` omitted. The exception is
  a business that has a reason to see the phone: it wrote to or heard from the user in the last
  30 days, or the user is in its contact book. The username is `contacts[].profile.username`.
- **Statuses.** A status carries `recipient_user_id`, except a failed status of a send to a phone
  number. `recipient_id` is omitted for a send to a user_id when the phone is not shared.
- **Number changes.** Meta regenerates the user_id when the user changes phone number. It sends a
  `system` message, `user_changed_number` or (with no phone shared) `user_changed_user_id`. That
  message carries `system.user_id` (the new id), `system.previous_user_id` and `system.wa_id` (the
  new phone, when shared), and no `from_user_id`.
- **Sends to a user_id** put it in `recipient`, with `to` omitted. When both are given, `to`
  wins.

What the gateway does:

1. **The owner key.** An owner row is keyed by its `conversation_id`, set once at the bind to the
   owner's user id and never changed after that (gp-g02t). Never the number: a number names its
   owner only while that owner is bound and no one else shows it, so a key taken from one would
   outlive the owner and pass to whoever binds on that number next, into the same box
   conversation. The row also holds the user_id Meta names the owner by now, unique (after a
   number change that is a newer id than the key). It holds no phone number: the number an owner
   shows now is its mark (rule 3). A row PR 73 bound by its number alone keeps that number as its
   key, holds it in `wa_id`, and has no user_id (rule 2), until the operator re-invites it (Deploy
   step 7).
2. **Routing: by the user id, never the number** (gp-lv49; the design of record,
   `whatsapp/docs/design-bsuid-pairing-and-spans.md`). Since early April 2026 Meta puts the
   sender's user id on every message. A message goes to the binding that answers to its user id
   at the moment Meta stamped it, or to no city:
   - A binding answers to the user id it was bound by, and to each user id a chain of
     number-change notices links to it (rule 5). It answers to an id from its own invite text, or
     from that id's last unbind if that is later, until the notice that replaced the id.
   - **A message naming no user id reaches no city** and binds nothing, whatever number it names.
     A number can change hands without the gateway seeing it, and the pairing that would say so may
     still be in flight. Such a message hears nothing, because the gateway sends only to user ids,
     and it is counted as `unrouted_messages`.
   - **No adoption.** A user id no binding answers to is a stranger's. Its live invite code binds;
     any other text reaches no city: a code that does not bind, a six-digit typo included, is
     answered as such (rule 6), and an ordinary text hears the canned line. A row never gains or
     swaps a user id, except by a notice's link.
   - **A known user id's message that no span holds** reaches no city, hears nothing and is counted
     as `unrouted_messages`, once for each delivery Meta makes of it. That is a message stamped
     before its binding's invite text, after the notice that replaced its id, or at or before the
     id's unbind.
   - **A recycled number.** A phone number Meta pairs with another user id is someone else's now.
     The newcomer's messages are a stranger's: they hear the canned line, and the newcomer can join
     any city with an invite code. The number's mark moves to the newcomer (rule 3), so the old
     owner stops showing it, and the old owner's city still reaches the old owner at its user id.
   - An owner PR 73 bound by its number alone has no user id. Nothing routes to it, and nothing can
     be sent to it. The mayor unbinds and re-invites each such owner at the deploy (Deploy, step 7).
3. **The number an owner shows: the mark.** Each phone number has one high-water mark, its newest
   pairing with a user id (`marks`). Any message naming the number beside a user id moves the mark
   to that id, whoever sent it (an owner, a stranger, a code text), unless Meta stamped the message
   below the mark. A number-change notice moves its new number to the new id and clears its old
   number. An owner shows the number whose mark names its current user id. The mark decides only
   that: the admin listing's last four digits, the `wa_id` a delivery carries when the message omits
   it, and which owner a send's `to` names by a number (rule 7). It never routes a message. An
   owner known by its user id alone shows no number until Meta pairs one with it.
4. **The window** is the owner row's, so it moves on any message routed to the owner, under its
   current user id or a previous one, and never back.
5. **Number changes.** The notice is delivered to the owner's city as kind `message` with
   `message.type` `system`, the shape every system notice already has. It moves no window and is
   never answered. It is routed by its `previous_user_id`, as any message is by its user id. It
   also becomes a **link** from the previous user id to the new one (`links`):
   - **Links are recorded in any order of arrival.** A link whose old id a binding answers to
     re-keys that binding: its `user_id` becomes the newest id along the chain of links. A link
     whose old id no binding reaches yet waits, for 8 days, for the notice that reaches it. Two
     notices Meta delivers in reverse leave the owner on the newest id.
   - **A replay changes nothing.** There is one link per old id.
   - **One id, one binding.** A link to a user id another binding answers to is never recorded,
     and the two bindings stay as they are (see the known limit below).
   - **A notice naming no `previous_user_id`** (Meta omits it when the old id is unavailable) links
     nothing and reaches no city. It is counted as `notices_without_previous_id` and as
     `unrouted_messages`. The owner keeps its old id and needs a new invite.
   - The notice moves the marks (rule 3): its new number shows the new id, and its old number
     shows nobody.

   The `conversation_id` stays. The owner's next message, under its new id, therefore continues the
   same conversation.

   **Meta's retries** (gp-0g2s). Meta retries a webhook for up to 7 days, in any order, so a
   message can arrive after the notice that replaced the user id it names. The gateway routes by
   the binding that answered to the id at the moment Meta stamped the message (rule 2), not by
   who answers to it now:
   - **A retry under a previous user id reaches the owner** while its binding stands: the old id was
     the binding's until the notice. Once an operator has unbound the owner, it goes nowhere.
   - **A routed retry is the owner's message.** It is delivered and moves the owner's window. It
     counts no code attempt, binds nothing and changes none of the owner's ids or names.
   - **A notice that arrives late or twice** links what it links once, and changes nothing more.
   - **The horizon is 8 days** (`TOMBSTONE_SECONDS`). Meta retries a webhook for up to 7 days
     ("Webhook delivery failure", developers.facebook.com/docs/whatsapp/cloud-api/guides/set-up-webhooks,
     read 2026-11-06), and the gateway drops any message stamped more than 8 days ago, so no message a
     link, an unbind or a mark may decide can arrive later. The daily cron then deletes it. The
     horizon's safety does not rest on Meta's window: the stale filter drops whatever is stamped more
     than 8 days ago, whatever Meta does. A longer window would only drop more, and each drop is
     counted as `stale_messages`.
   - **Meta stamps every message.** One without a stamp is read as stamped on its arrival, so a
     previous user id never routes it.
   - **The 5,000-held cap.** It is read before the write, from the cities of the owners whose
     current user id the payload names. A retry under a previous user id is not counted there. That
     is a bounded overshoot: the retries are what the owner sent before the change.

   **A known limit** (the design note's question 2, answer (a)). Meta does not promise webhook
   order. Say a notice's first delivery fails, and the owner writes under the new id before Meta's
   retry. That message is a stranger's: it hears the canned line and is not delivered. Once the
   notice lands, the owner's next message reaches their city. An invite code texted in that window
   binds a second owner row, and the notice then links nothing.
6. **Strangers** are keyed by their user_id. This covers the canned line once per 7 days, the 5
   code attempts a day and the answer to a code that did not join. One text gets one answer at most.
   A canned line that Meta refused does not count as heard ("When Meta refuses one of the gateway's own
   lines").
   A message naming no user id hears nothing and counts no attempt.
7. **Sends go to a user id** (gp-lv49; the design note's point 3). `POST /v1/send`'s `to` names one
   of the city's owners by its `conversation_id`, its current `user_id`, or a number it shows (rule
   3). Whatever `to` named, the gateway sends to the owner's current user_id, byte for byte in
   Meta's `recipient`: a number can change hands without the gateway seeing it, and a user id
   cannot. The gateway's own lines (the welcome, the canned line, a code's answer) go to the user
   id too. An owner with no
   user_id (PR 73's binding by number alone) has no address, and a send to it answers
   `403 not_bound`.

   **A `to` naming two owners is refused** (gp-0g2s; the mayor's rule R1, 22:39Z 11/4). Say owner
   A is keyed by its phone number P (a binding PR 73 made; since gp-g02t no new binding is keyed
   by a number, rule 1), and owner B, bound by its user id, shows P now (a recycled number). Then
   `to: P` is both A's conversation and the number B shows. The box may mean either, and a guess
   would hand one owner's message to the other. So the gateway answers `409 {error:
   "ambiguous_recipient", hint: "send to the owner's current id", owner_user_id}`. It sends nothing
   and spends no key. `owner_user_id` is the current user_id of the owner whose `conversation_id`
   is `to`, the owner the box files under it, or null when that owner has none, as a PR 73 row
   never has (gp-w376; the Fable read r1). It is the user_id the gateway knows the owner by now:
   while a notice is still on its way, that may be one Meta has already replaced, and then a
   resend answers as any send to it would. The answer names nothing else: not the number, not the
   other owner, not an id the gateway has already replaced. The same id is the `user_id` of the
   owner's entry in `GET /v1/window`. Do not take it from the newest delivery: right after a number
   change that delivery is the notice itself, which still carries the old id. The pack's adapter
   never sends to a number: it sends to the user id `GET /v1/window` gives for the conversation
   (gp-g02t), so its own sends meet no 409, and it refuses one without a resend. A repeat of a key
   Meta already took still answers its first `message_id`, because it makes no new call. In
   another city, P names only that city's owner, so it is no ambiguity.
8. **Authentication templates.** One-tap, zero-tap and copy-code authentication templates cannot be
   sent to a user_id. Meta refuses them with code 131062, and the gateway answers `502 meta_error`
   with `meta_code` 131062, freeing the key. The one template here (`dynasty_update`, utility) is
   not one of them.

Contract v1, additive only (nothing renamed, nothing removed, no kind added):

| Where | Added |
|---|---|
| `GET /v1/inbox`, each delivery | `user_id`, `username`, `conversation_id`: null when unknown. `conversation_id` is the owner's key: the field a box files a delivery under, the same for every delivery of one owner whichever ids it carries. On a message or joined delivery, `user_id` is the one the message names (a notice's previous user_id), and `wa_id` is the number it names, or, when it names none, the number the owner shows (rule 3; null when it shows none). A status carries the recipient's ids as Meta sent them, and its `username` when Meta sends one (delivered, read). |
| `GET /v1/window`, each window | `user_id` (null when unknown). `conversation_id` is the owner's key. |
| `POST /v1/send` | `to` also takes a user_id (`^[A-Z]{2}\.(ENT\.)?[A-Za-z0-9]{1,128}$`), an owner's `conversation_id`, or a number an owner shows (rule 3). Whatever it names, the send goes to the owner's current user_id, in Meta's `recipient` (rule 7). A malformed one answers 400 `bad_request`; one that is no owner of this city, or one with no user_id, answers 403 `not_bound`; one that names two owners of this city answers 409 `ambiguous_recipient` with a `hint` and `owner_user_id`, the current user_id of the owner `to` is the conversation_id of (gp-0g2s, gp-w376, rule 7). |
| `GET /v1/admin/cities` | `phones_last4` holds the last four digits of the number each owner shows (rule 3), or `"id"` for an owner that shows none. No part of a user_id ever appears. The counters add `notices_without_previous_id` (rule 5). |
| `POST /v1/admin/unbind` (operator side, gp-lv49) | `{id}` under the admin token: unbinds every owner `id` names (its `conversation_id`, its current `user_id`, or the number a PR 73 binding holds), recording every user_id it answered to, and answers `{unbound: <n>}`. It replaces the raw `DELETE` the runbook gave ("Unbind an owner"). A malformed body answers 400 `bad_request`. |

An owner may join and write with a WhatsApp username: the gateway knows them by their user_id.

## Behaviours the box adapter relies on

- **The owner's key is `conversation_id`** (gp-g02t). Every delivery the inbox returns names its
  owner by `conversation_id`: a message, a joined and a status alike, and a row the v1 Worker
  wrote reads its `wa_id` as one. Its `wa_id` is only the number it shows: null for an owner
  known by user id alone, the new number after a number change, the same number for two owners
  after a recycled number. So the box keys every conversation, ack and journal line by
  `conversation_id`, shows the number only, and sends each reply to the user id `GET /v1/window`
  gives for the conversation (nothing at all when the window no longer lists it). The pack's
  adapter does so since gp-g02t (`whatsapp/adapter/src/render.js` `conversationOf`, `outbound.js`
  THE RECIPIENT). An adapter that keys by `wa_id` leaves a
  null-number owner's deliveries unacknowledged (held 7 days, then lost, and counted against the
  5,000 cap meanwhile), splits an owner's conversation at a number change, and puts two owners
  in one conversation after a recycled number. The boxes therefore take that adapter before
  this gateway deploys ("Deploy", before step 1).
- **The hold.** A delivery is held, body and all, until `POST /v1/inbox/ack` names its id, and
  every poll returns it again. The hold has two bounds: the 7-day cron, and the 5,000-held cap per
  city (beyond which Meta gets 503 and retries).
- **The no-op acks.** An ack of an id the cron already deleted, or an id an earlier ack already
  acknowledged, is a 200 that changes nothing.
- **One row per wamid.** Meta's redeliveries, the invite text and its redelivery, and an
  acknowledged wamid redelivered within 8 days each leave exactly one row. A status is one row per
  (wamid, status).
- **A message stays with the city it was sent to** (gp-0g2s). Say an operator unbinds a phone,
  the phone joins another city, and then Meta retries one of its earlier messages. If the first
  city stored the message, the retry is still the first city's row, held or acknowledged. The
  dedup key is `(wamid, status)`, with no city in it, and a media grant follows the city that
  holds the message's wamid. If no city stored it (its first delivery failed), it goes nowhere: the
  unbind recorded the owner's user ids, and a message Meta stamped before the unbind reaches no
  city, the new one included ("Business-scoped user ids", rule 2, and "Unbind an owner"). Either
  way the new city gets no delivery and no access to its media.
- **409 `ambiguous_recipient` on a send** (gp-0g2s). `owner_user_id` is the current user_id of
  the owner `to` names by its conversation_id (gp-w376), null when it has none; `GET /v1/window`
  gives the same id. See "Business-scoped user ids", rule 7. The pack's adapter sends to that
  window's user id for the conversation, never to a number (gp-g02t). It can meet a 409 only when
  its window read came from PR 73's gateway (no user ids: it names the conversation id) and the
  send reached this one, in the minutes of the deploy; it refuses it and does not resend.
- **Meta is answered after the commit.** The gateway answers Meta 200 only after every D1 write
  for the payload has committed. A failed write answers 500 with nothing acknowledged, and Meta
  redelivers.
- **Statuses of the city's own sends.** A status reaches a city only for a wamid one of its sends
  recorded. A status that beats the send's own record is held apart, and the send adopts it into
  its city when it records its wamid.

## Beyond the contract

These rules add to the contract without changing a route or a field. Each has its own test.

- **Stale messages.** A message Meta stamped more than 8 days ago is dropped and counted
  (`stale_messages`). That is longer than any dedup row lives, so it could otherwise be a second
  delivery of something already acknowledged. Meta's own retries stop at 7 days (Meta's webhooks
  page, cited at "Business-scoped user ids", rule 5, "The horizon").
- **What counts as an invite code** (gp-s0eb8). A stranger's text that is six digits and nothing
  else. One space, no-break space or dash may stand between the third and the fourth, because a
  page shows a code in two halves and people copy it as it stands. White space and invisible
  direction marks may stand around it. A longer number, two codes or a code inside a sentence is an
  ordinary text.
- **Invite-code attempts.** A stranger may text such codes 5 times a day, the 24 hours from the
  first. A fifth that does not bind locks codes for the rest of that day: none binds, a live one
  included. A text is decided once, by its wamid. A Meta redelivery of any attempt is not a second
  attempt, however the redeliveries interleave (A, B, A, B, A is two attempts, gp-0g2s), and it
  does not bind what its first delivery did not. The gateway keeps each code text's wamid for 8
  days, as long as Meta may redeliver it. Codes are checked against the time Meta stamped the text,
  so a code texted while live still binds after its expiry when no earlier delivery of it was
  stored. The residual risk is many WhatsApp accounts guessing in parallel: each live code is one
  in a million per guess, and a code lives 24 hours.
- **A code that did not join is answered** (gp-s0eb8), once per wamid, so Meta's redelivery is not
  a second answer. Attempts 1 to 4 hear "That code didn't work. Press Get my code on your page once
  more and send the six digits it shows. A new code replaces the old one, and each lasts a day."
  The fifth hears "That was too many tries from this phone. Codes work again 24 hours after your
  first try. Until then, please ask the person who set this up for you." A code sent while codes are
  locked hears that same line, at most once an hour from the last time it was told
  (`unknown_senders.last_code_wamid` names the text that was). Any other text hears nothing until
  the day is over, the canned line included: it would ask for a code that cannot bind. A code text
  never hears the canned line and never uses up its once in 7 days. A redelivery of a code that did
  join is not answered. The answer is best effort, like the welcome: a send Meta refuses is counted
  (`code_answer_failed`) and not repeated, and one lost between the write and the send is neither.
- **Sends Meta never confirmed.** See `outcome_unknown` above. Only Meta's explicit refusal frees
  a key for a retry.
- **Batches.** A payload is written in D1 batches of at most 400 statements, cut only between
  messages. One message's bind, code, joined row and delivery always commit together. On a later
  batch's failure the earlier batches stand (their texts are still answered), and Meta's
  redelivery writes only the rest.
- **Body limits.** Request bodies are read as a stream and abandoned at the cap: 1.9 MB for
  Meta's webhook, 256 KB for a city's call. That holds whether or not the request declared a
  length.
- **Platform logs.** The Worker's per-request invocation logs are off (`wrangler.toml`): they
  would record the URL, and Meta's handshake carries the verify token in its query string.

## The clients' mode (gp-qet27)

The same gateway, set up once more on a customer's OWN WhatsApp number, where people nobody invited
write first and the customer's assistant answers. One such gateway serves one number and one box, and
has a store and keys of its own. The rules are in `src/clients.ts`.

**The switch** is the var `LINE_MODE`. Not set, or empty: the Dynasty number's mode, as everywhere
else in this file. `clients`: this mode. Any other value, `false` and `0` without quotes too, answers
503 `not_configured` on every route but `/healthz`, so that a slip of the pen never runs a customer's number in the Dynasty number's mode.

In this mode the gateway writes no line of its own (no welcome, no canned line, no answer to a code).
`/v1/invites` is 404, and six digits are a line like any other.

### The door

One row (`door`), with three states: `closed` (at birth, and by the owner's word), `open`, and `held`
(closed by us or by a check; the box cannot open it).

| Route (the box's bearer) | What |
|---|---|
| `GET /v1/door` | `{state, opened_at, changed_at, why, words, dropped, answers_last_day, figures: {lines, day, quiet_days}, joined_at, health, no_training}`. `joined_at` is the second the sign-up was finished, null before it and after the way out. `why` is `never_opened`, `owner` or `let_go`, or what held it; `words` says a hold, or its end, in a sentence for the owner, else null. `health` and `no_training`: "The check and the switch". `dropped` counts the lines not taken since the last close, by delivery: one that Meta sends twice counts twice, and it is no number of people. |
| `POST /v1/door {state?, lines?, day?, quiet_days?}` | `state` is `open` or `closed`; `lines` 1 to 99 (starts at 3); `day` 0 to 99999, or null for no limit (starts at 500); `quiet_days` 1 to 365, or null for never (as at birth; "The office's own lines"). At least one. Answers as GET does. Opening an open door changes nothing. 409 `door_held` when it is held, 403 `other_box` for any box but the first that opened it. |

Whoever holds the box's credential can open the door. The owner's yes is asked and proven on the box.

**A line that comes in** is taken when the door is open and Meta stamped the line after the opening.
Then the person is known from this line on, and it reaches the box as a delivery of kind `message`
(there is no `joined`). Any other line is counted and dropped: its text and the person's name are
written nowhere. The pair of number and user id is noted as for any stranger, for 8 days ("Data,
retention, logs", Marks), and the hour of the line for the quiet days (below). Every opening starts
afresh: who wrote before it has to write again.

A line is text, a picture, voice, a video, a file, a sticker, a place, a contact card, a button's
answer or an order. A reaction, an edit, a deletion and a type Meta marks unsupported are no lines.
With the door open they go to the box from somebody known, but give neither new hours nor new answers,
and from a stranger they are counted as `unrouted_messages`. With the door shut they are dropped and
not counted.

One notice of Meta's is a line all the same, from a stranger alone: `unsupported` with error 131060, a
message Meta does not pass on, often a person's very first. They are known from it on, the box gets
the notice as Meta sent it, and it can be answered. Whether Meta opens its own 24 hours on it is not
known; if not, its 131047 reads `window_closed`. From somebody known it is no line, because Meta also
sends it when the person's device receives a message of the business. The full message is delivered
too when it follows, under the same id or another: the box can get two deliveries with one `id`, the
first of type `unsupported`.

### Whose chat it is

`POST /v1/chats {to, whose, since?}`: `whose` is `office` or `assistant`. `to` is a user id, a
`conversation_id` or a whole number, also of somebody who has not written yet. `since` is the second
the word was given (now when left out, never ahead of now). It answers the mark that stands,
`{whose, since}`: **the newest wins**, whatever order they arrive in, and at the same second the
office's. The mark stays with the person when they change the number, known to the gateway or not, by
the old user id in Meta's notice or, where that is left out, by the old number. A
Brazilian mobile number is the same with and without its ninth digit; every other number has to be
written as Meta writes it.

Two limits, because Meta does not say who the person is:

- Somebody who has not written yet, and whom Meta then shows without a number, is not found by a mark
  made under their number.
- When Meta's notice of a new number leaves out the old user id, the person is somebody new to the
  gateway. The mark that stands at the notice goes with them. One made later under the old chat does
  not. The same holds for a mark made under the old number after any change of number or of user id:
  a number is the person's whom Meta pairs with it today, and after such a change its next holder's.

`keep: true` beside `whose: "office"` is the owner's own word that this person is left alone. The answer
then has `kept: true`. A keep ends when the chat is given back (`whose: "assistant"`), and by nothing else.

`GET /v1/chats` answers `{chats: [{to, ends, kept, since}]}`: every chat that is the office's now, the
oldest mark first, each person once. `to` can be used as it stands in `POST /v1/chats`. `ends` is the
last four digits of the number, or the last four signs of Meta's id when Meta shows no number.

### The office's own lines (gp-wotjw)

The number also lives in the WhatsApp Business app, and Meta reports what somebody does there
(`smb_message_echoes`). Each such line makes the chat the office's, at Meta's hour of the line:
a text, a picture, also an edit or a deletion; with the door open, closed or held; for somebody who has
not written yet too. The rules are in `src/echoes.ts`. No text of it is kept, and the box gets no
delivery: it sees `whose` in `GET /v1/window`.

A line that this gateway sent is not the office's. Meta's page says that it reports the app's lines
alone; should it report one of ours, the id tells. While a send to that person that had begun before the
report is under way, the line decides nothing, because Meta may be faster than the answer that brings
our id. Once the send has ended, the line is ours or counts. Two cases cannot be told apart and count as
the office's: a send whose outcome stays unknown, and one whose id could not be written down.

**Quiet days** is the owner's figure `quiet_days` of the door (1 to 365, or null for never, as at birth).
When neither the client nor the office wrote for so many days of 24 hours, the client's next line gives
the chat back to the assistant, and that line can already be answered. A client who writes sooner starts
the count anew. A chat handed over (`whose: "office"` without `keep`) comes back the same way; a kept one
never does. For this the hour of each client's last line is noted, with the door shut too.

Contacts (`smb_app_state_sync`) and old chats (`history`) that Meta sends from the app are dropped. For
them a notice may be as large as Meta makes one (3 MB), where the Dynasty number's gateway stops at 1.9 MB.
The counters of `GET /v1/admin/cities` say how many notices came: `dropped_contacts`, `dropped_history`,
and beside them `office_lines` (reported lines, one that Meta reports twice counted twice) and
`unreadable_office_lines` (without an id or a person: they marked nothing).

**After migration 0011, never deploy a version from before it on a gateway in this mode.** On the new
`chats` that version answers 500 to every message and can send into chats that are the office's. No
statement that turns the table back is written; one would lose which chats the owner keeps, the quiet
days and the hour of each client's last line. When something is wrong, close the door (that holds in
the older version too) and deploy a newer version.

### Who said stop

A person whose message is only a stop word is not answered again on this number until the owner
allows them. The rules are in `src/stops.ts`, the table is `stops`.

**The words** are English, Portuguese and Spanish: with "please" or "por favor" beside them, with any
signs and accents, or as the last line of several. They are those of the box's own stop list, which
another program of the box keeps. They lie in `../stop-words.json` with lines that are a stop and
lines that are none; both sides run that file (`test/stops.test.ts` here, `../tests/test_stop_words.py`
against the other program). They count in a text, in the words under a picture, a video or a file, in a
tapped button and in an edited message, **whatever the state of the door**: while it is shut the line
is dropped as any other, and the stop stays.

**One list with the box's own.** The box keeps a file for each number that said stop, named by a hash
of the number. The same hash is the `key` here, so the box can hold the two lists together without
knowing a number. Meta may leave a number out, so a person has a row for the number and one for each
of Meta's user ids they were seen with, and all of them say the same. A change of number that Meta
reports takes the stop along; the old number stays on the list too, for whoever has it now. Where a
number and an id turn out to be one person, a stop that holds under one of them holds under both, also
when the other was allowed later: that "allow" may have been meant for whoever had the number before.
`since` then rises to its minute.

| Route (the box's bearer) | What |
|---|---|
| `GET /v1/stops` | `{stops: [{key, ends, stopped, since, off, by}]}`, one row a person, the oldest first. `ends` is the last four digits. `since`: when they said stop. `off`: the minute of the owner's last "allow", or 0. `by`: `person` or `box`. Who was allowed stays in the list with `stopped: false`. Where Meta never showed a number, `key` is Meta's user id and `ends` its last four signs; the box's own list has no file for it, and it goes back as `to`, not as `key`. |
| `POST /v1/stops {to, stop: true, since?}` | Puts a person on the list; `to` as for `/v1/chats`. `since` is now when left out. |
| `POST /v1/stops {key, ends, stop: true, since?}` | The same by a file of the box's own list. |
| `POST /v1/stops {to or key, stop: false, since}` | The owner's "allow". `since` is the minute of the owner's own line and has to be there. The gateway cannot see that line: the box proves it. |

Each change answers the person's row as it stands after it. **The newest word wins**, in whatever order
they arrive, and at the same second the stop: `stopped` is `since >= off`. So the box may say
everything again at any time, a stop with the `since` it had the first time: without one it is a new
stop, and counts from now. An "allow" from before the stop changes nothing that counts; one for
somebody who never said stop is kept (`since: 0`) but is not in the list. 400, 403 `other_box` and 404
are as for the door.

The lines of somebody on the list still reach the box while the door is open; what is refused is every
send to them and `POST /v1/read`. A stop word in a message that Meta withholds (error 131060) is heard
only when the full message follows.

### The check and the switch

`src/health.ts` (gp-tbnkv). The gateway of a customer's number runs its one timed job every 15 minutes:

```toml
[triggers]
crons = ["2,17,32,47 * * * *"]
```

Every run checks the line; the run between 04:15 and 04:30 UTC also does the daily cleaning. Nothing is
checked before the sign-up is done or after its key is wiped. The check asks Meta, with the customer's
key, for the sign-up's own look (our app's subscription, the account's address, the number's) and for
the number's `quality_rating`, `health_status`, `is_on_biz_app` and `platform_type`.

A fault holds the door. Only an answer that says so is one, or two hours without any. Each sign counts by
itself: a `RED` or a cut-off holds also when Meta leaves the rest of the answer out, and a `RED` holds at
once beside an address that is being set again or a first cut-off. Only what a cut-off brings with it (the
number called blocked, its address lost) waits with the cut-off for the next check.

| `why` | When |
|---|---|
| `override_lost` | Meta does not send here: the number's address is not this gateway's, or our app is not subscribed. First the gateway tries to set it again, once in 24 hours and never on a door that is held for a fault or by us. The next check holds the door when that did not help; so does one that finds the address lost again within the 24 hours. The account's address is set again in the same way and is no fault: Meta asks for it only when the number has none. |
| `key_refused` | Meta answers 401, or one of the codes 0, 3, 10, 33, 190, 200 to 299, 803, 131005, 133010. |
| `cut_off` | `is_on_biz_app` is false, or `platform_type` is another than `CLOUD_API`: Meta took the number off the app or off the platform, while the key, the subscription and the addresses may all stand. An answer without these fields says nothing. The second check in a row that finds it holds the door: after a change of phone Meta mostly brings the number back by itself within minutes. |
| `mark_low` | `quality_rating` is `RED`. `YELLOW` is no fault. A missing mark, or one that is none of `GREEN`, `YELLOW` and `RED`, changes nothing. |
| `account_blocked` | Codes 368 and 131031, or `health_status` says `BLOCKED` on sending for the number, its account, its business or our app. An account that is blocked for want of a card alone (code 141006) is no fault: the box is told `card_missing`. |
| `no_answer` | Two hours of checks that Meta left without a full answer (one whose `health_status` has no list, an empty one, or an entry without `AVAILABLE`, `LIMITED` or `BLOCKED` on sending is not full), or that the gateway could not ask, because the sealed key does not open. This holds an open door only, and ends by itself: at the first check that Meta answers in full and that finds nothing, the door is open as before. "Close the door" by its owner works meanwhile, and then it stays closed; opened before Meta answers, it is held again at the next check. |
| `us` | Our own stop. It takes the place of any other reason, and the check never undoes it. It is also the first step of the way out (gp-2drmu), which asks for a held door. |

The first reason stands until we let go; the check changes only `no_answer`. After that the door is
`closed` with `why` = `let_go`, and its box may open it. Letting go of a door held for `mark_low` accepts
that `RED`: the door is held for it again only after Meta has given `GREEN` or `YELLOW` in between. A line
that is signed up again after the way out is still held by our stop: we let go, and its owner opens the door.

| Route (the operator's bearer) | What |
|---|---|
| `GET /v1/admin/line` | `{door: {state, why, changed_at}, health, no_training, commit, key, waba_id, joined_at, overrides, subscribed}`. `commit` is the var `LINE_COMMIT`, the commit this gateway runs (null when it is not set): after a deploy the version before may still answer for some seconds. The last five are the sign-up's. |
| `POST /v1/admin/line {no_training}` | Keeps the day (`YYYY-MM-DD`) on which we last saw that the AI account of the line's box does not train on what it reads. The box reads it in `GET /v1/door` and cannot set it. Answers as the GET does. |
| `POST /v1/admin/door {state}` | `held` stops the line at once, from any state. `closed` lets go of a held door and changes nothing on another. Answers as the GET does. |

`health` is `{checked_at, fault, mark, card_missing, last_notice_at}`: the last check that Meta answered in full, what the
last check found (null: nothing; after one without an answer, what stood before it), the last mark
Meta gave (`GREEN`, `YELLOW`, `RED`, null: none yet), whether a card is missing, and when a notice of Meta's last
reached this gateway: a message, a report on one of our own sends, or a notice for another number of the
same account. (Meta sends its notices about the account itself elsewhere.) A `checked_at` older than an
hour on a signed-up line says that the check does not run, or gets no answer. Hours without a notice hold
nothing: only the box knows what is usual on its line.

There is no alarm to us. The box reads `GET /v1/door` and its assistant tells the owner. The log has
`door_held` with the reason, `door_resumed`, `door_let_go`, `override_reset` (`stands`: what
the sign-up read back), `no_training_marked`, `line_look_broke`, and `line_check` for each run.

### What holds back a send

One SQL expression holds the rules, in this order. It is asked before the send and again inside the
statement that claims it, so neither a change in between nor a second send at the same moment slips
past. The answer is `{error, words}`, and `words` can be shown as they stand.

| Status | Code | When |
|---|---|---|
| 422 | `no_template` | A template, always. |
| 403 | `not_bound` | Nobody by that name has written while the door was open. |
| 422 | `door_closed` (with `state`) | The door is closed or held. |
| 422 | `no_line` | Their last line is from before the present opening. |
| 422 | `stopped` | They said stop, and the owner has not allowed them since. |
| 422 | `office_chat` | The chat is the office's. |
| 422 | `window_closed` | The 24 hours less two minutes after their last line are over ("The window"), or Meta's own 131047 (without `words`). |
| 422 | `lines_spent` (with `figure`) | So many sends of ours stand after their last line. |
| 422 | `day_spent` (with `figure`, `free_at`) | So many sends went out in the last 24 hours, to all people together. |

A text, a file and a reaction each count as one send. One that Meta refused does not count; one whose
outcome is unknown does. A repeated `idempotency_key` gets its first answer whatever the rules say now.

`POST /v1/read` needs `to` beside `message_id` and is held back by the rules on who may be answered
(`not_bound`, `door_closed`, `no_line`, `stopped`, `office_chat`): it shows "typing" and takes the chat's
unread mark away. A message of another person's chat is 404 `not_found`, until the box has acknowledged
it: after that no row says whose it was.

`GET /v1/window` lists only the people whose last line is less than 24 hours old, each with `whose` and
with `refused`: null, or the code a send would get now. `office_lines` counts the lines the office typed to
them in the last 24 hours, and `office_last` is the second the chat last became the office's (a line of
theirs, a chat handed over or kept), null when it never did.

### The sign-up (gp-2drmu)

How the number gets here (`src/signup.ts`). The owner opens a link with a ticket, signs in at Meta's
window, and the page hands Meta's code to this gateway. The gateway trades the code for the
customer's key, seals it into its own store, asks Meta whether the number is that customer's and
lives in the Business app, subscribes our app to the account, sets the account's and the number's
address to itself, and reads all of it back.

**The settings of such a gateway:** the vars `LINE_MODE`, `META_APP_ID` (our app's id) and `PUBLIC_URL`
(its own address, without a path), and the secrets `META_APP_SECRET`, `META_VERIFY_TOKEN`,
`ADMIN_TOKEN` and `WRAP_KEY` (32 random bytes in base64url, for this gateway alone).
`META_ACCESS_TOKEN` and `META_PHONE_NUMBER_ID` are not read in this mode: the key and the number come
from the sign-up. Before it, `/healthz`, Meta's check, the box's enrollment and the admin's routes
answer. A notice of Meta's gets 503 until Meta has said that the number is the customer's, and a send
until the sign-up is done.

| Route | Who | What |
|---|---|---|
| `POST /v1/admin/signup-tickets {name}` | the admin key | `{ticket, expires_at, name}`: 32 random bytes in base64url, good for 3 days. `name` is the business the link is for: one line, 1 to 80 characters, no space at either end, else 400. An older ticket that was not used ends. 409 `signed_up` while a key is held. 503 `not_configured` when a setting above is missing. |
| `GET /v1/signup` | the ticket as bearer | `{state, name}`: `open`, `working`, `done` or `ended`. The name, so that the page can say whose link it is, stands beside every state but `ended`. |
| `POST /v1/signup {code, phone_number_id, account_ids}` | the ticket as bearer | the same, and `error: "code"` beside `open` when Meta did not take the code. One to five account ids. 502 `meta_error` when Meta gave no answer: the same body may come again. |

- **The ticket** is used up by the first code Meta takes. The store has its SHA-256 alone. Too old,
  replaced and unknown get one answer, `ended`.
- **Once the key is sealed** the state is `working`, and the gateway finishes by itself: with each
  question of the page and with each run of the timed job. A second code trades nothing.
- **The ids come from a browser**, so they are a hint. When Meta says that the number is under none
  of the accounts, or is not in the Business app, the gateway asks again for ten minutes. Then it
  wipes the key, and the ticket is `open` again with `error: "number"`. No address is set before Meta
  has said yes. A key that Meta does not take ends the same way.
- **After that yes the key stays**, whatever Meta refuses, because something of ours may stand there.
  The state stays `working`, and the log says `signup_waits` with Meta's code: ours to mend, or to
  take the way out.
- **The browser** may call these two from `https://dynasty.computer` alone; every answer of theirs
  names that origin.
- **The key** is sealed with AES-256-GCM. The sealed form in the store is its only copy: no route
  gives it out, and it stands in no log line, no answer and no error. If `WRAP_KEY` is lost, the line
  goes the way out and the owner signs up again.
- **No tracing.** Meta takes the code and our app's secret in the address of the call that trades them,
  and its page shows no other form. So a gateway of this mode runs without tracing, which would write
  that address down (`wrangler.toml` turns none on).
- **One line for each account at Meta.** The account's address and our subscription belong to the
  whole account, so two gateways on two numbers of one account would take them from each other.

### The way out (gp-2drmu)

First our stop: `POST /v1/admin/door {"state": "held"}` ("The check and the switch"). Then
`POST /v1/admin/leave {step}` with the admin key, one step at a time and in this order. It asks for a
`held` door (409 `not_held`) and for the steps before it (409 `out_of_order`). Without `META_APP_ID` it
answers 503 `not_configured` and does nothing: it could not tell whether our app is still there.

| Step | What |
|---|---|
| `overrides` | The number's address and the account's are taken away at Meta and read back. One that points elsewhere stays. |
| `subscription` | Our app is unsubscribed from the whole account, and that is read back. With the subscription goes the account's address, wherever it points. |
| `key` | The sealed key is wiped, and with it the ids of the account and the number. |

It answers `{step, result}`:

- `gone`: nothing of this gateway's is there, also when it was away before. `none`: the line never had a sign-up.
- `key_refused` or `refused`, with `meta_status` and `meta_code`: Meta no longer takes the key, or
  refuses the act. `key_unreadable`: this gateway cannot open the key (another `WRAP_KEY`), so Meta was
  not asked. In all three the next step may run. The same step said again asks Meta again while the key
  is here; after that it repeats this answer.
- 502 `meta_error`: no answer, a fault of Meta's or too many calls. Nothing is marked; say the step
  again. 409 `busy`: the gateway is asking Meta something right now, for two minutes at most.

The stop stays after the leaving, and after a new sign-up on the same gateway too: let go of it with
`{"state": "closed"}`, and then the owner opens the door.

The store's own history can still hold the sealed key for some time after the wipe. Without
`WRAP_KEY` it cannot be opened, so removing the gateway itself is part of a leaving.

### Forgotten after 90 days (gp-2drmu)

The daily run deletes a person 90 days after the last line in their chat, theirs or the office's, with
the door open, shut or held: their row, their numbers and whose chat it was, a hundred people at a time
(`src/forget.ts`). An owner's word is no line. Of somebody who never wrote while the door was open the
marks go by the same count, and by the owner's last word where nobody ever wrote a line.

A stop stays. So does the owner's word to keep somebody from the assistant, with their number and
Meta's id and nothing else of them, until the owner gives the chat back; the next daily run then deletes
the word that was taken back. Who writes again is a new person.

## Develop and test

Use the city's pnpm by its absolute path (it pins Node 24). Run these from `whatsapp/gateway/`:

```sh
PNPM=/Users/example-user/city/.gc/shims/toolchain/pnpm
$PNPM install
$PNPM test            # vitest run: workerd + D1 + a fake Graph API; nothing reaches the network
$PNPM typecheck       # tsc --noEmit
$PNPM exec wrangler deploy --dry-run --outdir dist   # builds the bundle; needs no login
```

No dependency runs an install script (`pnpm-workspace.yaml`, `allowBuilds`). esbuild and workerd
ship their binaries as optional dependencies.

## Deploy (the mayor's hand)

This section is about the Dynasty number's gateway. The gateway of a customer's
own number is made, rolled and removed by [`ops/wa-line.py`](../ops/INSTALL.md)
alone, which never touches this one.

**Replay attribution update:** apply `0005_send_attempt.sql` after the earlier migrations
and before deploying this gateway. It adds one nullable column; existing send records and
older gateway code remain valid. Deploy the gateway before the updated adapter to enable
accepted-attempt recovery at the retention boundary. Rollback may leave the nullable column
in place. The deployment commands below are operator steps, not actions taken by tests.

**Files-out upgrade (gp-755k), after merge, on the already-live gateway:**

1. In the Houmanoids deploy checkout, enter `whatsapp/gateway/` and run
   `$PNPM install --frozen-lockfile` using the supported Node/pnpm toolchain.
   Record the currently deployed Worker version and each city's pack pin
   for rollback. Run `$PNPM exec wrangler d1 migrations
   list whatsapp-gateway --remote`; confirm 0001–0003 are applied and
   `0004_uploads.sql` is pending. Run `$PNPM exec wrangler d1 migrations apply
   whatsapp-gateway --remote`, then list again and confirm 0004 applied.
   The migration adds only `uploads`, metadata and claims with no media
   bytes. The old Worker ignores it during this deploy gap; all old routes
   continue to work. Apply 0004 **before deploying the new gateway**:
   reversing that order makes upload/media-send requests fail and the daily
   cron throw before it can run any retention cleanup, because `uploads`
   does not exist yet.
2. From that same directory, run `$PNPM exec wrangler deploy`. Check the
   existing text door first: inside the owner's window, send one requested
   text with `gc whatsapp publish --to <conversation_id> --text "Deploy check"`
   and confirm its receipt and message id. Before each city's pin roll,
   choose its allowed outbound directories and set `WHATSAPP_OUTBOUND_ROOTS`
   in that city's adapter env (absolute directories separated by the host's
   path delimiter). The default includes the city directory and inbound
   media store; explicitly choose narrower roots where appropriate.
   Then roll the pack pin and restart the whatsapp adapter per city,
   through the mayor's normal city procedure.
   Before this deploy an upgraded adapter's file upload receives 404 and
   sends nothing. Text and inbound flows are unchanged.
3. On citadel, with the founder's phone inside its window, send one requested
   image and one PDF using `gc whatsapp publish --to <conversation_id> --file
   <allowed-path> --caption "Requested live proof"`. Record both printed
   idempotency keys and message ids, confirm receipt on the phone and the
   name/bytes/SHA256 in the transcript. Repeating each key must return its
   first message id with no duplicate on the phone. This live proof, the
   deploy and city pin rolls are the mayor's work; lane tests use fakes only.
4. If the checks fail, stop file publishes and restore each affected city's
   previous pack pin and adapter env, then restart its adapter. Then the Worker,
   from `whatsapp/gateway/`. First `$PNPM exec wrangler versions list`: when a
   "Secret Change" is newer than the recorded version, or that version is not on
   the list, it may have an old Meta token that is dead, and a rollback would
   silence the number. Then run no rollback: deploy the older commit with
   `$PNPM exec wrangler deploy` ([`ops/wa-token.md`](../ops/wa-token.md) says why).
   Only when the list shows the version and no such change after it, run
   `$PNPM exec wrangler rollback <previous-version-id>`
   using the recorded Worker version. Repeat the text check. Leave 0004
   and its upload rows in place: the previous Worker ignores the additive
   table. Preserve adapter journals and retry keys for recovery when files
   out is restored; do not resend an uncertain file under a fresh key.

The original initial-setup/deploy runbook follows.

Everything below happens in the **Houmanoids** Cloudflare account, which holds `dynasty.computer`.
Never a hosting partner's account or its domain.

**Before step 1: the boxes' adapter** (gp-g02t). Every box that runs the whatsapp pack must run
its adapter at this change's pack pin, or later, before step 3. That adapter keys every owner by
`conversation_id` ("Behaviours the box adapter relies on"). It still reads PR 73's inbox, whose
deliveries have no `conversation_id` field (it keys those by `wa_id`), so the boxes can take it
while PR 73's gateway serves. An older adapter refuses this gateway's deliveries that show no
number and splits or mixes conversations by the number. Check each box's pack pin names a commit
that holds `conversationOf` in `whatsapp/adapter/src/render.js`. The order is the boxes' adapter,
then the migrations (step 3), then the deploy (step 4).

1. **Log in and check the account.**

   ```sh
   cd whatsapp/gateway && $PNPM install
   $PNPM exec wrangler login
   $PNPM exec wrangler whoami
   ```

   `whoami` must name the Houmanoids account.
2. **Create the D1.**

   ```sh
   $PNPM exec wrangler d1 create whatsapp-gateway
   ```

   Copy the `database_id` it prints into the `[[d1_databases]]` block of `wrangler.toml`, in the
   deploy checkout only (`database_id = "<id>"` under `migrations_dir`). Never commit it.
3. **Apply the schema.**

   ```sh
   $PNPM exec wrangler d1 migrations apply whatsapp-gateway --remote
   ```

   **A migration that has run on any gateway is never changed: a correction is a new one behind it.**
   On a gateway that is already deployed, the same command applies only the migrations it has not
   yet seen, by their names, so it would miss the change. 0002 (business-scoped user ids) keeps
   every bound owner, and that owner's wa_id becomes its conversation id. Run the deploy (step 4)
   right after it. Between the two commands, the Worker still running behaves like this:
   - **It serves** bound owners' messages, sends, statuses and the window.
   - **It answers 500 to** a payload that holds a stranger's text or an invite text, because that
     code knows neither the new key nor `sender_key`. The owners' messages in the same payload
     wait with it, and Meta redelivers the whole payload once the new code is live.
   - **It leaves two traces, both handled:**
     - Its rows carry no `conversation_id`, and the new inbox reads their `wa_id` as one.
     - Its acks leave the backfilled `conversation_id` on a body-less row, and the daily cron
       clears it.

   (`assets/pr-evidence/gp-ac0u/deploy-gap.txt` runs the old code on the new schema.)

   0003 (Meta's retries, gp-0g2s; re-cut in place by gp-lv49) rebuilds the deliveries dedup key
   as `(wamid, status)`. It adds `phones.bound_stamp` and four tables (`links`, `unbinds`, `marks`,
   `code_attempt_wamids`) that the old code never reads. It adds nothing to the gap above:
   `assets/pr-evidence/gp-lv49/deploy-gap.txt` runs the deployed code (PR 73) on 0001, 0002 and
   0003 as re-cut. The rebuild fails only where two cities already hold one wamid. Only the
   misroute 0003 fixes could have written such a pair, and the deployed D1 holds no deliveries.
   0003 was edited in place because no remote D1 has applied it: main had only 0001. Confirm that
   before step 3 with `$PNPM exec wrangler d1 migrations list whatsapp-gateway --remote`, which
   must list 0002 and 0003 as not yet applied. **If it lists 0003 as applied, stop.** That D1 ran
   the parked text of 0003: wrangler skips this 0003 by its name, so `links`, `unbinds` and
   `marks` never exist and this code answers 500 to every message payload, and the new text cannot
   be run by hand either (its first statement fails: the index `deliveries_wamid_once` already
   exists). That D1 needs a new migration, written for it, before this deploy.

   0003 also carries each stranger's last counted code text (`unknown_senders.last_code_wamid`)
   into `code_attempt_wamids` (gp-w376). A code text the old code counted, and Meta redelivers
   after the deploy, is then no new attempt. No attempt is counted in the gap, because the old
   code's stranger path answers 500 (above). The order is always migrations, then the deploy, in
   one sitting.

4. **Deploy.**

   ```sh
   $PNPM exec wrangler deploy
   ```

   The `routes` entry (`custom_domain = true`) creates `whatsapp.dynasty.computer` with its
   certificate. Until the secrets are set, the gateway answers 503 `not_configured` to Meta and
   401 on every admin route. That is safe to leave live.
5. **Set the five secrets**, one prompt each, values from Afik's Meta setup below:

   ```sh
   $PNPM exec wrangler secret put META_ACCESS_TOKEN
   $PNPM exec wrangler secret put META_APP_SECRET
   $PNPM exec wrangler secret put META_VERIFY_TOKEN
   $PNPM exec wrangler secret put META_PHONE_NUMBER_ID
   $PNPM exec wrangler secret put ADMIN_TOKEN
   ```

   `META_VERIFY_TOKEN` and `ADMIN_TOKEN` are ours to generate (`openssl rand -base64 32`). The
   verify token goes to Afik for the webhook form. The admin token stays with the mayor.

   This is the first setting. A gateway that serves customers gets another
   `META_ACCESS_TOKEN` through [`ops/wa-token.py`](../ops/wa-token.md) alone: it checks the new
   token first and ends the old one last. Never press "Revoke tokens" at Meta: that ends every
   token of the system user, the live one with it.
6. **Check.**

   ```sh
   curl -s https://whatsapp.dynasty.computer/healthz
   ```

   A new empty gateway reports `ok: true`, `pending_total: 0`,
   `last_webhook_at: null`, zero for all four late-arrival fields, `own_lines_refused: 0` and
   null for `last_refused_code` and `last_refused_at`.
7. **Re-invite the owners PR 73 bound by number alone** (the design note's question 1, answer
   (a); gp-lv49). Such an owner holds no user id, so from this deploy on nothing reaches it and
   nothing can be sent to it. Its own messages, which carry its user id, are a stranger's: they
   hear the canned line. List them:

   ```sh
   $PNPM exec wrangler d1 execute whatsapp-gateway --remote \
     --command "SELECT conversation_id, city_id FROM phones WHERE user_id IS NULL"
   ```

   Unbind each by its `conversation_id` with `POST /v1/admin/unbind` (Operator runbook), then ask
   its city for a new invite code (`gc whatsapp invite`) and give it to the owner. The owner's
   code text binds it again, by its user id, and the new binding is keyed by that user id (rule
   1): the box files it in a new conversation (`whatsapp/<user id>`), and the old one, keyed by
   the number, keeps its history. The Fable reads of 11/5 found none; recount at the deploy.

The test-number to production-number switch is one `wrangler secret put META_PHONE_NUMBER_ID`.
Every box's gc account id is the stable alias `dynasty`, so no conversation identity changes.

## Meta setup (Afik's hand)

1. In the Houmanoids business portfolio, create a Meta app with the **WhatsApp** product.
2. Add the business number. Meta's free test number reaches five phones and is enough for the
   first week. Set the display name **Dynasty** and a plain photo.
3. Create a **system user** with a **permanent token** carrying `whatsapp_business_messaging`,
   `whatsapp_business_management` and `business_management`. This is `META_ACCESS_TOKEN`.
4. Copy the **app secret** (App settings, Basic). This is `META_APP_SECRET`.
5. Copy the **phone number id** from WhatsApp, API Setup. This is `META_PHONE_NUMBER_ID`. It is
   not the phone number.
6. Under WhatsApp, Configuration, set the webhook:
   - Callback URL: `https://whatsapp.dynasty.computer/meta/webhook`.
   - Verify token: the `META_VERIFY_TOKEN` value the mayor generated.

   Meta then calls the handshake, which must succeed. Subscribe to the **messages** field.
7. Submit the one template (next section).

## The one template

| Field | Value |
|---|---|
| Category | **utility** |
| Name | `dynasty_update` |
| Language | `en_US` |
| Body | `Your city has an update: {{1}}` |
| Language | `pt_BR` |
| Body | `Sua cidade tem uma novidade: {{1}}` |
| Sample for `{{1}}` | `The shipment cleared customs this morning.` |

A city sends it with:

```json
{
  "type": "template",
  "template": {
    "name": "dynasty_update",
    "language": "en_US",
    "params": ["..."]
  }
}
```

It is the only send the gateway allows outside the window, and it never opens or extends the
window. Meta reviews templates within 24 hours and can re-categorize one. If Meta reads
`dynasty_update` as marketing, its price changes; the route does not.

## Operator runbook

Admin calls carry `Authorization: Bearer $ADMIN_TOKEN`.

- **Mint an enrollment code** for a city (one per city, valid 72 hours):

  ```sh
  curl -s -X POST https://whatsapp.dynasty.computer/v1/admin/enroll-codes \
    -H "Authorization: Bearer $ADMIN_TOKEN" -H 'content-type: application/json' \
    -d '{"city_name":"Example City"}'
  ```

  It answers `{"code":"XXXX-XXXX-XXXX-XXXX","expires_at":...}`. The box runs
  `gc whatsapp enroll <code>`. `city_name` is the name owners see in the welcome line.
- **Read the cities.**

  ```sh
  curl -s https://whatsapp.dynasty.computer/v1/admin/cities -H "Authorization: Bearer $ADMIN_TOKEN"
  ```

  Each city carries its owner count (`phones`), the last four digits of the number each owner
  shows ("Business-scoped user ids", rule 3; `id` for an owner that shows none), its held
  deliveries and its live credentials. The gateway's counters follow: dropped_wrong_number,
  orphaned_statuses, stale_messages, welcome_failed, canned_failed, code_answer_failed (the
  gateway's own lines that Meta did not take, refused or without an answer), unrouted_messages (a message
  that reached no city and is no stranger's: one naming no user id, a known id's message no span
  held, a notice no binding answers to) and notices_without_previous_id (a number change Meta sent
  without the old id: that owner needs a new invite). The webhook log line counts unrouted
  messages per payload (`unrouted`). Both count deliveries: a message Meta delivers twice counts
  twice, and a payload that answered 500 writes no log line. No phone number and no user_id
  appears in clear.
- **Revoke a city's credential** (the box gets 401 on its next call):

  ```sh
  $PNPM exec wrangler d1 execute whatsapp-gateway --remote \
    --command "UPDATE credentials SET revoked_at = unixepoch() WHERE city_id = '<city id>'"
  ```

- **Re-key a rebuilt box.** Mint an enrollment code and let the box enroll, which mints a new
  city. Then move everything the old city owns to it in one `wrangler d1 execute --remote
  --command`. That includes its held deliveries, which are what a rebuilt box needs most:

  ```sql
  UPDATE phones SET city_id = '<new>' WHERE city_id = '<old>';
  UPDATE deliveries SET city_id = '<new>' WHERE city_id = '<old>';
  UPDATE media SET city_id = '<new>' WHERE city_id = '<old>';
  UPDATE uploads SET city_id = '<new>' WHERE city_id = '<old>';
  UPDATE sends SET city_id = '<new>' WHERE city_id = '<old>';
  DELETE FROM invite_codes WHERE city_id = '<old>' AND used_at IS NULL;
  UPDATE credentials SET revoked_at = unixepoch() WHERE city_id = '<old>' AND revoked_at IS NULL
  ```

  On a clients' line one statement more goes with them, or the new box gets 403 `other_box`:
  `UPDATE door SET city_id = '<new>' WHERE city_id = '<old>';`

  The new city is fresh, so no row collides. The box re-reads every held delivery from
  `after=0`. Moving upload grants and claims keeps a restored outbound journal's
  pending file handles and idempotency keys usable under the new credential.
- **Unbind an owner** (so it can join another city by a new invite code), by any id it is known
  by: its `conversation_id`, its current `user_id`, or the number a PR 73 binding holds:

  ```sh
  curl -s -X POST https://whatsapp.dynasty.computer/v1/admin/unbind \
    -H "Authorization: Bearer $ADMIN_TOKEN" -H 'content-type: application/json' \
    -d '{"id":"<id>"}'
  ```

  It answers `{"unbound":<n>}`, 0 when no owner has that id. Never unbind with a raw
  `DELETE FROM phones`. The route deletes the binding and, in the same write, records for 8 days
  every user id the owner answered to: its current one, and each one a number change linked to it
  (`unbinds`). That record is what keeps the owner's earlier messages out of its next city (the
  design note's T8). It covers every id a number change links to a recorded one, in either
  direction, whenever that notice lands, after the unbind included.

  No unbinding is needed for a recycled number. When Meta names that phone beside a different
  user_id, the new person is a stranger who joins by an invite code under their user_id, and the
  old owner's city still reaches the old owner at its user id.

  After an unbind, nothing the owner sent before it reaches any city, the next one included. A
  message the first city stored stays that city's row. One it never stored goes nowhere: Meta
  stamped it at or before the unbind, under an id the unbind recorded, so it reaches no city and
  binds nothing, even when its text is another city's live invite code. It is counted as
  `unrouted_messages`. What the owner writes after the unbind is a stranger's until it joins a city
  by a new code, which it can do at once. The cron deletes the record after 8 days, when no such
  message can arrive. The record compares Meta's stamp of a message with the gateway's clock at
  the unbind, so an owner's code text sent in the same second as its unbind binds nothing; the
  owner sends it again.

## Data, retention, logs

- **On a clients' line** a person's row keeps the `conversation_id`, the user id and the times, and no
  name. It and the rows in `chats` (whose chat it is, and the hour of the client's last line, also of
  somebody who wrote to a closed door) go 90 days after the last line in the chat ("Forgotten after 90
  days"). A line the office typed keeps Meta's id for a day; then the daily cron leaves its hour alone.
  Whom a stop or an "allow" was about stays for good, and needs no other table: a hash of the number,
  its last four digits, Meta's user id, the times and who said it. No name, no text, no whole number.
  The customer's key is there sealed until the way out wipes it.
- **Bodies.** A delivery's body is deleted on the city's ack, or by the daily cron 7 days after
  receipt, and its wa_id, user_id, username, conversation_id and profile name go with it. The
  body-less row keeps its timing fields and deduplication data until the existing
  eight-day cleanup. The daily cron also clears any id left on a body-less row.
- **Sends** keep the owner's `conversation_id` with their idempotency key for 30 days (statuses
  reach the city under it), even after the owner is unbound.
- **Uploads.** The `uploads` table keeps each file's name in clear, its type,
  size, declared SHA-256, city, handles and idempotency state for 30 days.
  The daily cron purges expired rows. It stores no file bytes.
- **Media.** Media ids are kept 7 days (Meta's lifetime for a webhook media id). No media bytes
  are ever stored: `GET /v1/media/<id>` streams Meta's bytes through.
- **Strangers.** An unknown sender's row (last canned reply, code attempts) is pruned after 7 days.
  The wamid of each counted code text is kept for 8 days, with no id beside it.
- **Number changes and unbinds.** A number change's link (the old user id, the new one, Meta's
  stamp) is kept 8 days from that stamp (`links`). An unbind's record (each user id the owner
  answered to, and the time) is kept 8 days from the unbind (`unbinds`). The cron deletes both at
  the end of that time. Before a link goes, the cron writes the unbind floor of its ids (the last
  unbind of any id linked to them) on both, so a late notice's reach outlives its link for as
  long as the unbind's own record lives. An owner row keeps Meta's stamp of its invite text (`bound_stamp`) until an
  operator unbinds it.
- **Marks.** Each phone number's newest pairing with a user id, and Meta's stamp of it (`marks`).
  A mark naming an owner's current user id is the number that owner shows, kept while it does. Any
  other mark (a stranger's number, an unbound owner's, one a notice cleared) is deleted 8 days
  after its stamp. A stranger's number beside its user id is kept nowhere else. On a clients' line a
  mark also stays while the office has the chat of its user id and the owner has not given it back, so
  that the owner can name that person by the number.
- **Orphan statuses** (a status no send has recorded) are pruned after one day. The gateway's own
  lines leave theirs there.
- **The gateway's own lines** (`own_lines`: Meta's id of the line, when it was tried, when and with which
  code Meta refused it, and for a canned line the stranger's user id) are pruned 8 days after the try.
  No text and no number.
- **Codes and keys.** Spent and expired invite codes are pruned 7 days after expiry, enrollment
  codes 30 days after, and send idempotency keys after 30 days.
- **Owners** (the phones table: the `conversation_id`, which is the owner's user id at the bind or,
  for a PR 73 binding, its number; the user id; the last username and profile name Meta showed;
  and for a PR 73 binding its number in `wa_id`) are kept until an operator unbinds them. A
  username the owner later drops stays until then.
- **Logs** carry fixed event names and counts only. No log line ever carries a body, a phone
  number, a user_id, a username, a profile name, a code, a token, a secret or an error's message.
  Three tests check every line against those values:
  - "no log line carries a phone number, a message body, a token or a secret" drives the
    gateway's logging paths: a bind, a message, a stranger, a wrong code (its answer refused by
    Meta, with the phone and the code in Meta's error text), sends refused by Meta (with a phone in
    Meta's error text), by `not_bound` and by `window_closed`, an `outcome_unknown` send, a bad
    signature and a failed D1 write.
  - "the Worker entry's own console lines" drives `src/index.ts` itself: a webhook, a refused
    handshake and the cron.
  - "no log line carries a user_id, a username or a phone on the BSUID paths"
    (`test/bsuid.test.ts`) covers the user_id paths. It drives a bind and a message by user_id with
    a username, a stranger by user_id, sends to a user_id (Meta's 131062 refusal quoting the id, an
    `outcome_unknown`, `not_bound`, a malformed id and `window_closed`), a status and a number
    change.
