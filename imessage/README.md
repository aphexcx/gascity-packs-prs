# iMessage

The adapter reads and sends through `imsg-line`, a small program built from the
open-source tool [imsg](https://github.com/openclaw/imsg) with a patch of this
pack. The patch puts the account check and the floor for old messages and old
chats inside the program. It has run on made-up stores only and has never sent.
The account mapping, schema, scripting permissions and delivery behavior on an
actual Mac remain unverified. Do not install or grant permissions before
operator approval.

## Contract

One private `proxy_process` binds the socket supplied by gc. Include
`city-fragment.toml` in the city configuration to route unbound conversations
to the mayor. Commands use the city API service proxy. The adapter registers
the callback, posts inbound envelopes to gc and reads pending receipts by ID.
There is no public listener, scheduler for sends, reaction sender or group
administration. Use Node 24 with built-in SQLite support. No npm packages
are needed. Keep System Integrity Protection on.

A founder must approve **each** message to an outside chat. Every current
member must be on the private company list to count as inside. An unknown,
empty or changed membership cannot silently authorize a send. A founder can
open a chat by writing the configured prefix. Only a direct chat can be opened
by command, with the reference to the founder's instruction. A stop closes it.
A private reference is an operator attestation. The adapter cannot verify
what was said in another system. The first accepted intent binds the reference
to its key, chat, membership and exact text or file digest.

## Operator commands

Use the opaque chat IDs from the local record. Keep message text in a private
file and preserve its exact bytes on retry. Each invocation targets one chat.

```text
gc imessage list
gc imessage open --chat ID --word-ref REF [--ask-first]
gc imessage close --chat ID
gc imessage read --chat ID
gc imessage reply-current --to MESSAGE_ID --key KEY --body-file FILE [--word-ref REF]
gc imessage publish --chat ID --key KEY --body-file FILE [--word-ref REF]
gc imessage upload --chat ID --key KEY --file FILE --type MIME [--word-ref REF]
gc imessage status
gc imessage resolve --key KEY --outcome sent|failed
gc imessage proof --key KEY [--chat ID] [--word-ref REF]
```

Use the actual approval reference for outside, ask-first and first-contact
sends. Opening a chat does not authorize a message. A first contact is plain
text only, during configured hours. Wait for the recipient to answer before
writing again. At a cap, keep the file and original key and explicitly retry
after the hold. The service never retries a send by itself. An unsure result
requires inspection. Resolve only after that inspection. Resolution never
releases the key for reuse. Proof sends a fresh code to an opened founder DM
after warmup and counts against the caps. The next inbound founder message
in that chat completes the proof.

## Private state

The operator provisions an owner-only directory at
`$GC_CITY_PATH/.gc/imessage` with owner-only JSON files. The adapter never
creates or modifies the pin, policy, arm or `gc.json`. Protect these files and
the journal as private message data. Changes to the pin, policy or `gc.json`
require a restart. One supervised writer owns this directory.

| File | Contents |
| --- | --- |
| `pin.json` | `account` (login), `accountID` (exact native ID independently verified by the founder), `line`, `minute` (ISO minute with explicit offset) |
| `policy.json` | `version` (measured macOS build), `founders`, `company`, `opening`, `proofChat`, optional `contacts` mapping direct chat IDs to handles, `types` (MIME list), `maxBytes`, `zone` (IANA), local hours `from` inclusive and `until` exclusive, positive limits `day`, `chatHour`, `firstDay`, `firstWeek`, `gapMs`, `unsureDay`, `proofDelayMs` and `staleMs`, and `program`, the sha256 of the build of `imsg-line` that may run |
| `gc.json` | `city`, the name of this city without URL escapes, and `api`, the address of gc's API without a path, such as `http://127.0.0.1:8372`. gc gives these two values to the pack's commands, but not to the service or the doctor, which read them here. No key or password belongs in this file. Without one of the values the service does not start, and its log names the missing one. It does not start either when `city` is not the city in the path that gc gives the service. |
| `imsg-line` | The built program. No other user may write it. The adapter compares its digest before every start and refuses any other build. |
| `arm.json` | Copy of the pin fields plus `word`, current boot and application instance `epoch`, and `mode` of `watched` or `normal`. Only the mayor writes this after the founder confirms both permissions. Use watched for the first direct reply. |
| `state.json`, `established.json` | Atomic journal, ledger, cursor, floor, opened chats and startup marker. `rejected` is cumulative. Installation checks `unreviewed` and any newly found early dates. `refused` keeps row IDs only. A journal entry names its chat and its event. It has `why` when it is a stop or closed the chat: `stop`, `service` (the message is of another service), `kind` (a direct chat became a group or the reverse) or `members` (the sender is not in the list, or the list is missing or cannot be used, as when only the chat is of another service). A chat that was open and is closed has `closed`: the time, the key of the entry that closed it and its `why`, or `operator` and `close` for the command. Opening the chat again removes `closed`. Back up together. Missing established state or corruption requires investigation. |
| `tripwire.json` | Durable stop. Only the mayor may remove it after investigating with a founder and receiving their word. Never reset a cursor on a new store generation. |

A refused row stops reads and sends without advancing the cursor. After the
mayor clears the wire, the next poll skips that row permanently and processes
the remaining messages in order. This also works before the first opening.
The mayor does not edit the cursor or select a row. A changed store still
stops the reader.

If the store doctor adds `program-missing`, `program-changed` or
`program-unpinned`, the program did not start. Nothing is read or sent until the
mayor puts the recorded build back or records a new one.

Omit `proofChat` to bind the first newly opened founder DM at installation.
For uploads, include an `extensions` map from each permitted MIME type to a
short lowercase extension. There is no default destination or company list.

The sender requires exactly one connected iMessage account with the pinned
native ID. The target chat must belong to that account, have the expected
line and participants, and be newer than the chat sequence recorded at
watch startup. Even an approved first contact cannot use a pre-existing or
unverifiable chat. A process change invalidates the arm. The mayor can
re-arm only after confirming the new epoch and account with a founder.
If Messages is closed or scripting permission is missing, the account doctor
and alert name the cause. Reads continue and sends wait for a verified
reading. A different or ambiguous account still trips the wire.
If the native ID cannot be verified, leave the line disarmed. A stored alias
cannot prove which identity a recipient saw. These checks prevent mistakes
by cooperating processes that share one user. They do not isolate them.

## The program

imsg is pinned to the tag v0.22.3, commit
`44083727c6179bd30695b5180ea09c42aec21117`, under the MIT license in
`imsg/LICENSE`. `imsg/line.patch` is the whole difference. On a Mac with Xcode,
run `imsg/build.sh SCRATCH` with the name of a new folder. It refuses any other
commit before it applies the patch, builds in that folder with one locked
dependency (SQLite.swift), and prints the digest. It installs nothing. After
approval, put `imsg-line` in the private directory with mode 700 and record the
digest as `program` in `policy.json`. A build on another machine or in another
folder can have another digest.

One process serves one request: JSON on standard input, JSON on standard output.
Message text is never a process argument.

| Limit | Where the patch holds it |
| --- | --- |
| Account | `LineSender.swift`. One script finds the running app by its process number and compares the process, the one connected iMessage account, the chat, the chat's account and every member. Then it sends once. It never starts the app and never asks for a permission. |
| Old rows and old chats | `StoreFloor.swift`. A store opens only with an explicit path and three floors: message row, date and chat row. Temporary views stand in front of the tables, so every query in the program sees only what is above all three. A row above the row floor that is in an old chat or on another account comes out as a number and a date. |
| No second road | `LineRows.swift` and `LineProgram.swift`. The target needs its row number, a unique identifier, the pinned account, login and line, and the exact members. imsg's recovery through an old chat's account, its send to a person without a chat, its first-service choice and its SMS fallback are not compiled. |
| Nothing else | `Package.swift` lists the files that are compiled. The chat list, statistics, search, contacts, bridge, launcher, read receipts and typing are not on it. The program knows six operations: inspect, watch, rows of one chat, count of early dates, target and send. |

In front of the program the adapter keeps three checks. It compares the digest.
It reads the arm and the wire again just before a send. It checks the type, size
and folder of a received file before it reads the bytes, because those rules are
in this pack's policy. An outgoing file stays a private copy in the adapter's own
directory. imsg would copy it into the Messages folder, which this pack does not
write to.

The app and the store need two grants, Full Disk Access and Automation. We expect
macOS to give both to the program at the head of the process chain that starts
the service. That is the gc supervisor, not `imsg-line`, Node or the script
runner. Such a grant covers everything that the supervisor starts. A script run
from a terminal uses that terminal's grants. This is unverified. The installation
checks both grants after the clicks.

## Operator checkpoints

Only the mayor runs the following scripts from this pack, after approval
and a founder's switch to the dedicated account. Each requires an interactive
terminal and an explicit yes before contacting the app or store. Stop on any
failed or ambiguous check. Never invoke the system sender as a workaround.

1. Provision the private settings, the built `imsg-line` and its digest. Then
   run `node operator/measure.mjs`. It prints the build, checks whether the
   current identity is readable and compares it with the pin. It counts older
   dates above an established floor without reading bodies. A missing grant or
   floor defers that count.
2. With the pack imported and route included, run `node operator/install.mjs`.
   Check the grants before and after the founder's permission clicks. Restart
   the supervised service disarmed. After the founder opens a fresh DM,
   verify its floor and date count, then write the watched arm. The service
   continues reading after startup. No installation step sends a message.
3. Run `node operator/first-send.mjs` in direct mode on the mayor's explicit
   word. Use a fresh plain text approved for this founder. Check one new
   outgoing row and exactly one copy from the expected number on their phone.
   This is the only send that day. On a later day, after confirmation, the
   mayor can change the arm to normal and use group mode for one new test
   group created and opened by a founder. Check every member's phone. A local
   success with no matching row, an unexpected sender or a missing copy fails
   the measure. Do not retry. Test the file and same-key cases separately
   only after both measures, with the same guards.

Two questions about macOS 27 stay open until these steps answer them. Do the
sends of this program work at all? Direct mode answers it. Is the silent failure
of group sends gone? Group mode answers it, on every member's phone. A third
question comes with the first file: does a private file arrive? imsg's authors
report that a file outside the Messages folder failed with error 25. If ours
fails too, stop. A copy into that folder needs its own approval.

## Reader and sender

`createAdapter` receives a reader, sender, gc client, private directory and
clock. The reader supplies these operations.

* `inspect()` returns the measured build, permission and running flags,
  process epoch, account check, store generation, latest sequence and the
  name of the script runner in the program.
  It reads no message body. The alias comes from the founder's pin and
  is checked against store metadata, never inferred from script success.
* `watch({after, since, generation})` returns ordered new rows and mutations,
  plus an overflow flag. A null cursor starts at the live tail. The first new
  message establishes the floor and can open its chat. Resume strictly after
  the saved cursor. On overflow return only a contiguous prefix so the next
  poll can resume there. Recheck generation inside each reader operation.
* `history({chat, after, since, generation})` restricts rows to one opened
  chat, strictly above the floor and no earlier than opening or pin time.
  Restart and overflow reconcile edits and unsends. Keep a stable revision ID
  per mutation. The journal stores only a notice for an unopened chat.
* `target(chat, bounds)` verifies the current service, account, line, kind and full
  member set. It must refuse ambiguous or stale targets. The sender accepts
  one guarded request, checks the exact target and process epoch at handoff,
  and makes at most one attempt. No fallback to another service or account.
* `receipts({chat, after, since, generation})` returns only fresh rows in that
  chat. A unique matching outgoing row gives a local result. Missing or
  ambiguous evidence becomes unsure. A local result is not proof of delivery
  to another device. The operator must verify the receiving phone.

State is written through a synced temporary file, rename and directory sync
before each external handoff. A `delivered` answer settles an inbound turn.
The adapter polls a pending receipt. It records proof of a whole copy when
one pending or delivered member reports exactly the expected number of bytes
and that number is positive. If gc later reports the receipt as `unknown`,
that proof settles the turn. The adapter holds a terminal pending turn and
marks `no_route` dead. Neither is posted again. A turn that becomes held or
dead alerts the mayor once with the kind, count and time.

After a failed or partial delivery, a lost receipt without proof of a whole
copy or an unanswered POST, the adapter retries the saved turn with the same
conversation, provider message ID and dedup key. Each cycle allows one
attempt and four retries,
after 2, 15, 60 and 120 seconds. If all fail, the adapter keeps the turn
and starts another cycle on its next pass. Status and `/healthz` report
`owed` and the oldest `owedSince` time in Unix milliseconds until recovery.

When a delivery times out, gc uses the retained receipt to prevent a second
copy. A message can arrive twice if gc restarts or evicts that receipt
between delivery and retry.

See gc at `4e1d27f87551`, `internal/api/handler_extmsg.go` lines 462–496 and
510–539 and `internal/extmsg/inbound_receipt_store.go` lines 58–79, 131–139
and 234–253.

Status shows ages and counts, never message contents.
The doctor checks platform, store, scripting, account, wire, activity, backlog
and caps. A missing pin prevents all checks.

## Tests

Run `node --test` in `imessage/adapter/test` or `python3 -m pytest tests -q`
in `imessage`. The suite uses no production files or Apple services. It runs the
floor's SQL and the script text out of the patch, and a stand-in for the rest of
the program.

On a Mac with Xcode, `imsg/test.sh SCRATCH` proves the limits on imsg's own code.
It asks the same questions of the unpatched source, where every test must fail,
and of the patched source, where every test must pass. Then it runs the door
tests against the patched program. That test program has another name and holds a
script runner that only writes to a file, so it cannot send. CI does not run this
script.
