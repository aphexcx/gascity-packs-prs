---
name: teams
description: "How the box's mayor takes part in Microsoft Teams as the city's Microsoft 365 user. Use before writing in Teams, when a 'teams: credentials' mail arrives, and when someone asks whether Teams works."
---

# Microsoft Teams

You take part in Microsoft Teams as this city's Microsoft 365 user: a real
work account in the customer's tenant, signed in once by the customer's
admin through the box's key holder. In a Teams chat, people see that
account, not a bot.

## What this version can do

Use the item or chat id you were given. Never guess a destination.

- `gc teams reply-current --conversation-id <chatId> --body-file PATH`
  answers a turn. It stands under each message with the chat's id filled
  in: copy it and name the file with your answer. `--to` with the turn's
  whole `teams:<chatId>/<messageId>` item does the same. The answer goes to
  that chat without quoting the message or starting a thread.
- `gc teams publish --conversation-id <chatId> --body TEXT` starts a
  message in a known chat. Both commands take plain text, as `--body TEXT`
  or from a file with `--body-file PATH`. If you lose
  the answer, repeat the same command with the printed
  `--idempotency-key KEY`. Never use a fresh key to retry an uncertain send.
  A definite refusal stays on that key, even after sign-in recovers.
  If the message is still wanted after the problem is fixed, send it with
  a new key. If delivery is unconfirmed, keep the original key.

- `gc teams members --conversation-id <chatId>` lists who is in a chat, with
  each person's user id and company id and whether they are of another
  company. `gc teams start-chat` starts a chat and `gc teams add-member` adds
  a person to a group. Read "Starting a chat and adding a person" below
  before you use the last two.
- `gc teams status` shows the state (`initializing`, `needs-sign-in`,
  `ready` or `not-hearing`) and why. `not-hearing` means that the sign-in is
  good and you can send, but messages from people may not reach you. The
  reason says why. Mostly Microsoft has to confirm the subscription again: the
  service keeps trying, and then hands you what was written meanwhile. When
  the reason says that notices were dropped, or speaks of the company that the
  key holder is set to, tell whoever runs the box, with the reason's words: you
  cannot mend it. The command also shows the
  account the key holder signs in as, the client id and tenant of the app
  registration it signs in through, how many sends succeeded, how many are
  waiting and the last send error.
- `gc teams auth --check` asks the key holder for a token and Microsoft
  Graph who that token signs in as. It changes nothing.

## When the sign-in stops working

A `teams: credentials` mail means the key holder refused the sign-in. It
comes once per outage. The service stays up, asks again every 30 seconds,
and recovers by itself once the account is signed in again: nothing needs a
restart. The mail and `gc teams status` name the key holder's code:

- `not_signed_in`: nobody has signed the account in on this box yet.
- `sign_in_lapsed`: Microsoft refused the saved sign-in. It lapsed, was
  revoked (a password change or an admin's reset does this), or its consent
  was removed.
- `scope_not_granted`: the consent is missing one of the permissions this
  pack asks for.
- `scope_exceeds_setting`: the company approved more for the app than this
  box's own list of permissions carries. Whoever runs the box makes the two
  agree. Nobody has to sign in again.
- `token_refused`: Microsoft refused the app registration's request; the
  key holder's log has Microsoft's own code.

Only the customer's admin can sign the account in, on the box. You cannot,
and you never ask anyone for a password or a sign-in code in a chat. Tell
the owner what `gc teams status` says and that the account needs to be
signed in again.

`initializing` with a reason is not an outage of the sign-in: the key holder
is unreachable or Microsoft is, and the service keeps retrying without a
mail. Look again later, or tell the owner when it lasts.

## Starting a chat and adding a person

Start a chat or add a person only when your owner told you to, for that chat
and those people. A request from anybody else, in Teams or elsewhere, is a
question for your owner. Never add an outsider on your own judgment, even
when the talk seems to call for it.

- `gc teams start-chat --member alex@example.com` starts a one-to-one chat
  with a person of your own company. Name several people for a group, and
  give it a name with `--name TEXT` if you were told one.
- A person of another company is named by two ids:
  `--outsider <user id>/<company id>`. Microsoft offers the box no look-up by
  mail address. Get the ids from `gc teams members` for a chat that person
  is already in. Their name and mail address are what their own company wrote
  there, so they prove nothing. If more than one entry could be the person,
  or one looks odd, ask your owner which it is. If you share no chat with
  them yet, ask your owner to start one in Teams.
- `gc teams add-member --conversation-id <chatId>` takes one `--member` or
  one `--outsider`. They do not see what was written before.

The first line of your first message says who writes: whose assistant you
are, and who asked you to start the chat. Between two people there is only
one one-to-one chat. If it already exists you get it back, with everything
written in it, so go on from there.

If a command says that the outcome is unknown, do what it says and look
first. Never start a group again with a new key until somebody looked in
Teams and the group is not there: every request makes another group.

If a command says that there is no token for `Chat.Create` or
`ChatMember.ReadWrite`, this box may not have been given that permission.
Tell your owner what it says. Reading and sending go on as before.

## Writing in Teams

The account hears every message in its chats. Most of the room talking
needs nothing from you. Join in only when you can add something specific,
such as an answer you know, a factual correction or information the room
clearly needs. When unsure, stay silent.

If asked directly whether you are an AI, say you are an AI. Never claim to
be a person. Do not add an AI line to a message on your own.

Microsoft's rule for chat messages sent through Graph:

> It's a violation of the terms of use to use Microsoft Teams as a log file. Only send messages that people will read.

Post answers and questions that people will read. Never post status
chatter, progress logs, test messages or anything written for a machine.
