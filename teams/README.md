# teams

Microsoft Teams for a Gas City box. One Microsoft 365 user account speaks
for the city's agents in Teams chats, through Microsoft Graph, with that
user's own delegated sign-in. The box's key holder keeps the sign-in and its
refresh token; this pack's adapter only asks it for short-lived Graph access
tokens over a Unix socket.

This version (0.1.0) sends plain text to Teams chats, keeps a Graph token,
reports the sign-in's state and tells the configured agent once when the
sign-in stops working. With ingress enrollment it reads Teams chats and
hands incoming messages to gc.

## What this version does

- One service, `teams` (`proxy_process`, private, health at `/healthz`),
  started by `adapter/run.sh`. The script reads the service's secrets file,
  names the file and every required key when either is missing, and runs a
  `gc-teams-adapter` found on `PATH` (or named by `GC_TEAMS_ADAPTER_BIN`)
  before it builds one with Go. Built Linux adapters come from the fork's
  `teams-linux-<arch>-<short commit>` releases, described in
  [pack binary releases](../docs/ops/pack-binary-releases.md).
- The adapter asks the key holder for a token at start and again five
  minutes before each one expires. Its state is `initializing` until the
  first token, `ready` while tokens come, and `needs-sign-in` while the key
  holder refuses the sign-in. `gc teams status` has a fourth word,
  `not-hearing` (see [Inbound](#inbound)). `/healthz` always answers 200 (with
  `X-GC-Health: ok` only when ready), so a box with no sign-in yet keeps the
  service up instead of restarting it.
- In `needs-sign-in` the adapter asks again every 30 seconds and leaves the
  state by itself at the first token, without a restart. The first refusal
  of an outage mails the configured agent once (`teams: credentials`, through
  `gc mail send --dedup`); the outage's start is kept in the state file, so
  a restart inside the outage mails nothing new.
- A failure that is not a refusal (the key holder unreachable, its socket
  missing, Microsoft unreachable) keeps `initializing` and retries with a
  backoff from one second to one minute, with no mail. If minting fails
  temporarily, the previous token can still be used until it expires.
  If minting succeeds but the account lookup fails or loses a known user
  id, the adapter drops both tokens, cancels waiting sends and reports
  the sign-in problem in `gc teams status`.
- The adapter registers its private service URL with gc under provider
  `teams` and the signed-in user's Graph id. It tells gc that it sends text
  only, without attachments or threads, and that a message holds up to 80 KB
  ([Microsoft's advice](https://learn.microsoft.com/microsoftteams/limits-specifications-teams#chat)
  for a chat message). It also gives gc the reply line that stands under each
  message. A gc older than that field gets the registration without it and
  prints its own general line, which the command takes as well. gc sends
  routed messages to `/publish`. Both commands reach `/commands/publish`
  through the city API. All three paths share one queue. A refusal stops it
  immediately. Signing back in never releases old messages.
- For inbound, the adapter keeps a notification RSA private key on the
  box. It opens only messages the account can already read through Graph.
  The Microsoft refresh token stays with the key holder.

What the adapter copies from gchat's key holder client, with file and line,
is in [docs/MEASURE.md](docs/MEASURE.md).

## Commands

- `gc teams reply-current --conversation-id <chatId> --body-file PATH` answers
  in the chat, without a quote or thread. It is the line that stands under
  each message, and `--to` with the turn's `teams:<chatId>/<messageId>` item
  does the same.
- `gc teams publish --conversation-id <chatId> --body TEXT` sends a new
  message. Both verbs accept `--body TEXT` or `--body-file PATH`.
  Text is escaped for Teams HTML and line breaks are kept. Both print an
  idempotency key before sending and the message id on success. Supply
  `--idempotency-key KEY` to retry the same message after a lost answer.
- `gc teams members --conversation-id <chatId>` lists a chat's members: user
  id, company id, whether the person is of the account's own company or
  another one, mail address and name. When the list does not show the
  account's own company, that column says `not known` for everybody.
- `gc teams start-chat` starts a chat and prints its id. One `--member
  <sign-in name>` or `--outsider <user id>/<company id>` makes a one-to-one
  chat, several make a group. `--name TEXT` names a group, and `--group`
  makes a group with one person.
- `gc teams add-member --conversation-id <chatId>` adds one person, named the
  same two ways, to a group chat.
- `gc teams enroll --code <code> --name <box name>` exchanges a one-use
  operator code with the ingress. The command writes the returned
  credential to the configured file with mode 0600 and prints no secrets.
- `gc teams resubscribe` ends the box's one subscription at Microsoft and makes
  a new one, without a new sign-in. It prints what it did and until when the
  new one runs, and never an id. Only a person starts it (see
  [Notices without a proof token](#notices-without-a-proof-token)).
- `gc teams auth --check` asks the key holder for a token, then asks Graph
  `GET /v1.0/me` with it, and prints `ready` with the account's id and
  principal name, plus the client id and tenant the key holder reports. On a
  refusal it prints the state and the key holder's code in plain words, and
  exits 1. Plain `gc teams auth` only says that the key holder signs in.
- `gc teams status [--json]` prints the state and its reason, since when,
  the account the key holder signs in as, the client id and tenant of the
  app registration it signs in through, and a lapse the key holder recorded.
  Outbound status includes sent and queued counts and the last error.
  Inbound status shows enrollment, subscription expiry, when Microsoft last
  confirmed it, the last failed renewal, last notice and ack, held and
  dropped POSTs at the ingress, and what the reader has waiting at gc, keeps
  behind a draft, could not confirm and dropped. The state is `not-hearing`
  when the sign-in is good and messages may not arrive (see
  [Inbound](#inbound)).
- `gc doctor` runs the `teams` row: the secrets file and its key, `auth
  --check`, and the service's state, which must be `ready`. When it is not,
  the row fails with the state's reason.

## Sending in a chat

The adapter posts at most once a second across the account, including
retries. Up to 16 sends can wait behind the active send. A full queue,
a throttle beyond the 25-second budget or three throttles in one request
return a temporary failure. Retry later with the same key. The adapter
honors `Retry-After` across restarts.

Each attempt checks Graph's `GET /v1.0/me` with the same token it uses
to send. The user id must match the callback and any prior attempt for
that key. If Graph and the key holder disagree, the queue stops until
they agree on a new token. Recovery never resends canceled messages.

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

## Starting a chat and adding a person

A person of the account's own company is named by sign-in name. Microsoft
takes a person of another company only by user id together with that
company's id, and offers the box no look-up by mail address. `gc teams
members` prints both ids for a chat the person is already in.

`gc teams start-chat` needs the permission `Chat.Create`, and `gc teams
add-member` needs `ChatMember.ReadWrite`. Both are optional. `gc teams
members` needs `Chat.Read`, which every box has. Each command asks the key
holder for that one permission when it runs. If the key holder refuses, the
command says why and exits 1. The service's state, its own token request and
the send queue stay as they were and no mail goes out, so a box without the
two permissions runs as before.

To give a box one of the two, put the permission on the box's own list
first. Then the company approves it at Microsoft. Approving it at Microsoft
first stops Teams on the box, sending and reading too, until the list carries
it. The reason is in [The key holder](#the-key-holder).

The adapter asks Microsoft once for a start or an add, and never again by
itself. Before it asks, it writes a record for the idempotency key under
`<state file>.chats/`. The same command with the same key then gives the
started chat's id back, also when only the command lost the answer. A clear
refusal from Microsoft (HTTP 400, 401, 403, 404 or 429) removes the record.
After any other answer, or none, the command says that the outcome is unknown
and how to look:

- One-to-one: run the command again. Microsoft keeps one such chat between
  two people and hands it back.
- Group: somebody looks in Teams. Microsoft makes a new group on every
  request, so the adapter asks again only under a new key.
- Add: `gc teams members` shows whether the person is there.

Starts and adds take no place in the send queue. A guest account in the own
company cannot be named, because Microsoft wants another role for it. The
adapter refuses a sign-in name with `#EXT#`, which marks a guest, before it
asks anybody.

## The key holder

The adapter speaks the protocol gchat already speaks with a key holder
(`../gchat/README.md`, Managed credentials):

- `POST /v1/token {"scopes": [...]}` answers `{"access_token",
  "expires_at"}` (milliseconds since the epoch) or `{"error": "<code>",
  "detail": ...}`. The adapter asks for `https://graph.microsoft.com/Chat.Read`,
  `ChatMessage.Send` and `User.Read`. `offline_access` belongs to the sign-in,
  which the key holder owns. The commands that list, start and add ask for
  `Chat.Read`, `Chat.Create` or `ChatMember.ReadWrite` alone, when they run.
- `GET /v1/info` answers `{"signed_in", "client_id", "tenant", "subject":
  {"id", "user_principal_name"} or null, "lapsed": {"at", "error"} or null}`.
  Every field is optional to the service. Starting a chat needs the subject's
  id, because Microsoft wants the account named among the members.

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
| `scope_exceeds_setting` | 403 | the company approved more for the app than the box's own list carries | `needs-sign-in` |
| `token_refused` | 400 | Microsoft refused the app registration's request | `needs-sign-in` |
| `endpoint_unavailable` | 502 | the key holder could not reach Microsoft | `initializing`, retried |

A refusal of `Chat.Create` or `ChatMember.ReadWrite` fails only that command.
Microsoft puts every permission the company approved for the app on every
token, and the key holder refuses a token that carries more than the box's own
list (`scope_exceeds_setting`, HTTP 403), the service's token included. So the
box's list carries a new permission first, and the company approves it second.

## The app registration is configuration

Every delegated Microsoft sign-in goes through an app registration (a client
id) in some tenant. The key holder signs in, so that client id is the key
holder's configuration. This pack holds no client id, tenant id or app name,
in code or as a default. `gc teams status` shows the client id and tenant
that the key holder reports, so a person can see which app the box signs in
through. Moving the box to another app registration (for example, one the
customer registers in its own tenant) is a change of one value in the key
holder plus a new sign-in; nothing in this pack changes. On an enrolled box
the reader's state file has to be moved away as well (see
[Inbound](#inbound)).

## Secrets file

The service reads `$GC_SERVICE_SECRETS_DIR/env` (for a pack command,
`$GC_CITY_PATH/.gc/services/teams/secrets/env`), or the file named by
`GC_TEAMS_ADAPTER_ENV`.

| Key | Required | Meaning |
| --- | --- | --- |
| `TEAMS_KEYHOLDER_SOCKET` | yes | the key holder's Unix socket. It comes only from this file. |
| `TEAMS_AGENT` | no | who gets the `teams: credentials` mail (default `mayor`) |
| `TEAMS_STATE_FILE` | no | the outage record (default `state.json` beside the secrets directory) |
| `TEAMS_GRAPH_API_BASE` | no | Graph's address for auth, inbound and sending, HTTPS or HTTP to a loopback fake |
| `GC_API_BASE_URL` | no | City API for callback registration, default `http://127.0.0.1:8372`. Set this for a different address. |
| `TEAMS_GATEWAY_URL` | for inbound | ingress URL, HTTPS or HTTP to a loopback fake |
| `TEAMS_GATEWAY_CREDENTIAL` | for inbound | path to the box's 0600 ingress credential file |
| `TEAMS_OWNERS_FILE` | no | absolute path to root's trusted JSON copy of owner pairs |

On a box, the box writes `TEAMS_KEYHOLDER_SOCKET` into this file when it
imports the pack.

## Inbound

Set both gateway keys in the secrets file and restart the service, then
enroll once. The running service finds the new credential within
seconds, so enrolling needs no second restart. `gc teams status` then says
`enrolled`, and shows the subscription's expiry once Microsoft has accepted
it. With either key missing, inbound stays off and token handling
continues. gc supplies `GC_CITY_NAME` and `GC_API_BASE_URL` for delivery.
The key holder must report the app's client id and its tenant through
`/v1/info`; that tenant says whose notices the box takes. The separate ingress
holds sealed notices until ack. No inbound port is needed on the box.

The tenant is the company's id or one of its domains. Microsoft names a
company by its id alone, on every notice, on every token and on the members of
a chat. For a domain the reader asks Microsoft's public sign-in service once
which id it has (`GET https://login.microsoftonline.com/<domain>/v2.0/.well-known/openid-configuration`,
without a sign-in: the `issuer` in the answer carries the id). It keeps the id
in `inbound.json` and compares with it from then on, so a later start does not
depend on that answer. Capital letters do not matter in the tenant, on a
notice or on a token. While the id is not known the state is `not-hearing`,
before the enrolment too, and the reader asks again after half a minute, or
after the time that Microsoft's answer names, up to an hour. On an enrolled box
what people write meanwhile comes in afterwards, from the ingress or from the
chats' history. The reason names the cause: Microsoft knows no company by that
domain, Microsoft did not answer, the key holder names no tenant, or the tenant
is neither an id nor a domain (`common`, for example). The adapter learns the
tenant together with a new token, so restart the service after a change of it.

`inbound.json` belongs to one app and one user. A change of the tenant alone
does not matter to it, once this version has started with the old one. For
another account or another app the reader stops, and the reason says so: move
the file away and restart the service. The new file begins at that restart, so
what people wrote before it does not come in.

Configure a Teams route in gc before enabling inbound. The pack supplies
no default route. For an offline box, put a prebuilt `gc-teams-adapter`
on PATH or populate the Go module cache before starting the service.

On first start the reader creates `inbound.json` beside `TEAMS_STATE_FILE`
with mode 0600. It holds the notification key pair, random clientState,
subscription, chat cursors, drop counts, the receipts of messages that gc
is still working on, the last 16,384 delivery results, the delivery keys of
each chat's last ten minutes, the times at which a chat is still to be
read again and those at which the account came into a chat or was taken out,
with the ids of the lines that count as written in between, and the time of
the last `gc teams resubscribe`. Preserve this
file across restarts and moves. The reader registers the clientState hash
before subscribing to creates, edits and deletes in the signed-in user's
chats. It requests 23 hours. A replacement keeps the old hash registered for
four hours.

Microsoft asks from time to time that a subscription be confirmed. If nobody
does it, "eventually change notification delivery pauses", and what people
write in the pause is never announced
([lifecycle notifications](https://learn.microsoft.com/graph/change-notifications-lifecycle-events)).
Microsoft gives no figure. On a test box the silence began about an hour
after the last confirmation (one measurement, 2026-12-25). One `PATCH` with a
new date confirms and renews, and the reader sends it

- at the latest 30 minutes after the last good `POST` or `PATCH`, also when
  the box's clock is set back or forward while the service runs. A call that
  fails makes it later, and so does a clock that was set back while the
  service was off (below);
- when the key holder has served a newer token than the one of that call. The
  reader looks every 20 seconds while it is not reading, so an idle one
  renews within a minute;
- on every `reauthorizationRequired` notice that passes the checks below, and
  with two hours or less left. A good call less than ten minutes old has
  answered a notice that lay in the inbox when it was made: one that waits
  there while gc or Graph is away is met again at every read. A notice that
  came after that call is answered when the ten minutes are over. A call from
  before the service's last start answers none.

It never calls `/reauthorize`: Microsoft asks not to mix the two calls. HTTP
404 means that the subscription is gone, and the reader makes a new one. Any
other failure is logged and shown by `gc teams status` with its time and the
HTTP status, or `no answer`, `not sent` or `answer without a subscription`.
The call is tried again after 30 seconds, or after the time that Microsoft's
answer names, up to an hour. Such a wait can hold a renewal past the 30
minutes, and the status then says `not-hearing` (below). The wait after a
`PATCH` does not hold the `POST` of a new subscription. Wakes do not make
the tries more frequent. After a failed `PATCH` the inbox is read all the
same. After a failed `POST` it is not read until one is good: without a
subscription Microsoft sends nothing new. The times of the last good and the
last failed call are in `inbound.json`, so a restart knows them. A file from
an older version has none, and the first cycle renews at once.

The box may not hear when

- the last good call is more than 45 minutes old, or there was none yet. The
  45 minutes are this pack's figure, a quarter of an hour before the silence
  on the test box;
- there is no live subscription: it was removed or its date passed, and the
  new one failed;
- the last good call lies ahead of the box's clock, because the clock was set
  back. The reader sees that at its next look and renews;
- the company's id is not known, or `inbound.json` belongs to another account
  or app (above);
- a notice of a message was thrown away because it failed a check (below), and
  no message was taken since. Microsoft then sends and the box refuses, so the
  times in the status look well. The reason has the count since the last
  message that was taken, also after a restart, and the time of the newest
  drop. The next message that passes the checks ends it. The reader then
  looks for what was thrown away before, as after a time without notices (see
  below): in every chat it knows, and in one that began since, for which the
  line can wait for the next daily look.

These drops do not count there. An item without the box's `clientState`:
nothing shows that it was meant for this box. A message that Graph refuses
with 403 or 404, or that gc refuses: it is in the number `dropped` alone,
because it says nothing about other chats. In a box with one chat that can be
every message. And a lifecycle notice, which is no message, unless it is not for
the box's company. A token that ended while the box was away, for ten minutes or
more, counts only until the chat's history was read, mostly in the same cycle:
then the line has come. When Graph refuses that chat, it goes on counting.

`gc teams status` then says `not-hearing` in place of `ready`, with the
reason, and `gc doctor` fails with the same words. Sending does not change:
the health header, the registration with gc and every send go by the sign-in
alone.

After such a time the reader looks for what was written meanwhile. In the
cycle of the renewal it reads every chat it knows, each from ten minutes
before its newest line, or from that line itself the first time after an
update from a version that did not go back. It lists
the chats once more to find one that began in between, at most once
between two daily looks and once after each `gc teams resubscribe`. When that
list fails, the messages go on and the list is tried again after 30 seconds.
The chats to read stay on disk until each is read, so a failure of gc or Graph
delays a message and does not lose it. A message that a late notice also names
is handed to gc once.

One case the reader cannot see: the clock was set back while the service was
off, and the last good call looks less than 45 minutes old although it is
older. The status then goes on saying `ready`. Unless a request of Microsoft's
waits in the inbox or comes, the renewal can wait until 30 minutes after the
start. In either case the reader does not look for what was written while
Microsoft was quiet: such a line waits for the next one in its chat or for the
daily look.

The box checks the state, signed validation tokens and content signature,
decrypts locally and sends plain text to gc with an item of the form
`teams:<chatId>/<messageId>`. The sender's name grants no permissions.
Root can list owners as
`{"owners":[{"tenantId":"<directory>","userId":"<object>"}]}`.
Both the file and its parent must be root-owned, free of symlinks at
those two entries, and writable only by root. Missing or untrusted lists
grant nothing. Other verified members of the account's own company are
`organization` unless guests: the account's own row in the chat's list of
members says which company that is, and not the key holder's tenant. Other
senders, including applications and unverified members, are `external`. The
reader skips the account's own messages and the chat's own events, such as a new
member or a new name: an item with Microsoft's `eventDetail`, on the notice or in
the chat's list, or with one of Microsoft's two type names for it. It names
attachments and reactions without downloading them.

A notice that fails a check is one line in the log, `Teams item dropped`, in
fixed words. `reason` names the check, among them `item shape`, `clientState`,
`company absent`, `company not ours`, `token list shape`, `token missing`, `token
unreadable`, `token key or signature`, `token time`, `token audience`, `token
company`, `token issuer or version` and `token publisher`. `kind` is
`lifecycle`, `notification` or `other`. A notification's line also says whether
there was a token list, whether the notice named a message and whether it held
sealed content. A lifecycle line also names the event, says which of the five
fields on Microsoft's page were there, in any capitals, and whether a token
list was, and counts the other fields. No value from the notice is logged, and
no name of a field that is not one of the five.

On a test box Microsoft's request to confirm (`reauthorizationRequired`) came
without a company, so it is dropped as `company absent`. The reader does not
need that request, because it confirms by its own clock, and the status does
not count it.

The reader drains the inbox at startup, on a WebSocket wake and every five
minutes. It reads the affected chat from ten minutes before its newest line,
because Microsoft's list can have a line later than a younger one, and hands
to gc only what it has not seen there. A chat that is new to the box is read
twice more, about half a minute and five minutes after its first notice: the
opening line can be written a moment before the event that announces the chat,
and its own notice may not come. The reader discovers
active chats once per 24 hours, and once more after a time in which the box
may not have heard. What was written while the account was not in a chat is not
handed to gc, however much of the history was shared when it was added: the
chat's own events name the account when it is added or taken out, and only they
make a line history. A line that Microsoft announces as new is always handed
on, and so is a later version of a line that was. Microsoft can list the event
of an adding late. Lines that need it then wait for two readings like those of
a new chat. If it is not there at the last one, they are handed on, old ones
too, with a line in the log: a new line can be among them. A replacement or more than four hours without a complete
read triggers catch-up for known chats. A new installation starts
at the time it first creates local state. For a retired certificate the
reader fetches the named resource from Graph.

The reader retries a gc refusal or an individual Graph 403 or 404 after
one second and again after two seconds. If refused again it logs the
reason (for example, `gc no_route`), counts the drop and acknowledges
the row once every item has a durable outcome. Service outages and failed
acknowledgements leave work for a later cycle. Microsoft can open the list of
a new chat later than it sends the first notice. A line that was dropped for
that comes with the first reading that finds the list open, whatever brings
that reading about, and is not counted any more.

gc can take a message and answer before it has finished. The reader then
goes by gc's own word:

| gc says | The reader | `gc teams status` |
| --- | --- | --- |
| still at work | asks for the receipt again in every cycle, for up to one hour, and never sends the message again. Other messages go on. | `waiting at gc`, after the hour `unconfirmed` |
| finished, with the whole text in every terminal. The agent may have been too busy to be seen starting on it. | acknowledges the message as delivered | not counted |
| held: a draft stands in the agent's input line and nothing was delivered | keeps the message and the later ones of that chat, and sends them again until gc takes them. Other chats go on. | `chats behind a draft` |
| finished, but part of the text or its submission is in doubt. Or gc started again and lost the receipt. | acknowledges the message and never sends it again, because the agent could get it twice | `unconfirmed` |
| not delivered | counts the drop and acknowledges the message | `dropped` |

While a message waits at gc or a chat stands behind a draft, a cycle comes
every 30 seconds, not every five minutes. The ingress keeps the row of such
a message unacknowledged, for up to 72 hours. After that the reader finds a
kept message in the chat's history. See
[T4 measurements](docs/MEASURE.md#t4-inbound) for the recovery rules.

### Notices without a proof token

`gc teams status` says that notices came without Microsoft's proof token, and
the log has `token missing`. The list `validationTokens` was absent, null or
empty then. The box cannot tell such a notice from one that somebody made up,
so it drops it.

Microsoft names one cause, in "Application configuration for notifications" on
its page about
[change notifications with resource data](https://learn.microsoft.com/graph/change-notifications-with-resource-data#application-configuration-for-notifications)
(read 2026-12-31). The app is limited to assigned accounts in the company:
"Assignment required?" is on for it, which is `appRoleAssignmentRequired`. One
of two steps ends that. Both are the company's administrator's, and nothing
has to be done on the box:

- Turn it off. Microsoft recommends this. In the Entra admin center: Enterprise
  apps, All applications, the app, Properties, "Assignment required?", No,
  Save. Other people of the company can then sign in to the app with their own
  accounts.
- Leave it on, and give Microsoft's service "Microsoft Graph Change Tracking"
  (`0bf30f3b-4a52-48df-9a82-234910c4a086`) an app role. Microsoft shows how to
  assign one service to another under "Restrict access to an app (resource) by
  assigning other services" on its page about
  [restricting an app to a set of users](https://learn.microsoft.com/entra/identity-platform/howto-restrict-your-app-to-a-set-of-users):
  by a command, not in the admin center. This pack has not tried it.

Then one line from a person shows whether it helped. When that one gets
through, the dropped lines come in with it, as above.

When the status still says so after that line, run `gc teams resubscribe`. It
ends the box's subscription at Microsoft and makes a new one, and the dropped
lines come in from the chats' history. They are no sign that it helped. The
next line from a person can be one. Before it, note `Last notice` and the
reader's `dropped` in `gc teams status`. It helped when the status then says
`ready`, `Last notice` has moved and `dropped` has not grown.

## What the customer's admin does

1. Create the work account the box will use, and assign it a licence that
   includes Teams. A personal Microsoft account cannot use Graph's chat
   calls.
2. Consent, for that account, to `offline_access`, `User.Read`, `Chat.Read`
   and `ChatMessage.Send` on the app registration the box signs in through.
   None needs admin consent under Microsoft's default policy; a tenant on the
   "microsoft-user-default-low" policy needs the admin to grant it. Whoever
   limits the app to certain accounts reads "Notices without a proof token"
   above first: messages may not arrive then.
3. Sign in as that account once, on the box's connect step. The admin holds
   the account's password and second factor; the box never sees them.
4. Start the group chat in the customer's own tenant, with the account in
   it, and add the people from outside the tenant.
5. Leave external access on for the outside organizations, as it is by
   default.

## Not built yet

- Reaction handling and file downloads.
- The owner-page lines for a lapsed sign-in and for a box that does not hear.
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
(cd teams/adapter && go vet ./... && go test -count=1 ./...)
(cd teams && python3 -m pytest tests -q -p no:cacheprovider)
```

The Go tests use a fake key holder on a Unix socket and loopback fakes for
Graph, signing keys, the ingress and gc. Building from source requires the
pinned Go modules for HTML, WebSockets, JWT verification and Unix file access.
