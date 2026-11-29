# gchat/adapter module: vet and the whole suite

Both ran from the repository root through the verify skill's `verify` function (origin/main's `.claude/skills/verify/SKILL.md`), on the lane's working tree just before the code commit `b63f36e3`. `inbound.go` and `own_thread_test.go` had the same blob hashes as in that commit (`2d0327cb` and `fccd690c`), and `SKILL.md` the same bytes, all checked before the commit. The README and changelog lines do not enter the Go build.

```
$ verify -C gchat/adapter go vet ./...
vet exit=0

$ verify -C gchat/adapter go test -count=1 -json -timeout=30m ./...
exit=1
```

start: 2026-11-29T02:30:36Z  20:30  up 19 days,  7:53, 5 users, load averages: 12.29 12.35 12.90; end: 2026-11-29T02:46:00Z  20:46  up 19 days,  8:09, 5 users, load averages: 27.11 32.25 24.65

| Result | Top-level tests | Subtests | Packages |
| --- | --- | --- | --- |
| pass | 991 | 49537 | 23 |
| skip | 2 | 0 | 1 |
| fail | 2 | 1 | 2 |

The two failures are in packages where the change edits no file, and both are waits that ran out at a load average near 30:

- `internal/server` `TestUndeliveredCommandNeverRetriesAutomatically/gc-refused` (4.1 s, `server_test.go:1618`)
- `internal/app` `TestNothingAsksForTheWriteScopeAtStart` (`join_test.go:27`, `health did not become ready in 5s`)

Each passes three times alone, at the head and at main, at the same load (`load-failures-alone.txt`). Every other test passed.

## Earlier full runs

- Before Codex round 1, at the code commit `657db044`, the same commands exited 0: 993 top-level tests passed and 2 skipped, 49535 subtests passed.
- A first run, before the self-review's fixes, had one failure among 995 top-level tests: `TestForcedOfflineResetAfterLockLossSurvivesServiceExit` in `cmd/gc-gchat-adapter` (`state_lock_test.go:212: service did not start`, after a 4.4 s wait, at a load average near 25). It passed in both later runs.

## The same suite at the commit itself

The same test command ran again with `b63f36e3` checked out and no tracked file changed.

```
$ verify -C gchat/adapter go test -count=1 -json -timeout=30m ./...
exit=1
```

start: 2026-11-29T02:48:44Z  20:48  up 19 days,  8:11, 5 users, load averages: 25.10 29.88 25.03; end: 2026-11-29T03:01:34Z  21:01  up 19 days,  8:24, 5 users, load averages: 10.94 14.16 18.32

| Result | Top-level tests | Subtests | Packages |
| --- | --- | --- | --- |
| pass | 990 | 49535 | 22 |
| skip | 2 | 0 | 1 |
| fail | 3 | 3 | 3 |

This run had three failures, none of them in the run above, again in packages where the change edits no file and again waits that ran out at a load average near 30:

- `internal/ack` `TestAcknowledgementDeliveryDoesNotWait` (`service_test.go:70`)
- `internal/server` `TestExpiredDirectCommandFailureSurvivesRestart` (`unbound` and `no-session`, `server_test.go:1927`)
- `test/e2e` `TestEndToEnd/subscription_renewed_before_expiry` (`e2e_test.go:781`, `condition did not become true within 5s`; the whole end-to-end test took 758 s in that run)

Each passes three times alone, at the head and at main (`load-failures-alone-2.txt`). Every other test passed.
