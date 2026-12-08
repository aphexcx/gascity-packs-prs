# gc line publish

Send text to an owner's LINE chat, or to a group the adapter has admitted,
through the running adapter.

## Usage

```
gc line publish --to <conversation_id> --reply-to <message_id> --text-file <path>
gc line publish --to <conversation_id> --text "message"
```

## Flags

- `--to` (required): the conversation id gc shows in the paste
  (`line/<conversation_id>`): a LINE user id (`U...`) for a one-to-one chat,
  a group id (`C...`) or a room id (`R...`). Only an owner bound by an invite
  code, or a group an owner has written in, is accepted; anything else is
  refused `unknown_conversation` and nothing is sent.
- `--text-file`: a file holding the message, read as UTF-8; preferred, since
  reply text with quotes or code is unsafe to put on a command line. Trailing
  line breaks are dropped; nothing else is changed.
- `--text`: an inline message (simple strings only).
- `--reply-to` (or `--reply-to=ID`): quote the id from the inbound "Message
  id:" line on the first message of the answer. Only a text, sticker, image
  or video message can be quoted on LINE; for any other the answer goes
  without the quote and stderr names the reason.
- `--idempotency-key`: rerun a send under the key the first run printed. The
  adapter resumes after the requests already delivered and never repeats one.
  The same key with other text is refused (HTTP 409).

## Reply, push and hold

LINE has two ways to send, and the adapter picks for each request:

- a **reply**, by the reply token of a message the person sent in the last
  50 seconds: not counted against the account's monthly messages;
- a **push**, otherwise: counted, once for every person it reaches. stderr
  says `sent by push`.

When LINE refuses a push for the monthly limit, or the city runs with
`LINE_PUSH=off`, the answer is **held**: this verb prints
`not delivered (held_monthly_limit)` or `(held_push_off)` and exits 1, and
the adapter sends the answer, free, on a reply token of that conversation's
next message: with the next answer when one is sent while the token lives,
else by itself ten seconds before the token lapses. Do not send it again. An
answer held more than a day goes to the outbound dead letter and the mayor
gets mail.

`not delivered (outcome_unknown)`: LINE gave no answer to a free reply, so
it may or may not have arrived. The adapter never repeats a reply by itself.
Look at the chat; send again under a new key only if it did not arrive.

## Length

A LINE text message holds 5,000 characters, counted in UTF-16 code units (an
emoji counts two). Longer text is cut into several messages, preferring a
line break and never inside a character, five messages to a request.
