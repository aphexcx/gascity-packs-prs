# gchat

## Arrival reactions and stopwatch

`ACK_REACTION` is empty (off) by default. Set it to `jev` to send only the
message's text to TypeSafe, cut to 1,000 Unicode characters after the same
secret redaction as Slack's,
using `JEV_API_KEY`; no sender, room, IDs or attachment bytes are sent. Jev
chooses from the arrival rows of `reactions.json`; absent credentials, unusable
catalogs, timeouts and unusable answers use the fixed eyes reaction. Before a
text is sent, a one-time code in it (an owner code, or a join or removal
approval code) is cut out, alone or inside a sentence, when it has one of these
shapes: the code as the owner page shows it, pasted as one run, in groups of
four, or split by Chat's formatting marks or invisible marks. A message that is
all code is not sent at all and gets the eyes reaction. Ordinary words can have
a code's shape and are cut the same way: a message made only of words with no
I, O, 0 or 1, ten letters or more in all, is not sent, and a single such word of
ten letters or more, or a run of such four-letter words, is cut from a longer
text. Some codes can still reach the provider; these are the known cases, not
a proof that no other shape passes. A code that its writer splits by spaces or
punctuation into pieces that are not groups of four, inside a sentence or alone
beside one punctuation mark or emoji, can go unfound and be sent whole, and so
can a code written with letters that only Unicode normalization maps to the
code's alphabet (mathematical bold, circled letters, the Kelvin sign). A code
whose last group of four runs into the next word, or with some letters typed
as look-alikes from another script, can leave most of its characters in the
text. A code glued to the end of a secret-shaped token, or written after the
word "Bearer", in a longer text can leave its last four characters in the
secret redaction's mark, as every token does.

A fixed arrival row's `slack_name` also works in every adapter. Claim rows,
`auto`, `model`, and unknown names are rejected at startup. With an unusable
catalog, only `jev` and `eyes` are available. `ACK_SCOPE=addressed` is the
default; `all` includes delivered room messages. Own messages, bots, mutations,
reactions, keeper events, replays, duplicates, and messages over 60 seconds old
are excluded. A durable attempt marker prevents a second acknowledgement after
a restart, even if a channel response was lost; markers older than a day are
removed at start and once a day. Acknowledgements are never removed.
`ACK_SCOPE` is read only when `ACK_REACTION` is set; unset, any value starts as
before this feature.

The adapter env file overrides inherited values; otherwise `JEV_API_KEY` comes
from the process environment. Key changes require an adapter restart. Status
reveals only whether a key is set. `JEV_API_BASE_URL` defaults to
`https://api.typesafe.ai` and requires HTTPS (local HTTP is allowed for tests);
`JEV_MODEL` defaults to `jev-latest`. There are at most four concurrent choices,
each with a budget of 1,500 milliseconds from first sight. Delivery to gc runs
independently of choices and channel requests. The reaction request target is
two seconds from first sight; channel confirmation can take longer.

Google Chat keeps one shared reaction pace of five requests per second, without bursts; with `ACK_REACTION` unset the mayor's own reactions keep the earlier gate at the same rate. At twelve simultaneous messages, that pace cannot fit every request inside two seconds; overflow uses eyes, stays queued, and records the actual confirmation time.

While choices are pending, the scheduler counts backward from each message's two-second deadline. It abandons a choice only at the latest safe slot; a lone message retains its full 1,500 milliseconds. Ready choices use available slots immediately.

Google words times use the message's create time. With `ACK_REACTION` unset the stopwatch makes no Google call of its own, so a message in a space whose kind is not yet known gets no inbound line. State defaults to the directory containing the effective `GCHAT_STATE_FILE`; supply `--state-dir` when the adapter env file overrides that path.

The stopwatch runs even with acknowledgement off. It writes monthly UTC
`stopwatch-YYYY-MM.jsonl` files with mode 0600, containing coordinates and
timestamps only. Inbound lines include the first 12 SHA-256 hex characters of
the running binary, or `unknown` with one warning when it cannot be read; the
adapter starts either way.
Reaction lines record the first confirmation, actor and adapter choice method;
words lines record posts. An unwritable journal warns once and delivery continues.
Lines are written by one background writer with a queue of 1,024 lines, so no
delivery or post waits on a disk flush; a full queue drops the line with that
one warning, never a message.
The adapter never deletes these files. `GC_SERVICE_STATE_ROOT` overrides the
timing directory for every adapter.

Run `gc gchat stopwatch` with the pack's installed alias. It requires Python 3.11+
and needs no running adapter.
With city context it discovers the service's state directory when present.
`--state-dir DIRECTORY` selects a custom directory; `--since TIME` and
`--until TIME` filter inbound channel timestamps inclusively; `--json` prints
the same numbers as JSON. Each release reports count, nearest-rank median and
p90 seconds to the first reaction and first words, plus messages older than an
hour without words. A reply answers all waiting messages in its conversation
and thread; torn journal lines are skipped.

## What it is

A reusable Google Chat provider pack for Gas City. One Workspace user identity
speaks for the city's agents. It receives DMs, messages in joined spaces,
edits, deletions, reactions and attachments through Workspace Events API and
Pub/Sub streaming pull. It sends text, files and reactions through the Chat API.
There is no public listener or webhook URL. gc supervises the Go adapter and
proxies its private Unix socket.

DMs always wake the bound agent. Spaces default to every message, with a
per-space `mentions` option. A `mentions` space delivers a tag of the identity
and a person's untagged reply in a thread where the identity posted earlier.
Unbound conversations route to the configured default agent; `gc extmsg bind`
can route individual conversations elsewhere. Every agent uses the same
visible identity, without a name prefix. A second identity runs as a second
service (see A second account). Cards, dialogs and slash commands are outside
this version.

## Google-side setup

- [ ] A Google Cloud project in the company's Workspace, with the Google Chat API, Google Workspace Events API and Cloud Pub/Sub API enabled.
- [ ] OAuth consent screen: user type Internal; an app name chosen with care.
- [ ] Chat API configuration (Google Chat API, Configuration tab): application name (25 characters at most), an avatar URL (HTTPS, square PNG or JPEG, 256 pixels or more) and a description (40 characters at most); interactive features left off. Google requires this before any create, update or delete call, even as a user, and attributes those writes to this name.
- [ ] Markup syntax (same Configuration tab): either value. Google gives a newly created Chat app Markdown and an older one Chat, and every message the adapter sends states Chat markup (`MARKUP_SYNTAX_CHAT`), so its formatting and `<users/ID>` tags read the same under both. Numbered lists and tables have no Chat markup, so they show as plain text, as in every project saved as Chat; a list number (`1. `) is sent with a no-break space after it, so a reader that takes the message as Markdown does not make it a list and drop the number. A Markdown link reads `label: address`, or the bare address when the label is the address: Chat shows the `<url|label>` form as plain text in a message sent as a person, and the adapter sends as one (see Text formatting).
- [ ] An OAuth client of type Desktop app; its JSON placed on the city machine at the path in `GCHAT_OAUTH_CLIENT_FILE` (mode 600), never sent through chat.
- [ ] A Pub/Sub topic; `chat-api-push@system.gserviceaccount.com` granted Pub/Sub Publisher on it.
- [ ] A pull subscription on the topic, acknowledgement deadline 60 seconds.
- [ ] The identity's user account granted Pub/Sub Subscriber on the subscription (or the project).
- [ ] Project id, topic and subscription names into the secrets file; `gc gchat auth` at the keyboard; the route line into `city.toml`; `gc reload`; the live checklist.

Seen live: the `spaces/-` subscription delivers the identity's membership in
a space joined after the subscription was created. The message that added
the identity was older than the recorded join and did not arrive on the live
stream; the first history read now reaches back for it. Whether later messages
in a newly joined space arrive on the live stream at once remains unmeasured.
Also to confirm: end-to-end event latency and whether the sender's email is
present under user authentication.

Use an account belonging to the agent identity. An External consent screen in
Testing issues refresh tokens that expire after seven days; use Internal for
this Workspace deployment. Consent requests `chat.messages`,
`chat.spaces.readonly`, `chat.memberships.readonly`, `pubsub`, and `openid`.
The last scope supplies the identity's numeric user ID at sign-in, allowing
inbound delivery before the first outbound message.

The `pubsub` scope is a Google Cloud scope, so this sign-in falls under a
Workspace's Google Cloud session control (Google's page: "Set session length
for Google Cloud services", support.google.com/a/answer/9368756). When the
session length the admin set runs out, Google refuses the next refresh with
`invalid_grant`, error subtype `invalid_rapt` ("reauth related error"); the
adapter enters `needs-sign-in` and mails `gchat: credentials` naming
`invalid_rapt`. Google's page gives these cures: sign in again (`gc gchat
auth`) to start a new session; have the admin add this OAuth client to the
trusted apps list and tick "Exempt Trusted apps" when setting the session
length; or have the admin pick a longer reauthentication frequency (one hour
at least, 24 hours at most), which can differ by organizational unit or group.
A service account is the road that does not lapse: the key holder below (a
service account with domain-wide delegation) mints each token from its own key,
with no user session for this control to end.

## Managed credentials (a key holder)

A headless machine can use desktop consent with a browser elsewhere and a
secure loopback callback tunnel or operator-assisted relay; see boxboxbox's
[Google onboarding skill](../../skills/google-onboarding/SKILL.md). A browser's
localhost is not the remote box. When another process on the machine already
holds a credential for the identity, such as boxboxbox's key holder (a service
account with domain-wide delegation, serving one Workspace user over a Unix
socket), the adapter can take its tokens from there instead:

```sh
GCHAT_TOKEN_SOURCE=keyholder
GCHAT_KEYHOLDER_SOCKET=/run/boxboxbox-keyholder/keyholder.sock
```

replaces `GCHAT_OAUTH_CLIENT_FILE` and the token file. The key holder must
answer `POST /v1/token {"scopes": [...]}` with `{"access_token", "expires_at"}`
(milliseconds since the epoch) or `{"error": "<code>", "detail": ...}`, and
`GET /v1/info` with `{"subject": "<address>"}`. The adapter asks it for
`KeyholderScopes` (`adapter/internal/token/scopes.go`): the Chat and Pub/Sub
scopes without `openid`, plus `directory.readonly`, which finds the identity's
own Chat id in the Workspace directory (without it, the id is learned from the
first outbound message). `gc gchat auth` then
belongs to the key holder's enrollment (on boxboxbox, `boxboxbox-google
enroll`), and `auth --check` asks the key holder for a token. A permanent
refusal (`delegation_not_authorized`, `subject_not_found`) is `needs-sign-in`
with the usual notice, retried every 30 seconds without a restart; a Chat
refusal of a token the key holder still mints (Chat app not configured, Chat
off for the user, a new user with no conversation yet) stays `initializing`
with one `chat-access` notice and keeps retrying. The Pub/Sub topic,
subscription and grants in the checklist above are still needed; boxboxbox's
key holder creates them.

To enable accepting room invitations, add one permission only when this
feature is needed. This box cannot accept invitations yet. A Workspace super administrator must open Google Admin console > Security > Access and data control > API controls > Manage Domain Wide Delegation, edit this client's entry, add https://www.googleapis.com/auth/chat.memberships beside the existing permissions, and click Authorize; changes can take up to 24 hours.
Google describes this permission as "View, add, update, and remove members
from conversations in Chat." The adapter uses it only to join one invited
conversation: a room after the owner's yes, or, by the rule described below, a
teammate's direct chat that Google shows as an invitation, with no owner's yes.
A person's first direct chat that stays closed is no reason to add it: this
permission does not open one. The box's key holder must also hand out that permission. If it refuses the scope:
"This box is not set up to hand out that permission yet. Whoever runs the box updates it or turns the permission
on; the admin's step alone will not help." Only `delegation_not_authorized`
means the admin's step above. Other permanent refusals name their code in
`permission_error` and say: "The permission could not be given for another
reason. The admin's permission step will not fix it; nothing changed."
The key holder and the customer's own setup instructions live
outside this repository. Desktop consent stays unchanged and cannot use join.

`gc gchat join --check` checks only that permission. To accept one invitation,
use `gc gchat join --space spaces/ID --request`, ask the owner in a direct
message naming the room and its exact id as Google gives it. Ask the owner
to reply with the returned code alone, nothing else, and pass that reply as
`gc gchat join --space spaces/ID --yes spaces/DM/messages/ID`. The code is
random, belongs to that room, and expires after 24 hours. The approval record
stores only its hash, and the join audit contains no code. The saved text of an
incoming message may contain the code, and so may that of an outgoing one still
being sent or recorded, or finished before the adapter dropped such text. A new
request replaces it. The adapter checks the sender, the direct
message's room and creation time, and that the whole reply is the code (letter
case and surrounding whitespace ignored), then saves its use before
one write naming the identity herself. An already joined room needs no yes
and no write permission. A lost write answer is reported as an unknown outcome;
the next run reads membership before any new write.
The skill gives the owner's ask and the rule after no or silence.
A token with too little time left is refused before approval is used; nothing
changes, and the same owner's yes can be retried with a usable token.
A create answered HTTP 403 PERMISSION_DENIED or HTTP 400 FAILED_PRECONDITION
reports Google's answer and says the cause is not known yet; it does not
promise that an organization setting will fix it.

`gc gchat join` does not open a person's first direct chat with the identity.
Measured on 2026-12-30 with two accounts of one Workspace: Google refused the
read of the identity's own membership there (403 PERMISSION_DENIED), where the
command stops, and also the one write (400 INVALID_ARGUMENT, "Can't create
memberships in direct messages between human users or with an app.").

What opens such a chat is one press on Accept in Google Chat, signed in as the
identity. Before the press, check the person's address; for a person outside
the organization, ask the owner and press only after a clear yes. The steps are
in the google-chat skill, under "A person's first direct chat".

The command keeps a rule for a teammate's direct chat, should Google ever show
one as an invitation. By the answer above, Google would refuse that join too.
After Google shows the identity INVITED, and only then, `gc gchat join --space
spaces/ID` with no other flag tries the join, with no owner's code, when all
five of these hold: Google types the conversation DIRECT_MESSAGE; one read of its
members gives exactly one member who is not the identity, and that member is a
human; that member's domain id, as Google
gives it, is not empty; the identity's own domain id, as the adapter learned
it from Google on the identity's own messages, is not empty; the two are
equal. The permission is asked for and the one write is made as for a room,
with no request and no owner's message, and the identity is read again just
before the write. A box with no owner tries it too. With `--request`
or `--yes` there, nothing is minted, used or sent, and the answer is
`no_code_needed`. In every other case the join above is unchanged and the
owner's code decides: a room, a group chat, a direct chat with a person
outside the organization, a failed or empty read of the members, more than
one other member, or an empty domain id on either side. Google's domain id
alone decides; `GCHAT_ORGANIZATION_DOMAIN` and addresses play no part. The
join's attempt record and its `gchat join` log line carry `basis`:
`owner_yes` once an owner's yes was used, `teammate_direct` once the bare
form met the five conditions. Other attempts carry none, a `no_code_needed`
answer included, and the command's answer never carries it. UNPROVEN: that one
read of its members answers an invited identity and carries the other member's
domain id, and that a box has learned its own domain id. If Google does not show
such a chat INVITED, this rule never fires. If the read of its members fails
or gives no domain id, or the box has not learned its own, the chat needs the
owner's code.

UNPROVEN: Google's pages do not say that creating one's own membership
accepts an invitation to a room. For a room, this command has only fake
coverage and awaits a real proof call. Updating the pack alone preserves the
permissions requested at start, all existing commands, inbound delivery,
health, and existing ledger fields. The only new command is `join`; until both
the admin and key holder allow the permission, it explains what is missing and joins nothing. Its
optional approval and attempt records are dropped by the released adapter
on rollback, leaving its existing records intact. The pack version is unchanged.

## Install

Requirements: gc with schema-2 packs, `proxy_process` services and the extmsg
API; a Unix platform with advisory file locks; Go 1.27.2 or newer for builds;
POSIX sh, curl, jq, and the standard `od`
and `tr` utilities. Python 3.11+ runs the stopwatch command and wrapper tests. The source
module is independent; no global Go install step is required.

1. Place the pack at `packs/gchat`. Import it under the binding `gchat` in the
   city's `pack.toml` (adjust the source path if stored elsewhere):

   ```toml
   [imports.gchat]
   source = "./packs/gchat"
   ```

2. Create `<city>/.gc/services/gchat/secrets/env` and the adjacent
   `<city>/.gc/services/gchat/config.toml` using the examples below. Keep the
   secrets directory private and the env and OAuth client JSON files mode 600.
   Use absolute paths to files and the API base URL for this city.
3. Paste the block from [city-fragment.toml](city-fragment.toml) into
   `city.toml`. The pack parser does not accept extmsg configuration inside
   `pack.toml`. The route is required to wake an agent.
4. Build once with `(cd packs/gchat/adapter && ./build.sh)`, then run
   `gc reload`. A missing token leaves the service in `needs-sign-in`, with
   health and status still available. Launchers rebuild a missing or stale
   binary from the local sources.
5. On the city machine, run `gc gchat auth` and complete consent in the browser.
   This command works while the service is stopped. The running service watches
   the token file and accepts a validated replacement without a manual restart.
6. Run `gc gchat auth --check`, `gc gchat status`, and `gc doctor`.
   The pack's doctor stops at the first failure: secrets, token refresh,
   subscription `ACTIVE`, then a gchat default route in `gc config show --json`.

gc supplies `GC_API_BASE_URL` to pack commands. Ordinary commands never source
secrets; the service reads its own configured API base from the env file.

Live checklist after installation: list spaces; DM round trip; a message in an
`all` space; a mention, and an untagged reply in a thread the identity posted
in, each in a `mentions` space; a reply in the correct thread;
a file and a reaction each way; join a new space and receive its first message;
observe subscription renewal; restart and observe catch-up; measure latency.
Verify a paginated catch-up clamped to the 28-day event window, including an
event near the moving retention boundary between pages. Compare the
`identity_user_id` from `auth --check` with the first created message's sender.
Explicitly verify DM threading: this version sends `thread.name` without the
named-space reply option, and the live test must confirm Google's behavior.

## A second account

A city can speak in Google Chat as a second Workspace user beside the first,
also one of another company. Each account is a service of its own: its own
sign-in, state, topic, subscription and spaces. One config file still holds one
`[[identity]]`; a second block in it is refused at the start (an adapter before
this version took it and never served it).

1. Do the Google-side setup for the new user: a topic and a subscription of its
   own, and the subscriber grant. The same OAuth client can serve both users. A
   user outside the client's Workspace needs a consent screen of type External;
   Google can then warn that the app is not verified, and that user's admin can
   have to mark the app as trusted.
2. Import the pack `gchat-2` from the same commit as `gchat`:

   ```toml
   [imports.gchat-2]
   source = "./packs/gchat-2"
   ```

   It runs the adapter of the `gchat` folder beside it.
3. Write `<city>/.gc/services/gchat-2/secrets/env` and
   `<city>/.gc/services/gchat-2/config.toml` as for the first account, with
   another `name` in `[[identity]]` (letters, digits, dot, dash, underscore) and
   a copy of the OAuth client file in the new `secrets` folder. A secret or
   state path that leads into the other service's folder is refused, in both
   directions. A default route in `city.toml` that names an `account_id` covers
   that account only; the second one needs its own.
4. If the `gchat` pack was updated in place, restart its adapter first: `gc
   service restart gchat`. gc keeps a running service whose settings did not
   change, and an adapter from before this version would tell every message
   again. The second service does not start beside such an adapter; its log says
   so. A `gc-gchat-adapter` found on `PATH` must be built from this version too.
5. `gc reload`, then `gc gchat auth --account NAME`, `gc gchat auth --account
   NAME --check` and `gc doctor`.

**Which account a command is for.** Every command takes `--account NAME`; for
`auth`, `state`, `status` and `stopwatch` it comes first. Without it:

- an answer or a reaction goes out by the account that told the city of the
  message;
- a send goes out by the only account in the space; if both could be meant, or
  neither is known there, nothing is sent and the refusal gives both names;
- `read`, `resolve` and `spaces --space` follow the same two rules, and every
  other command, `join` too, means the first account. A command that falls back to the
  first account says so on stderr. `status` shows both, the first one first.

A second service that does not run takes nothing from the first: one that was
refused, still waits for the first, or has said nothing for some minutes.
`status` names it in one line, and a command means it only by `--account NAME`,
by a message it told, or by a space it is in. So `gc gchat auth --account NAME`
still reaches it, and nothing meant for it goes out under the first account's
name: an answer to its message fails, and a send to a shared space asks which.
What it told stays with it: an edit of such a message reaches the city when it
is back. If it was signed in as the first one's Google user, sign it in as its
own with that same command, and it runs again.

The commands printed in the second account's turns and mails carry its name.

**A message both accounts see** reaches the city once, and its edits and
deletions go the same way. The account it is meant for tells it: the one it
tags, or else the one that last wrote in its thread. A message for neither, or
for both, is the first account's, so one room is not answered under two names.
If the account it is meant for does not take it within three seconds, the other
tells it. Those seconds are for a gap, not a way to choose: where the second
account is meant to speak in a room, take the first one out of that room.

A message that tags one of the two accounts stays with that account also while it
is busy, because an answer under the wrong name is worse than a late one (in one
city 73 of 1,024 messages stood behind another one for longer than three
seconds). The other account notes it and goes on, and tells it only when the
tagged one was not ready for two minutes (stopped, signed out, or a POST hangs),
or had nothing in hand for two minutes and still did not take it, as after it was
taken out of the room. When the note cannot be written, the message is not
acknowledged, and Google brings it again. What one account writes or reacts is not told by the other. A space set
to `mentions` for one account leaves its other messages to the other account.

An account keeps the order of the messages it tells itself. One that waits, for
example because gc did not answer its POST, does not hold back what the other
account tells in the same room. While a POST of one account hangs, the other one
takes the messages meant for it in the rooms both are in, those that tag it after
about two minutes and the others after those three seconds, except in a room that is set to `mentions` for the other one. Such a POST
can last two minutes and come again about every three (see Delivery
uncertainty).

**What the two share** is the folder `<city>/.gc/gchat-accounts`: the services'
names, account names, Chat user ids, subscriptions, space ids and when each was last ready, and for
thirty days which service told or wrote a message and which one last wrote in a thread.
When a second account comes, the first one writes down its last day, and goes on
writing for as long as the folder is there, also while the second one is down.
It holds no secret, no text and no address, and does not exist in a city with
one account. Uploads come from the one `upload_root`; received files go to
`.gc/gchat-2-media`. Two services with the same account name, subscription or
Google user do not both run: the second one stops, and its log says why.

**A sign-in that lapses.** The session control described under Google-side setup
is set by the admin of the user's own Workspace, so the second account can have
another limit than the first. Google's cures are the same: that admin marks the
OAuth client as trusted and ticks "Exempt Trusted apps", or a key holder mints
the tokens.

**To take it out**, first look at `gc gchat status --account NAME`: a message
counted there as `pending` or `unresolved` stays there, and once the service is gone
nobody posts it or mails about it. Then remove the import and reload, and delete the folder
`.gc/gchat-accounts`. The first account then tells every message again. Its own folder keeps the sign-in until you revoke it at Google; the two
accounts can share one OAuth client, so revoke as the second user only.

## Secrets and settings

Secrets at `<city>/.gc/services/gchat/secrets/env`:

```sh
GCHAT_PROJECT_ID=example-project
GCHAT_PUBSUB_TOPIC=projects/example-project/topics/chat
GCHAT_PUBSUB_SUBSCRIPTION=projects/example-project/subscriptions/chat
GCHAT_OAUTH_CLIENT_FILE=/absolute/path/client.json
GCHAT_TOKEN_FILE=token.json
GC_CITY_NAME=examplecity
GC_API_BASE_URL=http://127.0.0.1:8372
GCHAT_OWNERS=dana@example.com,cfo@example.com
GCHAT_ORGANIZATION_DOMAIN=example.com
```

The last two are optional and drive the provenance frame, the first line of
every turn: `[from: Alice Example <alice@example.com> | organization | item
gchat:spaces/AAA/messages/BBB]`. The item is the message's own resource
name: what the agent passes to `boxboxbox-google mail --for` so the key
holder can verify who asked at the source.
`GCHAT_OWNERS` lists owners by address or Chat id (`users/123`) in a city
that is not a box (see Owners on a box, below);
`GCHAT_ORGANIZATION_DOMAIN` makes senders with that mail domain the
organization. Addresses come from the Workspace directory (People API,
`directory.readonly`, which the key holder source requests); a desktop
sign-in has no directory scope, so the frame shows the Chat id and the
organization is the Workspace domain the identity's own messages belong to,
learned from the first one it sends. Bots and deleted users are always
external. Invisible characters are removed from the text and counted in a
trailing `[N hidden characters removed]` line; `gc gchat read` history
returns the text without the frame.

**Owners on a box.** Where root's directory `/run/gchat-owner-claim`
exists, owners come from root's file alone: the copy `owners.json` there,
which the box's root-side door writes. The adapter trusts it only because
root owns it: a regular file, not a link, owned by root, that neither its
group nor others may write, at most 16384 bytes, in a directory that passes
the same test, holding exactly a version and at most 50 owners by Chat id.
A copy that fails is no copy, and the box then has no owner. The adapter
ignores any owner `GCHAT_OWNERS` names there and says so in one log line,
`gchat owners settings ignored`. The path is fixed in the adapter: no
setting, environment variable or flag moves it or relaxes the rule. The
adapter's state holds no owner, no claim and no try, so a restore, a reset
or a backup made by hand changes no owner.

A new owner comes by a one-time code from the owner page, and by nothing
else. The person sends it alone to the mayor in a direct chat. Before the
mayor sees that message, the adapter hands the code, the sender's Chat id and
the message's name to the door on `/run/gchat-owner-claim/door.sock`; the
door decides, and the turn ends with one fixed line saying what it answered.
`gc gchat owners` lists the owners and removes one after an owner's yes. The
last owner may be removed; the box then has no owner until a code from the
page, or until a restart or an image update, after which root trusts the
folder it finds. `gc-gchat-adapter owner-claim-check` prints `owner-claim 1`
only while the door answers, and the box's helper gives no code without it.

A city that is not a box has no root directory: its owners are the ones its
settings name (`GCHAT_OWNERS`), as before, and no owner code is ever taken
there. The door is the box image's part, not this pack's; this adapter was
tested against a stand-in door only.

Filling an incomplete sender costs one GET for each new sender, bounded at 3 seconds, inside the gate (no call for a message or a reaction of a sender the cache holds), and a sender is asked again after 1 hour, a failed one after 10 minutes.
Whether the message and membership GETs return both fields is UNPROVEN, and the rule can classify a sender whose name is still missing.

All keys except `GCHAT_TOKEN_FILE` are required, with `GCHAT_OAUTH_CLIENT_FILE`
replaced by `GCHAT_TOKEN_SOURCE=keyholder` and `GCHAT_KEYHOLDER_SOCKET` for
managed credentials. The token defaults to
`token.json` relative to the secrets directory; `auth` writes it atomically.
Keep values literal `KEY=VALUE`, with optional single or double quotes. Use
full paths rather than shell expansion, and put comments on separate lines.
The file contains credentials and must never be committed or sent through chat.

The service resolves its env file from `GC_GCHAT_ADAPTER_ENV`, then
`$GC_SERVICE_SECRETS_DIR/env`, then `~/.config/gc-gchat-adapter/env` for standalone
use. Auth and doctor use the same order; when gc supplies only `GC_CITY_PATH`,
they derive its `.gc/services/gchat/secrets` directory. Explicit overrides win.
Settings are at `<secrets dir>/../config.toml`; the standalone home fallback
instead uses `~/.config/gc-gchat-adapter/config.toml`. A missing settings file
uses defaults, but create it before changing wake policies with `spaces`.

Settings example:

```toml
join_reachback = "5m"

[defaults]
wake = "all"

[[identity]]
name = "example"
agent = "mayor"
token_file = "token.json"

[[space]]
id = "spaces/AAAA"
wake = "mentions"

[media]
inbound_dir = "/absolute/path/examplecity/.gc/gchat-media/inbound"
upload_root = "/absolute/path/examplecity/.gc/gchat-out"
max_bytes = 209715200
max_attachments = 20
max_total_bytes = 2147483648
```

Configure one identity; a second block is refused (see A second account). Its name is gc's `account_id`; omit `token_file` to use
`GCHAT_TOKEN_FILE`. If the identity section is absent, the account ID defaults
to `default` and the agent to `mayor`. Settings reload on change after validation.
Media defaults to the city paths shown above; uploads must be inside
`upload_root`, without symlinks, and at most 200 MB. Inbound attachment text
includes its local path and MIME type, or an unavailable reason; Drive
attachments remain links. One message carries at most `max_attachments` (20)
downloaded files, and the store under `inbound_dir` is capped at
`max_total_bytes` (2 GiB); past either bound the attachment is reported
unavailable instead of stored. Nothing is deleted to make room, and nothing
expires by age, so a full store needs a decision, not a background sweep.
The root-level `catchup_budget` setting defaults to
50 records per space per pass; it is a budget, not a truncation limit.

When the adapter learns that a message was deleted, it removes the attachment
files it saved for that message, including copies saved by history reads and
edits. An accepted edit removes only the saved files of attachments it no
longer carries. Files saved before this change have no attachment link: an
edit leaves them, and a message deletion removes them. Attachment resource
names are assumed to stay the same across edits (UNPROVEN). If Google changes
a kept attachment's name, its earlier paths stop working and the edit saves
a fresh copy. Text edits and history reads still save additional copies.

Failed removals remain in the ledger and are retried at startup and every
five seconds, independently of credentials, registration, subscriptions and
history recovery, without holding later messages. Configured media roots are
remembered across settings reloads and restarts, so a deletion also reaches
copies in earlier stores. Attachment links use a digest scoped to their store;
while a filename has pending removal debt, new downloads choose another name.
Each copy's link records the snapshot revision it came from; a delayed edit
cannot remove a copy from a newer snapshot. Links from an older ledger without
that source revision are treated as older than any edit. Catch-up snapshots
reconcile saved copies before delivery deduplication.
An edit checkpoint keeps its revision across a crash, preventing older edits
from restoring removed attachments. Directory removals are synchronized before
their ledger obligation is cleared; synchronization failures remain retryable.
Cleanup does not hold the health lock while waiting for downloads, so a
credential or settings reload can cancel a stalled download. The adapter log
reports the message id, removed count, and, on failure, a remaining count and
one cause word; `remaining=-1` means the directory could not be inspected.
Links and nested folders are left in place and reported for operator attention.
The first start after an update leaves files of past deletions alone: only
cleanup obligations recorded by the new code are retried. A rollback to the
released adapter drops these obligations, attachment links and remembered
media roots. Fields understood by that adapter remain, and it does not remove
saved attachments.

Only the adapter's saved files are removed. Ledger text, turns already sent
to the mayor's session, and copies made elsewhere remain. Deletions in rooms
the mayor has left, or during outages longer than Google's event retention,
cannot be learned; files of a room the mayor leaves stay. Commands, settings,
Google subscriptions and deletion turns are unchanged. A merge changes no
box; adoption needs a separate adapter release and image or pack update.

The root-level `coalesce_window` setting is a Go duration string from `"0s"`
to `"60s"`, default `"8s"`. Room chatter waits this long from the first act,
then arrives as one turn. `coalesce_window = "0s"` restores individual turns
with their original text and ids. A validated settings replacement reloads it
with the other settings. Remove this key before rolling back to 0.5.0,
whose settings loader refuses unknown keys, as with `first_start_history` below.

The root-level `first_start_history` setting optionally includes a short history
window on first start or reset. It is a Go duration string, from `"0s"` to
`"168h"` inclusive; write `"24h"` for a day, not `"1d"`. Omit it to start at
the first successful subscription attempt. Set it before connecting; changing
it after a subscription has been recorded does not change the saved history bound.
Remove this key before rolling back to 0.5.0, whose settings loader refuses
unknown keys. The older ledger reader drops the floor, per-space starts and
inventory boundary, keeps saved cursors, and recognizes skipped acts as non-turns.

Optional endpoint/path overrides for tests and private deployments:
`GCHAT_CHAT_API_BASE`, `GCHAT_EVENTS_API_BASE`, `GCHAT_PUBSUB_ENDPOINT`,
`GCHAT_OAUTH_AUTH_URL`, `GCHAT_OAUTH_TOKEN_URL`, `GCHAT_PEOPLE_API_BASE`,
`GCHAT_MEDIA_DIR`, `GCHAT_UPLOAD_ROOT`, `GCHAT_STATE_FILE`. Export overrides in the service process;
OAuth URLs can also be read from the env file by standalone auth.

The five URL overrides must be `https`, or plain `http` on this machine
(`127.0.0.1`, `::1`, `localhost`), with no credentials and no query. The Chat
base carries the identity's bearer token and the token URL the OAuth client
secret, so a plaintext host leaks a credential rather than reaching a mirror:
the adapter refuses to start and names the key. `GCHAT_PUBSUB_ENDPOINT` is an
unauthenticated `host:port` and is refused off this machine for the same
reason — events would arrive from anyone. Both exist for the in-memory fakes.
A relative `GCHAT_STATE_FILE` resolves beside the env file, consistently for
the service and offline recovery commands.

## Never silent (opt-in)

Set `NEVER_SILENT=on` to enable notices for newly admitted human messages addressed to the mayor. It is off by default. Edits, deletions, reactions, bots and recovery traffic do not start notices. A busy mayor is never reported just for taking time to reply.

An act older than its history bound starts no notice, and a message whose attempt the first load retired earns none.

The adapter knows `not_delivered` when it stops trying, or observes three continuous minutes of definite delivery failures or connection/dial errors, city-not-found responses or server errors. A successful HTTP response saying pending resets the failure wait. An uncertain stopped delivery raises operator mail immediately but waits three minutes without a session reply or reaction before telling the owner.

The other causes are `no_seat`, `seat_at_cap` and `session_down`. They require delivery (including a concluded pending receipt with every member's whole message pasted), three minutes without words or a reaction from the addressed session, and fresh health evidence. A reaction from the session counts even when the adapter's acknowledgement placed the same one first; the acknowledgement alone never does. Set `MAYOR_HEALTH_FILE` to override `<city>/.gc/mayor-health.json`. The JSON contains `state` (ok, no_seat, seat_at_cap or session_down), RFC 3339 `since` and `checked_at`, and optional RFC 3339 `resets_at`. Missing, malformed, unrecognized or more than five-minute-old health reads unknown.

Nothing in these packs writes that file yet. Its writer must run independently of gc's supervisor so evidence remains fresh when the supervisor fails. It must never call an asleep, drained or suspended session down: gc wakes those sessions for incoming messages. Until a writer exists, only not_delivered can fire.

The owner receives one of these exact lines in the same conversation and thread, with the usual reply identity:

- not_delivered or session_down: "I can't read your message right now. The team that runs me has been told, and I'll answer as soon as I'm back."
- no_seat: "I can't answer yet because no Claude account is signed in for me. The team that runs me has been told."
- seat_at_cap: "I've reached my usage limit for now and can't answer until it resets. The team that runs me has been told."

A durable reservation permits at most one attempt per conversation in six hours. A refused post is logged once, and restart never repeats that attempt. There are no reminders or recovery messages to owners. Notices do not count as session replies. The local mayor also learns which fixed line was posted.

Set `NEVER_SILENT_OPERATOR_CONTEXT` to the operator city's gc context. `NEVER_SILENT_OPERATOR_AGENT` defaults to mayor; `GC_BIN` defaults to gc. Without a context the adapter logs once when an outage starts and sends no remote mail. Each adapter/cause outage gets a start mail and a cleared mail, with durable sent marks and failed-send retries at most once a minute for 24 hours. Remote gc accepts `--dedup` but the pinned implementation does not forward it; the adapter's durable sent mark provides the guard.

Operator mail contains only city, adapter, cause, times, aggregate counts and age, owner-notice counts, relevant health state/check time and a status command. It contains no customer text, name, address or conversation coordinates. Local state retains the coordinates needed to reply; those never leave the city in operator mail.

`gc gchat status` and its `--json` output include enabled state, health and its age or unknown reason, open outages with aggregate counts and sent marks, and the number of owner lines posted in seven days.

## Commands

| Command | Purpose |
| --- | --- |
| `gc gchat auth [--check]` | Sign in, or force a token refresh and print readiness and `identity_user_id`. |
| `gc gchat publish --conversation-id spaces/AAAA --body-file post.txt` | Start a new topic that answers nothing; use `--to MESSAGE` to answer a message. |
| `gc gchat reply-current --to spaces/AAAA/messages/ID --body-file reply.txt` | Answer with the command printed by the turn. The adapter takes the space and thread from that message. |
| `gc gchat upload --to spaces/AAAA/messages/ID --file /absolute/path/file.txt` | Send a file in reply; use `--conversation-id spaces/AAAA` for a new topic. |
| `gc gchat react --message spaces/AAAA/messages/ID --emoji '👍' [--remove]` | Add or remove the identity's reaction. |
| `gc gchat read --space spaces/AAAA [--thread NAME] [--since RFC3339] [--limit 100]` | Read normalized history, newest last; limit 1–1000. |
| `gc gchat spaces [--space spaces/AAAA --wake all\|mentions\|default]` | List spaces, or persist a wake override; `default` clears it. |
| `gc gchat status [--json]` | Show health, subscription, last event, backlog, counters, and deliveries with their age and cause. |
| `gc gchat resolve ID --accept\|--replay` | Settle an unresolved delivery. |
| `gc gchat owners [--remove users/ID --request\|--yes MESSAGE]` | List who is an owner, or remove one after an owner's yes. On a box the owners are root's file; `--add` only answers that a new owner comes by a code from the owner page. |
| `gc gchat state restore FILE\|reset` | Send the contents of a local backup or request a reset through the running service's `/state` endpoint. |

Text commands accept `--body TEXT` or `--body-file PATH`. File contents retain
trailing newlines and stream through the wrapper without becoming process
arguments. The service accepts at most 4 MiB of JSON per command; escaping adds
to the body size. For an answer, run the reply command printed by that turn,
with `--to MESSAGE`. The value is on its Message id line or in the `gchat:`
item in its first line. A bare message name, its `gchat:` item, or the adapter's
edit, deletion or reaction id all identify the same message. The adapter uses
its recorded thread, or reads the message from Google when it has no record.
An unknown or unreadable message is refused. `--top-level` sends in the same
space without a thread. An additional `--conversation-id` or `--thread` must
agree with the reference; a conflict is refused.

`reply-current` requires `--to`, including for turns printed before this
change. `publish` and `upload` require `--to` or `--conversation-id`; both
may be supplied when they agree. Publishing with a space starts a new topic
and answers nothing. Sends use `--session`, then `GC_SESSION_ID`, for transcript
recording. If only a session name is available, pass its id with `--session`.
The wrappers make no event, binding or session lookup.

Publish, reply and upload print an idempotency key to stderr **before** sending.
Keep that key and pass `--idempotency-key KEY` on every retry of the same send,
with the same text, including after a timeout. A new invocation without a key
creates a new send. Once a send is delivered and settled, or its failure is
returned, the adapter keeps only a digest of its text. A retry that still has
something to post or record then takes the text from its own request; if that is
another text, it is refused as `permanent`, with nothing posted or recorded. So
is a text of several parts that an updated adapter would cut in another way.
JSON output reports `delivered` and `recorded` separately, and the last line on
stderr says the outcome:

| Exit | Last line | Meaning and next step |
|---:|---|---|
| 0 | `Delivered and recorded.` | Done. |
| 3 | `Delivered, not recorded: do not send it again.` | The message is in the room, but gc did not confirm a transcript entry. Unless gc refused to record it, or the session has no binding for the room, the adapter keeps trying. |
| 1 | `Not delivered: safe to send again ...` | Nothing was posted. Inspect `reason`, `failure_kind` and `retry_after` (nanoseconds), then retry with the printed key. |
| 4 | `Unknown: look in the room first. ...` | Nothing proves that the message was not posted: gc or Google took the send and its end was not seen, the adapter stopped in the middle, or part of a long message is in the room. `failure_kind` is `unknown`. If the message is not there after two minutes, retry with the printed key. |

The two minutes are gc's: it holds the key of a send whose end it did not see
that long, and answers a retry with `unknown` without sending. An unknown
outcome stays unknown until a later try with its key delivers; a try that is
refused does not settle it. A try with the same key never posts a second
message. One without it does.

The root-level `send_budget` setting is how long one send may take, from its
command to gc's record of it: a Go duration string from `"25s"` to `"10m"`,
default `"5m"`. An upload gets its transfer time on top. gc needs minutes when
the city's store is slow, so give the command that long: if a shell ends it
sooner, the outcome is unknown. The send commands wait up to 20 seconds more
than the longest budget. gc's own callback to the adapter keeps a bound of 25
seconds, below the 30 after which gc hangs up. When the adapter must replace
its clients (new credentials or settings, or a lost connection), it waits 25
seconds for sends in flight, then ends the text sends, and the uploads waiting
for gc, so that messages come in again. A settings change reloads the key.
Remove it before rolling back to a version without it, whose settings loader
refuses unknown keys.

Every result also includes `conversation_id`, `space_name` (when known),
`thread`, and `in_reply_to` (empty for a new topic). A delivered send writes
one INFO line with its operation, destination ids, answered message, key,
posted message id and session; the text is excluded. The ledger keeps the
answered message and known space name. Rolling back drops those optional
fields on the next save; existing delivery receipts and destinations survive.
An older adapter does not know the digests either: after rolling back, send a
message that had failed again with a new key, and do not retry a delivered one
that gc refused to record.

Google holds a person's first direct chat with an account as a request until
that account presses Accept once in Google Chat. The messages arrive before
that, but Google refuses every answer and reaction, and `join`'s first read,
with 403. In a direct chat with a message in it and no answer ever out, the
adapter then says so and names the steps: in `reason` for a send, `error` for a
reaction, `message` for `join`, there also in place of the desktop sign-in's
words. `failure_kind` and `join`'s `result` stay as they are. A 401, and a 403
that Google marks as a missing scope, a policy, or an API or project that is
off, keep their own words, as does every refusal in a chat that was answered
before. The adapter never presses Accept and makes no extra call. When Google's
sentence is not one known for such a chat, a WARN line keeps its ordinary words
in `google_words`. Quoted text and every word outside a fixed list (a name, an
address, an id, a number, a link) are masked there.

All network commands use `/v0/city/$GC_CITY_NAME/svc/gchat/<route>` at
`GC_API_BASE_URL`; mutations include `X-GC-Request: gc-gchat`. Publish and reply
use `/commands/publish`, upload uses `/commands/upload`; `/publish` is gc's
callback. Wrappers never connect directly to the service socket. Auth is local.
A second account's commands use `/svc/gchat-2/<route>`.

## Operating

`status` distinguishes `initializing`, `needs-sign-in`, `recovery-required`,
`catching-up`, and `ready`. `/healthz` answers immediately during startup,
with HTTP 200 and `X-GC-Health: degraded` when work cannot yet proceed, so gc
keeps the proxy available. Check the health body and subscription state rather
than treating HTTP 200 alone as ready. Subscription expiry and retry details,
last event time, backlog, quarantine, recording backlog and all counters are
visible. `pending` includes intents waiting to be sent or retried and receipts
still in flight; each delivery's status is shown separately, and `stuck`
counts those waiting two minutes or more (see Delivery uncertainty). Health
can read `ready` while messages are waiting or stuck: a message that gc keeps
refusing is retried by the adapter's poll and does not hold catch-up or
readiness. `status` and the `gchat: delivery` mail are where a stuck message
shows.

A rejected access token gets one forced refresh and client restart, counted
under `credential_refresh_restarts`. Permanent refresh failures such as
`invalid_grant`, or two credential failures within five minutes despite
refreshes, enter `needs-sign-in`. The configured agent receives one
`gchat: credentials` mail at the first refusal of each outage, the missing
token at install included, with Google's error code and error subtype when
Google gives them (never the token or the client secret). The mail's dedup key
names the outage by its start, kept in the state file, so a restart within one
outage mails nothing more and an unread mail from an earlier outage never holds
back the next one. When a credential works again (a validated replacement,
or a start that reaches `ready`) the log says `credentials recovered` once. Run `auth` again; accepted token replacements resume work. Old token
files without `identity_user_id` warn once to re-run auth and can otherwise
learn the identity from the first outbound response. An observed sender that
disagrees with the consent seed wins, with one log entry.
On the first upgrade from a ledger without `identity_seed`, the token seeds
the identity once, replacing any old observed identity. Later starts retain
an observed identity until the consent subject changes.

Google deletes a subscription once it expires, and a Get of a deleted one can
answer 403 as well as 404: Google checks permission before existence. So a
403 or 404 on the saved subscription is checked against the List with the
adapter's filter. A List that answers with no live subscription proves it
gone: the adapter creates a new one and logs `subscription made again` once,
with no mail. A renewal or reactivation answered 403 or 404 asks the List
the same way. A 403 or 404 on a pending operation drops it (a dropped create
holds two minutes first, as a failed create does), and the next attempt reads
the subscription. Subscription 403/404 failures that remain (a refused List,
create, or a renewal of a subscription the List still shows) immediately notify
`[[identity]].agent` (default `mayor`) with setup guidance and a sanitized cause. Other subscription failures,
including quota errors, retry with backoff and notify after three consecutive
failed reconciliation attempts; isolated transient failures stay quiet. Status
polls do not count as attempts. Notices deduplicate by cause until subscription
recovery, which clears the failure count and notice deduplication.

### Room message windows

After a hosted box updates this pack and restarts its adapter, room chatter
arrives up to eight seconds later, with a burst in one turn. Direct messages,
mentions of the mayor and replies in a thread she wrote in arrive as fast as
before. A mention or thread reply takes that room's held messages along in
one turn. Reactions wait out the window, including reactions in DMs. After
downtime, missed messages arrive in merged turns. A box that sets nothing
changes behavior when its adapter updates: the default is on at eight
seconds. Restart the adapter after updating; `coalesce_window = "0s"` turns
coalescing off.

Each space has a fixed window, ending early at 50 acts or before adding a
message would exceed 32,000 bytes. One oversized message goes alone. Each
message keeps its own sender, class and reply id. Edits inside a window replace
unseen text, and messages created then deleted are omitted. Status shows the
window and held act count; held acts are not stuck deliveries.

The ledger saves held messages before acknowledging them and saves a merged
turn before posting it. A stop leaves them there; the next start delivers them
before that space's catch-up. A merged turn has one receipt, retry record and
unresolved id, with its member count in status. Resolve that id once to replay
the saved current text or accept every member. Before a retry, deleted members
are removed and edited members use their current text. A surviving owner keeps
the key; when the owner was deleted, the newest survivor owns the replacement,
including the turn's attempt count, fragment marker and retry schedule.
Changing the owner never resets the fragment retry bound. A turn whose POST gc
did not answer is looked for in the agent's session under its own ID before the
withdrawal changes it. If the session shows it, it is delivered. If not, the
members that are left are posted again, marked as a possible repeat. With a new
owner that copy has a new ID, so neither gc nor a later look at the log can tell
that the first copy had come. If a turn was
already unresolved when the withdrawal arrived, its frozen payload is cleared
and only acceptance is available.
The deleted owner's retired record has no replayable payload and can be accepted.
The edit or deletion follows that delivery. When gc had recorded a turn before
it refused it, gc's saved transcript keeps that first text; the adapter sends
the current text and then the withdrawal; a gc change is needed for the saved
row itself. History reads still use each message's own text. Any pending or
already unresolved merged or folded copy containing withdrawn text loses its
replayable payload, even if it stopped for another reason or coalescing is now
off. Its prior reason and cause remain intact. Pending receipts are still
polled; a failed receipt may rebuild a replacement with current survivors.
Replaying an unresolved record whose payload was cleared returns
`stored turn is malformed; cannot replay` (HTTP 400), preserves its reason,
and makes no POST, including after a rollback to 0.5.0. Use `--accept` to settle
that record. A rollback delivers held messages individually and keeps
delivered groups completed. A frozen group in flight remains one delivery on
the older reader: pending receipts are polled, and an unanswered or interrupted
POST becomes one unresolved record there, which needs an explicit replay or
acceptance.

### Delivery uncertainty

gc answers every inbound POST with a delivery status. `delivered` and
`no_route` settle the message. `failed` and `held` mean nothing reached the
agent's terminal, so a retry is clean: the adapter retries the message until
gc takes it. The first four POSTs follow each other within seven seconds.
After that the adapter waits 8, 16 and 32 seconds, then one minute between
POSTs, for up to 24 hours from the time it recorded the message. The usual
cause is text in the agent's input box (`draft_deferred`): gc will not paste
over it, and the message lands once the box clears. `partial` means a fragment
already reached the terminal, and each retry can add another. So once gc has
answered `partial` to any POST of a message, the message is not posted after
its fourth POST, whatever gc answers to its other POSTs; if that answer comes
after the fourth POST, the adapter stops there. The same goes for a message
that gc answers `held` with a `partial` member: when a message goes to several
sessions, gc ranks `held` above `partial`. The ledger keeps that mark
(`fragment`) across a restart. A replay clears it: the replay's POSTs are
counted from one again.

The messages of one space reach gc in the order the adapter recorded them. A
message waits (`behind_earlier`) while an earlier message of its space is
still retrying or not yet posted. A message pending at gc holds nothing back:
the next message is posted at once, so a burst to a busy agent flows. The
cost: if the earlier receipt then concludes that it was not delivered, the
earlier message is retried after the later one reached the agent, as adapter
0.5.0 allows. A message of another space never waits.

When gc's receipt concludes with the status `pending`, the adapter reads its
members. If every member took the whole paste and none is a terminal hold,
the message commits as `landed_unconfirmed`, counted under `turns:<space>`
and `unconfirmed:<space>`. gc vouches that the whole message is in the
session's terminal. It does not prove that the agent read it. A terminal hold
becomes unresolved with the cause `held`.

Any other concluded pending receipt means that gc kept the message in its own
queue, as it does while the agent's session restarts, and hands it over at the
session's next safe moment. gc says nothing more about it, so the adapter
holds the message (`queued by gc for the agent's session`) and looks for it in
that session's own log, at most twice a minute:

- **The log shows the message:** it is delivered. Only text the agent was
  given counts: a turn, a message taken in mid-turn, or a prompt hook's
  output. If the client cut that output to a preview, the message counts once
  the agent has opened the rest. What a sender writes proves nothing: the
  adapter goes by marks that gc strips from every message.
- **The log does not show it** 61 minutes after the adapter learned that gc
  had it queued, and the session has worked for ten minutes without it, or its
  log could not be read for ten minutes: the message is posted once more. gc refuses a second copy
  before that. The copy opens with one line, `[possible repeat] ...`, which
  names the time the message was sent, because the first copy may still come.
- **The session is silent:** the adapter waits. gc keeps the message for a day.
- **The second copy does not show either, or 24 hours have passed:** the
  message is unresolved with the cause `queued_unseen`.

The hold is in the ledger (`queued_at`, `queued_for`, `repeat_of`), so a
restart of the adapter or of gc and a handoff of the session keep it. An older
adapter ignores these fields: it polls the receipt and gives the message up as
before, and it posts a waiting second copy without the `[possible repeat]`
line. Look at `queued` in the status before a roll back.

A POST can end without a clear answer: gc is slow or restarts, the call is cut
off, or the adapter stops in the middle. The agent may then have the message or
not. The adapter keeps it (`gc did not answer the POST`, cause `unanswered`),
and the later messages this account tells in its space wait behind it. It is
settled like this:

- **Once more at once**, if gc's `/health` proves that the same process answered
  the last POST with a receipt. That process does not give a message it has
  taken a second time: it answers the repeat with the receipt of the first copy.
- **The agent's log shows the message:** it is delivered. Right before each
  further POST the adapter reads the log of the agent the space is bound to. The
  same text counts as proof as for a queued message. While gc is away nothing is
  posted. If gc answers and cannot show the log, the next POST waits up to two
  minutes for it. A space nobody is bound to has no log.
- **The log does not show it:** it is posted again. This copy opens with one line,
  `[possible repeat] ...`, with the time the message was sent. If gc says that it
  has delivered the message before, that settles it. If gc refuses the copy (HTTP
  4xx), the message is unresolved. After any other answer it goes on, with waits
  that grow from one second to one minute.
- **24 hours have passed:** the message is unresolved, and one mail says so. It
  keeps gc's last word as its cause, or `unanswered`. A message with a fragment in
  the terminal ends at its fourth POST, as described above.

A message its sender withdrew is looked for once and not posted again. The mark
is in the ledger (`unanswered_at`), so a restart of the adapter or of gc keeps
it. An ended message keeps the mark too: its mail and `status` say that the agent
may already have it.

The message that has waited longest is looked for first, so one that gc hangs on
does not take the turns of the others. The agent can get a second copy, with the line, when gc no longer knows the
first one, because gc restarted or an hour has passed, and the log does not show
it: it has not come there yet, it stands in the log of a session that was
replaced since, or the log could not be read for two minutes. An older adapter
ends such a message as `interrupted POST; delivery unknown`; one whose next copy
was allowed and not yet posted it posts without the line. Look at `unanswered`
in the status before a roll back.

`status` shows each delivery's age and cause, and for a waiting one its next
attempt and the number of POSTs, plus the waiting and end mail times and any
fragment mark. `stuck` counts deliveries waiting two minutes or more since
they were recorded, or, while pending, since their latest POST if later.
The adapter mails about such a message, with the subject `gchat: delivery`:
the agent gc routes the space to, or the identity's agent
(`[[identity]].agent`, default `mayor`) when nothing is bound to the space, gc
does not say, or that agent takes no mail. A message that ended undelivered is
always mailed to the identity's agent, with the place where its text lies.
Every delivery mail asks gc for a turn of the agent it goes to. A notice the dedup key
suppressed costs one line in the agent's session.
When several messages of a space wait, only the first of them is mailed: the
others wait behind it, and its mail says how many did when it was sent. The
mail is not sent again when that count changes. A message that waited behind
it is mailed on its own when it becomes the first waiting message itself, or
when it ends unresolved. A message pending at gc holds nothing back and is
mailed on its own. Messages of one space in gc's queue wait for one session,
so the first of them is mailed for all. The mail names the space, thread, message, cause and age,
the time the adapter stops retrying, and the commands to read the message and
the status. It says that the message will still be delivered when the
agent's session clears, with the same delivery ID, so an agent that acts on
it from Chat history must not act on it again when it arrives.

A message that becomes unresolved is mailed too, unless its sender withdrew
it. A message is mailed at most twice in each life (its first, and each
replay): once while it waits, and once more if it then ends unresolved for a reason other than the 24-hour bound its first
mail named, a withdrawal by its sender included. When the first mail went to
the space's own agent, the 24-hour bound is mailed too, to the identity's agent. That second mail says the
adapter will not deliver it again on its own; the cause and reason say
whether it reached the agent. The ledger keeps both marks (`raised`,
`raised_end`), so a restart sends neither again. A replay clears both marks:
it gets one new waiting mail if still waiting two minutes after the replay
(or its latest pending POST, if later), and one new end mail under the same
rule. A replay that lands sends no mail. Its waiting mail covers the messages
behind it. A mail still in flight when a replay starts marks nothing in the
new life. Each life has its own mail keys at gc, so an earlier mail never
suppresses the replay's mail. A burst released by a stuck head, or after a gc
outage, gets two minutes from each pending POST before a waiting mail is due.
An upgrade does not clear marks on a replay already in flight under an older
adapter: those marks keep their earlier suppression rules. Replays requested
on this version start the new mail allowance.
The mail never carries the message's text, its sender or gc's error text.
The adapter records it after gc confirms the mail and the wake has been
requested. The mail command may run up to 120 seconds and its wake command
up to 60. A failed try is retried a minute later. The retry state lives in the
ledger: after a restart the next POST still waits for its time, and a message
whose POST was in flight when the adapter stopped is settled as one gc did not
answer.

Adapter 0.5.0 could stop between its two saves after a fourth "not
delivered" answer, leaving a message in intent with four POSTs and no cause.
This version never posts such a record again: it ends unresolved as
`delivery retries exhausted` with the cause `unknown`, as 0.5.0 would have
ended it, and is mailed. Going back to adapter 0.5.0 over a ledger this
version wrote turns a waiting message with four or more POSTs unresolved
without a mail, and posts a message that waited behind another at once:
resolve the waiting rows before a roll back. This follow-up adds no ledger
fields. Adapter 0.5.0 still reads it, but drops the retry and mail fields on
save and does not implement the replay mail or pending-age rules.

An inbound post may hold the adapter's gate up to 120 seconds, and with the
second one at once up to 245. A message in doubt whose POSTs gc never ends takes
one such POST about every three minutes, for up to 24 hours, and the messages of
other spaces wait while it runs, except those the city's other account takes over
(see A second account). The check of `/health` takes at most 5 seconds,
and gc's uptime must place its start at least five seconds before both posts.
Three things are read in gc's source and tested here only against a fake: that
gc claims a message by its ID, that a receipt is a sign of it, and that
`/health` speaks of the process that claims. Mail notification and
deduplication (P6) and the wake command (P7) are UNPROVEN.

An unresolved delivery stays in the ledger and is never automatically
reposted. Read its ID, reason and cause in `status`; verify whether the turn
arrived, then use `resolve ID --accept` to treat it as delivered or `--replay`
to post it again. Replay can duplicate a turn whose first outcome is unknown.
If a space's history is retired before an unknown delivery's notice goes
out, the notice stays due. Retirement redacts the stored turn, so only
acceptance is available for that historical delivery.
A replay is posted at once and takes its place in its space's order by the
time of the replay. Its answer reports `landed`, or `waiting` and why, using
the result of that pass; a message with no gc route reports `not_routed`.
Once the replay is saved, the command succeeds even if its delivery pass
cannot finish: the answer includes `pass_error` alongside the message's
state. Previously that case returned HTTP 502. Scripts should inspect the
answer's `status`, `reason` and optional `pass_error`; command success alone
does not mean delivery. `waiting for an operator` means the adapter has
stopped retrying, including when a withdrawn message only needs accepting.
If a fragment remains in the input box, clear the fragment first, then replay.
Status is authoritative: `receipt lookup failed beyond
deadline; retry pending` is still pending and cannot be resolved. The
terminal reason omits `; retry pending`.

| Cause of an unresolved delivery | What happened | What to do |
| --- | --- | --- |
| `draft_deferred`, `pending_interaction`, `not_delivered` with `not delivered within the retry bound` | gc did not take the message for 24 hours. | Clear what blocks the agent's session, then `--replay`. |
| `not_delivered` (or another waiting cause) with `delivery retries exhausted` | gc answered one of the message's POSTs `partial`, or `held` with a `partial` member, so the adapter stopped at the fourth POST, or at that answer when it came later: a fragment may be in the terminal. | Look at the session; `--accept` if the agent has the message. Otherwise clear any fragment left in the agent's input box, then `--replay`. A replay into a box that still holds the fragment meets `draft_deferred` and waits up to 24 hours. It gets its own waiting mail after two minutes; `gc gchat status` shows it. |
| `behind_earlier` | It waited 24 hours behind an earlier message of its space and was never posted. | Settle the earlier message, then `--replay`. |
| `held` | gc holds a paste it cannot finish without an operator. | Look at the session before anything else; `--accept` if the message is there, else `--replay`. |
| `unanswered` | gc's last word on the message was no answer, and no session log showed it for 24 hours. | Read the message in Chat with the command in the mail. `--accept` if the agent has it or you passed it on, else `--replay`. |
| any, with `a POST got no answer from gc at ...` in `status` | The cause is gc's word on a later copy. The agent may have the first one. | Look at the session before a `--replay`. |
| `unknown` | The outcome is not known: a rejected POST, a redirect, a receipt past its deadline, a status the adapter does not know, no answer from gc at all for 24 hours (`not delivered within the retry bound` while gc was down), or a record adapter 0.5.0 left between two saves (`delivery retries exhausted`; gc's last answer was not recorded). The reason says which. | Check whether the turn arrived; `--accept` if it did, `--replay` if not. |
| `queued_unseen` | gc took the message into its queue for the agent's session, and that session's log never showed it. | Read the message in Chat with the command in the mail. `--accept` if the agent has it or you passed it on, else `--replay`. |
| `withdrawn` | The sender deleted or edited the message before it was delivered. | Nothing; an edit arrives as its own message. It is mailed only when a waiting mail went out for it, to say it will not be delivered. |
| none | Unresolved before causes were recorded. | Check, then accept or replay; it is not mailed. |

`receipt pending beyond deadline` comes one hour after the latest POST (after
the recorded time, for a record written before the POST time was kept). It is
usually the `--accept` case after verifying the existing turn, rather than a
reason to assume the message was never delivered.

Space-unavailable, parent-unavailable and permanent lookup retentions are
committed records, counted under `unavailable:<space>` and logged at WARN.
Permanent lookup reasons end in `: permanent (HTTP n)`. These records are not
in Unresolved and `resolve --replay` cannot target them today. Own echoes,
local-only records and wake-policy exclusions do not add to that unavailable
counter. `no_route:<space>` means gc accepted the message without routing a
turn; check the default route or binding. Quarantine holds malformed events.

### Catch-up and restart recovery

A first start with no ledger and no established marker begins at the start of
the first successful subscription attempt. Failed setup attempts keep moving
that bound until a subscription is recorded. `first_start_history` can include
up to a week before it. Status names the saved bound.

Each create, edit, deletion or reaction is judged by when that act happened.
An act before its space's bound is never a turn, queued delivery or delivery
mail, on the live stream or during recovery. A new edit or reaction on an old
message still arrives. `gc gchat read` keeps reading the old message's body.
For a message missing its resource time, the history bound uses its event time;
Pub/Sub publish time never decides. With neither time, an edit is quarantined
and a create in a bounded space is skipped, counted as
`history_time_missing:<space>` and logged without message text. Spaces without
a bound keep the released behavior: a missing edit time is quarantined, and a
timeless create is a turn.
Other acts keep their publish-time fallback when event time is missing.

A space first encountered without a cursor or observed join starts at the
previous completed spaces inventory. On a running adapter this includes at
most the preceding hourly sweep. A direct message opened during an outage
keeps messages since the inventory before that outage. On a fresh install's
first inventory the start is the first-start bound, including its configured
window. A known membership still supplies its join bound.

At its first load under this version, a released 0.5.0 ledger establishes an
inventory boundary at load time, with no operator step and no global floor.
Its cursorless spaces start there. A space with a saved cursor stays unchanged
and recovers its whole outage, with the existing overlap and event-retention
limits. An unfinished cursorless interval restarts from its new bound; queued
older acts leave the queue as committed non-turn records. Their count appears
in status as `history_backlog_skipped:<space>`. They remain readable from Chat.
A space never read reports no lost history merely because its start is old.
Before a box takes this version, check `gc gchat status` for waiting and
unresolved deliveries: a delivery still waiting in a conversation with no
reading position is ended at the first load. Each one ended is counted as
`history_delivery_retired:<space>` and named in one mail to the city's agent
at that load; a backup restore or a running sweep counts retirements but does
not mail them.

A rollback keeps the saved cursors and skipped acts as non-turn records. It
drops the new history bounds and inventory boundary, so spaces first found
after rollback return to the released adapter's history behavior. Remove
`first_start_history` from settings before rolling back.

Catch-up runs on startup and subscription recovery, retries unfinished work
with backoff, and stops when caught up. Subscription recovery is a
subscription that comes back under a new name, from a saved SUSPENDED state,
or after its saved expiry, since Google can make it again under its old name.
A recovered message that gc keeps
refusing, or that waits behind an earlier one of its space, does not keep
catch-up open: once catch-up handed it over, the ledger holds it and the
poll retries it. A receipt still pending at gc keeps its item open, for at
most an hour from its POST. Live delivery uses Pub/Sub streaming
pull; there is no minute-by-minute Chat polling. Message and event cursors are
separate and advance only when a frozen interval has been handled; live
deliveries never advance them. Backlog drains over repeated budgeted passes.

The identity's join event also triggers a read, and the hourly inventory sweep
recovers rooms discovered without an event. A room's first message read starts
`join_reachback` before its join time (default `"5m"`, maximum `"60m"`;
`"0s"` disables it). Negative or invalid durations are refused. Before the
join, only messages mentioning the identity or messages in a direct message
can become turns. Other pre-join messages are discarded before queuing and use
no delivery budget. Space events still start at the join. The saved lower bound
survives a restart in the middle of the read; subsequent reads use the normal
cursors and overlap. A known room with cursors never gains this reach-back,
including when the identity leaves and rejoins. Existing open reads with a cursor
are preserved. A cursorless open read starts at the history start.

For a listed room with no row, or a bare row with no join, cursors or open read,
the same inventory refresh gets the identity's membership once. Its creation
time supplies the join bound, no earlier than the last successful inventory
or the installation floor (`time_source history_floor`).
An absent/invalid time, a state other than JOINED, or HTTP 403/404 uses that
recorded inventory time; without one, it uses the time found. The same first-read
margin applies. Temporary failures fail the refresh without saving a new room;
the existing retry handles them. Newly discovered rooms never start at 1970.

Two Info messages identify this lifecycle: `gchat space first seen` records
the space resource, `found_by` (`event`, `sweep`, `startup`, or `recovery`),
`joined_at`, `time_source`, and `message_lower`. `gchat space first read complete`
records the space, discovery source, `turns`, `pre_join_turns`, and
`elapsed_seconds`. Each is emitted once per newly bounded room. They contain
no message text, display name or user ID.

When Google refuses a space's history, status shows `History held` and its
reason; `unavailable:<space>` and a WARN appear for each new hold, not every
retry. The first hourly inventory refresh at least one hour after the last
denial retries it, as do an observed listing rejoin, service restart, and
subscription recovery. A successful page clears
the hold. Only records after the held page then post; records already enumerated
before the hold remain committed `catchup.unavailable` records and cannot be
replayed by `resolve`.

Google retains space events for 28 days. `unrecoverable:<space>` is reported
once per interval when a known event cursor is older than the local 28-day
boundary; retained records still deliver. A space first discovered during the
outage has no old cursor and reports no such loss. A clamped request omits its
start time and requests Google's retained window. The same omission applies
within five minutes of the boundary to tolerate clock skew, without changing
the persisted bound or the loss-reporting rule. Older unavailable history
cannot be reconstructed by this adapter.

Outbound parts and receipts are persisted before gc recording. Restart recovery
and retries use the saved key to avoid sending the same parts again. Recording
can succeed only for a bound session; no session, another session's binding,
gc downtime, or a transcript write failure is reported separately from delivery.
A later successful record-only retry repeats gc's notification to the
conversation's other sessions: gc deduplicates the transcript, not that
notification.

At startup the adapter registers with gc and re-registers after a refused
connection, gc's no-adapter 422, or its restart-time city-not-running 404.
An already-running registration retry keeps its backoff, up to 60 seconds.
Its registration key is
`gchat-register-<sha256(body)>`. gc caches it per city for 30 minutes. An
identical registration within 30 minutes of a manual `DELETE /extmsg/adapters`
replays cached success without registering again: restart the city or wait
30 minutes after that deletion.

### Ledger recovery

Back up `<city>/.gc/services/gchat/state.json` with its `secrets/.gchat-established`
marker. The ledger owns delivery outcomes, multipart progress and acknowledged
backlog. A corrupt ledger, or a missing ledger after the marker was created,
enters `recovery-required` and preserves the bad bytes. Health, status and state
remain reachable; publishing returns a typed transient failure and new events
are not acknowledged.

The state file is a complete compact JSON document, atomically replaced and
fsynced on every save. Whitespace is insignificant: older indented JSON ledgers
load unchanged, including pending sends, unresolved turns, and backlog. Typed
in-memory clones isolate mutations before saving. Every save still rewrites the
whole ledger; large catch-up runs incur disk and serialization cost. Keep enough
free space for the current file and its replacement, and back up the JSON rather
than depending on its indentation.

Use `gc gchat state restore /absolute/path/backup.json` to request recovery
through the service to keep its saved history bound and recovery cursors, or
explicitly choose `gc gchat state reset`. Reset starts at the current time,
minus the optional `first_start_history` window, and moves that bound to its
first successful subscription attempt. Acts before the bound will not be delivered;
`gc gchat read` still reads them. Use restore to retain recovery of the gap.
The command reads the backup locally. It posts `{"action":"restore","ledger":"<ledger JSON text>"}`
to `/state`. Reset posts `{"action":"reset"}`. The service accepts up to 32 MiB
for the encoded request. Use offline recovery for larger backups. These proxy
commands require `recovery-required` and refuse while delivery is in flight.
If reconciliation fails, retry the same request with the same backup contents.

For offline recovery, **stop the service first** (gc users stop the city or
service), set `GC_GCHAT_ADAPTER_ENV` to its env file, then run the adapter binary's
`state restore FILE` or `state reset`. The service holds `<ledger>.lock` and
records its socket there; offline commands take the same lock even when gc uses
a private socket elsewhere. `--force` routes recovery to that running service.
Never delete the lock file. If it was removed or replaced, restart the service:
the old process permanently refuses further saves and requires recovery. An
unheld lock file is stale and does not block recovery.

### Text formatting

This release converts its supported Markdown subset to Chat markup before
splitting messages at 32,000 bytes, preserving code and source whitespace.
The pinned Chat client exposes `Message.MarkupSyntax`, including
`MARKUP_SYNTAX_MARKDOWN`. Switching modes still needs live user-auth checks for
code spans, fences, links, lists and block quotes, and split/rejoin tests for
each. A per-message setting is safer than changing a shared app default across
cities, so every message the adapter creates states `MARKUP_SYNTAX_CHAT`
whatever the project saved; the Markdown mode is not enabled by the adapter.

Links. The adapter sends as the city's Workspace user. In a message sent as
a person, Chat was seen to show the `<url|label>` form as plain text, and its
own linking took the text up to the next space as the address:
`<https://example.com/a|the page>` linked `https://example.com/a|the`.
A link therefore reads `label: address` (`[the page](https://example.com/a)`
reads `the page: https://example.com/a`), or the bare address when the label
is empty or is the address. The label keeps its own formatting. The address
is written byte for byte, except that `<` and `>` become `%3C` and `%3E`
(Chat markup reads `<...>`) and a space or tab inside `<...>` becomes `%20`
or `%09`. The rule: an address is always followed by whitespace or the end of
its line. Emphasis that would close right after a link closes before the
address (`**[the page](https://example.com/a)**` reads
`*the page*: https://example.com/a`; bold around a bare address is dropped),
and any other character right after a link gets one space first
(`[the page](https://example.com/a).` reads `the page: https://example.com/a .`).

The converter is a subset, not a full CommonMark parser. Quoted fences are
ordinary text: markers inside them can be converted, and splitting does not
add quoted fence wrappers. In rare nested emphasis, an inner opener of the
same marker inside a different-marker pair can leave the outer opener literal.
Same-marker nesting also differs from CommonMark: `*(*foo*)*` renders the outer
markers as Chat bold. Backslash escapes pass through unchanged; a backslash
does not protect a following formatting marker from conversion.
Backticks in link destinations can also affect later code/link lookahead.
Use unquoted fenced blocks and simple emphasis when exact presentation matters.

## Troubleshooting

| Output | Action |
| --- | --- |
| `Missing secrets file: ...; required keys: ...` or `secrets ...: missing required keys: ...` | Create the named env file and set every listed key; verify env path precedence. |
| `settings ...: unknown key ...` or `defaults.wake must be all or mentions` | Correct the named setting; invalid reloads keep the previous configuration. |
| `installed (Desktop) client is required` | Download a Desktop OAuth client JSON rather than a Web or service-account credential. |
| `OAuth consent failed: access_denied` / `context canceled` | Repeat auth at the keyboard; failed or canceled consent keeps the old token. |
| `OAuth consent missing scopes: ...` | Grant every named scope on a new consent attempt. |
| `OAuth consent returned no valid id_token sub` | Repeat auth with the requested `openid` scope. |
| `OAuth loopback listener ...` | Check loopback access, free ephemeral ports and local firewall rules; retry. |
| `write token ...` / `replace token ...` | Check directory ownership, permissions and disk space; inspect the named path. |
| `OAuth credential needs sign-in` | Run `gc gchat auth`; inspect the refresh failure reason. |
| `subscription is SUSPENDED; expected ACTIVE` | Inspect status retry cause, API enablement, membership and Pub/Sub IAM; doctor stops until ACTIVE. |
| `state restore/reset requires recovery-required health` | The live service is not in recovery mode; do not overwrite its ledger offline while it runs. |
| `reply-current requires --to MESSAGE` | Use the Message id line or the `gchat:` item in the first line of the turn being answered. |
| `This chat waits for your Accept in Google Chat. ...` | A person's first direct chat with this account is still a request. Press Accept once at chat.google.com, signed in as the account, after checking the person's address; the sign-in is not broken. |
| `Not delivered: safe to send again` | Inspect the JSON reason and retry hint; retry the same send with the printed key. |
| `Delivered, not recorded: do not send it again` | Inspect binding/session and gc health; the message is in the room. |
| `Unknown: look in the room first` | Look in the room. If the message is not there after two minutes, retry the same send with the printed key; inspect gc health. |

From the repository root, validate source changes with `gc lint gchat`, shellcheck and `bash -n`
on every shell script, and the Python wrapper tests in `tests/`. From `adapter/`,
run `gofmt -l .`, `go vet ./...`, and `staticcheck ./...`.
Use `go test ./... -count=1 -timeout=30m` for the full suite and
`go test -race ./... -count=1 -timeout=45m` for a full race run. The 3,000-message
recovery test performs real durable writes and needs that explicit budget.
No test finds the gc, the keys or the environment of the machine it runs on:
each package starts through `internal/fakes/wall`, which runs no test when that
does not hold. A test brings its own stand-in for gc.
The integration fixtures use in-process fakes. `GC_BIN=/absolute/path/gc
go test ./test/contract -count=1 -timeout=2m` runs the real-gc contract in an
isolated temporary city on an ephemeral port, including a failed delivery's
retry hint. The real `gc init` requires `lsof` on `PATH`. It never needs a
running city's API.
