# iMessage

The portable core is tested with an invented store, a fake sender and a local
gc stand-in. The startup entry point has **no live door** in this draft.
It cannot operate a line. Do not install it or grant permissions.

## Contract

One private `proxy_process` binds the socket supplied by gc. Include
`city-fragment.toml` in the city configuration to route unbound conversations
to the mayor. Commands use the city API service proxy. The adapter registers
the callback, posts inbound envelopes to gc and reads pending receipts by ID.
There is no public listener, scheduler for sends, reaction sender or group
administration. The portable code needs Node 20.10 or newer and no npm packages.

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
creates or modifies the pin, policy or arm. Protect these files and the
journal as private message data. Changes to the pin or policy require a
restart. One supervised writer owns this directory.

| File | Contents |
| --- | --- |
| `pin.json` | `account`, `line`, `minute` (ISO minute with explicit offset), from the founder's switch confirmation |
| `policy.json` | `version` (measured macOS build), `founders`, `company`, `opening`, `proofChat`, optional `contacts` mapping direct chat IDs to handles, `types` (MIME list), `maxBytes`, `zone` (IANA), local hours `from` inclusive and `until` exclusive, positive limits `day`, `chatHour`, `firstDay`, `firstWeek`, `gapMs`, `unsureDay`, `proofDelayMs` and `staleMs` |
| `arm.json` | Copy of the pin fields plus `word`, current boot and application instance `epoch`, and `mode` of `watched` or `normal`. Only the mayor writes this after the founder confirms both permissions. Use watched for the first direct reply. |
| `state.json`, `established.json` | Atomic journal, ledger, cursor, floor, opened chats and startup marker. Back up together. Missing established state or corruption requires investigation. |
| `tripwire.json` | Durable stop. Only the mayor may remove it after investigating with a founder and receiving their word. Never reset a cursor on a new store generation. |

The account check uses a live read when available. Without one, a process
change requires re-confirmation and a watched first send to the founder.
A switch within one running process may be invisible. A stored alias cannot
prove which identity a recipient saw. These checks prevent mistakes by
cooperating processes that share one user. They do not isolate those processes.

## Reader and sender

`createAdapter` receives a reader, sender, gc client, private directory and
clock. The reader supplies these operations.

* `inspect()` returns the measured build, permission and running flags, boot
  and app epoch, optional live account and line, store generation and newest
  row number. It reads no message body.
* `watch({after, since, generation})` returns ordered new rows and mutations,
  plus an overflow flag. A null cursor starts at the live tail. The first new
  message establishes the floor and can open its chat. Resume strictly after
  the saved cursor. On overflow return only a contiguous prefix so the next
  poll can resume there. Recheck generation inside each reader operation.
* `history({chat, after, since, generation})` restricts rows to one opened
  chat, strictly above the floor and no earlier than opening or pin time.
  Restart and overflow reconcile edits and unsends. Keep a stable revision ID
  per mutation. The journal stores only a notice for an unopened chat.
* `target(chat)` verifies the current service, account, line, kind and full
  member set. It must refuse ambiguous or stale targets. The sender accepts
  one guarded request, checks the exact target and process epoch at handoff,
  and makes at most one attempt. No fallback to another service or account.
* `receipts({chat, after, since, generation})` returns only fresh rows in that
  chat. A unique matching outgoing row gives a local result. Missing or
  ambiguous evidence becomes unsure. A local result is not proof of delivery
  to another device. The operator must verify the receiving phone.

State is written through a synced temporary file, rename and directory sync
before each external handoff. An unanswered inbound POST is held for inspection
rather than risk posting twice. Pending receipts are polled. Only delivered
settles an inbound turn. Status shows ages and counts, never message contents.
The doctor checks platform, store, scripting, account, wire, activity, backlog
and caps. A missing pin prevents all checks.

## Tests

Run `node --test` in `imessage/adapter/test` or `python3 -m pytest tests -q`
in `imessage`. The suite uses no production files or Apple services.
