# gp-e5w3 evidence

A merged room turn's Created is its first act's recorded time. When gc refused such a turn and a history bound fell between its acts, RetireSpaceHistory judged the whole turn by that first time and retired every act. The later acts were never posted. The Fable read of packs pull request 135 found it, as its finding 10 (probe P9), the same at main `926f17912914d9470b4ef477cc65e9fb70792b56`. A room's first read installs such a bound, in the same save as the retirement (catchup.go:183-194).

The code is round 5, at `7984024b9d404a76d8b8d99e4f5c7ce602f0df6e`. It was built under the mayor's rulings on the lane's two BLOCKED mails.

**Parked.** The lane's Codex round 3 ended BLOCK on findings that are NEW and sit in the two ruled decisions (round5/codex-r3.md). The ruling bounds this work to one round, so the lane stopped there: the pull request stays a draft, and any further step starts with a design note that the mayor orders. The files of round 5 are in `round5/`. The files at this folder's top level are rounds 1 to 4, kept as the record of the design that was replaced.

## The rulings

- **Q1: one judge, Chat's time for the act, kept from the moment the act is recorded.**
  - When an act is recorded, the time the live judge decided by is saved with it in a new field. That is Chat's time for the act, with the README's event-time fallback: exactly what HistorySkipCause compares. It is not ActAt, and there is no ActAt fallback.
  - The retirement keeps an act of a refused turn whose Created is before the bound only when that saved time is at or after the bound. Every other act, and every act with no saved time (an older state file), is treated as main treats it.
  - RetireQueuedHistory saves the queue's own reading on a member, and it supersedes the saved live one.
  - P9 by a first read is shown red at main and green at the head.
- **Q2: one delivery.**
  - A bound takes acts away from a turn. It never makes a new delivery.
  - The kept acts are one turn under the old delivery, as refreshMerged does. Its attempts, fragment mark, Created and raise mail stay.
  - A pass that read the turn before is stopped by a revision on the delivery that the POST's save compares, not by a changed Created.
- **The bound on the work:** one round, with the lane's own review and its own Codex round. A BLOCK on a finding that is NEW and sits in these two decisions means a stop.
- **Left alone and named open:**
  - an edit folded into a creation before the bound;
  - an unresolved merged turn across a bound;
  - a turn in flight across a bound;
  - a whole turn first recorded after the bound that carries a late act;
  - a reachback mention.

## How

- **`ledger.ChangeState.HistoryAt` (`history_at`).** `record()` saves `c.ActTime()`, the time `HistorySkipCause` compares. RetireQueuedHistory saves the queue's reading over it on a committed member of an undelivered turn (history.go).
- **`RetireSpaceHistory` → `keepCurrent`.** It looks into a merged turn whose Created is before the bound and that refreshMerged could rewrite: never POSTed, or every POST answered "not delivered".
  - **Kept:** an act is current when its `HistoryAt` is at or after the bound (`current`). The current acts stay one turn.
  - **Taken away:** the others are marked `gone` and retired as before, whatever their recorded time.
  - **No current act:** the turn is retired whole, as at main.
- **The delivery.** Its Created, attempts, next attempt, last POST, reason, cause, fragment mark and raise marks stay.
  - When the owner is kept, the owner stays the delivery.
  - When the owner is taken away, the latest current act carries the delivery on, with those fields, as refreshMerged does.
  - The text is written again from copies of the kept acts' own events (`mergeActs`, with the dated header).
- **`ActsRevision` (`acts_revision`).** It rises with each rebuild, and `saveAttempt` compares it. A pass that read the old text before the bound cannot POST it.
- **`carried`.** It keeps the kept acts and the edits folded into them out of the retirement. An edit folded into an act taken away goes with that act, as at main.
- **`carriedOn`.** A waiting mail that is in flight when the delivery moves marks the act that carries it on too. That act is the mailed turn's other act that now owns a turn with the mailed Created. Only a move by a bound or by a refresh makes one, and the mark follows it whatever state the turn is in. Nobody gets a second waiting mail from a bound.

Why this way:
- The rulings fix the judge, the time and the one delivery.
- Saving the time when the act is recorded is what reaches a first read: it retires before its queue reads a page.
- Keeping the delivery in place, and moving it only as refreshMerged does, keeps the attempts and marks without copying them onto new deliveries.

## A state file written by main

It has no `history_at`. No act of it is current, so every turn in it is treated as at main: a refused turn whose Created is before the bound is retired whole. Row state_file_written_by_main shows it.

Going the other way, the reviewer's rollback probe found that main's adapter, reading a state file this change wrote after a bound, posts only the kept acts, once each (review-r3-report.md). Main ignores `history_at` and `acts_revision`, and drops both on its next save.

## Files of round 5 (`round5/`)

| File | What it shows |
| --- | --- |
| red.txt | The new tests at main's code. The overlay puts back main's coalesce.go, history.go, inbound.go, raise.go and ledger.go, so only test files differ from main. Results: 18 of 26 rows fail, and so do TestHistoryBoundStopsAPassThatReadTheTurnBefore, the three rows of TestHistoryBoundDuringAWaitingMail, TestHistoryBoundKeepsTheTurnsWaitingMail, and catchup's TestFirstReadBoundBetweenTheActsOfARefusedTurn (P9 by a real first read: `"body-002" 0 times (want 1)`). The 8 rows that pass are where main was already right. |
| green.txt | The same tests at the head: all pass. |
| mutants.txt, mutants-diff.txt | 19 mutants of the new code, one overlay each. Every mutant fails at least one test. |
| module.md | Vet and the whole gchat/adapter module at the head and at main, with counts before and after. None removed. |
| bec278a4-failures-alone.txt, e756360d-failures-alone.txt, 7984024b-failures-alone.txt | The timing failures of each round 5 module run, alone: three times at that head and three at the base. |
| review-r3-report.md, review-r3.md | The lane's review round 3 (fresh reviewer) and its delta review, with each finding's outcome. At bec278a4: BLOCK on one test-only MAJOR outside the two decisions, fixed in e756360d. At e756360d: CLEAN, and its MINOR is fixed in 7984024b. |
| codex-r3.txt, codex-r3.md | The lane's Codex round 3 at 8b2cdaaa: BLOCK, CRITICAL 1 / MAJOR 3 / MINOR 1 / NOTE 1, with each finding's decision and status. The stop. |

## The rows

`gchat/adapter/internal/inbound/coalesce_refused_bound_test.go`, TestHistoryBoundAcrossARefusedMergedTurn. Each row's comment says what it arranges.
- **Where the bound falls:** before the first act, at the first act's time, between the acts, at the second act's time (probe P9), and after the last act.
- **A restart** between the refusal and the bound.
- **A state file written by main.**
- **The owner taken away:** with one later act, and with two later acts.
- **Two acts after the bound.**
- **Refreshes:** to a later owner; the first act deleted after the refusal; the first act edited after the refusal.
- **Chat's time against the recording:**
  - an owner Chat dates before the bound, from the start and after a refresh;
  - an owner Chat dates after the bound although it was recorded before, from the start and after a refresh;
  - a member recorded after the bound that Chat dates before it.
- **Folds:**
  - a kept owner carrying a folded edit;
  - a kept member carrying one;
  - a kept owner whose folded edit was recorded before the bound.
- **The delivery's state:**
  - a fragment in a terminal;
  - a frozen turn never POSTed;
  - a turn whose POST may have landed, which is left as at main.
- **The queue's reading** superseding the live one (Codex round 2 finding 2).
- **Unchanged and open:** a whole turn first recorded after the bound with a late act, pinned as at main.

Every row checks:
- that each act is retired or kept;
- that each text is posted once or never;
- the number of turns, and of merged turns;
- for a kept turn: the delivery's key, Created, attempts, retry state, fragment mark and raise marks, its members, and `acts_revision`.

Three more tests:
- **TestHistoryBoundStopsAPassThatReadTheTurnBefore:** the bound lands while a pass waits between its POSTs.
- **TestHistoryBoundKeepsTheTurnsWaitingMail:** a waiting mail before the bound.
- **TestHistoryBoundDuringAWaitingMail:** a waiting mail in flight while the delivery moves. Its three rows: the carrier is still waiting; a pass POSTs the carrier, which goes pending; or a refresh moves the turn.

`gchat/adapter/internal/catchup/refused_turn_first_read_test.go` runs P9 through catch-up's real `Freeze`:
- live messages, merged and refused;
- a membership dated at the second message;
- the first read's bound and retirement in one save;
- the queue's passes;
- polls.

## Open

**Fixed:** a bound between the acts of a refused or never-POSTed merged turn, by a first read or a start, keeps the acts that Chat dates at or after it. They stay one turn under the old delivery, and its attempts, fragment mark, Created and waiting mail stay.

**Not fixed** (the Codex round 3 findings are in round5/codex-r3.md; gchat/README.md's catch-up section names them for an operator):
- **An act with no time of its own** (Codex r3 finding 1, CRITICAL; ruling 2's named residual for a creation or an edit). A message or an edit that came live without its own time is judged by its event time, and a reaction or deletion without an event time by its publish time. If that time is at or after the bound, the act is kept and posted, even when the first read later dates it before the bound. It takes such a live act, in a merged turn still waiting when a room's first read sets the bound between those two times.
- **A later edit read as withdrawn** (Codex r3 finding 2, MAJOR). Taking away an edit that holds its message's own ID frees the ID. The message's next edit takes it, and `superseded` reads the newer revision-keyed edit as proof that it was withdrawn, so it is never posted.
- **An earlier folded edit kept unredacted** (Codex r3 finding 3, MAJOR). `carried` follows a folded edit to a kept act, so an earlier edit folded into a later kept edit keeps its text in the state file.
- **Outside keys change with the owner** (Codex r3 finding 4, MAJOR). Beyond the waiting mail, gc's transcript can hold the kept text under both IDs, and a waiting mail whose acknowledgement was lost goes again under the carrier's ID.
- **The carrier does not take the last ReceiptID** (Codex r3 finding 5, MINOR), so `status` cannot name that receipt.
- **A turn whose owner is taken away is posted under the carrier's ID.** A waiting mail sent before the bound named the old ID (review-r3 finding 7). It is as refreshMerged does.
- **refreshMerged's own move of a turn, after a waiting mail has returned, drops the mark.** This is at main (review-r3 finding 2). The move while the mail is in flight is covered by `carriedOn`.
- **The queue's saved reading reaches no path of today's ledgers** (review-r3 finding 4). RetireQueuedHistory runs only for a space with no cursor, join or history start.
- **Unchanged, as ruled:**
  - an edit folded into a creation before the bound;
  - an unresolved merged turn across a bound;
  - a turn in flight across a bound;
  - a whole turn first recorded after the bound that carries a late act;
  - a reachback mention.

## Rounds 1 to 4 (the files at this folder's top level)

The first design kept each owner's recorded time (`member_created`) and split a divided turn into single acts. Four review rounds in a row gave BLOCK:
- lane review r1, at 34b0a5a6: review-r1.md;
- lane review r2, at a5a19dc8: review-r2.md;
- Codex r1, at 6640237a: codex-r1.md;
- Codex r2, at a5258518: codex-r2.md.

The lane then asked the mayor (BLOCKED gp-e5w3) which time decides and whether a split turn stays one delivery. The rulings above answered. Round 5 removed `member_created` and the split into single acts.

The message of fac6df13 says five rows failed at main. Six did at that commit.
