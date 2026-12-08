# gchat/adapter module, before and after

Each run below is one full run of the adapter module from the directory that holds its `go.mod`, through the verify skill's function, in a clean clone:

```sh
verify -C gchat/adapter go test -count=1 -json -timeout=30m ./...
```

Counts are test events from `go test -json`, subtests included.

| Commit | Passed | Failed | Skipped |
|---|---|---|---|
| base `0f5ec0a7` | 50798 | 3 | 2 |
| `8f50505e` (first change, before the review fixes) | 50815 | 5 | 2 |
| head `b9c9f622` | 50824 | 1 | 2 |

Head has 24 more tests than base. They are exactly the new ones:

| Package | Tests |
|---|---|
| events | 16: `TestSavedSubscriptionLookup` (4 cases), `TestUnreadableOperationIsDropped` (6 cases), `TestRenewalRefusedWithA403AsksTheList` (2 cases), `TestDroppedCreateHoldsBeforeCreatingAgain` |
| token | 4: `TestRefusalKeepsGoogleErrorSubtype` (3 cases) |
| app | 4: `TestGoneSubscriptionIsMadeAgainWithoutAnIAMNotice`, `TestRefusedListKeepsTheIAMText`, `TestCredentialsMailOncePerOutage`, `TestRestartInAChatRefusalOutageKeepsItsKey` |

The two skips are the same at base and head: `contract TestRealGCContract` and `contract TestRealGCReplyReminder`, which need a real gc. The verify function clears `GC_BIN`.

## Failures, and the same tests run alone

### Base `0f5ec0a7`

- `app TestFirstStartCountsAndToldRetiredDeliveries/restore-cursor`
- `app TestFirstStartCountsAndToldRetiredDeliveries`
- `app TestStateHandlerRefusesLostLockBeforeRecovery`

Alone at base, `TestStateHandlerRefusesLostLockBeforeRecovery` passed 20 of 20 (`-count=20`), and `TestFirstStartCountsAndToldRetiredDeliveries` passed 3 of 3. These failures are load timing.

### `8f50505e`

- `app TestDefaultNoticeUsesConfiguredAgentAndDedup`: a real failure from the change. The test pinned the old fixed key `...:credentials`. The key now names the outage, and the test is updated in `b9c9f622`.
- `app TestStateHandlerRefusesLostLockBeforeRecovery`: a real failure from the change. It failed 20 of 20 alone, because health showed `needs-sign-in` before the outage's start was saved. In `b9c9f622` the save comes first, and the test passed 20 of 20 alone. Its red is in `red-review-fixes.txt`.
- `app TestObservedIdentityReplacesContradictedLedgerIdentity` and `app TestStartupCleanupDoesNotWaitForRemoteServices/gc`: load timing. Both passed 3 of 3 alone at `b9c9f622`.

### Head `b9c9f622`

- `app TestRevokedTokenReplacementResumes`: under load it was still initializing when its 5-second wait for `ready` ended. Alone it passed 10 of 10 at head and 10 of 10 at base, about 3 seconds per run.

An earlier run at base, without the verify function, had different failures: `contract TestRealGCContract` and `puller TestRunQuarantineRecoversDuringRun` (3 cases). Under verify the contract test is skipped, and the puller test passed at base and at head. The verify run is the result of record.

## Vet

`verify -C gchat/adapter go vet ./...` exited 0 with no output before the code commits `8f50505e`, `75bd7aea` and `b9c9f622`. The seam commit `6f88b4ed` had a plain `go vet ./...` (exit 0) and no verify. `gofmt -l` printed nothing at head.
