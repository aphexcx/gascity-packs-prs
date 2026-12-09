# gp-jwhv evidence

Base `0f5ec0a7`. Commits:

| Commit | What it holds |
|---|---|
| `a0b97e8b` | the tests and the fake's two knobs |
| `6f88b4ed` | the seam: `Source.Refusal` answers nothing yet |
| `8f50505e` | the change |
| `75bd7aea` | the fixes from an independent read |
| `b9c9f622` | the fix from the full module run |
| `99fa2d20` | round 1's evidence |
| `2c155e43` | round 2 (gp-grf2): the tests and the fake's `CreateName` |
| `70c3eb07` | round 2: the change |

Every run went through the verify skill's function, in clean clones. Local paths are replaced with `<clone>`, `<tmp>` or `<home>`.

## Files

| File | Contents |
|---|---|
| `red-seam-first-tests.txt` | The first tests at the seam `6f88b4ed`. Every new behavior fails. The end-to-end mail test stops where the second outage's mail never comes (line 145): this is the 12/8 silence, reproduced with a stub gc that holds back a send while a live message has the same `--dedup` key. |
| `red-seam-final-tests.txt` | The final tests on the seam's code: the test files from `b9c9f622`, and `credential_outage_test.go` from `8f50505e`, whose newest test needs the new state field. The guard cases pass at base: a live subscription adopted from its Get, a renewal refused while the List still shows it, and a refused List that keeps the IAM text. |
| `red-review-fixes.txt` | The tests from `b9c9f622` on the code of `8f50505e`. They show the three review fixes and the ordering fix failing before them. |
| `module.md` | The whole module before and after, the failures, and alone reruns. |
| `python.txt` | The 14 Python directories CI selects, at `70c3eb07` (round 1's run, at `b9c9f622`, is in this file's history). |
| `reachable.txt` | The Reachable Node suite, at `70c3eb07` (round 1's run is in this file's history). |
| `red-round2.txt` | Round 2's tests on the code before the change: the three rows where the subscription comes back under its old name after the saved expiry fail; the guard rows and the startup app test pass. |
| `green-round2.txt` | The same tests at `70c3eb07`. |
| `mutations-round2.txt` | Each check of round 2 broken alone, and the row that fails for it. |

## Review

An independent read of `8f50505e`, by a fresh subagent given the code and the requirements, found no MAJOR. It found three MINORs, all fixed in `75bd7aea`:

1. A dropped create operation left no hold, so a second Create could follow a second later.
2. A renewal answered 403 at the expiry instant still mailed the IAM text.
3. An Events answer after a restart could end an outage that Chat still refuses.

Of its NITs, one is fixed: a failed recovery save now keeps the outage. Two are noted in the pull request:
- An adopt after a 409 logs the adopt line, not "made again".
- A key holder that keeps refusing and minting again mails once per cycle.

A Codex gate was not run. The ticket asks for none.

## Round 2 (gp-grf2)

The two points left for a ruling were ruled on:

1. A subscription made again under its old name now signals recovery when the saved expiry had passed when the new one began. Built in `70c3eb07`, with its tests in `2c155e43`.
2. One credentials mail per outage cycle stays as built.

At startup the new signal fires during the first reconcile, and the app empties it before its mandatory startup freeze, which already covers the lapse. `TestSameNameMadeAgainAtStartupRecoversTheLapseOnce` shows the lapse read once and each of its messages reaching gc once. With the app's emptying removed, the lapse is read twice (`mutations-round2.txt`, M5).

The module counts before and after are in `module.md`, under Round 2.
