# gchat/adapter module runs

Every run went through the verify skill's function with
`go test -count=1 -json -timeout=30m ./...` in `gchat/adapter`. The
counts are test results, subtests included. The machine was shared with
other sessions, at load averages between 20 and 52 during these runs.

## Runs in the lane

| Tree | Pass | Skip | Fail | The failures |
|---|---|---|---|---|
| the fix on 89f2a24b, before the second tests and the ledger test | 50,861 | 2 | 2 | `internal/app` TestFloorFollowsTheFirstSuccessfulConnection/create: "TempDir RemoveAll cleanup: ... directory not empty" |
| 6608f72f | 50,874 | 2 | 2 | `internal/app` TestMissingTokenReplacementResumes ("health did not become ready in 5s"), TestDeliveryWakeReceiptWhileMailIsHeld ("condition did not become true") |
| e7047ef6 | 50,873 | 2 | 8 | `internal/app` TestMissingTokenReplacementResumes ("health did not become needs-sign-in in 1s"), TestDeliveryWakeApart ("held POST did not start"), TestNoOldActIsEverATurn/message.deleted/batch=false/O (client timeout); `internal/server` TestExpiredDirectCommandFailureSurvivesRestart/no-session ("deadline result: 500"), TestCommandSettlesGCResultAfterRequestCancellation/false ("context deadline exceeded") |

Each failure is a wait that ran out. None of them touches the join, the
peer record or a direct chat.

## The failures alone, at START's code and at the head

START's code is 1a1882ec: the base's code with this branch's first
tests. Alone, `-run` on the named tests:

- TestFloorFollowsTheFirstSuccessfulConnection, `-count=8`: passes 8 of 8 at
  the fix and 8 of 8 at START.
- TestMissingTokenReplacementResumes and TestDeliveryWakeReceiptWhileMailIsHeld:
  - `-count=8`: one failure at the fix, 8 of 8 at START, run once each,
    the fix first.
  - Then 3 of 3 at the fix.
  - Then, interleaved START, fix, START, fix, `-count=4` each: 8 of 8 at
    START and 8 of 8 at the fix. The durations matched: 3.17 to 3.48 s at
    the fix and 3.18 to 3.24 s at START for the first test; 1.43 to 1.65 s
    at both for the second.
- All seven names above, `-count=3`, in `internal/app` and `internal/server`,
  interleaved START, e7047ef6, START, e7047ef6:
  - START: 20 of 21, then 21 of 21. Its one failure was
    TestExpiredDirectCommandFailureSurvivesRestart, as at the head under
    load.
  - e7047ef6: 21 of 21 both times.

These tests are load-sensitive at START as at the head.

## The clean clone at the head

`e7047ef6` in a clean local clone: 50,876 pass, 2 skip and 5 fail:

- `internal/markdown` TestToChatUnclosedOpenersLinearTime/nested_emphasis_and_distinct_backtick_runs_1000000 ("conversion took 786ms; limit 500ms"). This package is not touched by this branch.
- `internal/app` TestRevokedTokenReplacementResumes ("health did not become ready in 5s").
- `internal/app` TestSameNameMadeAgainAtStartupRecoversTheLapseOnce ("health did not become ready in 5s").
- `internal/app` TestShutdownSavesBeforeDrainingStuckPublish ("publish did not start").

The same four names, `-count=3`, interleaved START, head, START, head:

| Tree | First run | Second run |
|---|---|---|
| START | 12 of 12 | 12 of 12 |
| head | 11 of 12 | 12 of 12 |

The head's one failure was TestRevokedTokenReplacementResumes.

TestRevokedTokenReplacementResumes and TestMissingTokenReplacementResumes,
`-count=5`, three interleaved rounds, at load averages of 44 to 78:

| Tree | Result | The failure | TestRevokedTokenReplacementResumes durations |
|---|---|---|---|
| START | 29 of 30 | one TestMissingTokenReplacementResumes | 3.21 to 6.14 s |
| head | 29 of 30 | one TestRevokedTokenReplacementResumes | 3.20 to 7.27 s |
