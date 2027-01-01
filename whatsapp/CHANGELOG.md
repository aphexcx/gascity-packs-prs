# Changelog

## Unreleased (dy-szd6au)

- When `gc whatsapp publish --file` is refused, the refusal says which file it means, the
  file or the caption file, and its path. Before, a caption file in `/tmp` was refused in
  words that read as if the file itself lay outside the city directory.
- The skill and the command's help say that a caption file must lie inside the city
  directory too, and that `--caption` is the short way for a few plain words. The rule
  itself is unchanged.

## Unreleased (gp-8ks0n)

- When Meta refuses the Dynasty number's fixed line to somebody who writes for the first
  time, at once or by a report a moment later, that person's next text is answered, from
  an hour after the refused try. Before, they heard nothing for seven days. A line that
  may have gone out is still never sent twice.
- The gateway's `/healthz` says how many of its own lines Meta refused in the last 24
  hours (`own_lines_refused`), and Meta's error code and the time of the last one
  (`last_refused_code`, `last_refused_at`). No number, no country, no text.

The gateway's store gets one table (`0012_own_lines.sql`), to be applied before the
deploy. No box changes, and nothing changes for an owner. The gateway of a customer's own
number writes no line of its own: it shows the three fields too, always 0, null and null.

## Unreleased (gp-a40ml)

- On the clients' line `gc whatsapp send` and `gc whatsapp handover --matter` take the words
  on standard input alone (`-`). A file's name is refused, and so is more than the limit:
  nothing is cut off in silence.
- The owner's commands and the set-up of that line refuse the session `clients`.
- `gc whatsapp day` says in which group the team hears of a hand-over and over which line, and
  when nobody does.
- The linked road's tool is judged where it is named and before each run: after all links it
  is a file outside the sessions' folders, the line's own data, `.wa-media` and the
  temporary folders.

## Unreleased (gp-f54op)

- The clients' line has its session: the pack `whatsapp-clients` brings the agent and the
  named session `clients`, its rules and its skill. It answers from the owner's own
  words in `whatsapp-answers` and from the talk, and hands over the rest. A second skill
  tells the owner's assistant what the owner's words about that number mean and how the
  answers are kept. The doctor's row `session` is red when that session would run on
  another account than the owner's assistant, and yellow when gc or the line does not say
  who that assistant is.
- `gc whatsapp read` shows where the owner allowed somebody again or gave a chat back, so
  that an old wish for no more messages is not taken for a new one.

## Unreleased (gp-vy8jq)

- A chat of the clients' line can be given to the office: `gc whatsapp handover p-1234
  --lang pt --matter FILE`. The client reads one fixed line, the chat is the office's and
  stays unread on its phone, and the team reads one notice for all who wait, in its own
  WhatsApp group or else in the owner's chat; with `--urgent`, for somebody in danger, one
  of its own at once. `gc whatsapp day` is the owner's one line a day, counted by the tool,
  at the owner's hour. Without a model's turn the team also hears once an hour that people
  have waited longer than 15 minutes, and the owner's assistant hears when the door is held
  or Meta's mark falls. What a client wants never goes over the Dynasty number.

## Unreleased (gp-rwlrj)

- The clients' line takes the adapter's lock, on `adapter.lock` in its own folder,
  before it reads its list of people. gc runs two processes for some seconds when the
  pack moves to another commit, and each wrote its own list: a client who wrote in
  those seconds could be lost, and one whom the owner had forgotten could come back.
  The move to this version itself is not covered: the process before it has no lock.

## Unreleased (gp-pgynx)

- `gc doctor` has seven rows for a clients' line, in the pack `whatsapp-clients`:
  its route, its session, its gateway, the door with the reason when it is held,
  the gateway's look at Meta, the AI account's no-training mark with its day, and
  whether a client has waited longer than ten minutes. `gc whatsapp status --line
  clients` prints the same in eight lines, and no name, number or text of a
  client. A box without the line sees no new row.

## Unreleased (gp-vpaqv)

- The owner's door of a clients' line: the new command `gc whatsapp door`. The first
  yes is the sign-up sitting; a yes after a close is one question with a code, in
  English, Portuguese or Spanish, and only the owner's own line with that code opens
  the door, unless a line after it takes it back. "Close the door" in the owner's chat
  on the Dynasty number closes it within seconds, and needs no proof. The owner keeps a
  chat or gives it back, allows somebody who said stop, and sets the figures. Who said
  stop on one road is not answered on the other. The linked road's lists are taken along
  once. Last digits that fit two people touch nobody, and neither does a name that is
  somebody else's since it was read. The Dynasty number's adapter is not changed.

## Unreleased (gp-dwqhe)

- The clients' line can be read and answered: `gc whatsapp people`, `read`, `send`,
  `send-file`, and `react` with `--chat p-1234`. A refusal of the line's gateway is printed in its own words
  and is final. A send is written down before it goes out and never goes twice, also
  over a restart; the next command says what became of one that was cut off. An answer
  goes only to the person whom a read showed under that name, and after a line that they
  changed or deleted it waits for a new read. `gc whatsapp react --to` is the Dynasty
  number's as before.

## Unreleased (gp-wfr7i)

- The clients' line takes messages from its gateway. Each goes into the file of the
  person who wrote it, in the line's own folder, and is confirmed only then. No
  client's words, number or name go to gc. When somebody waits, the session
  `clients` gets one wake with a count: after a minute, then at most once in five
  minutes. The line binds its conversation to that session itself, so that a
  missing route can never give it to the owner's session. What is kept of a person
  goes 90 days after their last line, and at once by the new command `gc whatsapp
  forget`. A talk is shown to the session only when the gateway has said, for the
  newest message in it, that the chat is the assistant's. There is no command yet to
  read or to answer.

## Unreleased (gp-w9u8m)

- Two adapters no longer run side by side when the pack's version changes. gc
  starts the new adapter before it ends the old one, and for a second or more
  both held one WhatsApp session and wrote one journal. The adapter now takes a
  lock on `adapter.lock` in its state folder before it opens the journal. A
  second adapter waits for it, shows as `degraded: waiting for the adapter
  before me` in `gc service list`, holds the new sends that reach it, and goes on
  within about a second of the first one's end.
- Without `flock` (Linux) or `lockf` (macOS) the adapter starts as before, with
  one line in its log.

The move to this version itself is not covered: the adapter that runs before it
has no lock. A box gets this with a new pin of the pack and a restart of its
`whatsapp` service. The gateway is not touched.

## Unreleased (gp-3th9g)

- A box can carry a second line of this adapter, for a business's own number to
  which its clients write: the new pack `whatsapp-clients`, one service with its
  own folder, settings and gateway. This version is only the ground for it: the
  line takes no message yet and sends none. `gc whatsapp enroll` and `gc
  whatsapp status` take `--line clients`. A box that does not import the new
  pack is not changed.
- `gc whatsapp enroll`, for either line, makes the new settings file ready before
  it sends the code, which is good once. Settings that cannot be read are no
  longer replaced by a file without them.

## Unreleased (gp-pbb1b)

- `ops/wa-line.py`, a program for the operator's Mac: it makes, rolls, closes and
  removes the gateway of one customer's own WhatsApp number, keeps the list of
  these lines, and prints an owner's sign-up link only when somebody has seen,
  within the last 31 days, that the box's AI account does not train on what it
  reads. Nothing changes on a box or at the Dynasty number's gateway.

## Unreleased (gp-2drmu)

- A customer's own WhatsApp number can join its gateway, and leave it (the
  clients' mode alone). The owner connects the number in Meta's window; the
  gateway trades Meta's code for the customer's key, seals the key into its own
  store, has Meta send the number's messages to itself, and reads that back. The
  key has no other copy, and no route gives it out. An admin route takes the
  same back step by step when the customer leaves, and wipes the key.
- The link of a sign-up carries the business's name, for the page to show.
- On such a number a person is forgotten 90 days after the last line in their
  chat, theirs or the office's. A stop stays, and so does the owner's word to
  keep somebody from the assistant until the owner takes it back.

The Dynasty number's gateway does nothing differently. Its store gets one table
that it never reads (`0009_signup.sql`). No box changes.

## Unreleased (gp-wotjw)

For the gateway on a customer's own number (`LINE_MODE` = `clients`):

- When somebody of the office types in the WhatsApp Business app, that chat is
  theirs and the assistant no longer answers there. This holds with the door
  closed too, and for people who have not written yet.
- The owner can have quiet chats come back to the assistant after so many days
  (`quiet_days`, off at birth). A chat the owner keeps by name (`keep`) never
  comes back by itself.
- `GET /v1/chats` lists the chats the office has. `GET /v1/window` says how many
  lines the office typed to a person in the last 24 hours (`office_lines`) and
  when the chat last became theirs (`office_last`), without a word of them.
- Contacts and old chats that Meta sends from the app are counted and dropped.

The Dynasty number's gateway does nothing differently. `0011_office.sql` changes
two tables that it never reads. No box changes.

## Unreleased (gp-tbnkv)

- The gateway of a customer's own number checks every 15 minutes whether Meta
  still sends that number's messages here, whether its key works, whether the
  number is still in the Business app and on Meta's platform, what mark Meta
  gives it and whether the account may send. When not, it closes the door
  itself, and `GET /v1/door` has the reason, a sentence for the owner and when
  Meta's last notice came. An
  address that got lost is set again once a day. After two hours without an
  answer from Meta the door closes too, and opens again when Meta answers.
- Our own switch: `POST /v1/admin/door` stops one line at once and lets go of
  it; `GET /v1/admin/line` shows it. The box cannot open a door that we hold.
- `POST /v1/admin/line` keeps the day on which we last saw that the box's AI
  account does not train; the box reads it in `GET /v1/door`.

The Dynasty number's gateway does nothing differently: its timed job, its routes
and its answers are as they were. Its store gets one table that it never reads
(`0010_health.sql`). No box changes.

## Unreleased (gp-gmlvx)

- On a customer's own WhatsApp number (the gateway's clients' mode, below), a
  person who writes only a stop word ("stop", "pare", "no me escribas") is not
  answered again until the owner allows them. The gateway hears it, also while
  the door is shut, and refuses every send to them. It uses the words of the
  box's own stop list and its key for a number, so that the two can be kept as
  one (`GET` and `POST /v1/stops`; the gateway README, "Who said stop").

The Dynasty number's gateway does nothing differently. Its store gets one table
and one column that it never uses (`0008_stops.sql`). No box changes.

## Unreleased (gp-qet27)

- The gateway has a second mode, for a customer's own WhatsApp number: people
  nobody invited write first, and the customer's assistant answers them. It is
  off unless the var `LINE_MODE` is `clients`. A door that the owner opens and
  closes decides whether anybody is taken, and every rule that holds back an
  answer is checked in the gateway: only after a person's own line, only within
  24 hours, no templates, not in a chat the office has, three answers after a
  person's last line, and a daily figure of the owner's. The gateway README has
  the routes and the refusals ("The clients' mode").

The Dynasty number's gateway does nothing differently. Its store gets two tables
that it never reads and two indexes (`0007_clients.sql`). No box changes.

## Unreleased (gp-yk8ny)

- `ops/wa-token.py`, a program for the operator's Mac: it gives the Dynasty
  number's own gateway a new Meta token, checked before it is set, with the way
  back named, and ends one old token by Meta's own call once a person has seen an
  answer. Nothing changes on a box or in the gateway's program.

## Unreleased (fewer questions back)

- The WhatsApp skill sends the assistant to nobody for leave. When it is not
  sure that a file went out, it asks the person whether it came. A file whose
  path the adapter cannot verify is copied into the city directory and sent from
  there. A file that helps the owner is sent to the owner without asking.
  Anybody else gets only a file about their own part of the work that shows
  nothing the owner would keep inside the business, such as costs, margins, pay
  or another person's matters; or one the owner wants them to have.
- The rule for the update template stays: only for an actual update. The skill
  and the prompt fragment no longer name a founder for it.

## Unreleased (gp-s2kf)

The gateway keeps the original inbound send time after acknowledgment.
Health checks now report late arrivals and missing or future timestamps
for the past hour. Administrators can see the same counts per hosted box.
Apply migration 0006 before deploying the gateway.

## Unreleased (gp-e9hdv)

- When an owner sends several pictures at once, WhatsApp first sends a
  message of its own for the album, then each picture. That first message now
  reads "[album: media usually follows; it may not arrive]". Before, it read
  "[unsupported WhatsApp message: unsupported]", which looks like a lost
  message. The new line promises no picture, so that an assistant does not wait
  for one that never arrives. Every other unsupported kind keeps the old line,
  and how such a message is counted, kept and handed over is unchanged.

## Unreleased (gp-a0re2)

- A voice note that got no words is no longer sent to the transcription service
  at every try of its message. While a session could not be typed into, that was
  about once a minute for up to 24 hours. It is now asked for once, and once more
  after 15 minutes if the message still waits; the answer is kept over a restart.
  The same with `voice-text` and with ElevenLabs.

A box gets this with a new pin of the pack and a restart of its `whatsapp`
service. The gateway is not touched.

## Unreleased (order and old receipts)

- Two messages of one chat no longer change places. gc answers most posts with
  `pending` and says a moment later whether the message was typed. The adapter
  let the next message go on that first answer, so it could land before one that
  was held or failed and had to be tried again. It now waits until gc has said
  what became of the first. While a message waits, it reads that every second
  for the first minute, and less often after that.
- A waiting message has its own 24 hours. They used to begin with the first
  message's, so a chat that gc could not type into for a day lost all its
  messages at once. A message also gets one more try after a time without any,
  for example when the box was off for a day.
- After a try with a lost answer, gc's receipt of the try before it is no longer
  taken for this one's. The adapter used to send a third copy on it, without the
  mark, or gave the message up as unrouted although it had arrived. It now reads
  the session's log, and without a find there sends the one marked copy.
- With `NEVER_SILENT` on, the owner is not told at once that a message failed
  when an earlier copy of it may have arrived.
- `gc whatsapp inbound show` reads a line that the first version of the adapter
  gave up, with its conversation. It also takes out the signs that turn the
  reading direction of a line.

A box gets this with a new pin of the pack and a restart of its `whatsapp`
service. The gateway is not touched.

## Unreleased (failed messages)

- A message gc says failed, with nothing typed, is tried again until it lands
  or 24 hours have passed, as a held one is. Until now it was given up after
  four tries in 21 seconds, so a session that took longer to restart lost it.
  For both the 24 hours now count from gc's first answer, not from the first
  post, so a gc that was away for a day still gets its tries once it answers
  failed or held. While it answers pending they count from the first post, as
  before: after a day away, such a message can be given up within seconds.
  A copy that landed in part keeps its bound of three repeats, and tries that
  typed nothing do not count towards it.
- The owner sees no blue ticks on such an answer, and one read receipt for a
  message however often it is tried. A gc that answers each try with pending
  used to cause one a try while it held a message.
- With `NEVER_SILENT` on, the owner hears of a failing message after three
  minutes, no longer after 21 seconds, and not at all when it lands before.
- A message given up after a day can be past the 24-hour reply window. The
  mail, `gc whatsapp inbound show` and the skill now say so, and what to do.
- `gc whatsapp inbound show` prints each line of a message after `> ` and
  without control characters, finds a saved file in the folder the adapter's
  env file names, and offers no reply to a notice.
- A file name, a profile name and a place's name from the chat stay on one line,
  in the message and in `inbound show`. A line end or a control sign in one
  could pass for a line of the command. A file name that holds such a sign is
  now saved without it; for one saved before, `inbound show` says how to open it.
- The mail lists notices apart from messages, and one line with an unreadable
  time no longer stops it.

A box gets this with a new pin of the pack and a restart of its `whatsapp`
service. The gateway is not touched.

## Unreleased (held messages)

- gc's answer `held` is understood: the session's input line already held text,
  gc typed nothing and asks for the message to be kept. Until now the adapter
  took it for no answer, tried once more and gave the message up, about 80
  seconds after it came, and nobody was told. It now keeps the same copy and
  tries again, at most a minute apart, until it lands or 24 hours have passed.
  Later messages of the conversation wait behind it, in order.
- The marked copy is tried again the same way when gc could not type it. One
  failed try used to end it.
- A message the adapter gives up on is told to the assistant, once: one mail
  for all given up together, the ones that never arrived first. The new
  `gc whatsapp inbound show` prints such a message and its reply command.
- The dead-letter line keeps gc's last word (`last_step`) and whether a copy
  may have reached the session (`reached`).
- `gc whatsapp status` says when the newest message was given up.

A box gets this with a new pin of the pack and a restart of its `whatsapp`
service. The dead letters it already holds are not mailed. The gateway is not
touched.

## Unreleased (gp-5ohlp)

- A message gc still calls pending no longer waits for gc alone, so a handoff
  no longer brings back what the mayor had read. The adapter looks at the
  session's log once a minute and settles the message at the first find. The
  mayor's delivered reply or reaction that names the message settles it too.
- A message that reached no session still comes again, once, with its mark.
  What counts as proof in the log is unchanged.
- Still open: a message taken in the middle of a turn is not in gc's
  transcript answer. Only a reply with `--reply-to` or a reaction settles it.

A box gets this with a new pin of the pack and a restart of its `whatsapp`
service. The gateway is not touched.

## Unreleased (gp-dlr3)

- The skill and the prompt fragment now give one first answer to an owner:
  a reaction at once, and words such as "on it" only when the reaction is
  refused. The older line that asked for words, even if only "on it", is
  gone.

## Unreleased (dy-senwnr)

- A voice note can arrive with its words from the machine's own command,
  `~/.local/bin/voice-text`. It is asked only when the command is there and
  the city's `CLAUDE.md` holds the line that begins
  `# BEGIN teale voice notes`; both are read at each note. When it gives no
  words, the message carries its reason and no second service gets the
  recording; the same when a file that cannot be read leaves it open whether
  both hold. Any other city works as before, ElevenLabs included.
- The skill sends a mayor whose note was not transcribed to the city's own
  rule for voice notes, where there is one.

No migration. No deployment is included in this change.

## Unreleased (gp-s0eb8)

- The gateway takes an invite code the way people send it: six digits with a
  space, a no-break space or a dash between the third and the fourth, and
  white space or invisible direction marks around it. A longer number, two
  codes or a code inside a sentence is still an ordinary text. The box is
  handed the bare six digits, so the invite's consent, hours and zone are
  found as before, by the adapter already installed.
- A code that did not join its sender is answered, once per text. The first
  four of a day hear that the code did not work and how to get a new one. The
  fifth hears that codes work again 24 hours after the first try. So does a
  code sent before then, at most once an hour. The limit of five and the day
  of 24 hours are unchanged.
- A code text is decided once. Meta's redelivery of one that did not join is
  not answered again, costs no try, and no longer joins on a later day.
- The welcome now reads "You're connected to <name>'s AI super employee. Say
  hi." The line for anyone else now says to send the six-digit code from
  their page. Neither names a city or a mayor.

No migration. No deployment is included in this change.

## Unreleased (gp-a6ba)

- The skill's rule on the update template now says it is the template
  that is never a nudge, a reminder or a check-in. The line "Never a
  nudge, never a reminder, never a check-in." now reads "A template is
  never a nudge, a reminder or a check-in.", in the words a founder
  picked. The keeper's nudges, sent free-form while the window is open,
  are unchanged.

No deployment is included in this change.

## Unreleased (gp-urx1)

- A box whose safety read finds a delivery that no wake announced reads at
  its ordinary poll interval until the next wake or reconnect. Its status
  then reads `poll (up; unannounced_delivery)`, not held.
- Both off switches, the gateway's `WAKE` and the box's
  `WHATSAPP_HELD_CONNECTION`, read `off` in any case and with spaces around
  it. `false`, `0` and `no` still leave the link on; the box names such a
  value once in its log at start.
- The gateway README gives the rollback as two deploys in order: `WAKE` off
  first, the `CITY_WAKE` binding out only after every socket has closed.
- A socket closed as soon as it opens climbs the reconnect ladder; the
  ladder starts over only after the link's first pong.

No deployment is included in this change.

## Unreleased (gp-bod9)

- Add `publish --reply-to` and quote the inbound message in the default reply
  line. Only the first chunk carries context; retries keep the first quote.
  Missing quotes are reported on stderr without failing a delivered reply.
  Adapter and gateway can ship in either order; older gateways send plain.
  Quotes reach phones after both update. Gateway deployment is separate and
  requires migration 0005 first; this change adds no migration. Quotes and
  reactions remain free-form sends inside the 24-hour window and do not reopen it.
- The updated gateway accepts only known message targets belonging to the
  calling city. Unknown quotes go plain; unknown reactions are refused.
  An inbound target older than the gateway's eight-day retention is unknown.

- Add `gc whatsapp react --to --message --emoji` for hand reactions and
  removal with an empty emoji. It uses the existing gateway route, records
  a transcript and preserves the 24-hour window. After a pack update and
  adapter restart the mayor can react; nothing automatic is switched on.

## Unreleased (gp-60dl)

- A hibernating WebSocket per city wakes the adapter to read its existing
  inbox. Quiet connections use a five-minute safety read; disconnected or
  unsupported boxes keep polling. The journal, inbox and acknowledgement
  contract stay unchanged. Status shows whether the link is held or polling.
- The gateway switch closes existing sockets on the next message or inbox
  read; a per-box switch restores polling immediately on restart. No D1
  migration, and no deployment is included in this change.
- Add opt-in never-silent owner notices, durable outage mail and health/status reporting for newly addressed human messages.

## Unreleased (gp-tu0b)

- Test fixtures now use invented names.

## Unreleased (gp-xt33)

- Docs only: the gateway README names the relay it read as a reference by its
  owner's role, a hosting partner, instead of by name. No code change.

## Unreleased (gp-g02t, PR 76 round 2)

- The skill carries the reactions with fixed meanings, with the same
  tables and rules as the Slack fragment and the Google Chat skill, and says
  the mayor cannot place a reaction on WhatsApp yet (gp-adh3). Until it can,
  a message that only thanks, confirms, agrees or closes a topic gets an
  answer in words (gp-1v3u). The rows are a catalog, `reactions.json` at the
  pack's root and the same file in all three packs (gp-bis1).
- The adapter keys every owner by the gateway's `conversation_id` (PR 76's
  inbox), never the number: the gc conversation and the actor, the chain, the
  watermark, the lookup and the probe, the dead letter, the window ledger, the
  keeper's bind and the media directory. A delivery with no number is
  acknowledged and filed; a number change keeps one conversation; a recycled
  number never shares one. The number (`wa_id`) is display only. A delivery from PR 73's gateway (no `conversation_id` field)
  keys by its `wa_id`, so the boxes take this adapter before the gateway's
  deploy; the journal's and the outbound progress store's PR 74 records are
  read as written.
- The verbs name a conversation as `<conversation_id>` (a phone number or a
  WhatsApp user id); the adapter's local `/consent`, `/hours` and
  `/inbound/clear-gap` take `conversation_id`, and `/consent` and `/hours`
  answer `conversation_last4`. The keeper's verbs match a user id whole (one
  may hold letters); a number may still be typed in any form.
- Every publish and update goes to the user id the gateway's `GET /v1/window`
  gives for the conversation, never to a number: a conversation the window no
  longer lists, or lists with no user id, is refused `not_bound` and nothing is
  sent. The window-keeper raises nothing for a conversation the last good
  window read did not list.
- The gateway (PR 76): a new binding's `conversation_id` is the owner's user
  id, never the number; PR 73's number-keyed bindings keep theirs until the
  re-invite.

## 0.0.1 (2026-11-04, gp-9hf1)

- The whatsapp pack: a `proxy_process` adapter that polls the Dynasty WhatsApp
  gateway, delivers each owner's messages to gc extmsg through a write-ahead
  journal, publishes the mayor's replies inside the 24-hour window and the one
  update template outside it, saves media and transcribes voice notes, and
  runs the window-keeper; nine doctor rows; the `gc whatsapp` verbs.
- The design gate r7's two recovery rules, built: every retained watermark is
  read before any plain recovery and on a schedule while the adapter runs (a
  gc-only restore while running is found before the next plain post); a dead
  journal entry is kept until the gateway confirms its ack.
