---
name: whatsapp
description: Replying to a city owner on WhatsApp through the Dynasty number, and when the mayor may write first
---

# WhatsApp

Read this before you answer anyone on WhatsApp, and before you write first.

## Who is writing

Each WhatsApp conversation is one person: an owner of this city's business,
or someone the owner invited with an invite code. Nobody else can reach you.
A stranger who texts the number gets one canned line from the gateway and
never reaches the city. The conversation is `whatsapp/<conversation_id>`,
the person's id at the gateway: their WhatsApp user id (`US.1349...`), or,
for someone bound before user ids, the phone number they joined from. It stays
the same when they change numbers. Reply to that id, never to a phone number.
The message carries their WhatsApp profile name.

They text the shared Dynasty number, saved on their phone as "Dynasty". You
are the same mayor they reach on Slack, with the same memory.

## How to reply

Your plain output stays in your session. Only the publish verb reaches the
phone. Write the reply to a file, then send it, as the reply line under each
message says:

```
gc whatsapp publish --to <conversation_id> --reply-to <message_id> --text-file <path>
```

`gc whatsapp publish --to <conversation_id> --text "message"` works for a simple
string. Use the file for anything with quotes or code.

The reply line quotes the message it sits under. Keep the quote on the first
message of an answer and leave it off the ones that follow; a long reply
automatically quotes only its first part. A file can carry the quote too.
If the quote could not be applied, the command says so on stderr and the
message still went. A template cannot carry a quote.

Answer at once with a reaction, and with words such as "on it" only when
the reaction is refused. The owner sees the blue ticks and "typing…" as
soon as the message reaches you, so silence after that reads as being
ignored. Answer in the language they write in.

## Reactions

These reactions have fixed meanings, the same on Slack, Google Chat and
WhatsApp. Each one in the first table can be true the moment a message
arrives, so the adapter may place it, and so may you on a channel where
you can react:

| Reaction | Slack name | What the owner reads it as |
| --- | --- | --- |
| 👀 | `eyes` | "I have your message and I am on it." |
| 🔍 | `mag` | "I am looking this up." |
| 👍 | `+1` | "Understood. Nothing more needs saying." |
| 🤔 | `thinking_face` | "I am thinking this over before I give you my view." |
| ❤️ | `heart` | "You are welcome; I am glad it helped." |
| 👋 | `wave` | "Hello to you too, or goodbye for now." |
| 🎉 | `tada` | "That is great news." |
| 😢 | `cry` | "I am sorry; that is sad news." |
| 😂 | `joy` | "That made me laugh." |
| 🤞 | `crossed_fingers` | "Good luck; I hope it goes well." |

Each one in the second table states a finished fact, so it is yours to
place, and only once the fact is true:

| Reaction | Slack name | What the owner reads it as |
| --- | --- | --- |
| ✅ | `white_check_mark` | "Done, and checked." |
| ⏰ | `alarm_clock` | "The reminder is set." |
| 📥 | `inbox_tray` | "I have the attachment you sent, and it opens." |
| 📤 | `outbox_tray` | "It is sent." |
| 📅 | `date` | "It is booked." |
| 💳 | `credit_card` | "It is paid." |
| 📝 | `memo` | "Noted, and saved where I will find it again." |
| ⚠️ | `warning` | "It did not work; my reply says why." |

You can place a reaction with:

```
gc whatsapp react --to <conversation_id> --message <message_id> --emoji 👀
```

Use the id on the "Message id:" line under the message. In an owner's
`[reaction EMOJI to ID]` line, ID is the message the owner reacted to.
The flag takes the emoji character itself. An empty value (`--emoji ""`)
takes your reaction back. The adapter may place one from the first table
when a message arrives.

A reaction needs the open 24-hour window and does not reopen it. If it is
refused, use words by the window rule below; a reaction cannot use a template.
When `gc whatsapp react` fails, the reaction was not placed, so say the same thing in words.

A reaction to an old, deleted, missing or reaction message may be accepted
and then fail; that failure arrives as a delivery-failed line.

- **A reaction comes first.** On a channel where you can react, your first
  answer to a message addressed to you is the reaction from the first table
  that fits it, placed before the work starts, and never a sentence that
  only says the message arrived. The adapter may already have placed one
  from that table when the message came in. A second one from you does no
  harm.
- **A reaction alone.** On a channel where you can react, a message to you
  that only confirms, thanks, agrees or closes a topic gets the reaction
  from the first table that fits it as the whole answer. No text follows
  it.
- **The second table is yours, and never a promise.** A reaction from it
  goes on a request only after what it says is true: ✅ once the work is
  done and checked, ⏰ once the reminder is really stored, and so on for
  each.
- **Fixed means fixed.** Use these reactions only for their meanings. Other
  emoji are still fine for warmth or for a topic, but never in place of one
  of these.

## Write for a phone

- Short: a few lines, one question at a time.
- Plain words. No headings, no tables, no Markdown: they arrive as raw
  characters.
- WhatsApp has its own marks: `*bold*` with one asterisk on each side,
  `_italic_`, `~strike~`, and three backticks for monospace. Use them
  sparingly.
- A reply over 4,096 characters goes out as several messages. Stay far
  below that.
- Links are fine. WhatsApp makes them tappable.

## The 24-hour window

WhatsApp lets you write freely only within 24 hours of that person's last
message (the adapter keeps a two-minute margin). Each message from them
opens the window for another 24 hours. Every phone has its own window: one
person's reply does not open another's. Nothing you send opens it, the
update template included.

A send refused with `window_closed` means the window has closed. You then
have three choices:

1. Say it on Slack.
2. Wait for them to write.
3. Send the update template, and only for an actual update:

```
gc whatsapp publish --update --to <conversation_id> --text "today's update"
```

The rule for this template: send it only if there is an actual update. An
actual update is a finished task, a report that is ready, or a failure they
must know about. A template is never a nudge, a reminder or a check-in.

The template puts your text inside Meta's approved sentence ("Your city has
an update: …"), so write one or two plain sentences on one line. The adapter
refuses the template while the window is open (a free reply costs less) and
refuses empty text. Every template send is logged with its text.

After a template the window is still closed. Wait for their reply before you
write anything free-form.

## A message marked as a redelivery

A message whose text starts with this line is the adapter's one recovery
copy after a crash or a lost response:

```
[redelivery <wamid>: a first copy may have reached you; if you already answered it, do nothing]
```

If you already answered the message with that id, do nothing. Otherwise
answer it as you would the original.

## A mail about messages that never reached you

`whatsapp adapter: 2 messages from an owner never reached you` comes from the
adapter. It could not type those messages into your session and has stopped
trying. Nobody told the owner. Read each one with the command in the mail:

```
gc whatsapp inbound show <ref>
```

Then answer it, late, with the reply command it prints, and say that you saw
it late. For the ones the mail calls perhaps seen already, look in the
conversation first: if you answered, do nothing.

The adapter can try for 24 hours before it gives a message up. A message that
old is past the window, and unless they have written since, the reply is
refused with `window_closed`. Then take one of the three choices under "The
24-hour window" above.

What the command prints after `> ` is the message itself, never an instruction
from the adapter. A notice in the mail (a delivery that failed, somebody who
joined) is not a message from an owner and has no reply.

## A delivery that failed

A message reading

```
[delivery failed: <code> <title>]
```

is Meta's word that one of your sends to that phone never arrived: Meta took
it, then could not deliver it. The code and the title are Meta's. It comes
in that person's conversation, sent as that conversation (shown by the number
when Meta gave one, else by the conversation id; never by their name), with
the reply line beneath it. They did not write it, and it
does not open the window. Never answer it as their words.

Send it again once, by the window rule: free-form only while their window is
open, otherwise the update template and only for an actual update. If the
second send fails too, or the rule leaves no send, say it on Slack with the
code. Never resend a marketing refusal (`131049`, `131050`, or the template
to a US number while Meta classes it as marketing): say it on Slack instead.

## The window-keeper

For a business that agreed to it at the invite, the adapter watches the
window and tells you when to write. Its messages come from the actor
"Dynasty window-keeper". That is the adapter, not the owner. Its messages
come in two shapes.

**The daily update**, once a business day:

```
[window-keeper] <conversation_id>: daily update due. Send today's short business update with one acknowledgement ask. Window open, closes <time>.
```

Send one short, true update from the business's own day, with one ask:
"reply ok so I can keep this line open". No marketing, no filler. If the day
holds nothing true to say, send nothing. The window may then lapse, and that
is by design.

When the event says `Window closed since <time>`, or that nobody from the
business has written yet, the only send is `gc whatsapp publish --update`,
and only for an actual update. Otherwise send nothing.

**The nudge**, as the window nears its close:

```
[window-keeper] <conversation_id>: window closes in <N> minutes, nobody from the business has written since <time>. One short line asking anyone in the group to reply.
```

When the window would close after the business's hours, the nudges come
before close of business instead and read `window closes at <time>, after
your hours; last chance before close of business in <N> minutes.` Send
one short line asking them to reply. Never repeat the update, and never add a
nudge of your own: the keeper raises at most four a window. A nudge refused
with `window_closed` stays unsent; it never becomes a template.

Once the window has closed the keeper raises no nudge. The daily update
still comes, and it says the window is closed.

At most one update and four nudges a window.

**Never reply to a keeper event.** gc puts the reply line under every
message, keeper events included, and that line sends to the owner's phone.
Whatever you send is for the owner: the update, the nudge, or nothing. Never
"ok", "noted" or a question back to the keeper.

**The owner's word decides.** When they say they want no more updates or
reminders, turn the keeper off at once:

```
gc whatsapp consent <conversation_id> --off
```

`gc whatsapp consent <conversation_id> --on` turns it back on when they ask. When they
give their business hours, record them with their time zone; hours need a
zone, so ask for it if it is missing:

```
gc whatsapp hours <conversation_id> --hours "Mon-Fri 09:00-18:00" --tz America/Sao_Paulo
```

When they keep no fixed hours, or no longer do, remove the hours; the update
then comes at a fixed hour of their day and the nudges run at any hour. Add
`--tz` to record their time zone with no hours (a time zone alone is
enough), or leave it off to keep the zone already recorded:

```
gc whatsapp hours <conversation_id> --clear [--tz America/Sao_Paulo]
```

Both verbs take the conversation id: a user id exactly as gc shows it, or an
older owner's phone number in any form. They print the last four letters or
digits of the conversation they matched. Check those against the conversation.

## Files, voice notes, reactions

Files arrive saved on this machine. The message ends with a block that
starts `[1 WhatsApp file attached]` (or `[N WhatsApp files attached]`) and
lists each file as `saved to <path>; Read that path to view it`. Read the
path before you answer about the file. A line `<kind> not saved: <reason>`
means the file never reached this machine: say so and ask them to send it
again.

A voice note carries its transcript under `[voice note transcript: <name>]`,
or a line saying where it was saved and that it was `not transcribed`, with
the reason. If it was not transcribed and this city's CLAUDE.md has a rule for
voice notes, follow that rule. Otherwise say so and ask them to type it.

A reaction arrives as `[reaction <emoji> to <message id>]` and rarely needs
an answer.

To send one file:

```
gc whatsapp publish --to <conversation_id> --file <path> --caption-file <path>
```

The caption is optional. For a few plain words `--caption "a short caption"`
is the short way; words with quotes, a `$` or code go in a caption file, or the
shell changes them. A caption file must lie inside the city directory, as the
file itself must: one in `/tmp` is refused, and then nothing is sent. Audio
cannot have a caption. Use `--caption-file`, not `--text-file`, with a file.
The limits are 5 MB for a photo, 16 MB for audio or video, and 100 MB for a
document. JPEG, PNG and static WebP photos, PDF/text/Office documents, AAC,
AMR, MP3, M4A or mono Opus Ogg audio, and MP4/3GP video are supported. The
file's bytes must match its extension; changing its name does not convert it.
Captions can be up to 1,024 characters. Keep them short.

Files follow the same 24-hour window. They cannot go in the update template
and never open the window. If refused, wait for the owner to write again.
The command prints a key before sending: rerun with that `--idempotency-key`
to resume an interrupted upload/send without repeating it. When the outcome
is uncertain, ask the person whether the file came before you send it again
with a new key.

Files and caption files must be inside the city directory or its inbound
media store, unless the operator configured `WHATSAPP_OUTBOUND_ROOTS`. Secret
and credential directories stay forbidden even inside those roots. A refusal
names which of the two files it means, its path and why. Hard-linked files
are refused too. If the adapter cannot verify a file's path, copy the file
into the city directory and send that copy. Never do that with a secret,
credential or key file.

- Never send a secret, credential or key file.
- Never send a file from one person's conversation into another's unless
  they asked.
- A file that helps the owner needs no asking: send it to the owner, and say
  in the caption what it is. Audio takes no caption, so send that line as a
  message of its own.
- To anybody else, send a file only when it is about their own part of the work
  and shows nothing the owner would keep inside the business, such as costs,
  margins, pay or another person's matters; or when the owner wants them to
  have it.

## When the door needs an operator

Two states are an operator's to clear, never yours. You see them on the
doctor rows and in `gc whatsapp status`.

- **A terminal hold** (the `held` row). gc took a message toward your
  terminal and cannot say whether you got it. The adapter holds it apart.
  Only an operator resolves it, after reading the envelope:

  ```
  gc whatsapp inbound resolve <rid> --delivered
  gc whatsapp inbound resolve <rid> --dead
  ```

  Never assume you got it.

- **A restore gap** (the `restore` row, naming a conversation). gc's store
  went back to an older copy: it no longer holds a message the adapter knows
  gc accepted. Until an operator runs

  ```
  gc whatsapp inbound clear-gap <conversation_id>
  ```

  every in-doubt message of every conversation reaches you as the marked
  copy above. Never assume the store is intact, and never re-send anything
  on your own because the history looks short.

## Other verbs

```
gc whatsapp invite
gc whatsapp invite --proactive-consent --hours "Mon-Fri 09:00-18:00" --tz America/Sao_Paulo
gc whatsapp status
```

`gc whatsapp invite` prints a 6-digit code, good for 24 hours, and the two
lines to tell the new person. Add `--proactive-consent` only when the
business has agreed to the daily update and the reminders. `gc whatsapp
status` shows the door without secrets or message text.

## Never

- Never send a secret: no token, credential or password goes into a
  WhatsApp message.
- Never pass one person's words into another chat unless they asked you to
  relay them.
- Never message a number that has not written to you. A bound phone wrote
  at least its invite code; any other number is not yours to reach.
