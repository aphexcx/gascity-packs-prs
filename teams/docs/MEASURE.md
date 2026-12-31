# What gchat's adapter does with a key holder (measured before the teams build)

Read at `9aed2533f0a533e8292412120639ef7d9e83c82a`. Every path is under
`gchat/`. This is the shape the teams adapter copies for its token client;
nothing here was run against Google.

## At start

1. `adapter/run.sh:4-10` picks the secrets file: `GC_GCHAT_ADAPTER_ENV`, else
   `$GC_SERVICE_SECRETS_DIR/env`, else a file under `$HOME/.config`.
2. `adapter/run.sh:12-15`: a missing file prints `Missing secrets file: <path>;
   required keys: ...`, naming every required key, including
   `GCHAT_KEYHOLDER_SOCKET` for `GCHAT_TOKEN_SOURCE=keyholder`, and exits 1.
3. `adapter/run.sh:31` sources the file through `commands/runtime.sh:6-31`,
   which keeps a fixed list of endpoint overrides from the process and takes
   the rest from the file.
4. `adapter/run.sh:39-42` execs a `gc-gchat-adapter` found on `PATH` (or
   named by `GC_GCHAT_ADAPTER_BIN`) before any build; only without one does
   `commands/runtime.sh:64-106` build it with `adapter/build.sh`.
5. A missing key inside the file is refused by the Go loader
   (`adapter/internal/config/config.go:138-149`), which names it.
6. `adapter/internal/app/app.go:154-159` binds the service socket gc gives it
   (`GC_SERVICE_SOCKET`, mode 600 at `internal/server/server.go:223-233`)
   before any credential work, so `/healthz` and `/status` answer from the
   first moment (`internal/server/server.go:158`, `:262`).
7. `/healthz` always answers 200 with the health object and an
   `X-GC-Health` header of `ok` (ready) or `degraded` (anything else)
   (`internal/server/server.go:313-320`). gc therefore sees the service up in
   `initializing` and `needs-sign-in`: neither state restarts the process.
8. `adapter/internal/token/keyholder.go:56-72`: the key holder Source starts
   `Ready` with no token; nothing is read from disk.
9. `adapter/internal/app/app.go:404-414`: `start()` reports `initializing`
   and starts a generation, whose first API call asks the key holder for a
   token (`POST /v1/token`, `keyholder.go:99-132`).

## At a refused token (the key holder says no)

1. `keyholder.go:121-127`: a non-200 answer below 500 whose `error` code is
   in `permanentKeyholderCodes` (`keyholder.go:38-41`:
   `delegation_not_authorized`, `subject_not_found`, `scope_not_allowed`,
   `key_rejected`, `invalid_scope`, `grant_rejected`, `bad_request`) is
   `ErrNeedsSignIn`. Any other answer (5xx, an unlisted code, a dead socket:
   `keyholder.go:107-109`) is transient.
2. `adapter/internal/token/token.go:323-325`: a permanent answer moves the
   Source to `NeedsSignIn` and keeps the code as its refusal.
3. `app.go:511-519`: the generation ends with a credentials error and the
   Source is not ready, so the app holds credentials, calls
   `credentialsRefused`, and reports `needs-sign-in`.
4. `adapter/internal/app/credentials.go:21-35`: one outage starts at the first
   refusal and its start time is saved in the state file; the notice carries
   it. `adapter/internal/app/operations.go:153-185` sends a notice once per
   key; the key holds the outage start, so a restart inside the same outage
   reuses it, and `operations.go:188-211` mails it with
   `gc mail send <agent> --dedup gchat:<city>:<identity>:<key>`, to the
   identity's configured agent (`operations.go:183`).
5. `keyholder.go:32-34` and `:264-315`: while `NeedsSignIn`, the Source asks
   the key holder again every 30 seconds. The first token it gets moves the
   Source to `Ready`, bumps its generation and signals a reload; the app
   (`app.go:453-462`) reports `initializing`, clears the outage
   (`credentials.go:38-66`, one log line, no mail) and starts again. No
   process restart.
6. A transient failure is not an outage: `app.go:520-524` reports
   `initializing` ("connection interrupted; retrying") and retries with a
   backoff from one second to one minute (`app.go:594-602`). No notice.

## At a lapsed one (a token that worked stops working)

1. The cached token is reused while `oauth2.Token.Valid()` holds, that is,
   until ten seconds before its `expires_at` (`token.go:285`, `:306`;
   `golang.org/x/oauth2` `defaultExpiryDelta`). After that the next call
   asks the key holder again (`token.go:312-327`).
2. If the key holder now refuses permanently (a revoked or lapsed grant), the
   path is the refused path above: `NeedsSignIn`, one notice, the 30-second
   retry, recovery without a restart.
3. If the service the token is for refuses it (HTTP 401) while the key holder
   still mints, `token.go:169-176` drops that token, and `app.go:476-499`
   asks again once. Two such refusals within five minutes from a key holder
   (`app.go:501-509`) stay `initializing` with one `chat-access` notice: the
   credential is not the problem, so there is nothing to sign in to.
4. While a generation runs, `app.go:584-588` catches a Source that went
   `NeedsSignIn` under it and reports `needs-sign-in` with the same notice.

## auth --check

`adapter/cmd/gc-gchat-adapter/main.go:162-191`: drops any cached token, asks
for one, and prints the state (`needs-sign-in: <error>` with exit 1 on a
permanent refusal, the bare error with exit 1 otherwise) or `ready` and the
identity, exit 0. `commands/auth.sh:12-13` hands plain `gc gchat auth` (no
`--check`) to the key holder's own enrollment command when it is installed.

## What the teams adapter keeps, and what it changes

Keeps: the socket protocol, the 30-second retry in `needs-sign-in`, one
notice per outage deduplicated by the outage start, `initializing` with
backoff for transient failures, `/healthz` always 200, `run.sh` naming every
missing key and preferring a binary on `PATH`.

Changes:

- No OAuth client, token file or desktop sign-in: the key holder is the only
  token source, so there is no `TOKEN_SOURCE` switch.
- Graph tokens: the scopes asked are Microsoft Graph's `Chat.Read`,
  `ChatMessage.Send` and `User.Read`. `offline_access` belongs to the key
  holder's sign-in.
- A refusal is permanent when the key holder answers 4xx with an `error`
  code, the key holder's own split on the box (refusals are 400,
  `endpoint_unavailable` is 502), so a code the Microsoft enrollment adds
  needs no change here. A 5xx, a 4xx without a code, a malformed answer or a
  dead socket stays transient.
- The adapter keeps its outage start in its own small state file, since it
  has no ledger yet.
- `GET /v1/info` may also report the sign-in's `client_id` and `tenant_id`;
  `gc teams status` shows them when present. The pack holds neither.

## T5. Sending a chat message

Measured before implementation at the same gchat revision,
`9aed2533f0a533e8292412120639ef7d9e83c82a`. Go paths below start at
`gchat/adapter/internal/`.

1. `commands/reply-current.sh:4` calls `commands/send.sh`. Lines 11–61 of
   that script check the target and body. Lines 62–84 print a supplied or
   random key before streaming JSON to `commands/publish`. The city proxy
   URL and POST are in `commands/common.sh:12–14,35–38`.
2. `server/server.go:138–140,836–853` receives the command. With a session
   it asks gc to check the binding and record the send through
   `extmsg/outbound`. No session or a missing binding takes the direct route
   (lines 1026–1030,1053–1065,1077–1079). A different owner is an error
   (`gcclient/gcclient.go:172–182`).
3. The adapter registers its provider, account and service proxy URL at
   `extmsg/adapters` (`server/server.go:1279–1304`,
   `gcclient/gcclient.go:193–203`). gc appends `/publish`. That handler
   calls the same sender and answers with a receipt, including on failure
   (`server/server.go:552–565`, `wire/wire.go:89–107`).
4. `server/server.go:570–606,624–654,688–731` saves the intent and a
   request ID per part, serializes by key and reuses the receipt.
   `chat/chat.go:284–302,839–875` calls Google's message create with that
   request ID, waits for write capacity and retries throttles and safe
   transient failures with backoff and the server's delay. The default
   retry budget is 30 seconds. Pending command records get another pass
   after restart. gc owns callback retries (`server/server.go:1241–1276`).

For Teams, gc supplies the service mount in `GC_SERVICE_URL_PREFIX`
(`internal/workspacesvc/proxy_process.go:221–235` in gc). That path
identifies the city even when the service lacks the command's
`GC_CITY_NAME`. The callback base includes the mount. gc appends
`/publish` in `internal/extmsg/http_adapter.go:82` and records a delivered
receipt in `internal/extmsg/outbound.go:151–226`.

### What Graph changes

The saved send reference (`chat-post-messages.txt:30–64`) requires
`ChatMessage.Send` and returns a chatMessage on HTTP 201. There is no
request ID for deduplication. The send, chatMessage resource, throttling
and API terms pages give **no byte or character limit for a chat body**.
Oversize rejection is **NOT TESTED** for that reason. A Graph rejection
comes back to the caller. The throttle table (`throttling.txt:1651–1666`)
allows one POST per second per user and per chat. One account-wide FIFO
covers both limits, including retries.

Both commands and the registration POST send `X-GC-Request` to gc.
The commands report the HTTP status and gc's explanation on refusal.
Registration logs carry the result and HTTP status on refusal, without
the response body. The commands and gc's `/publish` callback share one
queue and one durable record per hashed key beside the outage file.

### How the adapter checks a lost answer

1. Before the first POST, read the chat newest first using `Chat.Read`
   (`chat-list-messages.txt:56–68`, 50 per page). Save the newest Graph
   creation time and every id tied at that time, or an empty snapshot for
   an empty chat. Save the account and a fingerprint of the chat and text.
   A failed read stops the send. The box clock plays no part in the match.
2. After a lost response, 5xx or restart with a pending send, read back
   to that boundary. Skip older messages, ids already in the snapshot
   and ids owned by another key in the chat. The adapter rebuilds that
   index from delivered receipts at start. Match the account and plain
   text, allowing for HTML escaping and line breaks. A match supplies
   the receipt. A pending record from an older version with only a local
   timestamp requires checking the chat by hand.
3. An incomplete read cannot authorize a resend. Check again at least
   a second after a complete miss to allow for delayed visibility.
   Keep the original snapshot across uncertain attempts. After three
   uncertain attempts, return a transient failure for a same-key retry.
   A completed key returns its message id or definite refusal.

One active send and at most 16 waiting sends share the account.
The 25-second request budget includes queue time. The command stops
waiting at 30 seconds. A full queue, three HTTP 429 responses or a
`Retry-After` beyond the budget returns a transient failure. A 429
records the next allowed send time for the account across restarts.
No retry runs in the background. A sign-in refusal or account change
cancels waiting sends. If a POST was in flight, its outcome remains
unconfirmed until an explicit retry with the same key and account.

Graph cannot guarantee exactly-once delivery here. Another writer
using the same account, chat and text at the same time is indistinguishable.
An edit, late visibility or a markup rewrite can also affect the comparison.
No token or message text belongs in a log. The queue is in memory and is
discarded on a sign-in refusal. Recovery alone never starts a send.

## T4 inbound

Measured at `9aed2533f0a533e8292412120639ef7d9e83c82a` before building the
reader. Paths below are relative to the repository root.

* `gchat/adapter/internal/gcclient/gcclient.go:206-233,276-302` posts a
  `message` envelope with `X-GC-Request` to
  `/v0/city/{city}/extmsg/inbound` and reads a delivery or the earlier
  synchronous routing result. The wire fields are in
  `gchat/adapter/internal/wire/wire.go:9-46,67-87`.
  `gchat/adapter/internal/inbound/inbound.go:965-980,1003-1005,1476-1492`
  distinguishes revisions, skips repeats and records the attempt before
  posting. Lines 1112-1142 render deletes and edits. The speaker rules are
  in `principal/principal.go:90-115`, `provenance/provenance.go:59-83` and
  `owners/trust_unix.go:27-107` under that same internal directory.
* `whatsapp/adapter/src/gateway.js:42-50,77-88` exchanges a code once,
  pages by cursor and acks by id. `whatsapp/adapter/src/inbound.js:279-306`
  reads on a wake or a timer. Lines 357-374, 869-873 and 439-447 journal
  receipt and delivery before paying the ack. Teams pages also stop by byte
  count, so only an empty page finishes the read. A wake carries no data.

### Decisions for the v1 ingress

* F1. Key a delivery by chat, message and version. A resource and change
  type alone would collapse two edits. Save the result before ack and use
  the same key at gc during replay.
* F2. Microsoft says “notifications are dropped for a 10-minute window”
  ([webhooks](https://learn.microsoft.com/graph/change-notifications-delivery-webhooks)).
  A four-hour outage check alone misses this. Read from the previous
  chat cursor on a verified notice, coalescing the batch. Advance the
  cursor only after processing every page. Reconcile quiet chats at most
  once per 24 hours. Persist the start of discovery before listing chats,
  even if the list or a later delivery fails. A replacement or an outage
  within that window reads known chats from their cursors. Discovery of
  any new quiet chats waits for the next daily scan, except after a time in
  which Microsoft sent nothing because the subscription was not confirmed.
  A chat can have begun in it, so its end adds one discovery, at most one
  between two daily scans. That one is made once Microsoft has confirmed the
  subscription again, and is spent when the list was read to its end. One
  that failed is tried again.
  The [Teams rule](https://learn.microsoft.com/graph/api/resources/teams-api-overview#polling-requirements)
  says “If your app polls to see whether a resource has changed, you can
  only do that once per day.” It also says “You're allowed to GET the
  same resource multiple times a day, as long as it's not polling.”
  A new chat's opening line can be older than the event that announces the
  chat. When it has no notice and is not listed at the first reading, the
  cursor has passed it. So a reading begins ten minutes before the cursor,
  and the first notice of an unknown chat adds two readings, after 30 seconds
  and after five minutes. They follow a notice and end there, so they are no
  polling. The ten minutes and the two waits are this pack's figures: how
  late Microsoft's list can be was not measured, and the fault was shown
  with the stand-in alone (2026-12-30). What was seen in the ten minutes is
  kept by chat, because the 16,384 results are bounded for all chats
  together and forget a quiet chat's last lines first.
* F2a. A group's history can be shared with a member who is added. Measured
  with a test company on 2026-12-31, read from the chat's list as another
  member and from what reached the box:
  - A group made with the account in it: the chat was made at .418 of a
    second, the event `membersAddedEventMessageDetail` came at .912 with all
    three members in `members`, the event of its name at .957, the first line
    at 1.282. In a second group the event came 192 ms after the chat. The
    event's `visibleHistoryStartDateTime` is the moment at which the chat was
    made. All of them had a notice.
  - The account taken out: `membersDeletedEventMessageDetail` with the account
    in `members`, and no `visibleHistoryStartDateTime`.
  - The account added again with all history: `membersAddedEventMessageDetail`
    with the account alone in `members` and `visibleHistoryStartDateTime`
    `0001-01-01T00:00:00Z`. The three lines written while it was out were in
    the list, and the version before handed them over four seconds after the
    adding.
  - The account added once more without history: the same event, with
    `visibleHistoryStartDateTime` 58 ms before the event's own time. The line
    written while it was out did not reach the box.
  - The member's own row has that moment only in the last case. In a new group
    and with all history it says `0001-01-01T00:00:00Z`, so it does not tell
    when the member came.

  So a line is history only when these events show it: it was created while
  the account was out, and an adding came after it. An adding counts from
  `visibleHistoryStartDateTime` when that is less than a minute before the
  event, and from the event otherwise. The notice of a new line goes to
  members alone, so the line is handed on, whatever the events say. Told more
  than a minute after a removal, it also says that the account was in the chat
  by then. Whether Microsoft still announces a line in the first moments after
  a removal is not known, so such a line says nothing more. The minute is this
  pack's figure.

  Without the event of the adding nothing shows which lines are old. How late
  Microsoft's list can have it was not measured. A line that needs it waits
  for two readings like those of F2, five minutes in all, and is handed on
  after that: a new line that is lost is worse than an old one that is
  answered.

  `membersJoined` and `membersLeft` are taken the same way from Microsoft's
  list of events and were not seen. Nor was a chat that shares the history of
  some days, or an adding that is listed late.
* F3. For a retired certificate, use the resource's chat and message ids
  to read the message directly from Graph before ack. If Graph repeatedly
  denies access or reports the resource missing, record a terminal drop
  with that status. Never follow a URL supplied by a notification.
* Retry explicit gc refusals and individual Graph 403/404 responses with
  increasing waits. A durable receipt switches retries to GET only.
  The reader records terminal results before ack and tracks rejected item
  positions while a row is outstanding. If gc takes a POST but its answer
  never arrives, the reader can only retry with the same message and
  deduplication keys. A second notification is possible in that window.
* gc's receipt, read in gc's source at `7826259f`
  (`internal/extmsg/inbound_receipt_store.go`, `inbound_delivery.go` and
  `inbound_member.go`). `GET .../receipts/{id}` answers a `state` of
  `pending`, `concluded` or `unknown`, with a `delivery` only when concluded.
  A running receipt never expires. A concluded one is kept for an hour. So
  `delivery.status: pending` is gc's last word, not a reason to wait: the
  text landed, and gc did not see the agent take the turn. When every
  member's `delivered_bytes` equal its `expected_bytes` and nothing is marked
  `terminal`, the reader counts the message as delivered, as
  `gchat/adapter/internal/inbound/inbound.go:617-684` does.
* A wait never delivers twice. The delivery key is the hash of chat, message
  and version. The receipt is on disk under that key before the reader does
  anything else, and while it is there the reader only asks for the receipt.
  gc has its own guard: a second POST with the same `provider_message_id`
  gets the running receipt back and starts nothing
  (`internal/api/handler_extmsg.go`, `extmsgClaimInboundFanout`). The reader
  sends a message again only after `held`, which gc answers when nothing
  reached a terminal.
* A row that stays keeps the result of its first check. Its tokens can expire
  while the message waits behind a draft, and the reader would then drop it.
* F5. Renew by PATCH. A second POST for the same resource and changes
  would give 409. Keep the retiring clientState hash for the four-hour
  retry period. Retiring an old hook after a box moves is an operator
  action at the ingress.
* The [lifetime table](https://learn.microsoft.com/graph/change-notifications-overview)
  gives chatMessage three days but caps subscriptions with resource data
  at 1,440 minutes. Request 23 hours. The [user chat example](https://learn.microsoft.com/graph/teams-changenotifications-chatmessage)
  requests `created,updated,deleted`. Follow the
  [resource data instructions](https://learn.microsoft.com/graph/change-notifications-with-resource-data)
  for publisher, token and content verification. Only the public certificate
  goes to Graph.
* The saved Microsoft page `cn-resourcedata.txt:201-203` says “The expected
  caller identity is 0bf30f3b-4a52-48df-9a82-234910c4a086.” This is the
  public Graph notification service. Require the key holder's client id
  as audience and its tenant on both the item and the token (`tid`).
  For `ver=1.0`, check the publisher in `appid` and require issuer
  `https://sts.windows.net/<account-tenant>/`. For `ver=2.0`, check
  `azp` and require `https://login.microsoftonline.com/<account-tenant>/v2.0`.
  Reject all other versions. Basic lifecycle notices without tokens
  still require the account tenant and a matching clientState.
* `<account-tenant>` is an id on the item and on the token, never a domain
  (seen on a test box, 2026-12-30). The key holder may be set to a domain. The
  [OpenID Connect page](https://learn.microsoft.com/entra/identity-platform/v2-protocols-oidc)
  says that `{tenant}` in the configuration document's address "can be the
  domain name of the Microsoft Entra tenant or the tenant ID in GUID format",
  and that the document is publicly accessible. Read once by hand on
  2026-12-30: for a known domain HTTP 200 with
  `"issuer":"https://login.microsoftonline.com/<id>/v2.0"`, for a domain that
  no tenant has HTTP 400 with `"error":"invalid_tenant"` (AADSTS90002).
* Microsoft's example of a
  [chat's members](https://learn.microsoft.com/graph/api/chat-list-members)
  lists the calling user, with a `tenantId` (read 2026-12-30). So the account's
  own company comes with the list that says who a sender is.

* The [chatMessage page](https://learn.microsoft.com/graph/api/resources/chatmessage)
  (updated 2026-08-05, read 2026-12-30) gives `messageType` the values
  `message`, `chatEvent`, `typing`, `unknownFutureValue` and
  `systemEventMessage`, the last one only for a request with
  `Prefer: include-unknown-enum-members`. In both answers on the page
  [List messages in a chat](https://learn.microsoft.com/graph/api/chat-list-messages)
  a renamed chat has `"from":null`, the body `<systemEventMessage/>` and an
  `eventDetail`, and a person's message has `"eventDetail":null`. So the reader
  goes by `eventDetail` and sends no header. `unknownFutureValue` without it can
  be a kind of message that Microsoft adds later: it is handed on. None of these
  pages shows an event inside a notice. The page on
  [system messages](https://learn.microsoft.com/graph/system-messages) (updated
  2026-12-12, read 2026-12-30) says that they come by notices too and have an
  `eventDetail`, but does not name `/users/{id}/chats/getAllMessages` among the
  subscriptions that support them. A test box got them within seconds all the same (2026-12-25), in a form
  that was not kept. So for a notice without the field the reader also goes by
  the copy in the chat's list, which it reads in the same step.

## Starting a chat and adding a person

Read on 2026-12-25 on learn.microsoft.com, under `/en-us/graph/api/`:
`chat-post` (updated 2025-12-03), `chat-post-members` (2025-07-23),
`chat-list-members` (2026-06-19) and `resources/conversationmember`. The
tests compare the adapter's requests with the pages' own examples, listed in
`adapter/internal/fakes/fakegraph/examples/SOURCES.md`.

| What the page says | What the adapter does |
| --- | --- |
| Least delegated permission: `Chat.Create` to start, `ChatMember.ReadWrite` to add. `Chat.Read` is among those that list members. | Asks for each alone, when the command runs. |
| "Every user who will participate in the chat, including the user who initiates the create request, must be specified in this list." | Puts the account first. |
| "Out-of-tenant external users must be assigned with `owner` role." Example 7 names one by user id with `tenantId`. No example names one by mail address. | `--outsider` takes both ids and nothing else. |
| "In-tenant guest users must be assigned the `guest` role." | Not built. `--member` always gives `owner`, and a sign-in name with `#EXT#` is refused before the request. |
| It names no error answers for a start or an add. | Only 400, 401, 403, 404 and 429 free the key. Any other answer leaves the outcome unknown. |
| "If a one-on-one chat already exists, this operation returns the existing chat and doesn't create a new one." | After a lost answer the caller may ask for a one-to-one chat again. |
| It gives no such rule for a group and names no request id. | After a lost answer the same key never asks for a group again. |
| Adding answers 201 with a `Location` header. The example without `visibleHistoryStartDateTime` is titled "sharing no chat history". | Leaves that field out. |
| "For group chats, the chat must be initiated by a user in the tenant the request initiates from" (listing). | Passes Microsoft's refusal on in its own words. |

**NOT TESTED** against Microsoft: a group of two people, the status code for a
one-to-one chat that already exists (any 2xx with an id counts as the chat),
adding a person who is already there, and whether Teams shows a new group to
its people before the first message. If it does not, nobody finds a group whose
start lost its answer, and a new key makes a second one beside the empty first.
