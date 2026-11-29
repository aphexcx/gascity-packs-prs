# gchat/adapter module: vet and the whole suite

Every run used the repository root and the verify skill's `verify` function (origin/main's `.claude/skills/verify/SKILL.md`).

## At the head

The head is `32d1df44`, with the code at `b63f36e3`. No tracked file was changed.

```
$ verify -C gchat/adapter go vet ./...
vet exit=0

$ verify -C gchat/adapter go test -count=1 -json -timeout=30m ./...
exit=0
```

start: 2026-11-29T03:05:30Z  21:05  up 19 days,  8:28, 5 users, load averages: 14.18 13.91 17.17; end: 2026-11-29T03:18:45Z  21:18  up 19 days,  8:41, 5 users, load averages: 25.69 18.39 16.90

| Result | Top-level tests | Subtests | Packages |
| --- | --- | --- | --- |
| pass | 993 | 49538 | 25 |
| skip | 2 | 0 | 1 |
| fail | 0 | 0 | 0 |

vet ran on the working tree just before the code commit `b63f36e3`. `inbound.go` and `own_thread_test.go` had the same blob hashes as in that commit (`2d0327cb` and `fccd690c`), and `SKILL.md` the same bytes.

## The same code at a higher load

Two earlier runs of the same code began at load averages of 12 and 25, which rose to about 30 during the runs. They failed different waits in packages where the change edits no file. Every other test passed in both.

- On the working tree just before the commit, 2 tests failed: `internal/server` `TestUndeliveredCommandNeverRetriesAutomatically/gc-refused` (`server_test.go:1618`) and `internal/app` `TestNothingAsksForTheWriteScopeAtStart` (`join_test.go:27`, `health did not become ready in 5s`). Each passes three times alone at the head and at main (`load-failures-alone.txt`).
- At `b63f36e3` itself, 3 tests failed: `internal/ack` `TestAcknowledgementDeliveryDoesNotWait` (`service_test.go:70`), `internal/server` `TestExpiredDirectCommandFailureSurvivesRestart` (`server_test.go:1927`) and `test/e2e` `TestEndToEnd/subscription_renewed_before_expiry` (`e2e_test.go:781`). The whole end-to-end test took 758 s in that run. Each passes three times alone at the head and at main (`load-failures-alone-2.txt`).

## Earlier code

- Before Codex round 1, at the code commit `657db044`: exit 0, 993 top-level tests passed, 2 skipped, 49535 subtests passed.
- A first run, before the self-review's fixes: one failure among 995 top-level tests, `cmd/gc-gchat-adapter` `TestForcedOfflineResetAfterLockLossSurvivesServiceExit` (`state_lock_test.go:212: service did not start`, at a load average near 25). It passed in every later run.
