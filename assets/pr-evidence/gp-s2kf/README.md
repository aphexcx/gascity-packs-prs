# Inbound lag verification

Base `0df6f76a`. The tests landed first in `4d825f9f`, followed by
the gateway in `0d57d083`. All message, clock and Graph inputs were
local fixtures. No live requests or deployment were involved.

## Red and green runs

From `whatsapp/gateway` on Node v24.21.0 (`pnpm exec node --version`),
`pnpm test --reporter=verbose` ran the same seven new cases on each side.
With the original implementation, 351 passed and seven failed. With the
change, all 358 passed. Each row below is one test in `test/late.test.ts`.

| Case | Before | After |
| --- | --- | --- |
| reports only numbers and the original health fields for the last receipt hour | Missing fields | Pass |
| keeps the original send and receipt seconds for both inbound insert sites | No sent_at column | Pass |
| ack clears the body and identity while preserving both clocks | No sent_at column | Pass |
| counts the first receipt once across retries before and after ack | No sent_at column | Pass |
| separates missing and future stamps from skew and late arrivals | Missing fields | Pass |
| restricts per-city counts to admins and distinguishes newest from worst | Missing fields | Pass |
| ignores status receipts even when their timestamps are old | Missing fields | Pass |

The existing exact health key check also failed as expected when updated
before implementation. The isolated `node_modules/.bin/vitest run test`
runs went from 351 passing on the original tree to 350 passing and eight
failing with the updated tests, then 358 passing. The first implementation
run passed 357 cases and exposed the old five-migration name list.
Appending the sixth filename preserved that exact list check.

## Health example

The first case uses an invented clock. Five deliveries remain pending.
One expired receipt, one delay exactly at the threshold and one missing
timestamp leave just one late arrival inside the hour.

Before

```json
{"ok":true,"pending_total":5,"last_webhook_at":1808737200}
```

After

```json
{"ok":true,"pending_total":5,"last_webhook_at":1808737200,"late_count":1,"worst_lag_seconds":900,"last_late_at":1808737200,"missing_or_future_count":1}
```

## Migration and threshold

```sql
ALTER TABLE deliveries ADD COLUMN sent_at INTEGER;
```

`LATE_SECONDS` in the gateway defaults to 300. Both reads share that
setting. The available observations included status updates within three
seconds and inbound delays over 6,600 seconds. Five minutes gives the
second-resolution clocks a wide margin without claiming a normal inbound
distribution from so few samples. A phone that was offline can trigger the
same signal. Silence supplies no send and receipt pair.

## Suite results

Node v24.21.0 and Python 3.12.13 ran the local checks.
The gateway commands ran in `whatsapp/gateway`.

| Command | Result |
| --- | --- |
| `pnpm test` | 358 passed in seven files |
| `pnpm typecheck` | Exit 0, no diagnostics |
| `pnpm build` | Exit 0, one dry run, 75.36 KiB before compression |
| `make test PYTEST_DIRS='tests whatsapp/tests'` from the root, isolated as below | Node 219 passed, one skipped. Python 717 passed, 128 skipped and 161 subtests passed |
| Repository verification guide's 16-directory Python run with `-q -p no:cacheprovider` | 3,442 passed, 154 skipped, 11,052 subtests passed, two warnings |
| Guide's separate Reachable run with the archive replay case excluded | 218 passed, one skipped |

The first scoped Make run propagated the directory override to a nested
`make -n` test of the default directories. That assertion failed. For the
rerun, a temporary Make include contained only
`unexport PYTEST_DIRS MAKEFLAGS MAKEOVERRIDES MAKEFILES`. With
`MAKEFILES` pointing at that include and `PYTEST_ADDOPTS=-pno:cacheprovider`,
the parent selected exactly the requested directories and the child read
the defaults. The archive replay case timed out on the first isolated
attempt and passed on the repeat. The combined run above includes it.

The clean-environment scan excluded one approved, unrelated, ignored
test fixture by exact filename. No tracked inputs changed for verification.
The read-only DEEP review found no issues in the gateway delta.

## Published addition

Both contract records received this text unchanged before implementation.

## Late inbound messages

Public `GET /healthz` keeps `ok`, `pending_total` and `last_webhook_at`.
It adds four integers across all hosted boxes. Admin-only
`GET /v1/admin/cities` adds the same four integers to each city's row
for that city alone. Both reads cover first receipts in the preceding
hour, excluding the lower bound and including the current second.

| Field | Meaning |
| --- | --- |
| `late_count` | Number of inbound messages delayed more than 300 seconds by default |
| `worst_lag_seconds` | Longest delay among those late messages, or zero |
| `last_late_at` | Newest late receipt in Unix seconds, or zero |
| `missing_or_future_count` | Messages with no usable send time or a stamp more than five seconds ahead of receipt |

Invite texts (`joined`) and ordinary messages count once each, even after
acknowledgment. Status updates are excluded. No identity or content is
added to either response. The inbox and acknowledgment formats stay the same.
