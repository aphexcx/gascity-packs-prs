# gp-e5w3 round 5 module runs

The commands of record are the verify skill's commands for gchat/adapter, from `.claude/skills/verify/SKILL.md` on main. They ran through its `verify` function under GNU Bash 5.3, with Go 1.27.3 on darwin/arm64. Counts are the terminal events of the `go test -json` stream.

The head is `7984024b9d404a76d8b8d99e4f5c7ce602f0df6e`, the last code commit. The base is main `926f17912914d9470b4ef477cc65e9fb70792b56`: the round 1 to 4 base run, which ran main's module exactly (see ../module.md). Main has not moved since.

| Tree | Command | Started (UTC), load | Exit | Packages | Top-level tests | Subtests |
| --- | --- | --- | ---: | --- | --- | --- |
| head 7984024b | `verify -C gchat/adapter go vet ./...` | 18:37:58Z, 8.97 | 0 | | | |
| head 7984024b | `verify -C gchat/adapter go test -count=1 -json -timeout=30m ./...` | 18:37:58Z, 8.97 (10.73 at the end) | 1 | 23 pass, 2 fail, 1 skip | 985 pass, 6 fail, 2 skip | 49518 pass, 17 fail |
| base 926f1791 | the same, as main | 13:30:54Z, 8.46 | 1 | 24 pass, 1 fail, 1 skip | 984 pass, 2 fail, 2 skip | 49505 pass, 1 fail |

The head's six failing tests are all deadlines under load. None reaches the retirement or the mail mark. 7984024b-failures-alone.txt has each run alone, three times at the head and three at the base (load 8 to 14):
- **internal/inbound, TestLookupHoldCarriesCredentialKind** (15 subtests). It reported `space lookup failed: transient` against a 100 ms context. Alone it failed once in three at the head and once in three at the base. Five more runs: 2 fail at the head, none at the base. Twenty in one process: 20 pass at the head, 18 at the base.
- **internal/inbound, TestLookupHoldPreservesTokenError** (2 subtests): the same message. Passes 3 of 3 alone at the head and at the base.
- **internal/inbound, TestCancellationDuringPOSTAndWaitingPoll.** `Handle did not cancel promptly`. Passes 3 of 3 at the head; 2 of 3 at the base.
- **internal/inbound, TestNineArrivalsDeliverWhileJevIsHeld.** `maximum choices=3` (want 4). Passes 3 of 3 at the head and at the base.
- **internal/app, TestMissingTokenReplacementResumes.** `health did not become ready in 5s`. Passes 3 of 3 at the head; 2 of 3 at the base.
- **internal/app, TestFirstStartHistoryIsReadableAndNeverATurn.** A client timeout. Passes 3 of 3 at the head and at the base.

The base's two failures are internal/app timing waits too. Each passes alone (../base-failures-alone.txt).

**Counts before and after.** Every test the base ran is in the head's run, under the same package and name, so none is removed. The head adds 34:
- TestHistoryBoundAcrossARefusedMergedTurn and its 26 rows;
- TestHistoryBoundDuringAWaitingMail and its 3 rows;
- TestHistoryBoundStopsAPassThatReadTheTurnBefore and TestHistoryBoundKeepsTheTurnsWaitingMail;
- catchup's TestFirstReadBoundBetweenTheActsOfARefusedTurn.

So:
- Top-level tests: 988 at the base and 993 at the head, with 2 skipped at each (TestRealGCContract and TestRealGCReplyReminder in test/contract).
- Subtests: 49506 at the base and 49535 at the head.

**The run at e756360d**, before the delta review's fix, started 18:06:47Z at load 9.84 and exited 1:
- packages: 23 pass, 2 fail, 1 skip;
- top-level tests: 989 pass, 2 fail, 2 skip;
- subtests: 49532 pass, 0 fail.

Its two failures were TestNineArrivalsDeliverWhileJevIsHeld and TestSettingsReloadUpdatesWakePolicy. Each passes alone, three times at that head and three at the base (e756360d-failures-alone.txt).

**The earlier run at bec278a4**, the round 5 code before the review fixes, started 17:26:10Z at load 11.13 and exited 1:
- packages: 24 pass, 1 fail, 1 skip;
- top-level tests: 986 pass, 4 fail, 2 skip;
- subtests: 49525 pass, 6 fail.

Its failures:
- **Two timing waits in internal/app.** TestLegacyIdentityDiscoveryKeepsPublishingAvailable (a client timeout) and TestNeverSilentGateLockLoss/no-credentials/replaced (a 3 s health wait). Each passes alone, three times at that head and three at the base (bec278a4-failures-alone.txt).
- **TestSenderFillCredentialRefusal and TestSenderFillResourceUnauthorized.** These were caused by the change. They fail every run at bec278a4 and pass at main. They compare a live record with a no-fill replay field by field, and `history_at` differs: a reaction with no event time is judged by its publish time, which the fake Pub/Sub gives the live delivery after the replay builds its change. e756360d orders that field as the test orders the other clock fields. Both pass at e756360d, in the run above.
