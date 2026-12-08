# Where these fixtures come from

Every file here was written by hand in the shapes LINE documents, from the
pages below as read on 2026-12-08. No file was captured from a real account.
Every id, token and name is invented: user ids are `U` plus `0`s and a short
tail, group ids `C…`, room ids `R…`, message ids `9000…`.

| Fixture | Shape from |
| --- | --- |
| `text-user.json` | Messaging API reference, Webhook Event Objects, Message event, Text (one-to-one) |
| `text-stranger.json` | the same, from a user id no test binds as an owner |
| `text-group.json` | the same, with Source group chat and a mention of the bot (`isSelf`) |
| `text-room.json` | the same, with Source multi-person chat |
| `text-user-quote.json` | Receive messages (webhook), "Receive quote messages sent by users via webhook" |
| `file-user.json` | Message event, File |
| `image-group.json` | Message event, Image |
| `sticker-user.json` | Message event, Sticker |
| `location-user.json` | Message event, Location |
| `follow.json` | Follow event |
| `join.json` | Join event |
| `leave.json` | Leave event |
| `unsend-user.json` | Unsend event |
| `edit-group.json` | Edit event |
| `empty.json` | Webhooks, Response: the connection check with no event |
| `standby.json` | Common properties, `mode` `standby` (no reply token) |

Pages: `https://developers.line.biz/en/reference/messaging-api/` and
`https://developers.line.biz/en/docs/messaging-api/receiving-messages/`.

The signature tests sign these bytes in the test itself with an invented
channel secret. LINE's page
`https://developers.line.biz/en/docs/messaging-api/verify-webhook-signature/`
prints a worked example (a body, a secret and the signature); the check was
run against it once, outside this repository, and the example is not copied
here.
