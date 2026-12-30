# gc slack company-redrive

Operator redrive of failed or parked company-room receipt deliveries,
without reposting to Slack. The adapter resets the selected targets and
re-triggers delivery **reusing the same recorded idempotency keys**, so a
redrive is safe with respect to gc's session-message dedup.

Two legs, chosen by the receipt on the adapter side:

- Receipts **with frozen targets** — the selected targets (default: every
  `failed` target; `--target` filters) are reset to `pending`
  (`attempts: 0`, detail `operator_redrive`), the receipt returns to
  `routing`, recovery backoff is cleared, and delivery re-triggers.
- Receipts **with no recorded targets** (a `correlation_recovery_exhausted`
  or parked receipt — this verb is the designated recovery path) — the
  receipt resets to `received`, its reason and recovery fields clear, and
  first-routing re-runs from correlation.

## Usage

```bash
gc slack company-redrive (--receipt <id> | --origin <team>:<channel>:<ts>) \
                         [--target <session>]... [--include-failed]
```

## Flags

- `--receipt <id>` — the receipt to redrive. Mutually exclusive with
  `--origin`.
- `--origin <team>:<channel>:<ts>` — select the receipt by message origin.
- `--target [<city>/]<session>` — restrict to this target session; repeatable.
  It takes the session that is on record, and the one that today's bindings
  give the target. A target that had no session yet also goes by its agent's
  name. Where the name fits targets in two cities, it is refused and nothing is
  reset: put the city before it. Default is every `failed` target.
- `--include-failed` — **required** to touch a target whose detail begins
  `attempts_exhausted` or `unknown`.

## `attempts_exhausted` and `unknown` caveat

Nobody could say how the last post of an `unknown` target ended, and the
earlier posts of an `attempts_exhausted` one may have ended the same way: the
message may already be in the session. gc does not use the idempotency key of a
session message, so it does not hold back a second copy. Look for the message in
the target session's transcript before `--include-failed`.

## Errors

- `400` with `a target would take another one's place` — by today's bindings the
  target would go to a session that has a target of its own on this receipt, or
  two targets would go to one session. Nothing is reset. Leave the target out
  with `--target`, or change the binding.
- `404` — the receipt is terminal and already swept past the 7-day
  retention horizon; there is nothing left to redrive.
- `409` — the receipt's single-flight is held elsewhere (a concurrent
  delivery or redrive); the verb retries a few times, then asks you to
  re-run.

## Connection

In a supervised city the command uses the private Slack service through
`GC_API_SOCKET` or `GC_API_BASE_URL`. Explicit `GC_SERVICE_SOCKET` and
`LISTEN_INTERNAL` overrides take precedence, in that order. Standalone
adapters default to `127.0.0.1:8766`.

Routes to: scripts/slack_company_admin.py company-redrive
