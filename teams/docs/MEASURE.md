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
