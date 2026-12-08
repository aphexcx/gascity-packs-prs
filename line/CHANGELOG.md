# Changelog

## 0.0.1 (draft, unreleased)

The first draft of a LINE door into a city's mayor, on the CTO's order
(Afik Cohen: "let's have a fable worker start drafting a line adapter").
Modeled on the `whatsapp` pack. Every test runs on stand-ins; nothing has
run against a real LINE account.

- The adapter takes LINE's webhook on the box: one public route, the
  `x-line-signature` check over the raw bytes, a write-ahead journal before
  the 200, then gc's `extmsg/inbound`.
- One-to-one chats, group chats and multi-person chats render as the mayor's
  reminder: sender, conversation, message; a group message says whether it
  names the account.
- Owners are bound by a 6-digit invite code (`gc line invite`); a group is
  admitted when an owner writes in it; a stranger reaches nobody.
- Answers go by the free reply token inside 50 seconds, by push after it,
  and are held when a push is refused for the monthly limit or `LINE_PUSH`
  is off; a held answer goes out free after the conversation's next message,
  with the mayor's answer to it when there is one. A reply LINE gave no
  answer to is never repeated. Inbound and outbound dead letters.
- LINE has no reaction for a bot: the arrival signal is the read mark (and
  the loading animation one-to-one), and each reaction of the catalog has
  one fixed line in Japanese and English (`gc line signal`).
- Text is cut at 5,000 UTF-16 code units, never inside a character.
- The WhatsApp pack's never-silent piece, with lines in Japanese and English.
- `gc line publish`, `signal`, `invite`, `status`; three doctor rows; the
  mayor's prompt fragment and skill page; a set-up guide in Japanese.
