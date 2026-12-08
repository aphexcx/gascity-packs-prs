# gc line signal

Send one reaction's fixed meaning as a short line that quotes a message.

LINE gives an official account no reaction to place on a message. On the
other channels a reaction has one fixed meaning (the pack's `reactions.json`,
a byte copy of the catalog the other channel packs carry). Here each row has
one fixed line (`signals.json`), and this verb sends the mark and that line.

## Usage

```
gc line signal --to <conversation_id> --message <message_id> --emoji ✅
```

## Flags

- `--to` (required): the conversation id, as for `gc line publish`.
- `--message` (required): the id from the inbound "Message id:" line. It
  must be a message this adapter took in, in that conversation.
- `--emoji` (required): a mark of the catalog. Any other is refused
  (HTTP 400).
- `--idempotency-key`: as for `gc line publish`.

## What is sent

`<mark> <the row's fixed line>` in the city's language (`LINE_LANGUAGE`,
default `ja`), quoting the message when LINE lets that message be quoted.

A signal is a message like any other: free by a reply token inside 50
seconds of the person's message, a counted push after that, held when a push
is refused or switched off. The arrival signal needs no verb: the adapter
marks each message read when it has it.

A row that states a finished fact (✅ ⏰ 📥 📤 📅 💳 📝 ⚠️) is sent only once
the fact is true.
