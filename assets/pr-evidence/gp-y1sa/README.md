# gp-y1sa evidence

During a live-delivery outage, the slack-full adapter's liveness probe read only the newest page of channel history for thread parents, so a reply under an older parent was never read and nothing said so. This change makes the adapter remember the threads a session took part in, each with a cursor. A probe that covers a gap reads them whatever the parent's age, at most 20 a probe, and one alert per probe names what is still left unread.

The code and tests are at `77c19664f8bb703533345bebe47c17acb1dea126`, on main `5f8ec24ac8cd2addc0924dd59d1ac5db98b0be68`. Every command ran in a clean clone of the branch through the verify skill's `verify` function, with GNU Bash 5.3, Go 1.27.3, Python 3.12 and Node 24. `<scratch>` stands for the lane's scratch folder outside the repository, `<tmp>` for a temporary directory.

| File | What it shows |
| --- | --- |
| red.txt | The 15 new tests at main's code, through an overlay that puts back main's `inbound_liveness.go` and `main.go` and removes `inbound_liveness_remembered.go`, so the new test files are the only difference from main. They compile there. 14 tests fail; the 15th is the "and not otherwise" guard (below). The alarm in the file carries main's words, not the new sentence: the overlay applied. |
| green.txt | The same 15 tests at the head: 15 of 15 pass. |
| vet.txt | `go vet ./...` on the adapter module at the head: exit 0. |
| module.md | The whole adapter module. At the head: 1731 top-level tests pass, 2 skip, 12020 subtests pass. Main has 1716, so the head adds the 15 new tests. Under the race detector, the first head run failed one test, `TestArrivalCoversLegacyThreadRoutes/sticky`. The report was a data race between that test's cleanup restoring the stubbed Slack address (`thread_context_test.go:40`) and a reaction goroutine of `processSlackEvent` (`main.go:5176`); neither line is in this change. The race run at main and a second race run at the head pass whole, with no race report. |
| race-alone.txt | That test, 30 runs under the race detector at main and at the head: 0 failures and 0 race reports at each. |
| mutants.txt | 23 mutants of one rule each, in a separate clone of the head; the 15 new tests by name. 21 are killed. Two survive, and no test covers either path: M19 (a reply the backfill replays no longer remembers its thread; a live reply, a `/publish` post and the seed still do) and M21 (a failed remembered-path read goes to the pending set instead of staying owed on its entry; it is still read every probe). |
| python.txt | The fourteen CI Python directories at the head: 3212 passed, 132 skipped, 11048 subtests passed, exit 0. |
| reachable.txt | The Reachable Node suite with the archive-replay case left out by name, as the skill says: 218 pass, 0 fail, 1 skipped. |

## The tests, red at main and green at the head

Each test commit holds tests alone. Five commits, `c4a75b74`, `cf4ae745`, `997cf7bd`, `9de83ac3` and `ce2e4928`, then the fix `77c19664`.

| Test | At main | At the head |
| --- | --- | --- |
| TestRememberedThreadReplyUnderAnOldParentIsDeliveredOnceAfterAnOutage | FAIL: the reply under the three-day-old parent was delivered 0 times | PASS |
| TestRememberedThreadReplyIsNotDeliveredAgainWhenItsLiveEventArrives | FAIL: delivered 0 times by the probe | PASS |
| TestRememberedThreadReadsPerProbeAreBoundedAcrossChannels | FAIL: 0 probes read a remembered thread | PASS |
| TestRememberedThreadsAreReadOnlyByAProbeThatCoversAGap | FAIL: the reconnect probe made no replies call | PASS |
| TestRememberedThreadNoticeNamesRepliesTheWindowLeftUnread | FAIL: the reply above the floor was delivered 0 times | PASS |
| TestRememberedThreadNoticeNamesAnOwedThreadTheCapForgets/owed | FAIL: no notice | PASS |
| TestRememberedThreadNoticeNamesAnOwedThreadTheCapForgets/not_owed | PASS (guard) | PASS |
| TestRememberedThreadNoticeFiresWhenTheBoundLeavesRepliesToTheWindow/five_minute_window | FAIL: 0 reading probes | PASS |
| TestRememberedThreadNoticeFiresWhenTheBoundLeavesRepliesToTheWindow/one_hour_window | FAIL: the late answers delivered 0 times | PASS |
| TestRememberedThreadNoNoticeWhenEverythingWasRead | PASS (guard) | PASS |
| TestStallNoticesNameTheRepliesTheProbeCannotRecover/alarm_and_recovery | FAIL: the alarm lacks "threads no session took part in" | PASS |
| TestStallNoticesNameTheRepliesTheProbeCannotRecover/no_stall | PASS (guard) | PASS |
| TestRememberedPendingThreadIsHandedOverNotRetiredAtTheScanWindow | FAIL: the reply delivered 0 times after the hand-over | PASS |
| TestRememberedThreadsSurviveARestart | FAIL: delivered 0 times after the restart | PASS |
| TestRememberedThreadsAreReadOnceMoreWhenLiveDeliveryReturns | FAIL: delivered 0 times | PASS |
| TestPublishedThreadIsRememberedForTheNextOutage | FAIL: delivered 0 times | PASS |
| TestOwnThreadRegistrySeedsTheRememberedThreadsAtStart | FAIL: delivered 0 times after the first outage | PASS |
| TestASocketReconnectOwesEveryRememberedThreadARead | FAIL: the reconnect probe made 0 replies calls, want 20 | PASS |

The three guards pass at main by their nature, because main never reads a remembered thread and never posts the notice. Each is the "and not otherwise" half of a test whose other half fails at main. Each bites at the head: M23 (the notice posted with nothing left unread) fails `TestRememberedThreadNoNoticeWhenEverythingWasRead` and the `not_owed` row, and M15 and M16 are caught by `alarm_and_recovery`, the half `no_stall` guards.

## Slack calls per probe, counted

The fake fetcher records every call. The tests count the replies calls beyond the listing's:

- 45 owed threads in two channels: 20, 20 and 20 a probe, never the same thread twice in a probe, the first two reading probes disjoint (least recently read first).
- 25 owed threads after a socket reconnect: 20, then 5.
- A quiet watchdog probe (nothing missed, no alarm): 0. A socket reconnect with one thread under an old parent and one whose parent is on the page with nothing new: 1. The probes after it, with nothing owed: 0.

From the code, no history page is added: a probe reads `conversations.history` as at main. While threads are owed after a reconnect, the retry probe that reads them also reads one history page per watched channel, as any retry probe does.

The cost of a healthy day: one city's adapter log over 30 days counted 3 to 7 socket reconnects a day (typically 5) and about 0.5 starts a day; the 107 to 504 quiet watchdog probes a day read no remembered thread. That is at most about 550 replies calls a day at 100 remembered threads and 2,750 at 500. Each round of reads takes ceil(N/20) probes, 2 to 2.5 minutes apart: 10 to 12.5 minutes after each reconnect at 100 threads, and 50 to 62.5 minutes at 500. That puts the 20 reads a probe to use for about 55 to 70 minutes a day at 100 threads and about 4.6 to 5.7 hours at 500.

## Not run here, because

- `TestRegistration*` and `TestOffParity*` in the adapter module: the house evidence (gp-me0t) marks them as tests near real services (main against the real Slack address; the production local sender). CI runs the complete module.
