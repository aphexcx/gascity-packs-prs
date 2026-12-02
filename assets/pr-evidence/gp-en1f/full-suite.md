# The gchat/adapter module, whole

Command of record (the verify skill): `verify -C gchat/adapter go test -count=1 -json -timeout=30m ./...`, with `verify -C gchat/adapter go vet ./...` before it. The verify function clears GC_BIN, so the two tests that need a real gc (test/contract TestRealGCContract and TestRealGCReplyReminder) skip.

| Run | Exit | Top-level tests | Subtests | Packages |
| --- | --- | --- | --- | --- |
| d478877fa924d2d07427da928eb08e5980abf046 (implementation) | 1 | 1056 pass, 2 skip, 1 fail | 49730 pass, 1 fail | 25 pass, 3 no tests, 1 fail |
| ffa5f5b3c3ae9691cd12b8dd404a9eb85d62bd5c (code head) | 1 | 1056 pass, 2 skip, 1 fail | 49732 pass, 0 fail | 25 pass, 3 no tests, 1 fail |

vet: exit 0 at both. The machine's load average was between 12 and 21 during both runs.

## The one failure in each run

Each run failed a different test in internal/app, a package this change edits no file in. Each is a timed wait:

- d478877f: `TestDeliveryWakeSlow/mail_timeout` (`delivery_wake_test.go:104`, a 2-second mail timeout inside a 12-second budget).
- ffa5f5b3: `TestRevokedTokenReplacementResumes` (`app_test.go:348`: "health did not become ready in 5s: {State:catching-up Reason:recovering retained history}").

Run alone, each passes at the head of its run and at START. internal/app is the same at d478877f and ffa5f5b3:

| Test | Alone at the head of its run | Alone at START f45e6e56 |
| --- | --- | --- |
| TestDeliveryWakeSlow | 3 of 3 pass at d478877f (5.27s, 5.17s, 5.16s) | 2 of 2 pass |
| TestRevokedTokenReplacementResumes | 3 of 3 pass at ffa5f5b3 (3.49s, 3.48s, 3.37s) | 2 of 2 pass |

## internal/app alone, whole, at the head

`verify -C gchat/adapter go test -count=1 -json -timeout=30m ./internal/app` at ffa5f5b3: exit 0. All 108 top-level tests and 204 subtests pass, in 600.3 seconds. This includes both tests above.
