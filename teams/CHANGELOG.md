# Changelog

## Unreleased

- Added to a group chat that is there already, the agent gets what is written
  from then on and not the chat's history. Before, when the history was shared
  with the account, every line since the box's first start was handed over at
  once. The same holds for what was written while the account was taken out of
  a chat and before it was added again. The reader goes by the chat's own
  events, which name who was added and when. A line from before stays history
  when somebody likes or edits it later. It is not counted as dropped. When
  Microsoft has not listed the event of the adding within five minutes, the
  lines that need it are handed over, as before: a new one can be among them.
- A line of a new chat that Microsoft refused at first is not lost when Graph
  fails for a moment at the second reading of that chat.
- New: `gc teams resubscribe` ends the box's one Teams subscription at Microsoft
  and makes a new one, without a new sign-in. It is for a company whose
  administrator has just lifted a limit on the app, when messages still do not
  arrive. What was dropped before comes in from the chats' history, each line
  once. When Microsoft does not end the old one, nothing is changed on the box
  and the command names the HTTP status. Nothing calls it by itself. It
  refuses for ten minutes after the last use and after five new subscriptions
  within four hours, and names the time from which it can be used again.
- `gc teams status` says `not-hearing`, and `gc doctor` fails with the reason,
  when Microsoft's notices of messages fail a check and none was taken since:
  how many, which check and when the newest came. Before, only another
  company's notices showed, and a box that dropped every message for a missing
  proof token went on saying `ready`. For that one the reason names Microsoft's
  cause, an app that the company's administrator has limited to certain
  accounts, and the README has the step. The first message that gets through
  ends it and brings the dropped lines from the chats' history. A token that
  only ended while the box was away does not count once that history was read.
  While there is no live subscription either, the reason names that too.
- `ops/teams-code.py list` shows for each box how many notifications came
  without Microsoft's proof token since the last one that had it, and when the
  newest came. The gateway counts them and opens none. With an older gateway
  the command says that it does not count them yet.
- The opening line of a new chat reaches the agent also when Microsoft sends no
  notice of it. It can be written a moment before the event that announces the
  chat, and Microsoft's list of the chat can have it later than that event.
  Before, the reader then passed it over for good. A chat that is new to the
  box is now read twice more, about half a minute and five minutes after its
  first notice, and every reading of a chat begins ten minutes before its
  newest line. Nothing is handed to gc twice for it. A line that was dropped
  because Microsoft did not open the new chat's list yet comes with the
  reading at which the list opens, and is not counted as dropped any more.
- The newest line of a quiet chat is not answered again when the reader has
  taken in 16,384 other messages since. Before, the next daily look brought it
  a second time.
- An event of a chat (somebody is added, the chat gets a new name) does not
  reach the agent any more. Before, it came as an empty message from
  `unknown`, because Microsoft gives it the type `unknownFutureValue`. The
  reader now goes by Microsoft's `eventDetail` too, on the notice or in the
  chat's list. A message without that field is handed on as before, also when
  its type or its sender is not known.
- A key holder that names the company by one of its domains works. Before, the
  reader compared that domain with the company's id on Microsoft's notices,
  letter by letter, and threw every message away, while `gc teams status` and
  `gc doctor` said that all was well. The reader now asks Microsoft once for
  the domain's id and keeps it. At the first start of this version on such a
  box, the lines that were thrown away come in from the chats' history; one in
  a chat that began since can wait for the next daily look. The setting can be
  changed from the domain to the id and back after that start, not before it.
- `gc teams status` says `not-hearing`, and `gc doctor` fails with the reason,
  while the company's id is not known, after a notice was thrown away because
  it is not for the box's company, and when `inbound.json` belongs to another
  account or app. That last one stopped the reader before too, without a word.
- A sender is `organization` when their company is the account's own, as the
  chat's list of members has it. Before, it was the key holder's tenant, which
  is the app's and can be another company.
- `gc teams status --json` names the gateway that the running service speaks
  to: `inbound.gateway`, its scheme and host alone. `ops/teams-code.py` gives
  a box no code when that is another gateway, or when the adapter is older
  and does not say it.
- New, for the operator's Mac: `ops/teams-code.py` connects one named box to
  the Teams gateway. It looks whether the box is ready, gets the one-use code
  and hands it to the box in the same run, and says "done" only when the box
  and the gateway both do. The code and the admin key are shown nowhere.
  `ops/teams-code.md` has its sentences and the next step for each.
- `ops/teams-code.py end BOX` ends one box's key at the Teams gateway, for a
  customer who leaves, a box that is rebuilt or a key that leaked. Without
  `--live` it shows which enrolment it would end and changes nothing. The
  gateway has a new route for it, by the enrolment's id: the old key is refused
  from then on, the box's open connections are closed, and nothing is deleted.
  Before, that took SQL typed by hand against the gateway's database.
- The reader confirms its subscription with Microsoft at the latest every 30
  minutes, and whenever the key holder has served a newer token. Before, it
  sent the first renewal 21 hours after the start. Microsoft pauses delivery
  when nobody confirms a subscription, so a box went deaf about an hour after
  its start. A box clock that is set back while the service runs does not hold
  the renewal up. A failed renewal no longer stops the inbox from being read.
  It is logged, shown and tried again after 30 seconds, or after the time that
  Microsoft's answer names, and so is a new subscription that Microsoft
  refuses. The wait after a failed renewal does not hold up a new
  subscription.
- One good confirmation answers a request of Microsoft's to confirm that waits
  in the inbox while gc or Graph is away. Before, every read of the inbox sent
  another one, up to twelve a minute. A request that comes in the ten minutes
  after a confirmation is answered when they are over. A request that waits
  when the service starts is answered at once, whatever the box's clock says.
- `gc teams status` says `not-hearing` in place of `ready`, and `gc doctor`
  fails with the reason, when the last good confirmation is more than 45
  minutes old or there was none, when there is no live subscription, and after
  the box's clock was set back until the next renewal. The status also shows
  when Microsoft last confirmed the subscription and the last failed renewal.
  Sending does not change.
- After a time without notices the reader looks at the renewal for what was
  written meanwhile, in the chats it knows and in one that began in between.
  Before, a missed line waited for the next message in its chat or the next
  daily look. The chats still to be read are kept on disk, so a failure of gc
  or Graph in that moment loses no line. When the list of chats for this look
  fails, it is tried again, and the messages do not wait for it.
- A notice that fails a check is logged with the check that failed and the
  kind of notice, in place of `validation token` or `clientState` for all.
  For a lifecycle notice the line says which event it was, which of
  Microsoft's five fields were there and how many others. No value from a
  notice is logged.
- The adapter's registration with gc now carries the three capabilities gc
  requires: no child conversations, no attachments and 80,000 as the longest
  message. gc refused the empty list with HTTP 422, so it could not send
  through the adapter. The two send commands were not affected.
- The reply line that stands under each Teams message works when it is copied.
  gc printed its general line, `gc teams reply-current --conversation-id <chat>
  --body-file <path>`, and the command refused it with its usage text, because
  it took `--to` alone. It now takes exactly one of the two. The adapter also
  registers a line of its own with gc, one line long, with the chat's id. A gc
  that does not know such lines registers the adapter as before.
- The running service finds a new enrollment within two seconds, and `gc
  teams status` says `enrolled` at once. Before, the reader looked every 30
  seconds and the status changed only at the end of its first full read, so
  the box looked as if it needed a second restart.
- A message that reaches a busy agent is no longer counted as dropped. gc
  answers `pending` when the whole text is in the terminal and it did not see
  the agent start on it, and the reader now counts that as delivered. A
  message that gc is still working on waits for up to one hour. It is not
  sent again and does not hold up other messages. A message whose end gc
  cannot tell is counted as unconfirmed, and so is one of which gc says that
  only a part landed. Neither is sent again. `gc teams status` shows all of
  these apart from drops, and its count of drops no longer holds the
  account's own messages and Teams' system events.
- A message that gc holds because a draft stands in the agent's input line is
  kept and sent again. The reader used to acknowledge it, so it was lost
  without a count.
- Added `gc teams members`, `gc teams start-chat` and `gc teams add-member`.
  The first lists a chat's members with their user and company ids. The other
  two start a one-to-one or group chat and add a person to a group. Each asks
  the key holder for its own permission when it runs (`Chat.Read`,
  `Chat.Create`, `ChatMember.ReadWrite`), so a box without the last two runs
  as before. The adapter never repeats a start or an add by itself. After a
  lost or unclear answer the command says that the outcome is unknown and how
  to look. Only HTTP 400, 401, 403, 404 and 429 free the idempotency key. A
  guest's sign-in name (`#EXT#`) is refused before Microsoft is asked. The
  skill allows both only on the owner's word.
- When the company approved more for the app than the box's own list of
  permissions carries (`scope_exceeds_setting`), `gc teams status`, `gc teams
  auth --check` and the `teams: credentials` mail now say so.
- Added `gc teams reply-current`, `gc teams publish` and gc's Teams
  callback. Sends share a paced queue and durable delivery records.
  A sign-in refusal clears waiting sends. Status reports sent and queued
  counts and the last send error. The skill covers when to speak in a chat.
  Commands and adapter registration send gc's required request header.
  Lost answers are checked against the chat history Graph returned before
  the send. Queue size and retry time are bounded.
- New pack, version 0.1.0: Microsoft Teams for a box, first slice. One
  `proxy_process` service, `teams`, whose Go adapter takes Microsoft Graph
  access tokens only from the box's key holder over its Unix socket
  (`TEAMS_KEYHOLDER_SOCKET`), never a refresh token. A key holder refusal
  with HTTP 4xx and a code is `needs-sign-in`, asked again every 30 seconds
  without a restart, with one `teams: credentials` mail per outage to the
  configured agent; anything else stays `initializing` and retries.
  `/healthz` always answers 200. `gc teams auth --check` proves the token
  with Graph `GET /v1.0/me`; `gc teams status` shows the state, the account
  and the app registration the key holder signs in through; a doctor row
  checks all three. The app registration's client id is the key holder's
  configuration and appears nowhere in this pack.
- Added optional inbound Teams chat delivery, `gc teams enroll`, and
  subscription and inbox status. The box verifies and decrypts notices,
  frames senders, catches up from chat cursors and records each message
  version before acknowledging its row.
- New, for the operator's Mac: `ops/gateway-deploy.py` deploys the Teams gateway
  from the head of main. It takes the gateway's name and a word, plan, live or
  back, and nothing else. It stops when more than code has changed, looks at the
  gateway for a minute after the change, and goes back by itself when the look
  is bad. No part of the key it opens is ever printed.
  `ops/gateway-deploy.md` has its sentences and the next step for each.
