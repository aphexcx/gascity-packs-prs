# teams

Microsoft Teams for a Gas City box. One Microsoft 365 user account speaks
for the city's agents in Teams chats, through Microsoft Graph, with that
user's own delegated sign-in. The box's key holder keeps the sign-in and its
refresh token; this pack's adapter only asks it for short-lived Graph access
tokens over a Unix socket.

This version (0.1.0) sends plain text to Teams chats, keeps a Graph token,
reports the sign-in's state and tells the configured agent once when the
sign-in stops working.

## What this version does

- One service, `teams` (`proxy_process`, private, health at `/healthz`),
  started by `adapter/run.sh`. The script reads the service's secrets file,
  names the file and every required key when either is missing, and runs a
  `gc-teams-adapter` found on `PATH` (or named by `GC_TEAMS_ADAPTER_BIN`)
  before it builds one with Go.
- The adapter asks the key holder for a token at start and again five
  minutes before each one expires. Its state is `initializing` until the
  first token, `ready` while tokens come, and `needs-sign-in` while the key
  holder refuses the sign-in. `/healthz` always answers 200 (with
  `X-GC-Health: ok` only when ready), so a box with no sign-in yet keeps the
  service up instead of restarting it.
- In `needs-sign-in` the adapter asks again every 30 seconds and leaves the
  state by itself at the first token, without a restart. The first refusal
  of an outage mails the configured agent once (`teams: credentials`, through
  `gc mail send --dedup`); the outage's start is kept in the state file, so
  a restart inside the outage mails nothing new.
- A failure that is not a refusal (the key holder unreachable, its socket
  missing, Microsoft unreachable) keeps `initializing` and retries with a
  backoff from one second to one minute, with no mail. A token that still
  works is used until it expires while its renewal retries.
- The adapter registers its private service URL with gc under provider
  `teams` and the signed-in user's Graph id. gc sends routed messages to
  `/publish`. Both commands reach `/commands/publish` through the city API.
  All three paths share one queue. A refusal stops it immediately. Signing
  back in never releases old messages.

What the adapter copies from gchat's key holder client, with file and line,
is in [docs/MEASURE.md](docs/MEASURE.md).

## Commands

- `gc teams reply-current --to <item> --body TEXT` answers the
  `teams:<chatId>/<messageId>` item in its chat, without a quote or thread.
- `gc teams publish --conversation-id <chatId> --body TEXT` sends a new
  message. Both verbs accept `--body-file PATH` instead of `--body TEXT`.
  Text is escaped for Teams HTML and line breaks are kept. Both print an
  idempotency key before sending and the message id on success. Supply
  `--idempotency-key KEY` to retry the same message after a lost answer.
- `gc teams auth --check` asks the key holder for a token, then asks Graph
  `GET /v1.0/me` with it, and prints `ready` with the account's id and
  principal name, plus the client id and tenant the key holder reports. On a
  refusal it prints the state and the key holder's code in plain words, and
  exits 1. Plain `gc teams auth` only says that the key holder signs in.
- `gc teams status [--json]` prints the state and its reason, since when,
  the account the key holder signs in as, the client id and tenant of the
  app registration it signs in through, and a lapse the key holder recorded.
  Outbound status includes sent and queued counts and the last error.
- `gc doctor` runs the `teams` row: the secrets file and its key, `auth
  --check`, and the service's state, which must be `ready`.

## Sending in a chat

The adapter posts at most once a second across the account, including
retries. Up to 16 sends can wait behind the active send. A full queue,
a throttle beyond the 25-second budget or three throttles in one request
return a temporary failure. Retry later with the same key. The adapter
honors `Retry-After` across restarts.

Before posting, the adapter reads the newest messages from Graph. After
an uncertain send it checks for a new matching message before trying
again. Keep the same key if sign-in failed during delivery. A definite
refusal stays on its key. After fixing the cause, use a new key for a
new send if still wanted. The adapter keeps delivery records under
`<state file>.outbound/` across restarts. See [the measurements](docs/MEASURE.md)
for the limits of matching a stored message without a Graph request id.

The [skill](skills/teams/SKILL.md) calls for messages that people will read.
There is no automatic AI line. When asked directly, the account says it is
an AI and never claims to be a person.

## The key holder

The adapter speaks the protocol gchat already speaks with a key holder
(`../gchat/README.md`, Managed credentials):

- `POST /v1/token {"scopes": [...]}` answers `{"access_token",
  "expires_at"}` (milliseconds since the epoch) or `{"error": "<code>",
  "detail": ...}`. The adapter asks for `https://graph.microsoft.com/Chat.Read`,
  `ChatMessage.Send` and `User.Read`. `offline_access` belongs to the sign-in,
  which the key holder owns.
- `GET /v1/info` answers `{"signed_in", "client_id", "tenant", "subject":
  {"id", "user_principal_name"} or null, "lapsed": {"at", "error"} or null}`.
  Every field is optional to the adapter.

A refusal with HTTP 4xx and a code is permanent: the adapter enters
`needs-sign-in`. HTTP 5xx, 408, 429, a 4xx without a code, a malformed answer,
and a missing or silent socket are transient. The box's Microsoft key holder
answers with these codes:

| Code | HTTP | Meaning | Adapter |
| --- | --- | --- | --- |
| `not_signed_in` | 409 | nobody has signed the account in yet | `needs-sign-in` |
| `sign_in_lapsed` | 401 | Microsoft refused the saved sign-in: lapsed, revoked or consent removed | `needs-sign-in` |
| `scope_not_granted` | 403 | the consent lacks a permission the pack asks for | `needs-sign-in` |
| `scope_not_allowed` | 403 | the key holder does not hand out a permission the pack asks for | `needs-sign-in` |
| `token_refused` | 400 | Microsoft refused the app registration's request | `needs-sign-in` |
| `endpoint_unavailable` | 502 | the key holder could not reach Microsoft | `initializing`, retried |

## The app registration is configuration

Every delegated Microsoft sign-in goes through an app registration (a client
id) in some tenant. The key holder signs in, so that client id is the key
holder's configuration. This pack holds no client id, tenant id or app name,
in code or as a default. `gc teams status` shows the client id and tenant
that the key holder reports, so a person can see which app the box signs in
through. Moving the box to another app registration (for example, one the
customer registers in its own tenant) is a change of one value in the key
holder plus a new sign-in; nothing in this pack changes.

## Secrets file

The service reads `$GC_SERVICE_SECRETS_DIR/env` (for a pack command,
`$GC_CITY_PATH/.gc/services/teams/secrets/env`), or the file named by
`GC_TEAMS_ADAPTER_ENV`.

| Key | Required | Meaning |
| --- | --- | --- |
| `TEAMS_KEYHOLDER_SOCKET` | yes | the key holder's Unix socket. It comes only from this file. |
| `TEAMS_AGENT` | no | who gets the `teams: credentials` mail (default `mayor`) |
| `TEAMS_STATE_FILE` | no | the outage record (default `state.json` beside the secrets directory) |
| `TEAMS_GRAPH_API_BASE` | no | Graph's address for account and chat calls, https or plain http to a loopback fake |
| `GC_API_BASE_URL` | no | City API for callback registration, default `http://127.0.0.1:8372`. Set this for a different address. |

On a box, the box writes `TEAMS_KEYHOLDER_SOCKET` into this file when it
imports the pack.

## What the customer's admin does

1. Create the work account the box will use, and assign it a licence that
   includes Teams. A personal Microsoft account cannot use Graph's chat
   calls.
2. Consent, for that account, to `offline_access`, `User.Read`, `Chat.Read`
   and `ChatMessage.Send` on the app registration the box signs in through.
   None needs admin consent under Microsoft's default policy; a tenant on the
   "microsoft-user-default-low" policy needs the admin to grant it.
3. Sign in as that account once, on the box's connect step. The admin holds
   the account's password and second factor; the box never sees them.
4. Start the group chat in the customer's own tenant, with the account in
   it, and add the people from outside the tenant.
5. Leave external access on for the outside organizations, as it is by
   default.

## Not built yet

- The Teams ingress: a public endpoint that takes Graph's change notices for
  a box and holds them until the box fetches them.
- Inbound: the subscription to the account's chat messages, its renewal,
  decryption, the sender's frame, and the hand-off to gc.
- Reactions and files.
- The doctor and owner-page lines for a lapsed sign-in and stalled notices.
- The owner page's connect step, where the admin signs the account in.
- The customer's set-up page for the steps above.

## Open questions that bear on a customer

- Whether a group chat started in another tenant reaches the account's
  subscription and chat list, and whether the account can post there.
- Whether Microsoft requires its "Microsoft 365 E3 – Unattended License" for
  a user account that software drives through Graph.
- Whether the customer's tenant uses Conditional Access, and whether its
  consent policy is Microsoft's default or "microsoft-user-default-low".
- Which licence the customer buys for the account, and whether the tenant
  limits external access to listed domains.

## Tests

From the repository root:

```sh
cd teams/adapter && go vet ./... && go test -count=1 ./...
python3 -m pytest teams/tests -q
```

The Go tests run the adapter against a fake key holder on a Unix socket and a
fake Graph; nothing reaches Microsoft.
