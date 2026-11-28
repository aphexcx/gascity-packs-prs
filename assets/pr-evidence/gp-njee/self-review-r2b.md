# Self-review, round 2b

A fresh reviewer on the lane's model (Claude Opus 5.5) read the round's diff, `91cdfd16..dc1c115b`, against the round's order. It changed no tracked file. Its probes ran in a detached copy and were not committed, and they print no code. It ran at the same time as the lane's Codex round, at the same head.

Its runs:

- the new test at `03cc6fff`: both rows fail on the assertion that the cancelled pass ended a turn gc never received; at the head, both pass;
- a filtered inbound run (`Cancel|Retry|Replay|Unanswered|Owner|Repost|Interrupt|Merged|Coalesce|NeverSilent|Round2|Round3|Bound`): 297 passed, 0 failed;
- `gofmt -l` on the changed Go files prints nothing.

Its view of point 1: closed. A cancel that lands in the directory wait leaves the turn waiting on every path that reaches it: `Pass` (from the poll loop and from the replay route), `Handle`, the room-window flush, and the receipt-concluded path. Attempts, reason, next attempt and cause stay as they were, and no never-silent result is written. A deadline that ends the replay route's request inside the wait is caught the same way. Nothing posts twice.

Counts: BLOCKER 0, MAJOR 0, MINOR 3, NIT 3.

| # | Grade | Finding | Outcome |
|---|---|---|---|
| 1 | MINOR | The header of `owners/cut.go` still says the cut takes every one-time code out of a text | **FIXED** in `fae6a845` (the lane's Codex round found it too). |
| 2 | MINOR | `Cut`'s comment says a code in letters that only normalization maps to the alphabet is missed only when those letters part it into short pieces; a code written wholly in mathematical bold is missed too, and so are the outer groups of a code whose middle group is bold | **FIXED** in `80072f80`. The comment says the cut does not read such letters as a code's. |
| 3 | MINOR | Two shapes pass that nothing names, and the README's list reads as complete. Inside a sentence, a code in three groups of four whose last group runs into the next word leaves eight characters. A code with some letters typed as look-alikes from another script leaves most of the rest | **FIXED** in `80072f80`. The README says its list is the known cases, not a proof that no other shape passes, and names both. `Cut`'s comment and the pull request's Open name them too, and round 2's evidence README points to them. The lane checked both with its own scratch test, which was not committed. |
| 4 | NIT | The cancel test's last step need not ask the directory at all (the resolver keeps the cancelled lookup as a failure), and its goroutine would wait for the rest of the test binary if no lookup came | **FIXED** in `80072f80`. The goroutine ends with the pass's context too, and a comment says the owner label holds because root's copy names the owner by Chat id. The test asserts no count of lookups: that would fix the failure cache's behaviour in a test, and the cache is left to the mayor (the lane's Codex round, finding 2). |
| 5 | NIT | Some named gaps are wider than the real ones: a code after "Bearer" in groups of four leaves nothing, a message of only "Bearer" and a code is cut whole, and a split of eight and four is found | **FIXED** in `fae6a845`, where each gap says "can". In `80072f80` the changelog points to the README's list. |
| 6 | NIT | The provider tests' comments leave out the token-redaction case and say a text with no code reaches the provider unchanged, and several new lines were not wrapped | **FIXED** in `fae6a845` and `80072f80`. |

Outside the round, as the reviewer listed it:

- A cancel that lands after the new check and before the POST, while the attempt's save waits for the ledger's lock and writes it, still ends an unsent turn as delivery unknown. This window was there before round 2, and it is far narrower than the lookup's 30 seconds.
- The resolver's failure cache, as above: this errs on the safe side and loses no message.
