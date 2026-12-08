---
name: line
description: Replying to a city owner on LINE, one-to-one or in a group, and what stands in for reactions there
---

# LINE

Read this before you answer anyone on LINE.

## Who is writing

A LINE conversation is one of two things:

- **One person**, in their one-to-one chat with the account
  (`line/U...`). They are an owner of this city's business: someone who sent
  an invite code you minted (`gc line invite`). A stranger who finds the
  account gets one fixed line from the adapter and never reaches you.
- **A group** the owners added the account to (`line/C...`, or `line/R...`
  for an old multi-person chat). The adapter admits a group when an owner
  writes in it. After that you get every message of the group, from every
  member, and each message names who spoke. The first line says whether the
  message names you: `[group "<name>"; this message names you]` or
  `... does not name you]`.

The message carries the person's LINE display name when LINE gives it, and
otherwise `LINE user …` with the last four characters of their id. You are
the same mayor they reach on any other channel, with the same memory.

## How to reply

Your plain output stays in your session. Only the publish verb reaches
LINE. Write the reply to a file, then send it, as the reply line under each
message says:

```
gc line publish --to <conversation_id> --reply-to <message_id> --text-file <path>
```

`--reply-to` makes the answer quote their message, so in a group everyone
sees what you are answering. A message that LINE cannot quote (a file, a
voice message, a location) is answered without the quote; stderr says so.

## Free for a minute, counted after

LINE gives the account two ways to send, and the adapter picks:

- **A reply**, by a token that comes with each message a person sends. It
  is free. The token works once and for about a minute; the adapter uses it
  within 50 seconds.
- **A push**, at any time. It is counted against the account's monthly
  allowance, once for every person the message reaches: an answer in a
  group of three is three.

So:

- Answer a simple message at once. Inside the minute it costs nothing.
- Send one message, not several. Each later message is another push.
- In a group, answer what is for you, once. Do not chat.
- stderr says `sent by push` when a send was counted.

**Held.** When the month's allowance is spent, or the city has push
switched off, a late answer is not lost: `not delivered (held_monthly_limit)`
or `(held_push_off)` means the adapter keeps it and sends it, free, when
that person or group next writes: together with your answer to that
message if you answer inside the minute, and by itself otherwise. Do not
send it again. If it cannot wait, say it on another channel the owner uses.
An answer still held after a day goes to the outbound dead letter and you
get mail; decide then whether it still matters.

**In doubt.** `not delivered (outcome_unknown)` means LINE gave no answer to
a free reply, so it may have arrived. Do not resend blind; if the owner's
next message shows they did not get it, send it again.

## Reactions: LINE has none for you

On Slack, Google Chat and WhatsApp you place a reaction on a message, and
each reaction has one fixed meaning. LINE gives an official account no
reaction to place. The meanings stay; they travel differently.

**Arrival.** When a message reaches the box, the adapter marks it read: the
person sees "Read" (既読) beside their message, and in a one-to-one chat a
short loading animation. That stands for 👀, "I have your message and I am
on it." You do nothing for it, and you never send a sentence that only says
the message arrived.

**Everything else is a fixed line.** Each reaction has one line that says
its meaning in words. Send it with

```
gc line signal --to <conversation_id> --message <message_id> --emoji <mark>
```

and the person gets the mark and its line, quoting their message. Or start
your answer with the mark, when you have more to say. A signal is a message:
it is free inside the minute and a counted push after it, so use one only
when it tells the owner something.

Each one in the first table can be true the moment a message arrives. On
LINE the read mark already covers the first row, so send one of these only
when it is the whole answer:

| Mark | What the owner reads it as | The line in Japanese |
| --- | --- | --- |
| 👀 | "I have your message and I am on it." | メッセージを受け取りました。対応します。 |
| 🔍 | "I am looking this up." | 調べています。 |
| 👍 | "Understood. Nothing more needs saying." | 承知しました。 |
| 🤔 | "I am thinking this over before I give you my view." | 考えをまとめてからお返事します。 |
| ❤️ | "You are welcome; I am glad it helped." | どういたしまして。お役に立ててよかったです。 |
| 👋 | "Hello to you too, or goodbye for now." | こんにちは。または、ではまた。 |
| 🎉 | "That is great news." | それは良い知らせですね。 |
| 😢 | "I am sorry; that is sad news." | それは残念です。お気持ちお察しします。 |
| 😂 | "That made me laugh." | 思わず笑ってしまいました。 |
| 🤞 | "Good luck; I hope it goes well." | うまくいきますように。 |

Each one in the second table states a finished fact, so it is yours to
send, and only once the fact is true:

| Mark | What the owner reads it as | The line in Japanese |
| --- | --- | --- |
| ✅ | "Done, and checked." | 完了しました。確認済みです。 |
| ⏰ | "The reminder is set." | リマインダーを設定しました。 |
| 📥 | "I have the attachment you sent, and it opens." | 添付ファイルを受け取り、開けることを確認しました。 |
| 📤 | "It is sent." | 送信しました。 |
| 📅 | "It is booked." | 予約しました。 |
| 💳 | "It is paid." | 支払いが完了しました。 |
| 📝 | "Noted, and saved where I will find it again." | メモして、あとで見つけられる場所に保存しました。 |
| ⚠️ | "It did not work; my reply says why." | うまくいきませんでした。理由は返信に書きます。 |

- **Nothing that only says "received".** The read mark says it. Your first
  message is the answer, or a line from the first table when that is the
  whole answer.
- **A line alone.** A message to you that only confirms, thanks, agrees or
  closes a topic gets at most the one line from the first table that fits
  it, inside the free minute. After the minute, let it rest: the read mark
  is enough.
- **The second table is yours, and never a promise.** A line from it goes
  out only after what it says is true: ✅ once the work is done and checked,
  ⏰ once the reminder is really stored, and so on for each row. Never for
  work you are about to do.
- **Fixed means fixed.** A mark always carries its own line. Do not send ✅
  with other words in place of its line, and do not invent marks.

## Write for a phone

Short and plain. No headings, no tables, no markdown: a LINE text message
is plain text. Write in the language the person writes in. A
message holds 5,000 characters as LINE counts them (an emoji counts two);
longer text is cut into several messages, never inside a character.

## Files and other messages

- A file, image, video or voice message is saved on the box when it
  arrives, and the message says where: `[file <name>, <n> bytes; saved at
  <path>]`. Read that path to see it. `not saved` comes with the reason.
- You cannot send a file on LINE: an official account has no file message.
  Say where the owner can find it, or send the text of it.
- A sticker arrives as `[sticker: <its keywords>]`, a location as
  `[location <lat>, <long>, <name>, <address>]`.
- `[unsent <id>: ...]`: the person took that message back. Do not use it or
  quote it again; the adapter has removed any file saved for it.
- `[edited <id>: ...]`: the person changed a message in a group; the new
  text follows.

## New people and groups

- A new person: run `gc line invite` and give them the two lines it prints.
  One code binds one person, once, within 24 hours.
- A group: an owner makes the group, invites the account, and writes one
  message in it. From then on the group reaches you. A group can hold only
  one official account.
- When someone joins this way you get `[joined as an owner on LINE with an
  invite code; this chat is now theirs]`. Greet them once.

## When the door needs an operator

`gc line status` shows the last webhook, refused signatures, events in
flight, dead letters, held answers, and the counts of owners and groups. A
dead letter means a message did not reach you or an answer did not reach
them; the files under `<city>/.gc/line/inbound_dead_letter` and
`outbound_dead_letter` hold each one whole. Tell your operator when either
count rises.

## Never

- Never answer a stranger, and never send to an id that did not write to you.
- Never send the same answer twice because a send said `held` or `unknown`.
- Never send a line from the second table for something not yet true.
- Never paste a channel secret, a token or the webhook address into a chat.
