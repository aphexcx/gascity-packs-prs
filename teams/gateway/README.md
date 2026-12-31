# teams-gateway

The Teams ingress, a Cloudflare Worker with D1. Microsoft Graph delivers a box's Teams change
notifications to a webhook, which must be "a publicly accessible HTTPS-secured endpoint" (or to
Azure Event Hubs, which the design set aside), and a city box has no public address. So this
Worker does four jobs:

- It gives each enrolled city two addresses: one for notifications and one for lifecycle notices.
  The box names both in its Graph subscription.
- It answers Graph's validation request on both addresses.
- It stores every other POST as received, and answers 202 inside Graph's 3 seconds before doing
  anything else.
- It holds each city's notifications until that city fetches and acknowledges them by id.

**It cannot read the messages.** The box subscribes with resource data and gives Graph only its
certificate. Graph encrypts each message's content to that certificate, and the private key never
leaves the box. The Worker holds no key and decrypts nothing. "What the Worker can read" below
lists the fields Graph leaves in clear.

- Design of record: bead gp-q2ii's DESIGN.md, section 7.4 and T3 of section 5.4 (a city file).
  Built by bead gp-p1i5 on aphexcx/gascity-packs-prs main
  9aed2533f0a533e8292412120639ef7d9e83c82a.
- The precedent: this repository's `whatsapp/gateway/`. Enrollment, the credential, the inbox, the
  ack and the wake have its form. `MEASURE.md` records each with file and line, beside
  Microsoft's rules quoted from their pages.
- The box side is the teams pack's inbound (T4). It implements the other half of the contract
  below.

## Layout

| Path | What |
|---|---|
| `MEASURE.md` | Written before the build: what this Worker is shaped on, and Microsoft's rules, quoted. |
| `wrangler.toml` | The Worker: name, the D1 binding `DB`, the `CityWake` object, the daily cron, the vars. It names no account id, no database id and no route. |
| `migrations/0001_init.sql` | The schema: cities (with each city's hook), credentials, enroll_codes, client_states, notifications, stats. |
| `src/index.ts` | The Worker entry: env to gateway, `waitUntil` for work after the answer, the cron to `maintain()`. |
| `src/gateway.ts` | The routes: the Graph side, enrollment, addresses, client states, the inbox and ack, status, the operator routes, the cron. |
| `src/secrets.ts` | sha256 and the constant-time secret check, copied from `whatsapp/gateway/src/meta.ts`. |
| `src/wake.ts` | `CityWake`, copied unchanged from `whatsapp/gateway/src/wake.ts`. |
| `src/wake-client.ts` | The wake's client, adapted: one city per hint, sent after the answer. |
| `test/` | vitest on `@cloudflare/vitest-plugin` (a real D1 in workerd). A test plays Graph with Microsoft's own example payloads; `fixtures/SOURCES.md` says where each came from. Nothing reaches the network. |

## The contract (v1)

T4 builds against this section. A change to it is a bead comment on both this Worker's bead and
the inbound's bead, never a silent edit.

**Times** are integers of Unix epoch seconds. **Errors** are JSON `{error: <code>}`, unless a row
below says otherwise. `401 unauthorized` answers a missing, unknown or revoked credential, or a
wrong admin token. `404 not_found` answers an unknown path, and `405 method_not_allowed` a known
path called with the wrong method. A body over 256 KiB on a city or operator call is
`413 too_large`, and malformed JSON there is `400 bad_request`.

### Graph side: no bearer, the address is the city

Each city has one **hook**: 32 random bytes in base64url (43 characters), made at enrollment. Its
two addresses are:

- `POST <PUBLIC_URL>/graph/<hook>/notifications`, the subscription's `notificationUrl`;
- `POST <PUBLIC_URL>/graph/<hook>/lifecycle`, the subscription's `lifecycleNotificationUrl`.

Graph must validate both (`MEASURE.md` V5). A Teams chatMessage subscription that lives longer
than an hour must have the lifecycle address (N13).

| Request | Answer |
|---|---|
| A POST with `validationToken` in the query, on either address of a live city | `200`, `Content-Type: text/plain; charset=utf-8`, `X-Content-Type-Options: nosniff`. The body is the token, URL-decoded and otherwise unchanged (V1 to V4). Nothing is stored, and the POST's body is not read. An empty token answers an empty body. |
| Any other POST, on either address of a live city, in which at least one item of `value[]` carries a registered clientState (rule A) | The body is stored as received, as one row: `kind` is `notification` for the notifications address and `lifecycle` for the lifecycle address. The answer is `202` with no body, once the row has committed. The wake (below) runs after the answer. |
| Any other POST in which no item carries a registered clientState, or whose body is not UTF-8 JSON with a `value` list | `202` with no body, the same answer, so it tells a sender nothing (N8). Nothing is stored. The city's `dropped` count and `last_dropped_at` move. |
| A body over 1,900,000 bytes, declared or streamed | `413 too_large`. Nothing is stored. |
| A city already holding 5,000 rows, or one whose held bodies would pass 64 MiB with this one | `503 held_cap`. Nothing is stored, and Graph retries (N1). |
| A failed D1 write | `500 store_failed`. Graph retries. |
| A hook that is malformed or names no city | `404 not_found`, the validation request included. |
| Any method but POST | `405 method_not_allowed`. |

### City side: `Authorization: Bearer <credential>`

The credential is compared by its sha256. A missing, unknown or revoked one is `401` on every
route here but enrollment.

- **`POST /v1/enroll {code, name}`**, with NO bearer. `code` is a live enrollment code from the
  operator: case, spaces and dashes are ignored. `name` is the box's own name (1 to 100
  characters, no control characters). It answers `200 {city_id, credential}` once, and the code is
  then used. A used, expired, unknown or malformed code is `403 forbidden`; a missing name `400`.
  The credential is `tgc_` and 43 base64url characters. The box keeps it in its key holder; the
  Worker stores only its sha256.
- **`GET /v1/addresses`** answers `200 {notification_url, lifecycle_url}`: the two URLs the box
  names in its subscription. Both are fixed for the life of the city. `503 not_configured` means
  the Worker's `PUBLIC_URL` is not an https origin.
- **`PUT /v1/client-states {sha256: [hex, ...]}`** replaces the city's whole set of registered
  clientState hashes, 0 to 8 of them. Each is the sha256 of the clientState's UTF-8 bytes, as 64
  hex digits (case is ignored; the set is stored in lowercase, duplicates once). It answers
  `200 {ok: true, count}`. Anything else is `400 bad_request`. See "Rule A".
- **`GET /v1/inbox?after=<id>&limit=<1..200>`** answers this city's held rows with an id greater
  than `after`, oldest first:

  ```json
  {"notifications": [{"id": 41, "received_at": 1800000000, "kind": "notification", "payload": {"value": [], "validationTokens": []}}], "cursor": 41}
  ```

  - `payload` is Graph's POST body exactly as received, byte for byte: a changeNotificationCollection
    with `value[]` and, for rich notifications, `validationTokens[]`.
  - `after` defaults to 0, and `limit` to 100. Anything else is `400 bad_request`.
  - `cursor` is the last id in the page, or the `after` given when the page is empty.
  - A page also stops after the row whose body passes 4 MiB in total, and it always holds at
    least one row. So read until a page comes back empty, not until one is shorter than `limit`.
  - With no `after`, the inbox starts from the oldest unacknowledged row. A restarted box reads
    again everything it never acknowledged.
- **`POST /v1/inbox/ack {ids: [1..500 positive integers]}`** answers `200 {ok: true}` and
  **deletes** exactly the listed rows of THIS city. An id already deleted (acknowledged, or past the
  hold), a repeated id and another city's id are each a no-op, never an error. Ack a row only once
  its notifications are durable on the box. Until then every inbox read returns it again.
- **`GET /v1/status`** answers `200 {held, held_bytes, oldest_received_at, last_received_at,
  dropped, last_dropped_at, client_states}` for this city. Each time field is null until the first
  such event. `dropped` counts POSTs rule A answered 202 and did not store; a rise means a
  clientState the box gave Graph is not registered here.
- **`GET /v1/wake`** with `Upgrade: websocket` is the held connection (below).
- **`GET /healthz`**, no bearer, answers `200 {ok: true, held_total, last_notification_at}`.

### Operator side: `Authorization: Bearer <ADMIN_TOKEN>`

- **`POST /v1/admin/enroll-codes {city_name}`** answers `200 {code, expires_at}`. The code is
  `XXXX-XXXX-XXXX-XXXX` (Crockford base32, 80 bits) and lives 72 hours. One code per city; the
  box trades it once.
- **`GET /v1/admin/cities`** answers `200 {cities: [{id, name, box_name, created_at,
  last_received_at, dropped, last_dropped_at, tokenless, last_tokenless_at, held, held_bytes,
  credentials, client_states}], stats}`: counts only. It never shows a hook or a credential.
  - `tokenless` counts the stored notifications that came without a validation token since the
    last one that had one: `validationTokens` absent, null, empty, or without a text in it. The
    box drops these, so a city with a count does not hear. `last_tokenless_at` is the newest
    one's time, null without a count. A lifecycle notice comes without a token by design and
    does nothing here.
  - The count is written after the answer to Graph. A count that cannot be written is lost, and
    no notification with it. It lies in `stats`, in two rows for a city that has a count
    (`tokenless:<city id>`, `tokenless_at:<city id>`), so it needed no migration.
- **`POST /v1/admin/end-credentials {city_id}`** ends every live credential of that one city and
  answers `200 {ended, sockets_closed}`.
  - It takes the id and never a name: two cities can have one name. An id that no city has is
    `404 unknown_city`, and anything but a string `400 bad_request`.
  - `ended` counts them. A second call ends none and answers 0; that is no error.
  - From the answer on, each new call with the old credential gets `401`.
  - The city's open sockets are closed before the answer, with `4401` (with `WAKE=off`, `4503`).
    `sockets_closed: false` says that this failed. A socket that is still open, or that was being
    opened in the same moment, carries only the word `wake`. It closes at the city's next stored
    notification or at a second call.
  - Nothing is deleted: the city, its addresses, its clientState hashes and its held
    notifications stay.

## Rule A: a POST must carry a clientState the box registered

Graph puts the subscription's `clientState` in clear in every notification and lifecycle notice,
and Microsoft calls it a value "known only to your application and the Microsoft Graph service"
(N7). The box registers the sha256 of each clientState it gives Graph. The Worker stores a POST
only when at least one item of `value[]` carries a clientState whose sha256 is registered for that
city. Anything else is answered 202 the same way and dropped.

- **Why clientState and not the subscription id.** The box chooses its clientState before the
  subscription exists. The subscription id exists only after Graph has validated both addresses
  and created the subscription, and Graph can notify before the box could register that id.
- **Why one item is enough.** Graph may batch several notifications in one POST (N5), and a box
  in the middle of a rotation has two subscriptions. A sender who knows no registered clientState
  cannot make a POST stored either way. The box checks every item's clientState itself in any case
  (N7).
- **What it stops.** Without it, anyone who learns an address could fill that city's hold, and
  Graph would then get `503` for the city's real notifications.

The box's order is: register the hash (`PUT /v1/client-states`), then create the subscription.
To rotate a clientState:

1. Register both hashes.
2. Create the new subscription and delete the old one.
3. Keep the old hash registered for at least 4 hours: Graph may still retry the old
   subscription's notifications for that long (N1).
4. Then register the new hash alone.

## The hold

- **Age:** a row never acknowledged is deleted by the daily cron 72 hours after receipt. 72 hours
  is a Teams chatMessage subscription's longest life ("4,320 minutes (three days)", N12): a box
  away longer than that must create its subscription again anyway.
- **Count:** at most 5,000 rows per city.
- **Bytes:** at most 64 MiB of bodies per city, and 1,900,000 bytes per POST.
- **Past the count or the bytes:** Graph gets `503 held_cap` and retries for up to 4 hours (N1,
  N11). A notification the Worker refused is never silently lost to the box. Graph's retry still
  holds it, or the box's catch-up covers it.
- **The catch-up.** After a gap longer than Graph's retries (a box away for more than 4 hours, or a
  hold full for that long), the box lists each active chat's messages since its last cursor, by
  `lastModifiedDateTime`. That is the design's section 7.4, item 4, and it belongs to T4.
- **No dedup here.** An ack deletes the row: Graph's notification `id` is optional (N15), so the
  Worker has no key to dedup on. Graph may deliver the same notification twice (its retry after an
  answer it never saw). The box dedups, by the resource and the change type.

## The held connection

`GET /v1/wake` is `whatsapp/gateway`'s held connection, unchanged in its wire. That README's "The
held connection" is the full description. In short:

- The bearer is checked before the upgrade: a missing, unknown or revoked one gets `401`, and a
  live one without `Upgrade: websocket` gets `426 upgrade_required`. Success is `101`.
- The wire carries three fixed words: the Worker sends `wake` and `pong`, and the box sends `ping`.
  The close codes are `4401` (the credential was revoked), `1008` (an unknown frame, or the oldest
  of five sockets) and `4503` (`WAKE=off`).
- With `WAKE=off` (any case) the route is `404`, and each city's next inbox read closes its sockets
  with `4503`.

One thing differs: the hint goes after the answer to Graph, through `waitUntil`, never before it.
A stored POST wakes only its own city, and a dropped POST wakes no one. A wake is a hint and
carries nothing. A box that only polls the inbox keeps working.

## What the box does (T4)

1. Enroll once: `POST /v1/enroll` with the operator's code. Keep the credential in the key holder.
2. Read `GET /v1/addresses`.
3. Make its key pair and its clientState. Register `sha256(clientState)` with
   `PUT /v1/client-states`.
4. Create the subscription on `/users/{id}/chats/getAllMessages`: `notificationUrl` and
   `lifecycleNotificationUrl` from step 2, `includeResourceData: true`, its certificate, its
   clientState, and an expiry of up to three days. Graph validates both addresses against this
   Worker.
5. Hold `GET /v1/wake` open, and read `GET /v1/inbox` on each wake and on a slow safety interval.
6. For each row: check every item's clientState and each validation token, decrypt
   `encryptedContent` with its private key, dedup, and hand the message on. Read `lifecycle` rows
   first. `reauthorizationRequired` calls for a reauthorize or a renewal; `subscriptionRemoved`
   calls for a new subscription and then the catch-up (MEASURE.md L2, L3).
7. Ack each row once what it carried is durable on the box.
8. Watch `GET /v1/status`. A rising `dropped`, or no `last_received_at` while chats are active,
   is the doctor's "Teams notices stalled" (T7).

## What the Worker can read

From each notification, in clear (MEASURE.md, "What the Worker can read in clear"):

- `subscriptionId`, `subscriptionExpirationDateTime`, `tenantId`, `clientState`;
- `changeType`, or `lifecycleEvent`;
- `resource`, and `resourceData` with its `id`, `@odata.id` and `@odata.type`. These are the chat
  id and the message id, and a one-to-one chat's id carries both users' object ids;
- `encryptedContent.encryptionCertificateId` and `encryptionCertificateThumbprint`, and the
  optional `id`;
- the claims of the `validationTokens`.

So the Worker sees which chats are active and when, under which tenant. It never sees what was
said, who said it by name, or what was attached: that is `encryptedContent.data`, which only the
box's private key opens. The Worker reads only `clientState`, to apply rule A, and whether
`validationTokens` holds a token, to count the notifications without one. It logs none of these
fields.

## Develop and test

Use the city's pnpm by its absolute path (it pins Node 24). Run these from `teams/gateway/`:

```sh
PNPM=/path/to/the/city/toolchain/pnpm
$PNPM install --frozen-lockfile
$PNPM test            # vitest run: workerd + D1; a test plays Graph; nothing reaches the network
$PNPM typecheck       # tsc --noEmit
$PNPM exec wrangler deploy --dry-run --outdir dist   # builds the bundle; needs no login
```

The repository's verify skill runs the suite as `verify -C teams/gateway node_modules/.bin/vitest
run test`. Hosted CI runs no gateway JavaScript suite.

No dependency runs an install script (`pnpm-workspace.yaml`, `allowBuilds`). The dependency pins
and the lockfile are `whatsapp/gateway`'s.

## Deploy (the mayor's hand)

**After the first deploy nobody types `wrangler`.** The installed `gateway-deploy.py` does it. It is
installed first, with its sum on the list, as [its page](../ops/gateway-deploy.md#before-the-first-run)
says. The copy in this repository is never run: it would open the key without having been approved.

```sh
/<folder of the installed programs>/gateway-deploy.py teams        # the plan: what is live, and what main would change
/<folder of the installed programs>/gateway-deploy.py teams live   # deploys main's head, and goes back by itself when the look after it is bad
/<folder of the installed programs>/gateway-deploy.py teams back   # goes back later
```

It deploys new code alone: a change of `wrangler.toml`, of the packages or of `migrations/` stops it,
and a person does that step with the commands below.

Nothing in this bead deployed anything. Everything below happens in the Houmanoids Cloudflare
account, beside `whatsapp-gateway`.

1. **Rule the host.** The proposed host is `teams.dynasty.computer`. In the deploy checkout only,
   set `PUBLIC_URL` in `wrangler.toml` to `https://<host>` and add
   `routes = [{ pattern = "<host>", custom_domain = true }]`.
2. **Log in and check the account:** `$PNPM exec wrangler login`, then `$PNPM exec wrangler
   whoami`, which must name the Houmanoids account.
3. **Create the D1:** `$PNPM exec wrangler d1 create teams-gateway`. Copy the `database_id` it
   prints into the `[[d1_databases]]` block, in the deploy checkout only.
4. **Apply the schema:** `$PNPM exec wrangler d1 migrations apply teams-gateway --remote`.
5. **Deploy:** `$PNPM exec wrangler deploy`. The first deploy creates the `CityWake` class (its
   `[[migrations]]` tag). Cloudflare does not roll a version back across the deployment that adds
   a Durable Object class; `whatsapp/gateway`'s README, "The held connection", gives the forward
   rollback.
6. **Set the one secret:** `$PNPM exec wrangler secret put ADMIN_TOKEN`, a value of
   `openssl rand -base64 32`. It stays with the mayor. Until it is set, every operator route
   answers 401.
7. **Check:** `curl -s https://<host>/healthz` must answer
   `{"ok":true,"held_total":0,"last_notification_at":null}`.
8. **Enroll the first box** (Operator runbook). Graph's first validation request reaches the Worker
   when the box creates its subscription (T4).

## Operator runbook

The admin key is opened by `teams-code.py` alone.

- **Enroll a box**, with the installed copy of `../ops/teams-code.py`:

  ```sh
  teams-code.py enrol <box name> --customer --live   # for a box of our own: --ours
  ```

  Without `--live` it prints the plan and changes nothing. It mints the code and hands it to the box
  in the same run, and shows it to nobody. `../ops/teams-code.md` has its sentences and the next step
  for each.
- **End a box's credential**, when a customer leaves, a box is rebuilt or a credential leaks:

  ```sh
  teams-code.py end <box name>   # the plan; its last line, with the id, is the command that does it
  ```

  It takes the place of the SQL below that sets `revoked_at`: nobody types it any more. For a
  rebuilt box the old credential ends first and the new enrollment comes after it, for
  `teams-code.py enrol` stops while the old one lives. `../ops/teams-code.md`, "Ending a box's key",
  has the order, the wait and the command's sentences.

  Microsoft is not told. Its subscription goes on posting to the old addresses, and the Worker
  answers as before: it stores what carries a registered clientState, nobody can fetch it, and the
  daily cron deletes it once it is 72 hours old, so after four days at the most. The box asks Microsoft for 23 hours at a time, so the subscription
  ends by itself at most 23 hours after its last renewal. But a box whose Teams service still runs
  goes on renewing it about every half hour, for that call goes to Microsoft and not through this
  Worker. It stops when that service starts again, or when the file that `TEAMS_GATEWAY_CREDENTIAL`
  names is deleted on the box.
- **Read the cities:** `teams-code.py list`: each name, enrolled or not, and when the last
  notification came.
- **Revoke a city's credential** (the box gets 401 on its next call, and its sockets close with
  4401 at the next wake). Two cities can have one name, so look first, and end the one id:

  ```sh
  $PNPM exec wrangler d1 execute teams-gateway --remote \
    --command "SELECT id, name, box_name, datetime(created_at, 'unixepoch') AS enrolled FROM cities WHERE '<box name>' IN (name, box_name)"
  $PNPM exec wrangler d1 execute teams-gateway --remote \
    --command "UPDATE credentials SET revoked_at = unixepoch() WHERE city_id = '<city id>'"
  ```

- **Re-key a rebuilt box.** Mint a code and let the box enroll, which mints a new city with new
  addresses. Move the old city's held rows to it and revoke the old credential, in one
  `wrangler d1 execute --remote --command`:

  ```sql
  UPDATE notifications SET city_id = '<new>' WHERE city_id = '<old>';
  UPDATE credentials SET revoked_at = unixepoch() WHERE city_id = '<old>' AND revoked_at IS NULL
  ```

  The rebuilt box then subscribes with its new addresses. What the old subscription posts after
  the move stays with the old city until the cron deletes it, so the box's catch-up covers the
  gap between the move and its new subscription.
  A box that has had messages needs its subscription made anew after a new key; ask the boxes desk.
- **A leaked address.** Rule A already keeps a stranger's POSTs out. To retire an address anyway,
  re-key the box as above.

## Data, retention, logs

- **Notifications.** A row is Graph's POST body as received, with its city, kind, size and time.
  It is deleted on the city's ack, or by the daily cron 72 hours after receipt. Nothing of it
  remains after either.
- **Cities.** Each keeps the operator's name, the box's name, its hook, its last receive time,
  and its drop count and last drop time, until the operator deletes it.
- **clientState hashes** are kept until the box replaces its set. The clientState itself is never
  stored outside the bodies Graph sent.
- **Codes.** Enrollment codes are deleted 30 days after they expire.
- **Logs** carry fixed event names and counts only. No log line ever carries a body, a hook, a
  validation token, a credential, the admin token, a clientState, a tenant id, a subscription
  id, a resource or an error's message. The Worker's per-request invocation logs are off
  (`wrangler.toml`): they record the URL, which carries the hook and the validation token. Two
  tests check every line: "no log line carries a hook, a token, ..." drives the gateway's paths,
  and "the entry's own console lines carry no hook, token or credential" drives `src/index.ts`.
