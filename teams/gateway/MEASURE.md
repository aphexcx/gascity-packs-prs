# MEASURE: what teams-gateway is shaped on (gp-p1i5)

This file was written before the build. It records two things the Worker follows:

- the WhatsApp gateway this Worker is shaped on, with file and line at
  `9aed2533f0a533e8292412120639ef7d9e83c82a`;
- Microsoft's rules for a Graph change-notification webhook, each quoted from its page.

The Teams design of record is bead gp-q2ii's DESIGN.md (a city file, not in this repository),
sections 5.3, 5.4 (T3), 5.6, 6 (item 17) and 7.4. Its T3 line reads: "One endpoint per box. It
answers Graph's validation handshake, returns 2xx within 3 seconds, stores each body, and lets the
box fetch it. It never reads content (section 7.4)."

## 1. whatsapp/gateway at 9aed2533

Every path below is under `whatsapp/gateway/`.

### Enrollment

| What | Where | How |
|---|---|---|
| The operator's bearer | `src/gateway.ts:456-459` (`requireAdmin`), `src/meta.ts:142-146` (`sameSecret`) | `Authorization: Bearer <ADMIN_TOKEN>`, compared as SHA-256 digests in constant time; an unset secret never matches. |
| The operator mints a code | `src/gateway.ts:1287-1300` (`mintEnrollCode`) | `POST /v1/admin/enroll-codes {city_name}` answers `{code, expires_at}`. |
| The code | `src/gateway.ts:138`, `:150-156`, `:65` | 16 Crockford base32 characters (80 bits), shown as `XXXX-XXXX-XXXX-XXXX`, live for `ENROLL_SECONDS` = 3 days. |
| The box trades the code once | `src/gateway.ts:915-947` (`enroll`) | `POST /v1/enroll {code, name}` with no bearer. One D1 batch: insert the city from a live, unused code; mark the code used; insert the credential's sha256. A dead, used or unknown code inserts nothing, and the answer is `403 forbidden`. |
| The ids | `src/gateway.ts:922-923` | `city_` + 24 hex; the credential is `wgc_` + 32 random bytes in base64url. The credential is returned once and stored only as its sha256. |

### The credential

| What | Where | How |
|---|---|---|
| The bearer parse | `src/gateway.ts:183-185` (`bearer`) | `^Bearer +(\S+)\s*$`, case-insensitive. |
| The check | `src/gateway.ts:445-454` (`cityOf`), `src/meta.ts:134-136` (`sha256Hex`) | One row of `credentials` with `token_sha256 = sha256(bearer)` and `revoked_at IS NULL`. Anything else is `401 {error: unauthorized}`. |
| The table | `migrations/0001_init.sql:15-21` | `token_sha256` primary key, `city_id`, `created_at`, `revoked_at`. The README's operator runbook revokes a credential by setting `revoked_at`. |

### The inbox and the ack

| What | Where | How |
|---|---|---|
| List | `src/gateway.ts:969-1005` (`inbox`), `:187-194` (`intParam`) | `GET /v1/inbox?after=<id>&limit=<1..200>`. `after` defaults to 0 and `limit` to 100; anything else is 400. It returns this city's rows with a body and `id > after`, oldest first, and `cursor` is the last id in the page (or `after` when the page is empty). |
| Ack | `src/gateway.ts:1007-1032` (`ack`), `:90` (`MAX_ACK_IDS`) | `POST /v1/inbox/ack {ids}` takes 1 to 500 positive safe integers. It touches exactly the listed rows of THIS city. Another city's id, a deleted id and a repeated id are each a no-op 200 `{ok: true}`. |
| Body caps | `src/gateway.ts:200-223` (`readCapped`), `:47`, `:89` | The body is read as a stream and abandoned the moment it passes the cap, declared length or not: 1,900,000 bytes for the webhook and 256 KiB for a city's call. Over the cap is `413 too_large`. |
| Hold bounds | `src/gateway.ts:49`, `:51`, `:1421-1489` (`maintain`) | 5,000 held per city, past which the sender gets 503 and retries. Bodies are deleted on ack or by the daily cron after 7 days. |
| The router | `src/gateway.ts:1369-1413` (`routes`, `handle`) | Own-property lookup. An unknown path is `404 not_found`, a wrong method `405 method_not_allowed`, and a thrown error `500 internal` with a fixed log event. |

### The wake

| What | Where | How |
|---|---|---|
| The object | `src/wake.ts:1-44` (`CityWake`) | One hibernating Durable Object per city. It auto-answers `ping` with `pong` (`:7`), keeps at most four sockets (`:17`), and stores only a credential hash in each socket's attachment. `wake(liveHashes)` (`:24-30`) closes a socket with `4401` when its hash is no longer live; `closeAll` (`:32-34`) closes with `4503`. |
| The client | `src/wake-client.ts:10-24` (`createWake`), `:48-93` (`dispatchHints`) | `WAKE=off` (any case) turns it off. A hint is bounded at 1.9 s (`:74`) and never changes the sender's answer. |
| The call site | `src/gateway.ts:535-536` | The webhook awaits the hint before it answers Meta. |

### The Worker and its tests

| What | Where | How |
|---|---|---|
| Logs | `wrangler.toml:41` | `invocation_logs = false`: the platform's per-request lines record the URL. |
| D1 | `wrangler.toml:16-19` | The binding `DB` with no `database_id`; the deploy checkout adds it. |
| Cron | `wrangler.toml:31` | One daily maintenance run. |
| Tests | `vitest.config.ts:13-16`, `test/setup.ts:1-3` | `@cloudflare/vitest-plugin` runs the Worker in workerd against a real D1 with the migrations of record applied. |

### What teams-gateway keeps, and what it changes

- **Kept, in the same form:**
  - enrollment (operator code, one trade, `403` on a dead code);
  - the credential (`sha256` stored, `401` on unknown or revoked);
  - the inbox (`after`, `limit`, `cursor`, oldest first, this city only);
  - the ack (by id, `1..500`, a no-op on anything not this city's);
  - the body cap read as a stream; the router's `404`/`405`/`500`;
  - `CityWake` and its client, copied;
  - the Worker settings above.
- **Changed, because Graph is not Meta:**
  - **A city is found by its address, not by the payload.** Each city gets its own random hook
    in the path, so a POST belongs to exactly one city.
  - **An ack deletes the row.** There is no body-less dedup row: Graph's notification `id` is
    optional (quote N15), so the Worker has no key to dedup on. The box dedups.
  - **The hint goes after the answer** (`waitUntil`). Graph's window is 3 seconds (N1), and the
    WhatsApp call site awaits a hint of up to 1.9 s before it answers.
  - **No sends, invite codes, phones, window or media.** The box talks to Graph itself (T5).

## 2. Microsoft's rules

Each page was saved as text on 2026-12-11. A script checked every quote below against that text.

| Key | Page |
|---|---|
| cn-webhooks | https://learn.microsoft.com/en-us/graph/change-notifications-delivery-webhooks (updated 2026-04-22) |
| cn-resourcedata | https://learn.microsoft.com/en-us/graph/change-notifications-with-resource-data (updated 2026-04-17) |
| cn-chatmessage | https://learn.microsoft.com/en-us/graph/teams-changenotifications-chatmessage (updated 2026-04-03) |
| cn-lifecycle | https://learn.microsoft.com/en-us/graph/change-notifications-lifecycle-events (updated 2026-04-07) |
| cn-notification | https://learn.microsoft.com/en-us/graph/api/resources/changenotification (updated 2026-10-01) |
| cn-overview | https://learn.microsoft.com/en-us/graph/change-notifications-overview |

### Validation

- **V1** (cn-webhooks): "POST https://{notificationUrl}?validationToken={opaqueTokenCreatedByMicrosoftGraph}"
- **V2** (cn-webhooks): "The client must properly decode the URL to get the plain text validation token from Microsoft Graph."
- **V3** (cn-webhooks): "The client must respond with the following characteristics within 10 seconds of step 1:" / "A status code of HTTP 200 OK." / "A content type of text/plain." / "A body that includes the URL decoded plain text validation token."
- **V4** (cn-webhooks): "The validation token must be returned in plain text. If the client returns an encoded validation token, the validation fails."
- **V5** (cn-webhooks): "If you're subscribing to lifecycle notifications as well, the subscription service also validates the lifecycleNotificationUrl." (cn-lifecycle): "When using the webhooks delivery channel, you must validate both lifecycleNotificationUrl and notificationUrl endpoints."
- **V6** (cn-webhooks): "In general, treat the validation token value as opaque, as the token format can change without notice."
- **V7** (cn-webhooks): "Escaping any HTML or JavaScript is a good practice because malicious actors can use the notification endpoint for cross-site scripting type of attacks. Microsoft Graph never sends any value containing HTML or JavaScript code."

**The reading:** both addresses answer a POST whose query holds `validationToken` with
`200 text/plain`, and the body is the token as URL-decoded and otherwise unchanged. The page
shows `Content-Type: text/plain; charset=utf-8` on the request; the answer uses the same type.
The answer also carries `X-Content-Type-Options: nosniff`, so a browser never reads the
reflected token as anything but text (V7). Nothing is stored for a validation request.

### Notifications

- **N1** (cn-webhooks): "Once the Microsoft Graph change notifications service receives a 2xx HTTP response from your endpoint within 3 seconds, the notification is considered delivered. If the service receives a non-2xx HTTP response within that 3-second window, or if the request times out because no HTTP response is received within that window, it continues to retry delivery for up to 4 hours. For notifications that are retried, the request timeout is extended to 10 seconds."
- **N2** (cn-webhooks): "Otherwise, we recommend to validate and persist the notification in a queue on your endpoint and return 202 Accepted status code within the 3-second window."
- **N3** (cn-webhooks): "If the notification isn't processed or queued, return a 5xx class code to indicate an error so that Microsoft Graph can retry the notification."
- **N4** (cn-webhooks): "An endpoint is marked \"slow\" once more than 10% of responses take longer than the 3-second timeout allowance in a 10-minute window." / "Once an endpoint is marked \"drop\", notifications are dropped for a 10-minute window."
- **N5** (cn-webhooks): "A change notification payload sent to your endpoint can contain a collection of change notifications relating to your subscriptions." / "When many changes occur, Microsoft Graph might send multiple notifications that correspond to different subscriptions in the same POST request."
- **N6** (cn-webhooks): "Any query string parameter included in the notificationUrl property is included in the HTTP POST request when notifications are being delivered to your service."
- **N7** (cn-webhooks): "The clientState property is required. Setting the property allows your service to confirm that change notifications you receive originate from Microsoft Graph. For this reason, the value of the property should remain secret and known only to your application and the Microsoft Graph service." / "Validate the clientState property. It must match the value originally submitted with the subscription creation request."
- **N8** (cn-resourcedata): "Respond to the notification with an HTTP 202 Accepted status code immediately." / "Respond before validating the change notification, even if the validation fails later." / "Accepting and responding to a change notification prevents unnecessary delivery retries and hides validation results from potential attackers. You can always ignore an invalid change notification after you receive it."
- **N9** (cn-resourcedata): "All property values of the resource instance, encrypted as specified in the subscription, found in the encryptedContent property." / "encryptionCertificate: Provide the public key that Microsoft Graph uses to encrypt the resource data." / "Decrypt the symmetric key in the dataKey property of each item in the change notification using your private key."
- **N10** (cn-resourcedata): "Rich notifications include a validationTokens property, which contains an array of JSON Web Tokens (JWT). Each token is unique to the app and tenant pair."
- **N11** (cn-webhooks): "Missed notifications might take up to 4 hours to resend once your endpoint comes online."
- **N12** (cn-overview): the subscription lifetime table's row "Teams chatMessage", "4,320 minutes (three days)".
- **N13** (cn-chatmessage): "If you request a subscription expirationDateTime that is more than 1 hour in the future, you must subscribe to lifecycle notifications by including a lifecycleNotificationUrl property in your subscription request."
- **N14** (cn-notification): clientState: "The maximum length is 255 characters."
- **N15** (cn-notification): id: "Unique ID for the notification. Optional."
- **N16** (cn-notification): encryptedContent: "(Preview) Encrypted content attached with the change notification."

**The reading:**

- A POST that is not a validation request is stored as received, and the answer is
  `202 Accepted` (N2, N8) with nothing else done first.
- When the Worker cannot store it (the D1 write failed, or the city's hold is full), the answer
  is a 5xx (N3), so Graph retries for up to 4 hours (N1, N11).
- One POST is one row: a POST can carry several notifications (N5), and its `validationTokens`
  belong to the whole collection (N10).
- The clientState filter (rule A in README.md) answers 202 even when it drops a POST (N8), and the
  box still checks clientState itself (N7).

### Lifecycle notifications

- **L1** (cn-lifecycle): "A lifecycle notification payload follows the structure of the changeNotificationCollection object and the related changeNotification object as follows:"
- **L2** (cn-lifecycle): "subscriptionRemoved notifications - Outlook message, Outlook event, Outlook personal contact, Teams chatMessage" / "reauthorizationRequired notifications - All resources" / "missed notifications - Outlook message, Outlook event, Outlook personal contact"
- **L3** (cn-lifecycle): "Acknowledge receipt of the lifecycle notification by responding to the POST call with"
  followed by "202 - Accepted" (one sentence, split across lines on the page).
- **L4** (cn-lifecycle): "The lifecycleNotificationUrl endpoint can be the same as the notificationUrl."
- **L5** (cn-lifecycle): "Similar to change notifications, lifecycle notifications can be batched together and received as a collection, each with a possibly different lifecycleEvent value."

**The reading:** the lifecycle address behaves exactly like the notification address. Validation,
storage and the 202 are the same; only the row's `kind` differs, so the box can read lifecycle
notices first. For a Teams chatMessage subscription, the lifecycle notices are
`reauthorizationRequired` and `subscriptionRemoved` (L2). `missed` is not sent for this
resource. The two addresses stay separate even though one would do (L4). The box then never
parses a POST to learn which kind it is, and each kind has its own counter.

### What the Worker can read in clear

These fields are readable in clear, from the changeNotification properties (cn-notification) and
the examples on cn-chatmessage, cn-resourcedata and cn-lifecycle:

- `subscriptionId`, `subscriptionExpirationDateTime`, `tenantId`, `clientState`;
- `changeType` (a change), or `lifecycleEvent` (a lifecycle notice);
- `resource`, and `resourceData` with its `id`, `@odata.id` and `@odata.type`. These name the
  chat id and the message id. A one-to-one chat's id carries both users' object ids;
- `encryptedContent.encryptionCertificateId` and `encryptionCertificateThumbprint`, and the
  optional `id`;
- per collection, `validationTokens`: JWTs whose claims are readable, though their signature is
  for the box to check.

`encryptedContent.data`, `dataKey` and `dataSignature` are ciphertext and a MAC. Only the box's
private key opens `dataKey` (N9). The message text, its sender's display name, its mentions and
its attachments are inside `data`.

The Worker reads only `clientState`, to apply rule A, and whether `validationTokens` holds a token,
to count the notifications without one. It logs none of these fields: its log
lines carry fixed event names and counts.
