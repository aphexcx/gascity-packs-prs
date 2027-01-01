# Inbound session ingestion

`delivered` means gc handed the payload to the session transport. It does not
prove that the harness exposed it to the model. On 2026-10-30, four Slack
deliveries had complete tmux receipts with `submitted=true`, but no harness
enqueue or rendered attachment; three neighboring deliveries had both.

The adapter now fingerprints each journaled payload without storing its text.
The fingerprint leaves out the control characters that gc takes out of a text
before a session sees it, all but tab, LF and CR. It is the same whether gc took
them out or, as before gascity 8d729799f2, kept them. It also reads a text as a
terminal paste keeps it: characters that draw nothing do not count, and a tab is
four spaces.
A background observer checks gc's raw session transcript every five seconds,
sharing one bounded fetch across each target's pending receipts. Rendered-input
proof requires a complete matching
payload, its provider/channel/message/thread coordinates for extmsg envelopes, and a
timestamp within the delivery window. The evidence records the target session,
transcript entry UUID (or SHA-256 of the compact native Codex record), timestamp
and record kind. Native Codex proof does not require a gc-added ordinal.
The journal retains the message's provider so `ADAPTER_PROVIDER` overrides
match their actual rendered headers. Older rows default to `slack`.

Claude user text and rendered `queued_command` attachments count. Codex user
`response_item` message text counts. Assistant text, tool output, manual Slack
reads, queue enqueue/remove records, request snapshots, partial payloads and
quoted message timestamps do not count. Alias and mention-only reminders are
matched as complete reminder blocks. A coalesced receipt retains all its
original quoted-context windows.

What gc had queued for a session arrives as one block of items, and a line
counts by its own item. gc begins each item with a source in brackets
(`- [session] `) and writes how many there are on top. `- [ ] call`, `- [x] done`,
`- [name](url)` and `- [two words] more` are somebody's text and begin no item. One
word in brackets with a space behind it can be either: `- [urgent] call`, a sender
whose name begins with `[Ops] `, a quoted item. So can `- [x] ` and
`- [two words] ` when nothing follows on the line. A block of one item is read all
the same. In a block of several nobody can then say where the items end, so no chat
line counts by that block, and those lines are reported as unseen unless something
else shows them.
Alias and mention-only reminders are matched as complete reminders, by a rule of
their own: one that stands before another item and has a line that begins with `- [`
behind an empty line is reported as unseen too.

## What counts as seen

A complete rendered input, a successful explicit `/react` add on the inbound
message, or a confirmed session `/publish` reply into its thread can mark the
receipt `ingested`. Both acts must belong to the target session. A reply's Slack
timestamp must follow the inbound message's timestamp; the clock tolerance
cannot make an older reply cover a later input. A top-level inbound uses its
own message timestamp as the thread root. The reaction CLI sends its calling
session ID in current and explicit-message modes. An unattributed reaction,
including a legacy journal row without a session, is not proof. Company
admission eyes and automatic busy reactions do not count.
Failed reactions, reaction removals, and replies to another thread do not count.
An act settles the line. It does not say that the text came: a session can learn of a
line elsewhere. The row says so with `text_unseen` until the text is seen.

For a coalesced receipt, every constituent message needs a qualifying reaction
on its own timestamp or a reply into its own thread. The acts may be mixed;
one reaction to the final message cannot cover the other messages. The journal
keeps each member's proof, with the completing act supplying the receipt's
proof kind and timestamp. A partial receipt remains unresolved, and its alert
names only the members still lacking proof across the unresolved targets.

The adapter journals successful acts with their source, channel, message/thread,
session, emoji where applicable, and timestamp, never their text. Reaction time is the adapter
clock; reply time is Slack's original publish timestamp, including on a later
idempotent replay. Acts must fall between the saved send start (`StartedAt`)
minus the existing 30-second clock tolerance and the two-hour proof horizon
after delivery. Coalesced members share that send interval. A delayed delivery
confirmation cannot exclude an earlier session act; legacy rows without a
start use delivery time. Restart reconstructs the facts.
The in-memory act cache holds at most 4,096 entries; on overflow, a bounded
journal lookup prevents eviction from turning a seen line into an alarm.

The journal preserves each member's handoff eligibility. `pending` members
with complete byte counts are monitored from their initial receipt, including mixed fanouts;
complete recovery handoffs enroll even when no further receipt poll is needed.
Unconfirmed submission neither proves nor disproves ingestion. Direct reminder
fingerprints and the original send timestamp survive delayed alias and
mention-only confirmation. Name bindings are resolved
through gc's session API and pinned durably to the canonical session ID for
that delivery. New deliveries resolve names afresh. Repeated receipt polls
cannot undo `ingested`, move the first handoff's deadline, or exclude input
that arrived between initial acceptance and a delayed conclusion.

After checking rendered input and session acts, three minutes without proof
appends `delivered_unseen`. Each observer pass sends at most one
`gc mail send mayor --notify --dedup ... --json` per channel, with a count in the subject and
each message timestamp, thread and receipt in the body. Target sessions stay
in the journal so delayed fanout cannot enlarge a retry's mail payload.
Fanout targets share one line per uncovered message. Before mail, the journal saves
the exact message/target pairs and their stable batch dedup key. Completion records
which messages were named, their target attribution and their mail batch. A message
is mailed once across targets: a line already named is not mailed again for a late
target. The targets record attribution, not separate mail entitlements. A different
message previously seen only by the first target gets a new mail: if s1 has answered B
and only A was alerted, a later s2 with neither seen triggers B without repeating A.
Recovery retries only the saved message/target set under its original key, even if
a member completed or gained proof; new members wait for the next pass. If gc
accepted the original mail but its response was lost, recovery preserves the
entire original coverage, including members that gained proof before the retry.
Any completion retaining pairs beyond those confirmed by this pass is marked
`unconfirmed`, including a successful retry of only a subset. When every member
has proof, `sent` stays false. This retains ambiguous acceptance; it does not
claim that the original attempt was confirmed.
New attempts record the exact message/target coverage and attempt time immediately
before notification. A new mail uses `slack-ingest:<channel>:<message ts>`,
for one distinct timestamp. A batch with several uses the first timestamp in
lexical order and appends `:<batch digest>` so another batch that shares that
timestamp cannot suppress its other lines. Its attempt sidecar
keeps the mailbox key across an uncertain send, even when proof subsequently
arrives for that timestamp. An uncertain pre-upgrade send keeps its old key.
Each eligible retry atomically replaces its sidecar before
sending. Recovery keeps only
the union of attempts not definitely refused. A refused A+B plan followed by
an ambiguous B-only retry keeps B, leaving never-mailed A eligible for a later
target without proof. Refusing a retry cannot erase an earlier ambiguous send.
Nonzero gc replies and failures to start or establish a connection are
definite refusals; timeouts after start, signal termination and connection loss
after sending remain ambiguous. A refusal of a later retry cannot erase an
earlier ambiguous attempt. A version-five plan without a sidecar has never been
attempted. Older v0/v2 plans without attempt state retain their conservative
ambiguous interpretation; v3/v4 journal attempt/refusal markers are read-only
migration input and are never written again. These older plans were introduced
in earlier, unrolled revisions of this change. The
`alerted` flag in versioned rows settles that target's alert decision, never other
messages or targets. Only legacy unversioned rows retain receipt-wide coverage.
Attempt/refusal state lives in one file per plan under the journal's
`attempts/` directory, named by a digest of the plan ID. It records the exact
last attempted pairs, the bounded union of prior ambiguous pairs, the attempt
time, refusal state and retry schedule. It never expands legacy membership.
A temporary file is synced, closed and renamed; the directory is synced before
notification. Attempt updates never scan or rewrite a journal segment, so a
valid final plan row without a newline is accepted consistently by replay and
retry. The journal remains append-only, with plan and completion records.
Repeated refusals add zero journal bytes. Completion is durable before its
sidecar is removed; replay and retention discard completed/unknown sidecars,
and startup replay and pruning sweep abandoned temporary files.
Definite refusals
retry after 5, 10, 20, 40, 80 and 160 seconds, then every five minutes; the
counter and next eligible time survive restart. Recovery sends on the first
eligible retry pass. A gc exit is authoritative even when a descendant holds
its output pipes: the additional wait is limited to one second.
New batches are limited to a 64 KiB journal-record/mail-body budget; larger
backlogs drain over successive passes. This stays below both the journal
reader's 1 MiB line ceiling and command argument limits. Sidecars have a separate
8 MiB cap for legacy exact attempts; their bytes count toward the existing
64 MiB observation budget. An oversized sidecar write fails before notification
and leaves the previous state intact. A receipt with too many
message/target pairs is split into bounded saved plans. Named messages stay
covered across targets; unnamed messages remain eligible on the next pass.
Each target's journal row stores only its own coverage. Retention carries shared
coverage in separate `ingestion_coverage` rows only when its last durable source
will actually be deleted. A pair already present in a surviving segment is
not copied, and a prune that deletes nothing writes nothing. Coverage referenced
by an `All` completion still depends on the saved plan's segment.
Pending plans protect their source day until completion, even when proof
settles the last observation during that pass.
Source-day tracking uses the message/target pair without its batch attribution,
so a surviving copy under another batch prevents an unnecessary carry.
A single pair that cannot fit produces a visible retryable error without blocking
other channels.
An oversized batch saved by an older adapter retries under its original dedup
key, with a bounded receipt prefix, omitted count and journal batch ID; the
saved membership remains complete. It is not split into new mail identities.
Successful mail writes one atomic batch-completion record before the individual
receipt completion rows. Full completion references the saved membership,
avoiding another large record for legacy batches. Restart repairs missing individual rows without
mailing again, including after the late-proof horizon. Retention preserves
source records until those individual completion rows are durable, even if a
previous day's failed mail succeeds after its observation horizon. Failed mail is retried
on the next eligible pass and logged; a channel's state-write failure is collected
without preventing other channels from mailing.
The observer allows 10 seconds for each target's transcript fetch and 60 seconds for the notifying mail command.
The normal alert latency is the three-minute window plus one polling pass.
The controlled busy-session proof needed 2m16s for the first queued input to
render after the held tool call, so a two-minute window was too short.
Longer tool calls can outlast the alert window: the mayor's consolidator runs
for 60–90 minutes. An alerted row therefore remains observable for two hours
from handoff (90 minutes plus 30 minutes of margin). Matching input rendered
within that horizon appends `status=ingested`, `late=true` with its evidence;
this supersedes the earlier unseen verdict without retracting or repeating the
alert. After the horizon an alerted row stops polling. Failed alerts remain
retryable. The initial deadline remains three minutes, after checking rendered
input, explicit reactions and session replies. November 9's seven conditional
late samples had a 13m32.321s p95, but six came from one turn; that does not
establish routine handoff delay or justify increasing the deadline.

The adapter sends such a line again by itself, once, when it cannot see the first
copy anywhere: see "The second copy" below. The mail says for each message, beside the
session that it is about, when the line was handed off and why it is held or was given
up. When not all of these reasons fit into the mail, it says how many are left out. A
line that was mailed as held and is given up later gets one more mail, and so does a
session that the first mail did not name. A missing transcript or unsupported provider
format without qualifying session acts also produces `delivered_unseen`;
absence of proof is not a claim that
the message was definitely lost. The existing dead-letter file continues to
represent failed transport handoffs.

## The second copy

Until 2026-12-31 the adapter never sent a delivered line again, because the first copy
could still wait in the session, and a second one would double a person's instruction
(gp-ylvkc settled that anew). It can see now where a first copy waits. While a turn
runs, Claude Code keeps typed lines in a queue, and writes a record of each into the
conversation's own file. One look at the 751 lines that gc delivered in seven days
measured this: one line had no input with its number within two hours, and 682 stood on
such a record, 99 of 100 within 37 seconds of the hand-off. Two waited without a text on
their record. They were typed in the first moment of a turn, and Claude Code kept them
until it ended, 11 and 84 minutes later. Three minutes after the hand-off 40 lines were
not settled: 38 stood on a record, and two in the session, in a form that the adapter
does not recognize as the line.

How long a line can wait on such a record has no bound that a measurement shows. Of 512
waits from 2026-12-25 to 2026-12-31 half were over in 10 seconds and 90 of 100 in 39.
Eleven took more than five minutes, the longest 4,959 seconds, and each of the eleven
ended within a minute after the end of a turn. Two of them had stood through two earlier
turn ends. No line stood in the queue of a session at rest.

The hand-off is gc's word that it typed the line. When gc's first answer calls a line
queued, that is its later conclusion. Three minutes after the hand-off, when the session
shows neither the text nor a reaction nor a reply, the adapter looks for the first copy, and then every 30 seconds:

| Where the first copy is | What the adapter does |
| --- | --- |
| It waits with its own words: for the session's next tool call, in gc's queue for this session, or on a record of the session's own queue | No second copy. The adapter has no bound of its own for this: the line waits as long as that queue keeps it |
| The session was given the line in a text that does not prove it: the line as the post shows it, or a text that has the line's number and all its words, by letters and digits | No second copy |
| Nobody can tell: the session's own queue cannot be read (another agent than Claude Code, or no file of the conversation here) or not from its beginning (the file has more than 32 MB), gc's queue cannot be read, a pasted text stands in the session's input line, the conversation is on its way out, or the line has fewer than 12 letters and digits and another text names its number | The line is held. When that is over, or 30 minutes after the hand-off, the second copy goes out |
| Nowhere | The second copy goes out at once, to this session alone |

The marks of a late copy and what gc and the adapter write around a line are not its
words, but a number that its sender wrote is. The line's own number does not count where
it stands as the thread, the target of a reaction or the message to reply to of another
line.

A record of the session's queue counts from the moment in which the adapter began its
post (`post_began_at` in the journal), until the record that takes the line out. A record
that names no text (`dequeue`) does not say what was taken out, so after one the line waits
until the whole queue is empty, and then no more, whatever goes in later. Only a file that
is read from its beginning tells when that was. Of one with more than 32 MB the adapter
reads the end. A line that has a record there is held for 30 minutes after the hand-off at
most, and then its copy goes out although the first one may still wait. When the session's
last turn ended a minute ago and none began since, no record holds a line.

Several lines can go out as one post. Each is judged by its own number and its own words.
The second copy goes out when one of them is nowhere. It has the lines that are still open,
and the number of the newest of them. A line that was deleted or answered since is not in
it, and neither is one that the session was given in another text. One that only waits goes
along, because no other copy follows. When no line is left, none goes out. A single line
that was deleted goes out as the notice of its deletion. A post that an older adapter
stored has no list of its lines, and the adapter reads them out of its text, by their
numbers. When the older adapter had deleted that text already, no copy goes out, and the
mail says that the text is gone.

The adapter quotes other messages in front of a line or in it: the first line of a thread's
parent, the messages of the thread before it, and the beginning of a message that has a
reaction. When such a message was deleted, the second copy goes without the quotation. The
messages of a thread go all together, and the thread's number stays. What the sender wrote
stays as it is, also the same words. For this the adapter keeps the numbers of deleted
messages, without a text, for 26 hours in the hold queue's state.

A line that gc missed for one session of a room goes to that session again by itself. It
stays that session's, whatever id gc's conclusion names: no other session gets a second
copy of it. When gc's conclusion speaks of another id alone, the line counts as queued for
the addressed session, and has 30 minutes.

No second copy goes to the same conversation in these cases, and the mail says which it is:

- The post holds no person's line, such as another bot's line. A reaction alone goes to no
  later conversation either: it rides behind a line, so that it never wakes a session.
- The line is almost two hours old. The adapter looks for proof for two hours, and a copy
  needs its three minutes, so the last one goes out 1 hour and 57 minutes after gc first
  named the session for the line. This holds for the next conversation too, and after a stop of the adapter.

So the words are with the session three minutes and one look after the hand-off, or
half an hour after it when nobody can tell. Just before the post the transcript and the
session's answers are read once more.

A conversation gets one second copy of a line. It says `You may have this already: look
before you act on it. The first copy can still come: it is this same message.` The next
conversation of the session gets one too, as before, when the line was not seen until
then; three in all at most. Before the post the record says that the copy is about to be
sent, and after gc's answer that it was. When the record cannot be written, no copy goes
out, the line is held, and the reason says so. A post without an answer counts as sent,
because gc goes on with a post that its caller gave up on. A copy that gc refuses is none.
It goes out again after 20 seconds, one minute, two, five, ten and then every 15 minutes,
and so does one that could not be written down.

An adapter that stops between that record and gc's answer leaves a copy of which nobody
knows whether it went out. The next adapter goes by the journal, which has a row of each
copy that went out. Without a row it gives the copy its three minutes and then looks for it
as for the first one. When it stands nowhere, another copy goes out. When that happened
three times, or the time is over, the line is given up, and the reason says that nobody
knows.

When the session does not show the second copy for three minutes either, the line is given
up, with the mail. The adapter goes on looking for late proof for two hours.

A line that the hold queue still sends is left to it, and so is a line on the
mention-only road, which has these rules already. With `SLACK_ACKED_DELIVERY=on` the
second copy goes out only when the ledger posted the line once, to the present start of
the session, and owes it nothing. The ledger alone sends again to a new start of the
session or to its next conversation, never to the same one.

What the journal keeps:

- `phase=sent_again` for each second copy to the same conversation;
- `reason` on a `delivered_unseen` row: why the line is held or was given up. A new row
  follows when that changes, and `last_word_told` says that a mail told that the line gets
  no second copy any more. `delivered_at` is the first hour that gc named for the line;
- `text_unseen` on an `ingested` row that a reaction or a reply settled before the text
  was seen. It names the form of the reminder that the text would have come in. The
  adapter looks for the text once a minute for two hours, also in the file of a
  conversation that ended meanwhile, and then writes the row again without the mark. Of a
  line whose last row still has the mark when its two hours are over, the adapter found no
  text in the session.

This counts the answered lines whose text was not found, from the journal's folder:

```sh
jq -rs '[.[] | select(.phase == "ingestion" and .status == "ingested")]
  | group_by([.receipt_id, .message_ts, .target_sessions]) | map(last)
  | map(select(.text_unseen and (now - (.delivered_at | sub("\\..*Z"; "Z") | fromdate)) > 7200))
  | length' *.jsonl
```

The local never-silent owner notice asks for a turn with
`slack-silent:<episode id>`, using the existing digest of the tracked message ID
and its creation time. A retry of a local notice first attempted before
upgrade retains its original key. After a new inbound loss is written to disk, the
adapter also asks for a turn with `dead-letter:<file name>:<first message ts>`.
Each append uses the timestamp of its first record. Distinct losses in one
channel get separate mails, and a repeat of the same loss shares its live
mailbox entry. The mail contains the path and the delivery reason. Provider
response bodies stay in the file. The three notifying sends allow up to
60 seconds for gc to request the turn. Check the adapter log
for `operator mail` with `id`, `notified`, `key` and `already_done`. A missing
notification flag reads as false. If gc rejects either alert flag as unknown,
the adapter logs the fallback and makes one plain send. A dead-letter mail
failure is logged once and leaves the file available for recovery.

Transport recovery is separate from this observer: the durable HOLD queue
retries only definite non-delivery, polls outstanding receipts, and excludes
unpollable or refused records from automatic sends. Its status posts are
adapter-authored, never session acts or own-thread evidence. A terminal handoff
notice does not prove submission or reading. Dead letters older than the
configured 24h replay limit remain recorded and are skipped by automatic replay
and bare redrive. Explicit `--include-older` previews the eligible count before
requesting older replay. An operator can acknowledge a hand-checked line without
deleting its history. See the README's held-delivery section for clocks, notice bounds,
counts, additive state fields and acknowledgement syntax.

The observer starts with the adapter by default. Set
`SLACK_INGESTION_OBSERVER_DISABLED=1` before starting the adapter to disable
transcript polling and observer alerts; inbound journaling remains enabled
with its normal configured retention, without observation-related retention
extensions. Re-enabling observes retained eligible deliveries; expired records
are not recovered.
It uses
`GET /v0/city/{city}/session/{id}/transcript?format=raw&tail=1`, verifies the
response identity/format, and follows `before` cursors across compaction
boundaries. All pages together are capped at 32 MiB and 64 requests; missing
or repeated cursors fail visibly. Transcript text is never logged. It reads
at most 64 MiB of retained segments per journal scan, under the journal lock
(including a fallback lookup when the act cache overflows).
Malformed JSON lines are skipped with a counted warning that contains no
journal contents. Appends isolate an unterminated final fragment so it cannot
swallow the next complete record. Read errors and over-budget journals fail
visibly and require operator attention.
Retention preserves the oldest unresolved delivery's day and all later
segments until ingestion is proved or its alerted late horizon expires. This keeps
one-day retention from erasing an observation at midnight and preserves
failed alerts across restarts. Initial pending receipts retain their original
timing and settled-member evidence independently until transport follow-up
concludes or ends; a member's ingestion never concludes the whole receipt.
Before pruning, settled member verdicts are copied durably into the current
segment if newer retained transport rows could otherwise re-enroll them.
Their timestamps, evidence and alert state are preserved; copies expire with
normal journal retention. Follow-ups ending without
a gc conclusion write `phase=follow_up_ended`, `status=unverified`; this is an
adapter disposition, not a delivery claim. After a crash, orphan timing is
protected for at most 23 minutes: the two ten-minute follow-up attempts plus
the three-minute observation margin. This bound does not expire actual handoff
observations or unsent unseen alerts.
Normal pruning resumes when observations settle;
read failures or over-budget reconstruction defer pruning with an error.
Pre-upgrade rows without a payload fingerprint are excluded to avoid retroactive
alerts. The journal is the
recovery record; deleting it discards alert completion history. A crash between
mail acceptance and the completion append relies on gc's mailbox dedup until
the earlier mail is archived.

This observes the local channel, alias and mention-only deliveries that already
write the inbound journal. It changes no peer-city deliveries or company receipt
state machine. The gc input fix is tracked separately as `gf-b78`; this observer
exposes and escalates the gap, rather than claiming to fix gc's submit logic.
The founder gap watch stays enabled. Only the mayor retires it, after a full
week with zero `delivered_unseen` rows.
