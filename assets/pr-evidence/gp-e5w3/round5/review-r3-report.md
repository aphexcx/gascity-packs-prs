# gp-e5w3 lane review round 3 (fresh reviewer)

Change: `git diff 926f17912914d9470b4ef477cc65e9fb70792b56 bec278a40f2dae82d475a976ba27dfc4fdea0f2e`
(base main 926f1791, head bec278a4). Reviewer model: claude-opus-5-5.
The worktree was only read. Every probe ran in scratch copies under
<reviewer-scratch>/ (`head/`, `headclean/` and `main/` are `git archive`
exports; `mut/` holds the mutant overlays; `scripts/` holds the mutant scripts;
`rollback/` holds the state files from the rollback probe).

## Verdict: BLOCK at bec278a4, on the module suite only. The code itself is CLEAN.

**Why BLOCK.** At bec278a4 two existing tests in `internal/app` fail every run:
`TestSenderFillCredentialRefusal` and `TestSenderFillResourceUnauthorized`. Run alone
they fail 3 runs out of 3 at the head and pass 3 out of 3 at main (finding 0). The
cause is test-only. The tests compare a live record with a no-fill replay field by
field, and the new `history_at` field differs between the two. The ticket's acceptance
needs every suite of record green, and at this head it is not.

**What is right.** Apart from that, I found no CRITICAL or MAJOR defect. The change
does what rulings Q1, Q2 and B ask for:
- one saved time per act (`HistoryAt`, saved at record time from exactly what
  `HistorySkipCause` compares), and the queue's reading saved over it on a member;
- the bound reads that saved time only for a rewritable turn whose Created is before
  the bound;
- one delivery: Created, Attempts, NextAttempt, Posted, Reason, Cause, Fragment,
  Raised and RaisedEnd are carried to the act that carries the turn on;
- a revision mark (`ActsRevision`) that `saveAttempt` compares.

Nothing is posted twice, and no history is posted beyond the named residual and the
named open cases. Main's adapter reads the new state file correctly. One MINOR is NEW
and sits in Q2: a waiting mail that is in flight while the bound moves the delivery
causes a second waiting mail. The rest are NOTEs.

**A later commit, not reviewed.** While I worked, the branch moved on to e756360d
("Fixes from the lane's review round 3 at bec278a4"). It touches history.go, the
README, the new test file and `internal/app/sender_credential_test.go`. I did not
review it. The only thing I checked: bec278a4's code with only e756360d's
`sender_credential_test.go` swapped in (an overlay) passes both app tests. So
finding 0 is a test-only fix. A read of e756360d is still owed.

## Red and green (SHOWN)

- Head, the new tests: `TestHistoryBoundAcrossARefusedMergedTurn` passes 25/25 rows.
  `TestHistoryBoundStopsAPassThatReadTheTurnBefore`, `TestHistoryBoundKeepsTheTurnsWaitingMail`
  and `catchup.TestFirstReadBoundBetweenTheActsOfARefusedTurn` pass.
- Main's code: the head tree with an overlay of main's history.go, inbound.go,
  coalesce.go and ledger.go (`<reviewer-scratch>/overlay-main.json`).
  - 17 of the 25 rows fail. The 8 that pass are before_the_first_act, at_the_first_act,
    after_the_last_act, state_file_written_by_main, owner_chat_dates_before_the_bound,
    refreshed_to_an_owner_chat_dates_before_the_bound, post_may_have_landed and
    whole_turn_after_the_bound_with_a_late_act. In each of these, main was already
    right.
  - Both single tests fail.
  - The catch-up first-read test fails with `"body-002" 0 times (want 1)`. That is P9
    through the real `FreezeFrom`: `StartFirstRead` and `RetireSpaceHistory` run in
    one save (catchup.go:183-194).
- At main, StopsAPass and KeepsTheTurnsWaitingMail fail on the base bug itself, not
  on their own guards. The mutants below show that each one does catch its own guard
  at the head.
- Head, the whole module: `go vet ./...` exits 0. The `go test ./...` result is in the
  appendix.

## Mutants of the new code (SHOWN, one overlay each, against the four new tests)

| mutant | killed by |
| --- | --- |
| m01 saveAttempt drops the `ActsRevision` comparison | StopsAPass |
| m02 keepCurrent does not raise `ActsRevision` | 16 rows (acts_revision check) and StopsAPass |
| m03 Raised/RaisedEnd not carried | KeepsTheTurnsWaitingMail |
| m04 `current` made strict (`After`) | 12 rows, StopsAPass, WaitingMail, catch-up test |
| m05 record() does not save `HistoryAt` | every row, catch-up test |
| m06 RetireQueuedHistory does not save | queue_reading_supersedes_the_live_one |
| m07 rewritable = any intent | post_may_have_landed |
| m08 no `owner.Created < bound` gate | whole_turn_after_the_bound_with_a_late_act |
| m09 carried() without the MemberOf chain | kept_owner_with_a_fold_recorded_before_the_bound |
| m10, m11, m14, m15: Attempts/Fragment, Created, Reason/Cause, NextAttempt/Posted not carried | owner_before_the_bound(_two_kept) |
| m12 anchor always the latest act | two_acts_after_the_bound |
| m13 members judged by Created | 16 rows, StopsAPass, catch-up test |
| m17 `gone` does not force retirement | late_member_recorded_after_the_bound, queue_reading... |
| m16 queue save without the "undelivered" condition | survives: equivalent, because keepCurrent never touches a committed delivery |
| m18 rewritable without `Attempts == 0` | **survives** (finding 3) |

## Findings

### 0. MAJOR (test-only, no product effect), NEW, elsewhere, SHOWN: two existing app tests are red at the head

File: gchat/adapter/internal/app/sender_credential_test.go:219 at bec278a4 (inside the
helper `credentialFixture.change`, around lines 199-227).

The helper compares the live record with a record from a no-fill replay using
`reflect.DeepEqual`. It copies only Created, Posted and NoticeAt across before the
compare. `HistoryAt` is new and is not copied. A reaction without an event time is
judged by its publish time, and the fake Pub/Sub stamps the live delivery's publish
time after the replay builds its change. So the two `HistoryAt` values differ by a few
milliseconds, and `DeepEqual` fails.

What I ran:
- Alone, `-count=3`: `TestSenderFillCredentialRefusal` (the member subtests) and
  `TestSenderFillResourceUnauthorized` (all 3 subtests) fail 3 runs out of 3 at
  bec278a4 and pass 3 out of 3 at main.
- The failure prints got and want records that differ only in `HistoryAt`.
- With only e756360d's version of the test file swapped in, both pass against
  bec278a4's code.

Product behavior is right: the live judge's time for such a reaction is its publish
time, and that is what is saved. The ticket's acceptance asks that every suite pass,
and `internal/app` does not at this head. That is the only reason for the BLOCK. The
lane's module record is from 01cc478c (finding 6), which had no `history_at`, so it
could not have caught this.

### 1. MINOR, NEW, Q2, SHOWN: a waiting mail in flight when the bound moves the delivery leads to a second waiting mail

Files: gchat/adapter/internal/inbound/history.go:313-321 (the carry), raise.go:82-101
(the mark) and inbound.go:127-133 (the dedup key).

`raise` makes its mail call outside the inbound gate and the ledger lock. Only after
the call does it mark `records[c.ID]` whose `Created` equals the mailed life. The first
read's `FreezeFrom` runs under the catch-up gate, which is a separate gate
(catchup.go:975-986). If it lands during that call and keepCurrent takes the owner
away:
- keepCurrent copies `Raised` (still zero) onto the new carrier.
- The mark then lands on the retired old owner. That record keeps the same ID and the
  same Created, so the mark matches it.
- The carrier stays intent with no waiting mark. Its WaitingSince is the old Created,
  so it is mailed again right away under its own ID. The dedup key is ID plus Created,
  so gc does not collapse the two mails.

Sequence (probe `TestZZR3RaiseInFlightDuringTheBound` in
<reviewer-scratch>/head/gchat/adapter/internal/inbound/zz_r3_probe_test.go):
1. A refused turn, message_then_edit layout: owner m002 and member m007.
2. Three minutes pass, and a waiting mail goes out for m002.
3. Inside that Raise call, `installBound(acts[1].at)` runs.
4. Further polls follow.

Result: `waiting mails for the one delivery = 2, want 1: [m002 m007]`. The retired m002
has Raised 10:03:11 and the carrier m007 has Raised 10:06:11.

At main the whole turn was retired, so no second mail went out. The rulings' Q2 says
"Nobody gets ... a second raise mail from a bound." The window is one mail call long,
and it costs a duplicated operator mail, not a duplicated message. The round-4 evidence
README listed this as codex-r1 finding 7, "left for the mayor". Neither the head's
commit message nor the README names it any more.

Fix sketch: when the record at `c.ID` is now a history retirement (`committed`,
`local`, `before_history_floor`), put the mark on the intent record of the space that
carries the same Created and lists the mailed act's survivors. Another option is for
keepCurrent to leave a forward pointer that the mark follows.

### 2. NOTE, PRESENT AT BASE, elsewhere (refreshMerged), SHOWN: an anchor move by refreshMerged drops the waiting mark

File: coalesce_retry.go:129-137.

When a withdrawal moves the turn to another act, refreshMerged copies Attempts,
Fragment, Reason, Cause, NextAttempt and Posted, but not Raised or RaisedEnd.

Probe `TestZZR3RefreshAfterAWaitingMail`, three_messages layout:
1. A refusal.
2. A waiting mail for m004.
3. m004 is deleted.
4. Polls follow.

Result: two waiting mails [m004, m003], the same at main (overlay). It touches this
change in one way: a turn that keepCurrent kept, carrying its mark, loses that mark if
its new carrier's message is later deleted. This is outside the change. keepCurrent
itself does better than refreshMerged here.

### 3. NOTE, NEW, test gap, SHOWN: no row covers a never-POSTed frozen turn

File: coalesce_refused_bound_test.go.

`rewritable` (history.go:359-361) admits `Attempts == 0`. That is a frozen turn that has
not been POSTed yet, for example one waiting behind an earlier message of the room
(`heldBack`). Every row is built by `refusedTurn` (Attempts 4), and StopsAPass has
Attempts 1. Mutant m18 (`c.Status == "intent" && c.Reason == reasonRetry`) passes all
four new tests. By reading, the behavior is right. It is just not proven.

### 4. NOTE, NEW, Q1, READ: the queue's saved reading never changes an outcome with today's ledgers

File: history.go:110-112.

`RetireQueuedHistory`'s only caller is `startSpaceWithReport` (catchup/history.go:79-80).
That runs only when `StartSpace` returns true: no MessageCursor, no JoinedAt and no
HistoryStart (ledger.go:394-397).
- A live act sets HistoryStart before it is recorded (history.go:467-475).
- A backlog exists only after `begin()`, which runs after `startSpace` has set the
  cursors.

So a member written by this adapter never reaches the new branch. A member written by
an older adapter has no `HistoryAt`, so it is not current either way. The queue only
saves a reading that is before the bound or missing. The branch is what ruling B.3
asked for and is harmless. Row queue_reading_supersedes_the_live_one proves the
function, not a path that a running adapter takes. In practice the README's residual
is the only place where the two readings differ.

### 5. NOTE, NEW, docs, READ: the residual also covers an edit

File: gchat/README.md:715-728.

The paragraph names "a message ... without its own creation time". `ActTime` falls back
to the event time for `message.updated` too (puller.go:68-70). So an edit in a merged
turn that came live without its `lastUpdateTime` has the same residual. Chat sends that
field normally, so this is a wording gap only.

### 6. NOTE, NEW, evidence, READ: the evidence folder describes the replaced design

Files: assets/pr-evidence/gp-e5w3/README.md, module.md, red.txt, green.txt, mutants.txt
and mutants-diff.txt.

They ran at 01cc478c and describe round 4:
- `member_created`, `OriginalCreated()` and the `ActAt` fallback (README lines 9-29);
- a split into separate turns ("The cost: the kept acts ... are posted as separate
  turns");
- mutants of functions that no longer exist (`afterBound`, `unmerge`).

The mayor's Q1 ruling dropped the ActAt fallback, and none of this is at bec278a4. The
pull request's evidence does not match its head. It needs refreshing before READY.

### 7. NOTE, NEW (the refreshMerged model), Q2, READ: the delivery's key changes when the owner leaves

When the owner is taken away, the turn is posted under the carrier's ID (history.go:302,
313-327). A waiting mail sent before the bound named the old Delivery ID. That mail
says the message "will still be delivered ... with the same delivery ID" (raise.go:335),
and `gc gchat resolve <old id>` now names a retired record. The ruling chose "as
refreshMerged does", and refreshMerged re-keys the same way, so this is not a defect.
An operator reading the first mail may look for the wrong ID.

## The brief's questions, checked

- **Posted twice?** No.
  - SHOWN: the rows count each text after the bound.
  - SHOWN by the rollback probe.
  - READ: a redelivery or catch-up listing of a kept act reaches `message()` and then
    `resume(id)` on a committed member, which does nothing. One of a dropped act hits
    `history()`, then `l.Changes[historyID] != nil`, so it is handled.
- **History posted beyond the named residual?** None found.
  - The kept text is rebuilt from copies of the kept acts' `OriginalEvent()`, never
    from the owner's merged `Event`.
  - Attachments come from the kept acts only.
  - Dropped acts keep only a redacted frame.
  - The open cases (an edit folded into a creation before the bound; a whole turn
    recorded after the bound) are unchanged. m08 and the row
    whole_turn_after_the_bound_with_a_late_act pin the second one.
- **At-or-after-the-bound act lost?** Only where keepCurrent declines, and there it
  behaves as main: not rewritable (in flight, pending or unresolved), a missing member,
  a malformed member, or no saved time.
- **Fresh retry budget or second raise mail?** No fresh budget: Created, Attempts and
  NextAttempt are carried (m10, m11 and m15 are killed). A second raise mail only in the
  race in finding 1. One more case is at base, through `RetireQueuedHistory`'s owner
  path: it releases members as new single intents. That path is reachable only through
  the legacy migration described in finding 4.
- **Stale POST?** Guarded.
  - The catch-up gate and the inbound gate are separate but share `LedgerMu`, so
    `FreezeFrom` can land between a pass's snapshot and its `saveAttempt`.
  - The pass decodes its text from the pre-wait snapshot (inbound.go:1366-1377). The
    rebuild raises `ActsRevision`, and `saveAttempt` refuses. A moved owner is
    `committed`, which `saveAttempt` also refuses.
  - Inside the inbound gate, refreshMerged cannot overlap a pass. After `saveAttempt`
    the turn is no longer rewritable (Attempts++, Reason "").
  - m01 is killed.
- **Rollback to main (SHOWN).** In scratch, the head wrote real state files with
  `ledger.Save` after the bound, one with the owner kept and one with the owner moved.
  Main's adapter loaded them with `ledger.Load` and polled. Main posted only the kept
  acts, once each:
  - `m003: body-003`;
  - `m008: [2 messages ...] edit-007, edit-008`.

  Main ignores `history_at` and `acts_revision` and drops them on its next save. Rolling
  forward again treats such turns as main does. The CHANGELOG says so.
- **The paths that touch these records:**
  - The flush keeps each act's own `HistoryAt`, and Created is still the first act's.
  - The `merged`/`mergeActs` split behaves the same as before (`recent` is the negation
    of main's `> time.Minute`).
  - `resume` and `saveAttempt` are discussed above.
  - `preserveHistoryNotice` is never reached for a rewritable owner.
  - Never-silent reconciliation: retired records are forgotten, and kept members follow
    `Delivery` to the carrier.
  - `raise`: finding 1.
  - refreshMerged: finding 2.
  - `RetireQueuedHistory` and its owner path: finding 4.

## Outside the change, seen in passing

The live `membership.created` path (inbound.go `change()`, the membership branch) calls
`StartFirstRead` without `RetireSpaceHistory`, and the space is then no longer bare, so
`FreezeFrom` never retires it. The same is true at main. In practice it does no harm:
the join's time comes before any live act the identity can receive.

## Appendix: module run at head bec278a4 (scratch export of gchat/adapter only)

- `go vet ./...`: exits 0.
- `go test -count=1 -timeout=10m ./internal/... ./cmd/...`: every internal package
  passes except `internal/app`. That includes ack, catchup, chat, config, events,
  fakes, gcclient, inbound, ledger, markdown, media, neversilent, principal,
  provenance, puller, redact, server, stopwatch, token and wire.
  - `internal/app` hits the 10-minute package timeout. Run with `-timeout=30m` it fails
    4 tests:
    - TestSenderFillCredentialRefusal and TestSenderFillResourceUnauthorized fail every
      time alone (finding 0).
    - TestMissingTokenReplacementResumes and TestReleasedLedgerCursorlessSpacesStartAtLoad
      pass 3 runs out of 3 alone at the head. They fail only under load.
  - `cmd/gc-gchat-adapter`: TestRunScript and TestRunScriptMissingEnv fail only because
    my export lacks `gchat/commands/runtime.sh`. This is a property of my scratch copy.
- `test/e2e` and `test/contract`: they fail on the missing `gchat/commands/*.sh` in
  my scratch copy, plus a 3,000-message drain that hit its time budget under load. I
  did not chase these further, because none of them touches the changed code.


## Delta review of e756360d

Delta: `git diff bec278a40f2dae82d475a976ba27dfc4fdea0f2e e756360dc1ae5af1e90d6bc0f0e876b7bfa4c695 -- gchat`.
Same rules as above. The worktree was only read. The probes ran in scratch exports
under <reviewer-scratch>/:
- `fix/` (e756360d with my probe files);
- `fixclean/` (e756360d as committed);
- `fixbase/` (bec278a4's history.go and raise.go as an overlay);
- `mutfix/` (mutants of the delta).

### Verdict: CLEAN

No CRITICAL or MAJOR finding. Round findings 0, 3 and 5 are closed. Round finding 1 is
closed for the case it described: the act that carries the turn on is still waiting
("intent") when the mail returns. A narrower case stays open: delta finding D-1 (MINOR).

Runs at e756360d (fixclean):
- `go vet ./internal/...` passes.
- `go test -count=1 -timeout=10m` passes for internal/inbound (215.7 s),
  internal/catchup (154.7 s) and internal/ledger (3.4 s).
- `TestSenderFillCredentialRefusal` and `TestSenderFillResourceUnauthorized` pass.
- I did not rerun the whole internal/app package; the coordinator's module run covers
  it.

### What the delta's tests prove (c)

- **TestHistoryBoundDuringAWaitingMail** (coalesce_refused_bound_test.go:610):
  - SHOWN red on bec278a4's code (the fixbase overlay) and green at e756360d.
  - Mutant f02 (raise.go without `carriedOn`) is caught by it alone.
  - It proves that the carrier gets the mark when it is still in intent when the mail
    returns. Its two checks together (carrier marked, and exactly one waiting mail)
    rule out the mark coming from a second mail.
  - It does not cover a carrier that is pending or unresolved by then (D-1), and none
    of carriedOn's guards is tested (D-5).
- **frozen_turn_never_posted** (:398):
  - Mutant f01 (`rewritable` without `Attempts == 0`, which was round mutant m18) is now
    caught, by this row alone.
  - It builds its state from a refused turn by clearing Attempts, Reason, Cause,
    NextAttempt and Posted. A real turn waiting behind an earlier message would carry
    Cause `behind_earlier`, but `rewritable` ignores Cause.
  - It proves what it says: such a turn is looked into, the act before the bound is
    retired, and the kept act is posted once under the same delivery.

### The app test (b)

The comparison of `HistoryAt` is now ordering-only: `got >= want`, with
`want == c.ActTime()`. Then the field is copied across before `DeepEqual`. For a
reaction this is the most the test can check, because the live publish time comes from
the fake Pub/Sub. It hides no present difference: at bec278a4 the message rows passed
with exact equality. It does loosen the message rows, as D-4 shows.

### The README (d)

Accurate. `ActTime` falls back to the event time for both `message.created` and
`message.updated`. For such an edit, the queue's events listing adds a separate
history-skip record (its key is `name#history#message.updated#<time>`) and does not
touch the kept member, so the act is posted as the paragraph says. Reactions and
deletions have no resource time, so the two readings cannot disagree for them.

### carriedOn and the mark (a)

**Can it mark a delivery the mail was not for?** No (READ). A candidate must:
- be a member of the mailed turn;
- now hold a turn (`len(Members) > 0`);
- carry the mailed life's Created.

Only keepCurrent, or a later refreshMerged of that same delivery, makes such a record:
- members are `committed`;
- the flush merges only held acts;
- `RetireQueuedHistory`'s owner path releases members without `Members`, and it runs
  only at load.

A bound and then a refresh, both during the flight, are followed correctly. Mutant f05
(no `Members` guard) behaves the same in practice.

**A replay during the flight:** the existing `Created` check in raise.go skips a new
life. SHOWN by probe `TestZZDeltaNewLifeDuringTheMail`: a carrier given a fresh Created
during the flight gets no mark. Real replays (`resolve --replay`) reach only unresolved
records, never a carrier in intent.

### Findings

**D-1. MINOR, NEW (vs main; what is left of round finding 1), Q2, SHOWN: a carrier that is pending when the mail returns is skipped and mailed again**

Files: history.go:346 (`d.Status == "intent"`), raise.go:86.

In the app, the poll worker's `Pass` (workers.go:143) and the raise ticker's
`RaiseDue` (workers.go:154) run on separate goroutines, so a Pass can POST the carrier
while a waiting mail is in flight. Sequence (probe
`TestZZDeltaCarrierPendingDuringTheMail`, fix/.../zz_r3_delta_probe_test.go):
1. A refused turn, message_then_edit layout.
2. The waiting mail for m002 goes out.
3. Inside that mail call, the bound moves the delivery to m007.
4. Still inside it, a Pass POSTs m007's turn and gc answers `pending` with a receipt.
5. The mail returns. `carriedOn` skips m007 (pending, not intent), so the mark lands
   only on the retired m002.
6. After StuckAfter since the POST, m007 is mailed a second time.

Result: `waiting mails for the one delivery = 2, want 1: [m002 m007]`. With mutant f04
(the `intent` guard removed), the same probe gets 1 mail and every TestHistoryBound*
passes.

A carrier that ends unresolved in the same window gets its end mail in the first-mail
wording instead of the follow-up one. The mail count is unchanged.

Fix sketch: accept a carrier in any status that has the same Created and a non-empty
`Members`. Also mark `l.Unresolved[d.ID]` when the carrier is unresolved, as the loop
already does for `c.ID`.

**D-2. NOTE, PRESENT AT BASE, elsewhere (refreshMerged), SHOWN: a refresh during the mail flight is not followed**

`carriedOn` follows a delivery only when the old owner is now a history retirement. If
a withdrawal moves the delivery while the mail is in flight, the old owner is
`unresolved` (withdrawn) and the new carrier stays unmarked. Probe
`TestZZDeltaRefreshDuringTheMail`, three_messages layout: m004 is deleted inside the
mail call, and the result is 2 waiting mails [m004, m003]. This is round finding 2, the
same at base. Mutant f03 (no retired-owner check) would also cover this case and breaks
no test; whether to do that is the mayor's call.

**D-3. NOTE, NEW, Q2, READ: an owner retired under a new key is not followed**

`carriedOn` first reads `l.Changes[c.ID]`. A dropped owner that is not a creation is
retired under a new history key (history.go:233), so that read finds nothing and
`carriedOn` returns nil. In practice the dropped owner is a creation: the owner is the
latest creation by Chat time, and a non-creation owner is dropped only together with
every other act. The exception is an urgent edit that mentions the identity, which
becomes the flush's anchor, combined with a late event that puts a held act after it
in Chat time. A narrow edge.

**D-4. NOTE, NEW, test, SHOWN: the app test no longer pins the saved time for messages**

For the message rows, CreateTime is exact (`historyMessage`), and bec278a4's
`DeepEqual` pinned `HistoryAt`. At e756360d, mutant f06 (record() saves `PublishTime`
instead of `ActTime()`) passes both app tests. It is caught by 7 inbound
TestHistoryBound* failures, so no suite as a whole loses the check. Tightening is
simple: require equality when `c.Message != nil`.

**D-5. NOTE, NEW, test, SHOWN: carriedOn's guards are untested**

Mutants f03 (no retired-owner check), f04 (no `intent` check) and f05 (no `Members`
check) all pass the new tests:
- f04's guard is the cause of D-1;
- f03 would widen the fix to D-2;
- f05 is equivalent in practice.

### Status of the round's findings at e756360d

| finding | status |
| --- | --- |
| 0 (app tests red) | Closed. Both pass, and they also pass on bec278a4's code with only this test file. |
| 1 (second mail when the bound lands during a mail) | Closed for a carrier still in intent. Open for a pending carrier (D-1). |
| 2 (refreshMerged drops the mark) | Unchanged, PRESENT AT BASE (D-2). |
| 3 (no never-POSTed row) | Closed (f01 caught). |
| 4 (queue reading never changes an outcome) | Unchanged, NOTE. |
| 5 (README residual names only messages) | Closed. |
| 6 (evidence folder stale) | Unchanged: the delta does not touch assets/pr-evidence/gp-e5w3/. |
| 7 (key change when the owner leaves) | Unchanged, NOTE. |
