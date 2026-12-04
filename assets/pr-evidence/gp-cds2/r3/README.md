# gp-cds2 round 3 evidence: the mayor's gate round 1

Round 3 (ticket gp-f4g8) answers the mayor's Codex gate round 1 on the whole change at `a763edeeeb8d0e421118e268bf20b7a7ecbb3e79` (VERDICT: BLOCK). Three findings counted toward the block, and each ends the same way: a wait that never ends, and nobody is told. The ruling ordered one fix round: three orders, the one-line ride-alongs, and the rest parked on one ticket. After the round's first push (`727a9917`), the mayor's ruling on R3's shape came in: keep the shape, widen the sweep's net to any unrouted bead whatever its assignee, and retry the no-route mail. Two more commits build it (tests first), and the last evidence commit updates this folder.

- START: `a763edeeeb8d0e421118e268bf20b7a7ecbb3e79` (round 2's head). main is still `0b1af736090a408d0070f61c6df481f09eaee68f`, the merge base.
- Every red ran the new tests on START's code. Each test commit changes test files only: neither `git diff a763edee e49697bd` nor `git diff 727a9917 a685c308` touches a file under `gascity/assets`, `gascity/orders`, `gascity/template-fragments` or `gascity/README.md`. The ruling's tests were also run on START's tree by putting the two changed test files on it, in a clone of their own.
- Every run is in a fresh local clone, never the lane, with Python 3.12, pytest, PyYAML and jsonschema. The suites run through the repository's `verify` function. The opt-in sets (the real gc, `GC_TEST_BIN`; a real Beads store, `GC_TEST_BEADS_BIN`) run under `env -i` with fixture identities only (`GC_AGENT=fixture/worker` and the like), so no value of the session that ran them reaches a test.
- Paths in the transcripts are replaced: `<scratch>` for the work folder, `<home-path>` for a home directory, `<tmp>` for the system temporary folder. `implementation-worker` appears in the render transcripts only as the pack's own role name (`gc.implementation-worker`, in the rendered prompt, in the test ids and as the claim test's fixture route).

## The commits

| Commit | Kind | What |
| --- | --- | --- |
| `bc72a65f7746a3b6edb146f6f487f3a6e2fdffa6` | tests, R1 | the fake gc refuses any sender but `human` or `controller`, as gc does; the real-gc case |
| `d9c902cf47411afd8925fe00fb2a0945caa42529` | tests, R2 | the failed-read test renamed and changed; its under-24-hours pair |
| `3c599ea74822d7559efcac7c295f716591dc65fc` | tests, finding 4 | an ephemeral waiting bead, on both stores |
| `9229a0fe216d0f21ee09dc436342bad2f0d9cdae` | tests, finding 6 | a missing `gh` fails one bead, not the run |
| `e49697bdce69394aecda4766efc7f63223dd5f06` | tests, R3 | the route check pin (fragment and rendered prompt); the sweep's net, on both stores |
| `84f1e3e74ac85f6cf3b425326c2c47aad2e868a5` | fix, R1 | `--from controller` |
| `2c3403d671329d880d7a905199ddc1b7262c1561` | fix, R2 | the age before the event |
| `1d3b65595f034cb366b8e32cc7bd9969b19f45b3` | fix, R3 | the route check in step (d); the sweep's net |
| `42d65a877e98032f012bbb16ca9d01c6a4277e78` | fix, finding 4 | `--include-ephemeral` (one line) |
| `38189c655c50372ad195c224ae8a5d40a2bee80d` | fix, finding 6 | the per-bead handler catches `OSError` too (one line) |
| `727a9917f8bec547a719abe057b5d6d9b0624e1b` | evidence | this folder, first version (the round's first push) |
| `a685c308c4398ec87237fc294b35a015eebe925d` | tests, R3 ruling | the net's test renamed, its assigned-but-unrouted row now mailed once; the retry pin |
| `6dbd1a9845e908b9e5eeee3e68b3e0d682c21f21` | fix, R3 ruling | the net drops the assignee condition; the no-route mail is retried, then left on the bead |

The evidence commit after these updates this folder only.

## R1 (finding 2): the miss mail's sender

gc refuses `--from wait-sweep`: `--from` takes only `human`, `controller`, or a real session, named target or mailbox, and an order is none of those. So before this round every 24-hour, closed-without-merge and no-event mail failed, `wait.missed_at` was never set, and the run exited 1 every 2 minutes. The sweep now sends as `controller`, as the gastown pack's mail-wake order does.

- Red in the suite: the fake gc refuses any other sender with gc's words. 7 failed, 9 passed (exit 1): the four rows of `test_a_waiting_ticket_that_names_no_event_is_reported_and_left_blocked`, `test_a_second_run_changes_nothing`, `test_a_waiting_ticket_past_the_limit_is_mailed_once_and_not_twice` and `test_a_pr_closed_without_a_merge_is_mailed_once_and_left_blocked` ([`runs/r1-red-suite.txt`](runs/r1-red-suite.txt)). The same seven fail on the real store too ([`runs/red-realstore-all.txt`](runs/red-realstore-all.txt)).
- Red against gc's real rule: `test_the_miss_mail_reaches_a_real_gc_mayor` (opt-in, `GC_TEST_BIN`) fails with gc's own text, `gc mail send: invalid sender "": session not found: "wait-sweep"` ([`runs/r1-red-realgc.txt`](runs/r1-red-realgc.txt)).
- How that case works: the real gc makes its own scratch city in the test's temporary folder (`GC_BEADS=file GC_DOLT=skip GC_SESSION=fake gc init --template minimal --no-start --skip-provider-readiness`, the set-up of gc's own mail testscript): a file store and a mayor, with no controller, no Beads binary and no Dolt. Its env is built from nothing (PATH, HOME, `GC_HOME`, `GC_CITY`, `GC_BEADS`, `GC_DOLT`, `GC_SESSION`), and the case asserts those five are its only GC_ keys. The real `wait_sweep.py` runs on the shaped store with one waiting bead two days old; the fake gc hands only `mail send` to the real gc. It asserts the scratch mayor's inbox holds one mail from `controller` naming the bead, the scratch city's store file holds it, `wait.missed_at` is set, the gate stays open, and a second run adds no mail.
- Green at `84f1e3e7`: the seven pass (7 passed, exit 0) and the real-gc case passes (1 passed, exit 0): [`runs/r1-green-suite.txt`](runs/r1-green-suite.txt), [`runs/r1-green-realgc.txt`](runs/r1-green-realgc.txt).

## R2 (finding 7): the age before the event

`verdict()` read the PR or the awaited ticket and raised before the age was computed, so a mistyped repository or PR number, a deleted ticket or expired `gh` auth left a bead blocked for good with nobody told. The sweep now computes the age first. On a read failure past 24 hours it mails `mayor` once naming the error (the same `mail_once` and `wait.missed_at`), leaves the gate blocked, and still counts the failure, so the run exits 1. Under 24 hours nothing is mailed, as before.

- The test that pinned the silence:
  - old name: `test_a_failed_read_is_no_event_and_no_miss`
  - new name: `test_an_unreadable_event_past_24_hours_is_mailed_once_and_left_blocked`
  - the change: at three days old it asked for no mail; it now asks for one mail naming the read error, none on a second run, the gate still open and exit 1 on both runs.
- Its pair, new: `test_an_unreadable_event_under_24_hours_is_not_mailed` (passes before and after).
- Red: the renamed test fails on its first mail assertion, with 0 mails (exit 1; [`runs/r2-red-suite.txt`](runs/r2-red-suite.txt), and on the real store in [`runs/red-realstore-all.txt`](runs/red-realstore-all.txt)). Green at `2c3403d6`: 2 passed (exit 0; [`runs/r2-green-suite.txt`](runs/r2-green-suite.txt)).

## R3 (finding 3): a route before the give-back

Step (d) gave a waiting bead back with `--assignee ""` "on its own route" but never checked a route exists. A bead claimed by direct assignment has no `gc.routed_to`, so it was left with no owner, and when its gate closed the sweep only logged "its next session ends the wait" every 2 minutes.

- The text: step (d) reads the bead's `gc.routed_to` first and clears the assignee only when it is set. With no route the worker gives the bead back with `--status open` alone, keeping its assignee, and mails `mayor` once naming the bead, its gate and that it has no route; if that mail fails, it retries once, and if the retry fails too, it adds a bead comment naming the error. Of the labels' three shapes this is the smallest that keeps the bead owned and someone told: the worker writes no gc routing key and does not re-route a bead someone assigned on purpose, and the road itself is unchanged. The mayor's ruling kept it and added the retry.
- The sweep's net: an open waiting bead whose gate is already closed and that has no `gc.routed_to` is mailed to `mayor` once, whatever its assignee, with a line that asks for an owner instead of naming the closed gate. A routed bead is left to its next session, as before. As first pushed (`1d3b6559`) the net also asked for no assignee; the ruling dropped that, because the no-route give-back keeps the assignee and gc releases only a routed bead's stale assignee, so that net never fired on the bead the give-back leaves.
- Red at `e49697bd`: the fragment pin `test_waits_paragraph_reads_the_route_before_it_clears_the_assignee` (1 failed, 51 passed; [`runs/r3-red-fragment.txt`](runs/r3-red-fragment.txt)); the rendered prompt through the real gc, all 8 rendered-worker cases at the new route assertion ([`runs/r3-red-render.txt`](runs/r3-red-render.txt)); the sweep case, then named `test_an_unowned_bead_whose_gate_closed_is_mailed_once`, its no-assignee, no-route row on both stores ([`runs/r3-red-suite.txt`](runs/r3-red-suite.txt), [`runs/red-realstore-all.txt`](runs/red-realstore-all.txt)).
- Green at `1d3b6559`: the sweep case 3 passed, the fragment file 52 passed ([`runs/r3-green-suite.txt`](runs/r3-green-suite.txt), [`runs/r3-green-fragment.txt`](runs/r3-green-fragment.txt)).
- The ruling's tests (`a685c308`): the sweep case is renamed `test_an_unrouted_bead_whose_gate_closed_is_mailed_once`, and its an-assignee, no-route row now asks for one mail and none on a second run, on both stores; the fragment pin also asks for the retry sentence once, after the no-route mail. Red on `727a9917`'s code: that row on both stores, and the pin at the retry sentence ([`runs/ruling-red-at-727a-suite.txt`](runs/ruling-red-at-727a-suite.txt), [`runs/ruling-red-at-727a-realstore.txt`](runs/ruling-red-at-727a-realstore.txt), [`runs/ruling-red-at-727a-fragment.txt`](runs/ruling-red-at-727a-fragment.txt)). Red on START's code: both unrouted rows on both stores, and the pin ([`runs/ruling-red-at-a763-suite.txt`](runs/ruling-red-at-a763-suite.txt), [`runs/ruling-red-at-a763-realstore.txt`](runs/ruling-red-at-a763-realstore.txt), [`runs/ruling-red-at-a763-fragment.txt`](runs/ruling-red-at-a763-fragment.txt)).
- Green at `6dbd1a98`: the sweep case 3 passed on the shaped store (its real-store rows pass in the real-store set below), the fragment file 52 passed ([`runs/ruling-green-suite.txt`](runs/ruling-green-suite.txt), [`runs/ruling-green-fragment.txt`](runs/ruling-green-fragment.txt)); the rendered prompt and the real store at the head (below). The waits paragraph's (d) row in the fragment pin carries the new words; its other rows, the rendered pins and the count of `--status open --assignee ""` (once) are unchanged.

## The ride-alongs

A ride-along was done only if its whole fix, outside its own new test, is one line in one file.

- **Finding 4, done** (`42d65a87`, one line): the sweep's list passes `--include-ephemeral`. bd hides ephemeral (wisp-plane) rows from a list unless asked, so a waiting bead there was never swept. On a scratch bd 1.3.1 store, `show`, `update --set-metadata` and `gate resolve` already work on such a bead. Red on both stores (shaped: [`runs/f4-red-suite.txt`](runs/f4-red-suite.txt); real: [`runs/f4-red-realstore.txt`](runs/f4-red-realstore.txt), where the run prints nothing because the bead is never listed); green on both ([`runs/f4-green-suite.txt`](runs/f4-green-suite.txt), [`runs/f4-green-realstore.txt`](runs/f4-green-realstore.txt)).
- **Finding 6, done** (`38189c65`, one line): main's per-bead handler catches `(ReadFailed, OSError)`. A missing `gh` now fails that bead only; the run goes on to later beads and stores and exits 1. Catching it inside `run()` would take three lines. Red: the run ends in a Python traceback at the missing `gh` (pytest cuts it short; its last words name the missing file), since main caught only `ReadFailed` and no bead after the city store's PR wait was swept ([`runs/f6-red-suite.txt`](runs/f6-red-suite.txt)); green: [`runs/f6-green-suite.txt`](runs/f6-green-suite.txt).
- **Finding 1, parked**: the redaction alone is 34 + 34 lines in two evidence files, plus the fixture's env.
- **Finding 8, parked**: the honest fix names the gate id once and uses it twice (one line added, one changed).
- **Findings 5, 9 and 10, parked** by the ruling.

The draft ticket for every parked finding, with its file and line at this head, its fix shape and its red test: [`PARKED-TICKET.md`](PARKED-TICKET.md).

## The whole suite, before and after

Before is START (`a763edee`). The middle column is the code of the round's first push (`38189c65`); after is the code head with the ruling (`6dbd1a98`). Each in a fresh clone.

| Set | Before | First push | After |
| --- | --- | --- | --- |
| The fourteen Python directories CI selects | 3255 passed, 146 skipped (exit 0; [`runs/base-full.txt`](runs/base-full.txt)) | 3262 passed, 153 skipped (exit 0; [`runs/head-full.txt`](runs/head-full.txt)) | 3262 passed, 153 skipped (exit 0) ([`runs/head2-full.txt`](runs/head2-full.txt)) |
| The Gas City check (`make test-gascity`) | 1209 passed, 142 skipped (exit 0; [`runs/base-gascity.txt`](runs/base-gascity.txt)) | 1216 passed, 149 skipped (exit 0; [`runs/head-gascity.txt`](runs/head-gascity.txt)) | 1216 passed, 149 skipped (exit 0) ([`runs/head2-gascity.txt`](runs/head2-gascity.txt)) |
| Reachable's Node suite (the archive replay case left out by name) | 219 tests: 218 pass, 0 fail, 1 skipped (exit 0; [`runs/base-reachable.txt`](runs/base-reachable.txt)) | the same (exit 0; [`runs/head-reachable.txt`](runs/head-reachable.txt)) | the same (exit 0) ([`runs/head2-reachable.txt`](runs/head2-reachable.txt)) |
| The rendered prompt through the real gc (`GC_TEST_BIN`) | 95 passed (exit 0; [`runs/base-render.txt`](runs/base-render.txt)) | 95 passed (exit 0; [`runs/head-render.txt`](runs/head-render.txt)) | 95 passed (exit 0) ([`runs/head2-render.txt`](runs/head2-render.txt)) |
| The wait-sweep on a real Beads store and the shaped one (`GC_TEST_BEADS_BIN`) | 30 passed (exit 0; [`runs/base-realstore.txt`](runs/base-realstore.txt)) | 42 passed, 1 skipped (exit 0; [`runs/head-realstore.txt`](runs/head-realstore.txt)) | 42 passed, 1 skipped (exit 0) ([`runs/head2-realstore.txt`](runs/head2-realstore.txt)) |
| The real-gc miss mail (`GC_TEST_BIN`) | not in the file | 1 passed (exit 0; [`runs/head-realgc.txt`](runs/head-realgc.txt)) | 1 passed (exit 0) ([`runs/head2-realgc.txt`](runs/head2-realgc.txt)) |

The real-store set's one skip is the real-gc case, which needs `GC_TEST_BIN`.
The full suite's difference is the new cases: 7 more pass on the shaped store and the fragment, and 7 more skip without the opt-in binaries (the six real-store rows and the real-gc case).

The first render run at `38189c65` set `GC_TEMPLATE=fixture/worker` with the other fixture identities, and one case failed: `test_registered_claim_command_dispatches_store_aware_show_and_normalizes_json` (1 failed, 94 passed; [`runs/head-render-with-template.txt`](runs/head-render-with-template.txt)). That case's fixture spreads the outer environment into its scratch city (finding 1's mechanism, parked), and the claim command takes its expected route from `GC_TEMPLATE`, so it saw `fixture/worker` against the bead's `gc.implementation-worker` and refused with `CLAIM_REJECTED route mismatch`. No file of this round touches the claim command. The before and after render runs in the table leave `GC_TEMPLATE` unset, as round 2's did.

## Not proven

- Hosted CI does not run the opt-in sets in `gascity/tests/test_wait_sweep.py` (it sets `GC_TEST_BIN` only for named files), so the real-gc and real-store cases ran here only.
- The real-gc case ran against the installed gc (a dev build); no mail was sent in any live city.
- How often a worker holds a bead with no `gc.routed_to`, or waits on an ephemeral bead, is not measured. That gc releases only a routed bead's stale assignee was read in gc's source by the mayor's clerk, not measured here.
- Whether `gh` and `python3` are on a controller's PATH where the order runs is not checked; finding 6 only keeps a missing `gh` from stopping the run.
