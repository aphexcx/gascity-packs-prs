# The lane's Codex round on round 2b

This is the lane's own round. It ran in the gate helper's exec form, with the helper's read-only contract. The helper's review form takes no prompt of its own, and this round's prompt had to say one thing: findings outside the round's two points are listed and not graded ([codex-r1-prompt.md](codex-r1-prompt.md)). The review rules, REVIEW.md on main `926f17912914d9470b4ef477cc65e9fb70792b56`, followed the prompt whole. The round reviewed this round's diff, `91cdfd16..dc1c115b`, at class DEEP with model gpt-6.2-astra through the hub. It ran once and needed no retry.

Verdict **CLEAN**: 0 CRITICAL, 0 MAJOR, 5 MINOR, 2 NOTE. The answer as given is in [codex-r1.txt](codex-r1.txt), with local paths redacted. The fixes are in `a2cf5e7f` (code and test) and `fae6a845` (words). The self-review's fixes in `80072f80` came after it.

| # | Grade | Finding | Outcome |
|---|---|---|---|
| 1 | MINOR | A cancel that lands between the repost's check and the new check returns a repost's unanswered POST as waiting, with no reason recorded | **FIXED** in `a2cf5e7f`. The context is read once before the attempt is recorded: a repost ends as delivery unknown, and a first POST returns with the turn waiting. There is no red row, because the race is between two reads of one value and a single read removes it. |
| 2 | MINOR | The resolver keeps a lookup that a cancelled pass broke off as a directory failure for ten minutes, so the next pass in the same process can send a turn of an owner matched only by address as external | **For the mayor.** It is outside the round's two points. The failure cache in `principal.go` is round 1's, and a cancelled lookup for a new message's sender does the same. The label falls to the safe side, and no message is lost. Closing it takes not keeping a failure whose caller's context ended, with a row in settings mode. |
| 3 | NOTE | The replay row's last POST met gc's answer for a duplicate, and the test did not check that the cancelled pass ended with its cancellation | **FIXED** in `a2cf5e7f`. The replay row starts from a turn gc refused before it claimed it. Both rows end committed and delivered, and the first pass must end with `context.Canceled`. The test is still red at the round base's code (both rows) and green at the head. |
| 4 | MINOR | Three more comments promise that the cut takes every code, and two test comments say a text with no code is never cut | **FIXED** in `fae6a845`. |
| 5 | MINOR | The README calls two disclosures certain, but a split that leaves a ten-character piece is still cut, and a message of only "Bearer" and a code is cut whole | **FIXED** in `fae6a845`: each says "can". |
| 6 | MINOR | `Cut`'s comment names root's door as the holder of every code | **FIXED** in `fae6a845`. The door holds the owner page's code; the adapter holds the join's and the removal's digests. |
| 7 | NOTE | The Kelvin sign is a case of canonical normalization, not of compatibility folding | **FIXED** in `fae6a845`: the words say "Unicode normalization", and so does the pull request's Open. |

Outside the round, listed and not graded: a cancel that lands during the attempt's own save, after the check and before the POST, still ends an unsent turn as delivery unknown, as on main.
