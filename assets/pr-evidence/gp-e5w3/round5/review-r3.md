# gp-e5w3 lane review round 3, at bec278a4

A fresh reviewer on the builder's model (Claude Opus 5.5) read the round 5 change `926f1791..bec278a4`. Its brief gave the mayor's two rulings in full and none of the builder's reasoning. Its report is review-r3-report.md. It probed in scratch exports, never in the worktree.

Verdict: **BLOCK**, on one MAJOR in the module suite only (finding 0). The reviewer first wrote CLEAN on the code. Its module run then found finding 0, and it made that the verdict's one reason. CRITICAL 0, MAJOR 1, MINOR 1, NOTE 6. Finding 0 sits outside the mayor's two decisions (Q1, Q2). The fixes are in e756360d. The delta review of e756360d is below the table.

| # | Grade | Finding | Outcome |
| --- | --- | --- | --- |
| 0 | MAJOR, NEW, elsewhere (test), SHOWN | Two existing tests, TestSenderFillCredentialRefusal and TestSenderFillResourceUnauthorized in internal/app, fail every run at bec278a4. They compare a live record with a no-fill replay field by field, and `history_at` differs. A reaction with no event time is judged by its publish time, which the fake Pub/Sub gives the live delivery after the replay builds its change. | Fixed in e756360d. The test orders `history_at` as it orders the other clock fields (`got >= want`, and want equals the replayed change's act time), then equalizes it. The lane's own module run at bec278a4 found the same failure first; the reviewer found that bec278a4's code with e756360d's test file passes both tests. |
| 1 | MINOR, NEW, Q2, SHOWN | A waiting mail in flight when the bound moves the delivery to a later act leaves its mark on the retired owner. The act that carries the turn on is then mailed again. | Fixed in e756360d. The mark also goes to the act that carries the turn on (`carriedOn`, history.go): one of the mailed turn's own acts, still waiting, with the mailed Created. The test is TestHistoryBoundDuringAWaitingMail, from the reviewer's probe: two waiting mails without the fix, one with it. Mutant m18 is killed. |
| 2 | NOTE, PRESENT AT BASE, elsewhere | refreshMerged's own move of a turn to another act drops the waiting mark. | Not changed: it is refreshMerged at main, outside the change. Listed under Open. |
| 3 | NOTE, NEW, test gap | No row covered a frozen turn never POSTed (`Attempts == 0`). | Fixed in e756360d: row frozen_turn_never_posted. Mutant m19 is killed. |
| 4 | NOTE, NEW, Q1, READ | The queue's saved reading never changes an outcome with ledgers that today's adapter writes. RetireQueuedHistory runs only for a space with no cursor, no join and no history start. | Kept: it is what ruling B.3 asked for. Row queue_reading_supersedes_the_live_one proves the function. Named in the README of this folder. |
| 5 | NOTE, NEW, docs | The README's residual applies to an edit as well as a message. | Fixed in e756360d: the paragraph names both. |
| 6 | NOTE, NEW, evidence | The evidence folder described round 4. | Fixed: this folder (round5/) and the rewritten README. |
| 7 | NOTE, NEW, Q2, READ | When the owner is taken away, the delivery's key becomes the carrier's ID. A waiting mail sent before the bound named the old ID. | Kept: it is "as refreshMerged does", which the ruling chose. Listed under Open. |

## Delta review of e756360d

The same reviewer read `bec278a4..e756360d`, the fixes above, under the same rules. Verdict: **CLEAN**. CRITICAL 0, MAJOR 0, MINOR 1, NOTE 4. Findings 0, 3 and 5 are closed. Finding 1 is closed except for D-1.

The fixes are in 7984024b.

| # | Grade | Finding | Outcome |
| --- | --- | --- | --- |
| D-1 | MINOR, NEW, Q2, SHOWN | While the mail was in flight, a pass POSTed the carrier's turn and gc answered "pending". carriedOn took only a carrier in "intent", so the carrier was mailed again. | Fixed in 7984024b. carriedOn needs no state of either record: it names the mailed turn's other act that owns a turn with the mailed Created. Row TestHistoryBoundDuringAWaitingMail/carrier_pending, from the reviewer's probe: two mails at e756360d, one at 7984024b. |
| D-2 | NOTE, PRESENT AT BASE, elsewhere (refreshMerged), SHOWN | A refresh that moves the turn while the mail is in flight leaves a second waiting mail. | Fixed in 7984024b by the same rule: carriedOn no longer needs the old owner to be a retirement of history. Row refresh_moves_the_turn. refreshMerged's move after the mail has returned still drops the mark, as at main (finding 2). |
| D-3 | NOTE, NEW, Q2, READ | An owner that is not a message creation is retired under a history key, so carriedOn found no retired record at its ID. | Fixed in 7984024b by the same rule: carriedOn no longer reads the old owner's record. |
| D-4 | NOTE, NEW, test, SHOWN | The app test's ordering check would no longer catch a mutant that saves the publish time instead of Chat's time. Seven inbound bound tests still catch it. | Kept. The inbound tests pin Chat's time. The app test cannot pin a reaction's publish time, which the fake Pub/Sub sets. |
| D-5 | NOTE, NEW, test, SHOWN | None of carriedOn's three guards was tested. | Two guards are gone in 7984024b. The rows test what is left: a carrier in any state after a move by a bound or by a refresh. The `Members` and Created conditions name the move itself; the reviewer found no record other than a carrier that meets them. Mutant m18 removes the mark at the carrier and is killed by all three rows. |
