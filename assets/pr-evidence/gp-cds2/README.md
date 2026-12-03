# gp-cds2 evidence: a bead that only waits is given back blocked, and its session ends

- START (main): `a67bc49869f5ad119fc3a350b2cc6e19f40ff29c`
- `734063adeb60a4ab161d93285ed472b4a3b86ce3`: the tests, first (red below)
- `b65af6bcc4b9beea08aca7b649fd9372d81399e1`: the change
- `09a0dfc9a7b0cf615e218f930f31b9aa8e562dd5`: tests for the three mutations the first set let through
- `d00e26cceafcd9d6f688198a6b953bf85dc175a8`: the test row for a failed `waits` record (red below)
- `256cc9fd2f71f36270000db3b90db611c71872f1`: the wait-sweep test without a bare argv list
- `d938e0820160128f4c4347c0afd009a47cce21b9`: the failed-record sentence, and the README's two writes
- `a1097f12a1e4d9e8d8dd44a16736e0970d52ba75`: a generic name for a test fixture's HQ rig; the code/test head
- The evidence commit after it adds this folder only.

Every run below is in a fresh local clone of the branch (never the lane), with Python 3.12, pytest, PyYAML and jsonschema. The suites run through the repository's `verify` function (`.claude/skills/verify/SKILL.md`), except the rendered-prompt runs, which run the real gc (`GC_TEST_BIN`), and the real-store runs, which run the real Beads CLI (`GC_TEST_BEADS_BIN`). Each line gives the command, the counts and the exit code.

## Before the change: what the measurements found

These were measured on throwaway stores and in a scratch city, never on a live store. They decided the design.

1. **A gate's resolve starts the session by itself.** A routed bead with no assignee, blocked by a gate, gets no pool session. Once the gate resolves, the controller starts one on its next patrol tick: 16.9 s and 26.4 s in two runs, with the default work query and the default 30 s patrol. Nothing started over 4 ticks and over 3 ticks while the gate was open. With a stale assignee left on the bead, it starts one tick later, after the controller releases it. So the role needs no re-sling.
2. **A `gh:pr` gate reads the gate's `metadata.repo`.** `gc bd gate create` copies that value from the blocked bead's `repo` key when the gate is made. With no key, `gh` uses the repository of the directory the check runs in. A bead can wait on another repository's PR when its `repo` key is set first. In the probe, a merged PR's gate resolved, an open PR's stayed, and a gate with no repository failed with "no git remotes found".
3. **A `bead` gate resolves when the awaited bead closes, in the same store.** Core's `gate-sweep` order checks only the city store's timer and GitHub gates, and skips `bead` gates. So a rig bead's wait needs an order of the pack's own.
4. **A lane restart reuses the bead's branch with every committed change.** Uncommitted edits and untracked files stay only in an aside, with a `Recovery:` notice. If another ticket used the lane in between while edits were left, the aside keeps the branch checked out and the returning bead's lane starts detached. Hence the role's precondition: hand the work over and release the branch first.
5. **The give-back frees the claim at once.** `--status open --assignee ""` lets the next actor's claim succeed inside the old 5-minute lease window, and the old holder's heartbeat is refused.

Transcripts in `first-mail/`: `probe-lane.sh`/`.out` (4), `probe-lease.sh`/`.out` (5), and `probe-ghpr-2.out` (2). The other probe scripts and transcripts run the Beads CLI bare against a scratch store, and this repository's `tests/test_no_bare_bd_commands.py` refuses that text in any tracked file, so they are not committed. Their results are the numbered points above.

## Red: the tests commit, before the change

- `734063ad`, the tests alone on START: the fragment, provenance and wait-sweep suites, the wait-sweep cases on a real Beads store included (`GC_TEST_BEADS_BIN`). 36 failed, 147 passed in 145.43s (0:02:25) (exit 1). All 36 failures are the new tests: every waits-paragraph, third-exception, returning-session and recorder-word test, and every wait-sweep case (no script yet). The byte-for-byte guard on the staged hand-back and the bounded wait passes here, as it must: it pins text that does not change. [`runs/red-quick.txt`](runs/red-quick.txt)
- `734063ad`, the rendered prompt through the real gc (`GC_TEST_BIN`, `tests/test_gc_role_prompt_integration.py`): 17 failed, 78 passed in 571.38s (0:09:31) (exit 1). Every failure stops at the first new assertion: the third exception is not in the rendered prompt. [`runs/red-render.txt`](runs/red-render.txt)
- `d00e26cc`, the failed-record row alone, before its sentence: 1 failed, 49 passed (pytest exits 1 on a failure; this run kept only its summary), the one failure being `test_waits_paragraph_names_each_step_in_order`. [`runs/red2-fragment.txt`](runs/red2-fragment.txt)

## Green: the change

Before the change commit (`734063ad` plus the change, uncommitted, the same tree as `b65af6bc`), `verify make test-gascity`: 1 failed, 1205 passed, 140 skipped, 10807 subtests passed in 449.10s (0:07:29) (exit 2). The one failure, `test_toolchain_shims.py::PnpmShimGateRoundTests::test_a_signal_during_the_release_is_lost_and_nothing_is_left_standing`, is a pnpm-shim signal-timing test this change does not touch. It failed at a load average of 27 and passed alone 3 times out of 3 ([`runs/pre2-pnpm-alone.txt`](runs/pre2-pnpm-alone.txt)). [`runs/pre2-gascity.txt`](runs/pre2-gascity.txt)

Before the failed-record sentence (`d00e26cc` plus the sentence), `verify make test-gascity`: 1 failed, 1207 passed, 142 skipped, 10807 subtests passed in 490.85s (0:08:10) (exit 2). The one failure was real: `09a0dfc9` wrote a list literal starting with the bare Beads command in the wait-sweep test, which `tests/test_no_bare_bd_commands.py` refuses. It was fixed in `256cc9fd`. [`runs/pre4-gascity.txt`](runs/pre4-gascity.txt)

At `d938e082` (the code head but for one fixture string):

- `verify make test-gascity`: 1208 passed, 142 skipped, 10807 subtests passed in 531.52s (0:08:51) (exit 0). [`runs/final-gascity.txt`](runs/final-gascity.txt)
- the fourteen Python directories CI runs, through `verify`: 3254 passed, 146 skipped, 2 warnings, 11049 subtests passed in 719.45s (0:11:59) (exit 0). [`runs/final-full.txt`](runs/final-full.txt)
- the rendered prompts through the real gc: 95 passed in 515.17s (0:08:35) (exit 0). [`runs/final-render.txt`](runs/final-render.txt)
- the wait-sweep cases on both stores (`GC_TEST_BEADS_BIN`): 30 passed in 268.74s (0:04:28) (exit 0). [`runs/final-realstore.txt`](runs/final-realstore.txt)
- `gc lint gascity` and `gc lint gascity/roles`: both ok. Packs stood up against the real gc, composition warnings, and order scopes: 23 passed, 11 skipped in 197.87s (0:03:17) (exit 0). [`runs/final-gc-steps.txt`](runs/final-gc-steps.txt)

At `a1097f12`, the code head: the wait-sweep cases on both stores, the bare-command scan, and the fragment and provenance suites: 189 passed in 444.19s (0:07:24) (exit 0). [`runs/head3-sweep.txt`](runs/head3-sweep.txt)

The whole suite before and after (A5), as the same fourteen directories through `verify`:
- START `a67bc498`: 3229 passed, 132 skipped, 2 warnings, 11048 subtests passed in 858.81s (0:14:18) (exit 0). [`runs/base-full.txt`](runs/base-full.txt)
- `d938e082`: 3254 passed, 146 skipped, 2 warnings, 11049 subtests passed in 719.45s (0:11:59) (exit 0).

Hosted CI on PR 147 at `a1097f12`: 5 of 5 pass (Check, Reachable, CodeQL, Analyze go and python). The Check job's Python tests: 3249 passed, 151 skipped. `gc lint` is ok for every pack in its loop. The rendered prompts and composition: 103 passed. The maintained packs stood up: 14 passed, 11 skipped.

## Mutations

A harness mutates `gascity/assets/scripts/wait_sweep.py` 14 ways and runs the shaped-store cases. The unmutated baseline must pass, and a mutation counts as caught only when a named test fails.

- At `b65af6bc`, 11 of 14 were caught ([`runs/mutations.txt`](runs/mutations.txt)). These three survived:
  - listing by route instead of `wait.gate`;
  - accepting a `wait.gate` that is a plain blocker, not a gate;
  - sweeping a bead still in progress.
- `09a0dfc9` adds a test for each of the three.
- With those tests, 14 of 14 are caught ([`runs/mutations-2.txt`](runs/mutations-2.txt)).

## A6: one run in a scratch city, start to end

See [`a6/README.md`](a6/README.md) for the timeline and [`a6/worker.log`](a6/worker.log) for the worker's transcript.

- A pool session gave a routed bead back to wait on another ticket's close. Its session ended, and no session started while it waited.
- The pack's `wait-sweep` order resolved the gate 5 s after the awaited ticket closed.
- A new session started by itself, read the newest WAITS comment, checked the event and closed the bead.
- The `waits` record failed in that store, a proxied-server store where the provenance read fails for every outcome. That is what the failed-record sentence in `d938e082` answers.
