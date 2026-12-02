# The slack-full adapter module

Every run skips `TestRegistration*` and `TestOffParity*` by name (tests near real services; CI runs them). Counts are from `go test -json`: top-level tests, then subtests.

## At the head

`head: 77c19664f8bb703533345bebe47c17acb1dea126; main: 5f8ec24ac8cd2addc0924dd59d1ac5db98b0be68`

`$ verify -C slack-full/adapter go test -count=1 -json -skip ^(TestRegistration|TestOffParity) ./...`

- top-level: 1731 pass, 0 fail, 2 skip
- subtests: 12020 pass, 0 fail
- data race reports: 0
- package: pass; exit: 0

## At the head, race detector, first run

`head: 77c19664f8bb703533345bebe47c17acb1dea126; main: 5f8ec24ac8cd2addc0924dd59d1ac5db98b0be68`

`$ verify -C slack-full/adapter go test -race -count=1 -json -skip ^(TestRegistration|TestOffParity) ./...`

- top-level: 1730 pass, 1 fail, 2 skip
- subtests: 12019 pass, 1 fail
- data race reports: 1
- package: fail; exit: 1
- failed: `TestArrivalCoversLegacyThreadRoutes/sticky`, `TestArrivalCoversLegacyThreadRoutes`

## At main, race detector

`main at 5f8ec24ac8cd2addc0924dd59d1ac5db98b0be68; start 2026-12-02T15:43:02Z; uptime 19.06 17.06 14.41`

- top-level: 1716 pass, 0 fail, 2 skip
- subtests: 12014 pass, 0 fail
- data race reports: 0
- package: pass; exit: 0

## At the head, race detector, second run

`head at 77c19664f8bb703533345bebe47c17acb1dea126; start 2026-12-02T15:50:12Z; uptime 8.47 11.37 12.59`

- top-level: 1731 pass, 0 fail, 2 skip
- subtests: 12020 pass, 0 fail
- data race reports: 0
- package: pass; exit: 0
