# gp-5qjn self-review (round 1)

A fresh Claude reviewer (Opus 5.5, the builder's own model) reviewed the whole diff `0b1af736..07dfa91f`. It got the ticket's WHY and SCOPE and a read-only clone, but not the builder's reasoning.

Verdict: no BLOCKER and no MAJOR. It found 4 MINOR and 3 NIT. It confirmed that the delivery and acknowledgement decisions are the same as at the base.

| # | Class | Where | Finding | Outcome |
| --- | --- | --- | --- | --- |
| 1 | MINOR | SKILL.md (duties); inbound.go, the line | A sender can type `[reply in your thread]` as a last line. On a tagged reply that reads like the adapter's line, so the skill's "a tag never does" was not true. Nothing is gained over a tag. | FIXED in 64c605e5. The skill now says the line is the adapter's only at the end of the text of such a reply, or of an edit of it, that does not tag the agent, in a space set to mentions. On any other message it is text the sender wrote. |
| 2 | MINOR | inbound.go, the wake gate; coalesce_retry.go | An edit of such a reply was forwarded and skipped the gate's branch, so it arrived without the line, like an edit of a tag. A merged turn rebuilt from that edit lost the line too. | FIXED in 64c605e5. An edit carries the line when its first turn recorded it, it still tags nobody and the room is still set to mentions. The delivery decision and the gate's scan do not change. The rows are in `TestThreadReplyLineOnAnEdit`, and `TestIdentitysThreadReplyIsOneTurn`'s mentions edit now expects the line. Red at 07dfa91f (red.txt, run 3). |
| 3 | MINOR | own_thread_scan_test.go, row `untagged_in_a_room_set_to_all` | Point 3 and test C stop short of a room set to all. | NO CODE CHANGE, with a reason. The acknowledgement reads the room's setting after the scan, through resolveSpace in the goroutine. Skipping the scan on the setting at arrival could drop the acknowledgement of a reply that arrives while the room is being set to mentions. The ticket holds that kind of change OPEN. The reviewer agreed the reason is sound. The READY says so. |
| 4 | MINOR | own_thread_scan_test.go | Test C never puts a space in the ledger, so ignoring the ledger's kind, or reading the event first, would pass. | FIXED in 64c605e5. Two rows: the ledger knows a DM and the event gives no type (0 scans); the ledger knows a room and the event says DM (2 scans). Mutations of both orders fail these rows (green.txt). |
| 5 | NIT | SKILL.md (duties) | In a merged turn the line ends that message's part, not the turn. | FIXED: "the text of such a reply … ends with the line". |
| 6 | NIT | SKILL.md (post-join), CHANGELOG.md | A short leftover line in the rewrap; the CHANGELOG entry was one long line. | FIXED: both rewrapped. |
| 7 | NIT | own_thread_test.go | The test constant `ownThread` shared a name with the field `Processor.ownThread`. | FIXED: the field is now `Processor.ownThreadScan`. |

## What the reviewer checked clean

- **Readers of a turn's text.** FrameOf, framesNow, the deletion frame, merged turns (the line is not quoted and is not taken for a from line), retries and reposts, and history all handle the new last line. The owner-code line appears only in a DM and this line never does, so the two never meet.
- **The wake gate.** It checks the same things in the same order as at the base.
- **observeArrivals.** The lock is the same, and the kind is resolved as resolveSpace resolves it.
- **The ledger field and the history strip.** Both are exact. A copy the sender wrote stays.
- **The test seam.** There is no nil risk and no data race.
- **Public-repo hygiene.** The diff uses only invented ids and names.

## Checks the reviewer ran

All of these were in its own copies:

- inbound, server and ledger packages at the head: ok.
- The new and own-thread tests under `-race`, three times: ok.
- `go vet` and `gofmt -l`: clean.
- The reds at ca1db0f5 and 86ef8735, as recorded in red.txt.
- The skill's Python tests: 87 passed.
