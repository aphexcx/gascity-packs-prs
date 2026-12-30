# Changelog

## Unreleased

- `gc gchat join --help` and the README say that this command does not open a
  person's first direct chat. Google's answer to the join there, measured on
  2026-12-30, is a refusal by the kind of chat, so no permission helps. Such a
  chat is opened by Accept in Google Chat, as the skill says. Texts and a test
  only, the command does what it did.
- The skill has a section of its own on a person's first direct chat, before the
  one on rooms: the sign that it waits for Accept, and the three steps that open it.
  It no longer sends an agent to `gc gchat join` for such a chat: Google refused
  that command's first read there in every try we know of.
- A message that gc hands to a busy agent between two tool calls is found in the
  session's log. Before, the adapter did not read that entry and would have
  posted the message once more. While such a message waits for the agent's tool call
  to end, its owner is not told that the agent cannot read. A message given during a
  turn to a conversation on its way out (after `gc handoff`) counts as delivered only
  when that conversation finishes a turn after it; else it is posted once more, marked
  as a possible repeat.
- A message whose POST gc does not answer is no longer given up as `POST
  response unavailable`, `re-post not confirmed` or `interrupted POST`. It
  stays in the ledger as `unanswered`, over a restart too, and the later
  messages its account tells in that space wait behind it. Before each further POST the adapter
  looks for it in the log of the agent the space is bound to. Shown there, it
  is delivered. If not, it is posted again under a `[possible repeat]` line,
  with waits that grow to a minute, until gc answers. gc's `no_route` for a
  message it has delivered before now counts as delivered. A withdrawn message
  is not posted again, and a refusal (HTTP 4xx) still ends it. After 24 hours
  one mail to the identity's agent says where the text lies. Each such end says
  that the agent may already have the message. `gc gchat status` counts the waiting
  messages as `unanswered`, apart from the `unresolved`. Messages given up
  before this change stay as they are.
- A message that comes while its agent's session restarts, or cannot take a
  paste, is no longer given up as `receipt concluded with pending delivery`.
  gc keeps such a message in its own queue for the session, so the adapter
  holds it and looks for it in the session's log. Shown there, it is
  delivered. If the session works on without it past the hour in which gc
  refuses a second copy, it is posted once more under a `[possible repeat]`
  line. If that copy does not show either, or after 24 hours, one mail to the
  identity's agent names the room, the message and where its text lies.
- The mail about a waiting message goes to the agent the space is routed to,
  and to the identity's agent when there is none. Messages queued for one
  session get one mail. `gc gchat status` counts the held ones as `queued`,
  apart from the `unresolved`.
- A city can run a second Google Chat account as a second service, with the new
  pack `gchat-2` (see "A second account" in the README). Every command takes
  `--account NAME`. An answer goes out by the account its message came in by; a
  send that could mean two accounts is refused with both names. A message both
  accounts see reaches the city once. A city with one account is unchanged.
- With two accounts, a message that tags one of them is told by that one also
  when it is busy, and no longer by the other after three seconds. The other one
  keeps a note of it, and tells it when the tagged account was not ready for two
  minutes, or had nothing in hand for two minutes and did not take it.
- A config file with a second `[[identity]]` block is refused at the start. It
  was accepted, and the second account was never served. Before an update, check
  that `config.toml` has one block.
- A secret or state path that leads into the folder of another service of the
  city (`.gc/services/<other>`) is refused.
- When Google refuses an answer, a file, a reaction or `join` in a person's first direct chat because the chat still waits for one press of Accept in Google Chat, the command says so and names the steps, in place of a bare `auth` or `not_available`. This holds for a direct chat with a message in it and no answer ever out, and not for a refusal Google marks as a scope, a policy or an API that is off. The failure kinds, `join`'s result words and the calls to Google are unchanged. A sentence of Google's not known for such a chat is logged with names, addresses and ids masked. The Google Chat skill names the sign and the way through.
- A send is no longer given up after 25 seconds while gc is still delivering
  it. It has 5 minutes, the new `send_budget` setting (`"25s"` to `"10m"`), and
  the separate 35-second limit on gc's outbound call is gone. gc's callback
  keeps its 25 seconds. The recovery sweep's attempts have the same budget: cut
  at 25 seconds, they could ask a slow gc to record one message for as long as
  it stayed slow.
- `publish`, `reply-current` and `upload` say one of four outcomes on their
  last line, each with its own exit code: delivered and recorded (0);
  delivered, not recorded, never to be sent again (3, was 0 with advice to
  retry); not delivered, safe to send again (1); unknown, look in the room
  first (4, was 1 and "delivery failed"). "Not delivered" now needs proof that
  nothing was posted. Without it `failure_kind` is `unknown`, and stays so
  until a later try with the key delivers. A script that takes every nonzero
  exit for a failed send must let 3 pass.
- "Not delivered" no longer rests on gc's word alone. A send is marked open in
  the state file before its create goes to Google, and the mark goes only when
  Google refuses it or takes it. So a plain failure from gc, while its callback
  is still posting or after an answer was lost, is now `unknown`. A failed
  `--to` lookup says `unknown` too when its key may already have posted.
- The recovery sweep passes over a send whose own command is still at work.
- A finished send keeps no post text in the state file, only a SHA-256 digest of it. The text goes in the save that ends the send; a send still to be posted or recorded keeps it. Once it is gone, a retry with the same key must bring the same text to post or record what is left; another text is refused as `permanent`. Records finished before this change stay as they are.
- A Markdown link in a message reads `label: address`, or the bare address
  when the label is empty or is the address. It was sent as Chat's
  `<url|label>`, which Chat was seen to show as plain text in a message
  sent as a person (the adapter sends as one); Chat's own linking then took
  the address with `|` and the label's first word on its end, so a reader
  opened a wrong address. The rule: an address is always followed by
  whitespace or the end of its line. Emphasis that would close right after
  a link closes before the address (`**[a](https://example.com/a)**` reads
  `*a*: https://example.com/a`), and any other character right after a link
  gets one space first (`[a](https://example.com/a).` reads
  `a: https://example.com/a .`). The address is written byte for byte
  (`|` no longer becomes `%7C`), except `<` and `>` (still `%3C` and `%3E`)
  and a space or tab inside `<...>` (now `%20` or `%09`). A link whose label
  holds `>`, once left as Markdown, now converts too.
- A line-start list number (`1. `, `2) `) is sent with a no-break space after
  it. Chat markup has no numbered list, so the line was already plain text
  there; a reader that takes the message as Markdown made it a list item
  and dropped its number from the text. The adapter sent the numbers before
  this change too. Whether the line now shows its number on screen in every
  case is unproven until a person reads a real message.

- In a space set to `mentions`, the turn of a person's untagged reply in a
  thread where the identity posted earlier, and of an untagged edit of it,
  ends with the line `[reply in your thread]`, so the agent can tell it from
  a tag; `gc gchat read` leaves that line out. A tag, a DM and a space set
  to `all` keep their text.
- A subscription Google deleted after it expired is made again. Google
  can answer a Get of a deleted subscription with 403 "(or it may not
  exist)", not 404, and the adapter took that 403 as final: it never
  created a new subscription and mailed a wrong IAM cause. Now a 403 or 404
  on the saved subscription is checked against the List with the adapter's
  filter: a List with no live subscription proves it gone, the adapter
  creates one and logs `subscription made again` once; a refused List keeps
  its permission error and IAM text. A renewal or reactivation answered
  403 or 404 asks the List the same way. A 403 or 404 on a pending
  operation drops it (a dropped create first holds two minutes, as a
  failed create does), and the next attempt reads the subscription.
  Google can make a subscription again under its old name, so one made
  again after the saved expiry starts the lapse's catch-up at once, as a
  new name does, not at the hourly sweep.
- One `gchat: credentials` mail at the first refusal of each credential
  outage, not only at install. The mail's dedup key was the same for every
  outage, so gc held back every later mail while the install's mail was
  still unread. The key now names the outage by its start, kept in the
  state file (`credential_outage`), so a restart within one outage mails
  nothing more. The mail carries Google's error code and error subtype
  (`invalid_grant (invalid_rapt)`) and never the token or the client secret;
  `credentials recovered` is logged once when a credential works again. The
  README says what `invalid_rapt` means and Google's cures for it.

- `gc gchat join --space spaces/ID` with no other flag joins a teammate's
  direct chat with no owner's code. It does so only after Google shows the
  identity invited, and only when Google types the conversation a direct
  message and one read of its members gives exactly one other member, a
  human, whose Google Workspace domain id equals the identity's own as the
  adapter learned it, neither empty. A box with no owner joins such a chat
  too. With `--request` or `--yes` there the answer is `no_code_needed`, and
  nothing is minted or used. Every other invitation keeps the owner's code,
  unchanged. No mail domain is read. The join's attempt record and its log
  line gain `basis` (`owner_yes` or `teammate_direct`). Measured since: Google
  refuses this join in a person's first direct chat; see the entry on
  `gc gchat join --help`. UNPROVEN: that the members read answers an invited identity with
  domain ids, and that a box knows its own domain id.
- The adapter keeps no owner. On a box, where root's directory
  `/run/gchat-owner-claim` exists, owners come from root's owners file alone,
  trusted only because root owns it, and any owner the settings name is
  ignored with one log line. A code-shaped message sent alone in a direct
  chat is handed to the box's root-side door before the mayor sees it, and
  its turn ends with one fixed line saying what the door answered. New:
  `gc gchat owners` lists the owners and removes one after an owner's yes;
  a new owner comes by a code from the owner page alone. New:
  `gc-gchat-adapter owner-claim-check`, which the box's helper asks before it
  mints a code. A city that is not a box keeps the owners its settings name,
  and no owner code is taken there. With `ACK_REACTION=jev`, a one-time code
  in a text, alone, inside a sentence or between formatting marks, is cut
  out before the reaction provider reads it, in the shapes the README lists.
  Not every code is found. The README names the shapes known to pass, among
  them a code split into pieces that are not fours, which can reach the
  provider whole, and a code glued to the end of a secret-shaped token,
  whose last four characters the redaction's mark can keep.
  While the adapter cannot confirm which account it signs in as (its
  sign-in names no account and no Chat answer has shown it yet), a
  code-shaped message is not handed to the door: its turn says the box
  could not check it, and one log line records the refusal; one from the
  account the adapter's state carries waits until the adapter can tell
  whether that account is still its own. A turn's from
  line asks who is an owner as the turn is delivered, so a retry, a replay,
  a held room message, or a deletion that carries its original's from line
  no longer labels an owner removed since as an owner.
  Tested against a stand-in door only.

- A space set to `mentions` now delivers a person's untagged reply in a thread where the identity has an earlier message, and acknowledges it as it does a tag; the Google Chat skill says so and reads such a reply as addressed to the agent when it answers it or asks it something; spaces set to `all` keep their delivery and acknowledgement, never-silent notices are unchanged, and the check reads the adapter's ledger and makes no Chat call.

- Never-silent observations and operator resolution follow every enrolled member of merged turns; body headers are quoted across the full Unicode invisible and blank class without changing their bytes.

- Owner changes preserve delivery uncertainty, fragment limits and retry state; withdrawals clear every pending or unresolved merged/folded payload, and merged body headers are quoted as they display through Unicode format characters and spaces.

- Coalesced retries refresh withdrawn members before posting, preserve literal edit prefixes in history, quote body from-line prefixes, isolate malformed held records, and count retried catch-up acts against the budget.
- Withdrawn window-on deliveries retain their message history but cannot be replayed, including by a rolled-back 0.5.0 reader; replay leaves the withdrawal reason intact and operators can accept the record.

- Room chatter now waits a per-space window (default eight seconds) and arrives
  as one turn, with each message's full from line. DMs, mentions and replies in
  the mayor's threads arrive immediately; reactions wait for the window.
  Catch-up merges missed messages, and the ledger keeps held messages across
  stops and crashes. `coalesce_window = "0s"` restores individual turns.
  A box that sets nothing changes behavior when its adapter updates and restarts: the default is on.
  Remove the setting before rolling back to an older adapter.

- Required Google API reads now keep a message or reaction on hold when a
  redirect body gives a different error code. The adapter discards that body
  for required calls, optional lookups and replacement credential checks.
  Token refresh, sign-in code exchange and managed identity lookups now
  refuse redirects. P1 and P2 below remain UNPROVEN.

- The authenticated Google API clients for required calls, optional lookups
  and replacement credential validation now return the first redirect as a
  failed call. P1 (UNPROVEN) assumes Chat, People and Workspace Events
  answer ordinary requests directly. P2 (UNPROVEN) assumes media downloads
  also answer directly. A redirected download produces an unavailable
  attachment note.

- The skill tells an agent to tag the one person whose answer or action its
  message needs, as `<users/ID>` with their numeric Chat id, and nobody when
  it asks nothing of anyone. That Chat then notifies them is UNPROVEN (gp-fkb9).

- Every message the adapter sends states Chat markup syntax
  (`MARKUP_SYNTAX_CHAT`), so its formatting and `<users/ID>` tags read the
  same whichever syntax the project's Chat app saved. Google's default is
  Markdown for a newly created Chat app or a project with none saved, and Chat
  for an existing app. The rest of each request is unchanged. In a project
  saved as Markdown, numbered lists and tables now show as plain text, as they
  already did in one saved as Chat (gp-x8tx).

- Remove saved attachments when a message deletion is learned, and files of
  attachments an accepted edit took away. Cleanup retries survive restart;
  past deletions are left alone at an update. Nothing expires by age or is
  removed to make room. Ledger text, delivered turns and other copies stay;
  commands, settings, subscriptions and deletion turns are unchanged. Deletions
  outside membership or event retention cannot be learned. A merge changes
  no box (gp-s7oh).

- Bound a newly listed room's first read by the installation floor while allowing its adding message within the join margin.
- Add `gc gchat join` for one invited room, with a one-time code checked in
  the owner's direct-message reply. The membership write permission is asked
  for only by join, separately from standing credentials. Until the admin adds
  it and the box's key holder serves it, the command explains what is missing
  and joins nothing. Updating alone preserves startup scopes, every existing
  command, inbound delivery, health, and existing ledger fields; optional join
  records are discarded on rollback. No version change. Google acceptance is
  UNPROVEN: fake coverage awaits a real proof call.
- The join rechecks its identity before it spends the owner's yes and again
  before it writes. If the identity turned conflicted meanwhile, the yes stays
  unspent and nothing is written; past the spend, nothing is sent and the
  answer says to request approval again (gp-bmx4).
- Recover the mention that adds the identity to a room with a bounded first-read margin; bound rooms discovered without an event by membership/inventory time and log first discovery and read completion (gp-vak9).

- The skill gives reactions fixed meanings, with the same tables and rules
  as the Slack fragment and the WhatsApp skill, in place of any emoji that
  fits (gp-adh3). The rows are a catalog, `reactions.json` at the pack's
  root and the same file in all three packs: the reactions an adapter may
  place when a message arrives, and those that claim a finished fact,
  which only the mayor places (gp-bis1).
- Add opt-in never-silent owner notices, durable outage mail and health/status reporting for newly addressed human messages.

- Answer a message with `--to` on reply-current, publish or upload. The adapter
  takes the space and thread from the message and refuses conflicting ids.
  Reply-current no longer guesses a destination and requires `--to`; publish
  with a space starts a new topic. Results and identifier-only delivery logs
  show where each send landed. The ledger retains the answered message.

- Resolve reports whether a replay landed or is waiting and why. Each replay
  clears its waiting and end mail marks, so a stuck replay is mailed once
  after two minutes even if an earlier life was mailed. Clear a fragment
  from the input box before replaying it. Pending waiting-mail age counts
  from the later of recording and the latest POST; a burst released by a
  stuck head or gc outage gets a fresh two minutes. No ledger field is added.
- Text status includes the raise time, end mail time and fragment mark.

- A Chat message gc answers `failed` or `held` (nothing reached the agent's
  terminal) is retried until it lands, no longer given up after four POSTs:
  the first four run as before, then the waits are 8, 16 and 32 seconds and
  one minute, for up to 24 hours from when the adapter recorded it (then it
  is unresolved as `not delivered within the retry bound`). `partial` keeps
  its four-POST bound (a `partial` first met after the fourth POST stops
  there), and so does `held` with a `partial` member, also when gc answers
  the message's other POSTs `failed`: the record keeps the mark across a
  restart, and a replay clears it. gc's `held` status, from gc's
  composer-hold change, is understood.
- The messages of one space reach gc in the order they were recorded: a later
  message waits while an earlier one is retrying or not yet posted. A message
  pending at gc holds nothing back, so a burst to a busy agent flows.
- A retrying message, or one waiting behind it, no longer keeps catch-up
  open: health can read `ready` while messages wait or are stuck, and
  outbound recovery keeps running. `status` and the mail show them.
- A message waiting two minutes or more, and one that becomes unresolved, is
  mailed to the identity's agent (`gchat: delivery`): ids, cause, age and
  commands, never the text, the sender or gc's error text. Of the messages
  waiting in one space only the first is mailed, naming how many wait behind
  it. The waiting mail says the message still arrives when the session
  clears. A message mailed while waiting gets one more mail if it ends
  unresolved for a reason other than the 24-hour bound, a withdrawal
  included; no message is mailed more than twice in one life (a replay
  starts a new one). A withdrawn message never mailed while waiting, and an
  unresolved row from before this version, are not mailed. A mail still in
  flight when a replay starts marks nothing, so the replay is mailed as if
  that mail had not been sent; each life of a message has its own mail keys
  at gc.
- `gc gchat status` shows each delivery's age, cause, POST count, next attempt
  and raise time, and counts `stuck` deliveries.
- A receipt that concludes `pending` after every member took the whole paste
  commits as `landed_unconfirmed` (counted under `turns:<space>` and
  `unconfirmed:<space>`); a terminal hold is unresolved with the cause `held`.
- A pending receipt's one-hour deadline counts from the latest POST, not from
  when the message was recorded.
- A record adapter 0.5.0 left between two saves after a fourth "not
  delivered" (intent, four POSTs, no cause) is never posted again: it ends
  unresolved as `delivery retries exhausted`, cause `unknown`, and is mailed.
- The ledger's change record gains `next_attempt`, `posted`, `cause`,
  `fragment`, `raised` and `raised_end`, each omitted when empty; the version
  stays 1 and a 0.5.0 ledger loads and saves unchanged. Going back to 0.5.0
  turns a waiting message with four or more POSTs unresolved without a mail
  and posts a message that waited behind another at once: resolve waiting
  rows first.
- Docs only: the README's sample owners line uses an invented given name. No
  code change.

- First start and state reset begin history at the first successful subscription
  attempt, with an optional `first_start_history` window of up to 168 hours.
  Every older act stays out of turns on live delivery, redelivery and recovery;
  new acts on old messages still arrive, and `gc gchat read` keeps reading history.
  Cursorless spaces start at the preceding inventory, or first load on a released
  ledger without that boundary. Old queued acts leave those spaces as non-turn
  records. Saved cursors retain their outage, and never-read spaces report no
  false history loss. Rollback keeps cursors and recognizes the skipped records.

- Fill incomplete senders before classification and log each lookup failure cause once per source. The cost is one GET for each new sender, bounded at 3 seconds, inside the gate (no call for a message or a reaction of a sender the cache holds), and a sender is asked again after 1 hour, a failed one after 10 minutes. Whether the message and membership GETs return both fields is UNPROVEN, and the rule can classify a sender whose name is still missing.

- An inbound post may hold the adapter's gate up to 120 seconds instead of 35,
  and with a re-post up to 245. One GET of gc's `/health`, bounded at 5 seconds,
  follows an unanswered post only if the latest answered post supplied a
  receipt. At most one more post of a message is made on
  the receipt and uptime proof. The notice's mail command may run up to
  120 seconds and its wake command up to 60. Every `gchat: delivery` mail now
  asks gc for a turn of the agent. A notice the dedup key suppressed costs one
  line in the agent's session. Claim by message ID (P1), the sign (P2), uptime
  (P3), mail notification and deduplication (P6), and wake (P7) are UNPROVEN.

## 0.5.0 — 2026-11-09

- Prefer a prebuilt adapter on PATH (or GC_GCHAT_ADAPTER_BIN) before building;
  stamp the pack version into local and Linux release binaries.
- Keep unrecognized per-space history 403s scoped to that space; reserve credential holds for 401 and scope errors.
- Preserve supported nonempty path and endpoint overrides in shell launchers; keep authentication mode file-based, matching the binary.
- Bound subscription create, get, list, renew, and reactivate requests to the two-minute operation timeout.
- Give uploads a size-based transfer budget and align the command's timeout, including automatic retries.
- Retire spaces whose history returns 404, preserving fetched records and allowing live-space send recovery.
- Persist join-time history bounds and clamp catch-up overlap so pre-join messages stay unread.
- Serialize media accounting and downloads across readers; refuse downloads when usage cannot be measured.
- Clear the learned organization domain atomically when the authenticated identity changes.
- Reuse or strip provenance frames only when the ledger marks them adapter-authored; preserve legacy user text.
- Retry unknown managed identities and rebuild the running Chat client after discovery.
- Bound sender directory lookups to 30 seconds, then use the existing external fallback.
- Inbound attachments always carry a mime_type: Chat sends no contentType for
  Drive links, and gc rejects an attachment without one (HTTP 422), which
  silently dropped any message with a Drive attachment. Drive links without a
  type carry application/vnd.google-apps.file, other untyped attachments
  application/octet-stream, and the text line omits an empty "()". The fake gc
  now enforces gc's rule so the suite catches it.

- Bound inbound attachments: `media.max_attachments` (default 20) caps the
  files one message downloads and `media.max_total_bytes` (default 2 GiB) caps
  the store. Past either bound the attachment is reported unavailable —
  "attachment limit reached" or "storage quota reached" — and nothing already
  stored is deleted, because the agent may still be reading a path it was
  handed.
- Refuse endpoint overrides that would put a credential on the wire: the Chat,
  events, People and both OAuth bases must be `https`, or plain `http` on this
  machine, with no credentials or query. `GCHAT_PUBSUB_ENDPOINT` must name this
  machine too, since its transport is unauthenticated. The error names the key
  and the value, and the adapter does not start.

## 0.4.1

- The frame's directory lookup asks `people.get` for `READ_SOURCE_TYPE_PROFILE`
  only. `READ_SOURCE_TYPE_DOMAIN_PROFILE` is not a `ReadSourceType` and Google
  answers HTTP 400, so every sender resolved to no address and was classed
  `external`, owners included.

## 0.4.0

- The frame line ends with the message's own id, `| item
  gchat:spaces/A/messages/B`, so the agent can name the message it is
  acting on and the box's key holder can look it up at the source (sender
  and space members, from the Chat and People APIs) before reading another
  mailbox on that person's behalf. Reactions and the adapter's own notices
  carry no item.

## 0.3.0

- Every turn starts with a provenance frame, `[from: Name <address> |
  class]`, written from Chat's record of the sender: `owner` (`GCHAT_OWNERS`),
  `organization` (`GCHAT_ORGANIZATION_DOMAIN`, or the identity's own Workspace
  domain learned from its messages), `external` (everyone else, bots, deleted
  users). Addresses are read from the Workspace directory with the key holder's
  `directory.readonly`; without it the frame shows `users/<id>`. Invisible
  characters (zero-width, bidi overrides, Unicode tags) are removed and counted
  in a trailing line. A deletion keeps the original turn's frame. History
  (`gc gchat read`) returns the text without the frame.

## 0.2.0

- Add `GCHAT_TOKEN_SOURCE=keyholder`: the adapter asks a key holder over a Unix
  socket (`GCHAT_KEYHOLDER_SOCKET`) for the identity's access tokens instead of
  refreshing a desktop OAuth credential. No client file, no token file, no
  keyboard sign-in; a refused mint is retried every 30 seconds, and the Chat
  identity is learned from the Workspace directory (`directory.readonly`).
- With a key holder, a Chat refusal of a freshly minted token (no Chat app
  configured, Chat off for the user, a new user without a conversation) keeps
  the adapter retrying in `initializing` with one `chat-access` notice, instead
  of parking in `needs-sign-in` for a sign-in nobody can do.
- `gc gchat auth` forwards to `boxboxbox-google enroll` when sign-in is managed;
  `auth --check` asks the key holder.
- Drop a leading agent handle (`**mayor:**`) from outbound text: gc's reply
  reminder asks for it, Chat already shows the identity.
- Sweep a newly joined space's history from the join time: live, Google's
  all-spaces subscription delivered the identity's membership but not the
  message posted in the new space seconds later. Nothing before the join is
  read.
- With a key holder, learn the Chat identity from the user's own direct
  messages when the Workspace directory is closed to it.
- Hold a space, not the credential, on Google's generic 403 ("permission
  denied ... or the resource doesn't exist"): seen live for a direct message the
  identity was invited to as an external user and never joined. Only a 401 or
  an explicit "insufficient authentication scopes" is a credential problem.
- Send Chat's reply-fallback option only with a thread: Google refuses it on a
  top-level post into a named space ("does not specify which message to reply
  to", seen live), which broke `publish` and `upload` without `--thread`.
- `upload` passes the file's physical path: the service checks it against the
  upload root without following symlinks, and a home directory may be one.
- Run against gc 1.5: its inbound answer is the synchronous routing result
  (mapped to `delivered` or `no_route`; no receipts), and it rejects
  `reply_instructions` on registration, which is then resent without them.
  The contract test accepts both the 1.5 and the newer shapes.
- Ship the `google-chat` skill: when to speak, how to reply in a thread, files,
  reactions, history, sharing work.

## 0.1.0

0.1.0: first version, text, threads, DMs, ambient listening, history, files both ways, reactions, catch-up, unresolved deliveries

- Package the Google Chat user-identity adapter as a private gc proxy service.
- Add auth, publish, reply-current, upload, react, read, spaces, status, resolve
  and state commands, including idempotency keys and delivery/recording results.
- Add a doctor check for secrets, forced token refresh, subscription and route.
- Expose pending and unresolved delivery metadata in status for operator recovery.
- Document Google setup, per-city configuration, retained history, delivery
  uncertainty, registration caching and safe ledger recovery.
