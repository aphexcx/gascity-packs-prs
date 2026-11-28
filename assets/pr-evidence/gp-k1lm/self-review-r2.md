# Self-review, round 2

A fresh reviewer on the lane's model (Claude Opus 5.5) read the whole round diff, `ef21d6aa..f714e8c6`, against the contract, the round's order, round 1's gate and the ruling on point 2. It changed no file, and its probes and mutations ran in a detached copy.

Its runs all passed:

- the filter `-run 'ChatOwner|JoinTeammate|TestJevStateIsRedactedLikeSlack'`, in every package (174 tests);
- the same filter under `-race`, on owners, config, chat, app, principal, provenance, inbound and server;
- the full inbound, principal, provenance, owners, config and chat packages.

Counts: BLOCKER 0, MAJOR 0, MINOR 3, NIT 4. Its verdict: CLEAN.

## What it confirmed

- The knock is unchanged. The reviewer compared the base `CodeShaped` with the head's over 2,000,000 random strings and found no difference. The strings included non-ASCII letters, the long s, the Kelvin sign, full-width forms, tab, newline and invalid UTF-8.
- The only outside service that reads a message's text is the reaction provider's request, and it is fed through `AckRedact` alone. No log call carries text.
- With the refusal of point 3 taken out, its test turns red. With `framesNow` skipped, two tests turn red.
- `GC.Inbound` has one caller. Each member of a merged turn maps to its own sender by the frame's item. Only the class word changes.

## Findings and outcomes

1. MINOR. `principal.Resolver.Reclass` could raise a frame to owner. `Speaker` frames a deleted user as external before it asks the book, so a deleted user whose id is in root's copy would have been labelled owner at delivery. **Outcome: fixed** (`fd6ad2db`). `Reclass` only takes an owner label away, never adds one. The rows "an owner since is not raised" and "a deleted user's frame is not raised" are in the test, and the inbound row now asserts that a frame which did not say owner stays as it was.
2. MINOR. A code alone, split into pieces that are not fours, with one punctuation mark or emoji anywhere in the message, reaches the provider whole. The whole-text rule does not apply to such a text, and its pieces do not chain. **Outcome: kept as ruled** (the ruling keeps the built reading). It is named under Open, next to the case inside a sentence.
3. MINOR. Ordinary text with no code is cut too: a message made only of words with no I, O, 0 or 1, ten letters or more in all, and runs of such four-letter words. The README and the table did not say so. **Outcome: fixed** (`fd6ad2db`). Two rows with no code show the cut taking them, and the README says so. The cost is in the pull request.
4. NIT. A code-shaped message is left alone while the identity is unknown, and refused while it is unconfirmed. **Outcome: kept.** Inbound holds every message while the identity is unknown, so no turn is made; the row "while the identity is unknown" asserts that.
5. NIT. Only full-width forms are folded, so mathematical bold letters, circled letters and the Kelvin sign pass readable. **Outcome: named under Open** with the other gaps of the cut.
6. NIT. The parity test computes its expectation with `owners.Cut` itself. **Outcome: kept.** That test's job is the order (redaction, then the cut, then the 1,000-character limit). What the cut leaves is tested by the row table at three levels.
7. NIT. A code that follows the word "Bearer" becomes a bearer token's redaction mark and keeps its last four characters, the same mechanism as a code glued to a token. **Outcome: named under Open** in the same entry.
