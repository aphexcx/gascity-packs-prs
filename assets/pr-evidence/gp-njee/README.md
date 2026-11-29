# gp-njee: round 2b of the Google Chat adapter's owner part

Round 2b makes two changes. A recovery pass cancelled while it asks the directory no longer loses a turn. And the record says which one-time codes the reaction provider's cut finds, and that some can still pass.

- Round base: `91cdfd16e9e10675b7a3df2f784ffd85f5acc142` (round 2's head). Main was `926f17912914d9470b4ef477cc65e9fb70792b56` at the claim.
- Code head: `80072f8017297f7dcf4aed0c948fcffb3818b8f0`. The next commit, `e332334b`, adds this folder. Main then moved, and `75b9334a` merges it in (see the last section).
- `go version go1.27.3 darwin/arm64`. Python 3.12.13 for the pack's tests.

## Commits

| Commit | What |
|---|---|
| `03cc6fff` | Point 1, red: two rows where a recovery pass is cancelled while it asks the directory, an operator's replay and a retry after four "not delivered" answers. In both, gc receives nothing and the turn ends as "POST response unavailable; delivery unknown". |
| `21a39ade` | Point 1: the first POST of a pass checks its context after that wait and before it records the attempt. |
| `dc1c115b` | Point 2, words only: the changelog, the README, two doc comments, two test comments and round 2's evidence README. |
| `a2cf5e7f` | The lane's Codex round: the context is read once before the attempt, for a repost and a first POST alike; the test's replay row starts from a turn gc never claimed, and both rows end delivered. |
| `fae6a845` | The lane's Codex round, words: "can" where a gap is possible rather than certain, three more comments, and the door named as the holder of the owner page's code alone. |
| `80072f80` | The self-review's fixes: the README's list is the known cases and names two more; the test's goroutine also ends with the pass's context. |

The code change of point 1 is in [point1-fix.diff](point1-fix.diff), and every word changed for point 2 is in [point2-words.diff](point2-words.diff).

## Point 1: the red and the green

- **Red** ([p1-red.txt](p1-red.txt), at `03cc6fff`): 184 passed and 3 failed, the new test and its two rows. Each failure reads `the cancelled pass ended a turn gc never received: unresolved "POST response unavailable; delivery unknown"`.
- **Green** ([green.txt](green.txt), at the code head): 187 passed, 0 failed. In both rows the cancelled pass ends with its cancellation, gc receives nothing from it, and the turn is still waiting with its attempts and reason unchanged. The next pass sends it, and it lands committed and delivered, still framed as the owner's.
- The test as it stands at the code head was also run against the round base's code: both rows fail on the same assertion.
- The test's directory stands in for a new process's: nothing is cached, and each lookup waits for its context to end. The pass is cancelled once the lookup has started.
- Not changed, and said in the pull request: the wait can carry a first POST past the 24-hour retry bound by as long as its lookups take, and the turn is then sent, not ended. A cancel that lands during the attempt's own save, a disk write with no wait, still ends the turn as delivery unknown, as on main.

## Point 2: what the words say now

The cut takes a one-time code out of a text before the reaction provider reads it, alone or inside a sentence, in the shapes the README lists: the code as the owner page shows it, pasted as one run, in groups of four, or split by Chat's formatting marks or invisible marks. Some codes can still reach the provider. The README, `owners.Cut`'s comment and the pull request's Open name the known cases, and the README says they are the known cases, not a proof that no other shape passes:

- a code split by spaces or punctuation into pieces that are not fours, inside a sentence or alone beside one punctuation mark or emoji, can be sent whole;
- so can a code written with letters that only Unicode normalization maps to the alphabet (mathematical bold, circled letters, the Kelvin sign);
- a code whose last group runs into the next word, or with some letters typed as look-alikes from another script, can leave most of its characters;
- the last four characters of a code glued to the end of a secret-shaped token, or written after the word "Bearer", in a longer text can stay in the secret redaction's mark.

Each was checked against `config.AckRedact` at the round's code with a scratch test that was not committed. The tests keep their names, such as `TestChatOwnerCodeInATextNeverReachesTheReactionProvider`, so that no test leaves the counts. Their comments now say which shapes their rows cover.

## The commands of record and their counts

The repository's verify skill at the base is the command of record. Its function runs every command. "Tests" counts every test and subtest event.

| Check | Command | Before (the round base) | After (the code head) |
|---|---|---|---|
| C-1 | `verify -C gchat/adapter go test -count=1 -json -run 'ChatOwner\|JoinTeammate' ./...` | 184 passed, 0 failed ([c1-before.txt](c1-before.txt)) | 187 passed, 0 failed; every test of before is there, and 3 are new: the new test and its two rows ([green.txt](green.txt)) |
| red | the same filter at `03cc6fff` | n/a | 184 passed, 3 failed ([p1-red.txt](p1-red.txt)) |
| C-2 | `verify -C gchat/adapter go vet ./...` | exit 0 (round 2) | exit 0 |
| C-3 | `verify -C gchat/adapter go test -count=1 -json -timeout=30m ./...` | 50676 passed, 0 failed, 2 skipped (round 2, at `2b406cd6`, whose adapter the round base keeps unchanged) | 50678 passed, 1 failed, 2 skipped ([c3-whole-module.txt](c3-whole-module.txt)). The failure is `TestDeliveryWakeApart`, a three-second wait, which passes 10 of 10 alone at the code head and at the round base ([c3-timing.md](c3-timing.md)). Every test name of round 2's run is there, and the same 3 are new. |
| C-4 | `verify -C gchat/adapter go test -race -count=1 -json -run 'ChatOwner\|JoinTeammate' ./...` | 184 passed (round 2) | 187 passed, 0 failed ([c4-race.txt](c4-race.txt)) |
| C-5 | `verify -C gchat/adapter gofmt -l .` | prints nothing | prints nothing |
| C-6 | `verify python3 -m pytest gchat/tests -q -p no:cacheprovider` | 60 passed, 113 subtests passed | 60 passed, 113 subtests passed |

No test was removed and no existing assertion changed.

## Reviews

- [The self-review](self-review-r2b.md), by a fresh reviewer on the lane's model at `dc1c115b`: 0 BLOCKER, 0 MAJOR, 3 MINOR, 3 NIT, each fixed.
- [The lane's Codex round](codex-r1-outcomes.md), on this round's diff only, with findings outside the two points listed and not graded ([codex-r1-prompt.md](codex-r1-prompt.md)): CLEAN, 0 CRITICAL, 0 MAJOR, 5 MINOR, 2 NOTE. Four MINORs and both NOTEs are fixed. One MINOR is left to the mayor: the resolver keeps a lookup that a cancelled pass broke off as a directory failure for ten minutes. The answer as given is in [codex-r1.txt](codex-r1.txt).

## After the merge of main

Main moved during the round, to `36899bc9c6baaeb60d4099bbdab0f12fd1930dd7`, by one change (#135, the retirement race guards) that also edits `inbound.go` and `coalesce.go`. It is merged in at `75b9334aeaaba68ecbae28a204ba822228221577` with a merge commit, cleanly. Its guard sits before `resume`'s merged-turn refresh, and this round's check sits after `framesNow`, before the attempt is recorded. The commit after the merge adds only the lines below and the merge's transcripts. Every suite ran again at the merge:

| Check | At the merge |
|---|---|
| C-1 | 187 passed, 0 failed ([merge-green.txt](merge-green.txt)) |
| C-2 | exit 0 |
| C-3 | 50684 passed, 2 failed, 2 skipped: the failure is one subtest, `TestNeverSilentGateLockLoss/credentials-running/replaced`, and its parent, on a five-second wait for health; the subtest passes 5 of 5 alone at the merge ([c3-timing.md](c3-timing.md)). Every test name of round 2's run is there, and 10 are new: this round's test and its two rows, and main's two tests with their rows ([merge-c3-whole-module.txt](merge-c3-whole-module.txt)) |
| C-4 | 187 passed, 0 failed ([merge-c4-race.txt](merge-c4-race.txt)) |
| C-5 | prints nothing |
| C-6 | 60 passed, 113 subtests passed |

The self-review and the lane's Codex round read the round's diff before the merge, at `dc1c115b`. Main's change had its own review.
