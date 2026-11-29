# gchat/adapter module: vet and the whole suite

Both ran from the repository root through the verify skill's `verify` function (origin/main's `.claude/skills/verify/SKILL.md`), on the lane's working tree just before the code commit `657db044`. `inbound.go` and `own_thread_test.go` had the same blob hashes as in the commit (`f73bfdf6` and `d963e576`, checked before the commit). The README and changelog lines do not enter the Go build.

```
$ verify -C gchat/adapter go vet ./...
vet exit=0

$ verify -C gchat/adapter go test -count=1 -json -timeout=30m ./...
exit=0
```

start: 2026-11-29T01:57:53Z  19:57  up 19 days,  7:21, 5 users, load averages: 19.07 15.64 18.13; end: 2026-11-29T02:11:20Z  20:11  up 19 days,  7:34, 5 users, load averages: 7.78 13.59 16.58

| Result | Top-level tests | Subtests | Packages |
| --- | --- | --- | --- |
| pass | 993 | 49535 | 25 |
| skip | 2 | 0 | 1 |
| fail | 0 | 0 | 0 |

## An earlier full run

A first full run, on the tree before the self-review's fixes (the acknowledgement then took the rule in every room), had one failure among 995 top-level tests: `TestForcedOfflineResetAfterLockLossSurvivesServiceExit` in `cmd/gc-gchat-adapter` (`state_lock_test.go:212: service did not start`, after a 4.4 s wait, in the run's first minute at a load average near 25). It passed in the final run above. Every other test passed in that first run (992 top-level tests, 49535 subtests).
