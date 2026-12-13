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
