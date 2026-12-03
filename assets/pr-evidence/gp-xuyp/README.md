# gp-xuyp evidence: staged, a work outcome recorded and handed back open

- START (main): `f45e6e5675317d91af2bd6fccf7f0a2018f28f63`. Main had not moved
  when the branch was finished (fetched: `origin/main` was still START), so
  no merge was made.
- Commit 1, tests only (red): `5e5fdf1cd6d070228c64bee13231a5c5368a0f73`
- Commit 2, the change: `878446d29fa275e57736d1b2602b6edaee4ae1ab`
- Commit 3, self-review fixes: `43f05ec152acd8e59aadfa458628878efbcebb40`
- Commit 4, one test made stricter after the mutation run:
  `788d2f619df55633df045d76810f40706153b9af` (the code and test head; the
  next commit adds only this folder)

Every command ran from a fresh `git clone --no-local` of the branch, through
the `verify` function of `.claude/skills/verify/SKILL.md` at main, with
Python 3.12 (pytest, PyYAML, jsonschema) and Node 24 first on PATH. The
render tests ran outside `verify` (it clears `GC_TEST_BIN`), under `env -i`
with a scratch HOME and `GC_TEST_BIN` set to an installed gc. Machine paths
in the transcripts are written as `[checkout]`, `[tmp]`, `[home]` and
`[python]`.

## A0, the start

At START the recorder's line
`OUTCOMES = ("shipped", "ran", "no-op", "blocked", "abandoned")` (line 19)
held the five words and no `staged`, and the role fragment held the sentence
that begins "A bead that names any other" exactly once (line 269). PASS.

## Red: commit 1

`verify make test-gascity 'PYTEST_ARGS=-q -p no:cacheprovider'` at commit 1
gave 13 failed, 1140 passed and 128 skipped, with exit 2
([red-test-gascity.txt](red-test-gascity.txt)).

- The 13 failures are the new tests and nothing else. 10 failed on an
  assertion.
- 3 failed with `ValueError: substring not found`: `str.index` looked for
  text that was not there yet.
- Commit 2 makes those three tests assert the text before indexing it, so a
  removed sentence now fails them as an assertion. Commit 3's message says
  this was done in commit 3. That is wrong: it was done in commit 2.
- The prepared rows are red only because each one first records `staged`.
  The refusal of `prepared` itself already held at START.

## Before commit 2

The same command was run on commit 1 with commit 2's change applied:

- Result: 1 failed, 1152 passed, 128 skipped
  ([commit2-pre-test-gascity.txt](commit2-pre-test-gascity.txt)).
- The failure was
  `test_city_claim_command_bounds_ambiguous_hook_failures_without_drain_ack`,
  in `gascity/tests/test_formula_assets.py`, a file this change does not
  touch. It hit its 2-second subprocess timeout at a host load average near
  17.
- Run alone on the same tree it passed 3 times out of 3. It is load-sensitive.

## Green: commit 3, and commit 4

| Command | Result | Exit | Transcript |
| --- | --- | --- | --- |
| `verify make test-gascity 'PYTEST_ARGS=-q -p no:cacheprovider'` | 1154 passed, 128 skipped | 0 | [green-test-gascity.txt](green-test-gascity.txt) |
| `verify python3 -m pytest` over the fourteen CI directories `-q -p no:cacheprovider` | 3199 passed, 132 skipped | 0 | [green-full-python.txt](green-full-python.txt) |
| render tests: `python3 -m pytest tests -q -p no:cacheprovider -k test_gc_role_prompt_integration`, with `GC_TEST_BIN` set | 95 passed | 0 | [green-render.txt](green-render.txt) |
| `verify make test-gascity 'PYTEST_ARGS=-q -p no:cacheprovider'` at commit 4 | 1154 passed, 128 skipped | 0 | [green-test-gascity-788d2f61.txt](green-test-gascity-788d2f61.txt) |

The first three rows are at commit 3. Commit 4 changes one test file only,
so the Gas City check ran again there (the last row). The first Gas City row
ran before commit 3, on commit 2 with commit 3's change applied, so its last
line names commit 2. That tree equals commit 3's tree:
`git diff --quiet 43f05ec1` exited 0 in that clone.

## Old tests (A6)

`git diff --numstat` from START to commit 4 removes seven lines from test
files. They are four pinned items, each one rewritten in the commit that
rewrites the role or list it pins:

- `gascity/tests/test_worker_provenance.py:597`: the recorder's word set, now
  the five and `staged`.
- `tests/test_gc_role_worker_fragment.py:119-122`: the other-word paragraph,
  word for word.
- `tests/test_gc_role_worker_fragment.py:134`: the recorder's list, now
  equal to the five and `staged`.
- `tests/test_gc_role_prompt_integration.py:273`: the rendered example
  words, now ``(for example `prepared` or `investigated`)``.

## Mutations

A scratch harness made 33 mutations, each in a fresh clone. Each one removes
or breaks one fact the change states: in the recorder, in the role paragraph,
in the end-of-turn rule, in the other-word sentence, in the help or in the
README. The harness then runs the test file for what it mutated, and the
real-gc render test for two of them.

- At commit 3, 32 mutations bit and 1 survived
  ([mutations-43f05ec1.txt](mutations-43f05ec1.txt)). The survivor named the
  hand-back message a second time, before the record step. The order rows
  stayed true because each row is found by its first full match.
- Commit 4 counts each step of the order once, as well as checking its order.
- At commit 4, all 33 bit and 0 survived
  ([mutations-788d2f61.txt](mutations-788d2f61.txt)).

## Self-review

A fresh reviewer on the builder's model read commit 2 against main. Verdict:
CLEAN, with 0 BLOCKER, 0 MAJOR, 3 MINOR and 3 NIT. The outcomes, all
fixed in commit 3 unless they say otherwise:

1. **MINOR, ORDINARY: the order had no place for a close.** A bead whose
   contract says close, but that names no hand-back form, would have been
   given back open. Fixed: the order ends "give the bead back … or close it
   when its contract says close", and the default form is for a bead that
   names neither.
2. **MINOR, ORDINARY: a close with `staged` skips the checks a closing word
   gets.**
   - Not taken: the reviewer's fix, closing with one of the five. The bead's
     own contract keeps `staged`, and the role does not overwrite it.
   - Fixed: where an enforcing close gate refuses `staged`, such a close
     records the one of the five that fits, with its facts, and closes with
     it.
   - Unchanged by design: the facts recorded with `staged` are the same
     commit, PR, review and evidence facts. Only a delivered file's
     checksum is absent, because the artifact form stays `shipped` only.
3. **MINOR, FAULT: a failed hand-back send met the PR handoff's failure
   close.** Fixed: the staged paragraph says that close is for a close, not
   for a hand-back.
4. **NIT: "warns".** Fixed: the help and the README now say the close
   command refuses `staged` where the work record is enforced, and the
   README names the close exception. Left as it was: help line 6 shows no
   `[--commit]`, for `staged` and for the three words it shared the line
   with before.
5. **NIT: a branch kept after a hand-back without a commit.** Fixed: the
   branch is released at every hand-back.
6. **NIT: a delivered file had no durable-path rule.** Fixed: the paragraph
   now says a durable absolute path outside the lane, never a temporary
   directory. Left as they were: the older "staged directory" and "staged
   state" wording, which existing tests pin.

## Round 2: a pooled hand-back recipient, and two riders

The Codex gate's first read of `812e3447` ended BLOCK. By the mayor's ruling,
one finding blocks and two ride along in the same paragraph. All three are
fixed here, each with a test first; the other three findings are parked.

- Base of the round: `812e3447a9520450728fd92737c60ac7e7283d3e` (round 1's
  head). Main had moved to `5f8ec24ac8cd2addc0924dd59d1ac5db98b0be68`, with
  no file in common with this branch, so main was not brought in.
- Test commits, each tests only and each red at the fragment of `812e3447`:
  - order 1: `abe85271` (both give-back forms; the pool sentence rendered once)
  - rider 2: `bf479e8c` (the fallback comment carries the message's text)
  - rider 3: `342d6ec5` (one failure path for each disposition)
- The fix, the role fragment only:
  `d4880891675e616f1b9c1afdd231e8dc30443e97` (the code and test head; the next
  commit adds only round 2's evidence to this folder).

What the staged paragraph said at the end of round 2 (round 3, below, takes
item 1 out):

1. **A pooled recipient.** A named session (`mayor` by default) keeps the
   form `--status open --assignee <recipient> --unset-metadata gc.routed_to`.
   A recipient that is a pool, not a named session, gets
   `--status open --assignee "" --set-metadata 'gc.routed_to=<pool>'`, as pool
   dispatch does. An assignee on pool work is not pool demand, so a pool named
   as the assignee left the finished bead where no session picks it up.
2. **The fallback comment.** When both hand-back sends fail, the bead comment
   names the recipient and both errors and carries the hand-back message's
   text: every delivered path, the PR URL and its state.
3. **One failure path for each disposition.** A give-back takes the comment
   and is still given back. A bead whose contract says close takes the PR
   handoff's failure close instead.

A scratch Beads store (Beads 1.3.1, run directly, not through gc) checked the
pool form before it was written. The claim holder's update with
`--status open --assignee "" --set-metadata gc.routed_to=<pool>` exited 0. The
bead then read open and unassigned, with the pool's routing key, in the
store's ready list. The old holder's heartbeat was refused, and a second actor
could claim the bead.

Transcripts are copied as in round 1, with the same placeholders. Round 2's
copies also have trailing spaces trimmed at line ends, so they pass
`git diff --check`. Round 1's files are left as they were.

### Red, at the fragment of `812e3447`

| Command (at `342d6ec5`) | Result | Exit | Transcript |
| --- | --- | --- | --- |
| `python3 -m pytest tests/test_gc_role_worker_fragment.py -q -p no:cacheprovider -rf` | 3 failed, 38 passed: the three new tests, each on an assertion | 1 | [r2-red-fragment.txt](r2-red-fragment.txt) |
| render test, `-k test_role_prompts_render_public_worker_fragment --tb=line`, with `GC_TEST_BIN` set | 8 failed (every rendered role prompt lacks the pool sentence), 87 deselected | 1 | [r2-red-render.txt](r2-red-render.txt) |

The render red was kept with `--tb=line`, one line for each failure. A
first run with full tracebacks gave the same 8 failures.

Before the fix commit, `verify make test-gascity 'PYTEST_ARGS=-q -p
no:cacheprovider'` ran on `342d6ec5` with the fix applied. Result: 1157
passed, 128 skipped, exit 0
([r2-precommit-test-gascity.txt](r2-precommit-test-gascity.txt)). Its tree
equals `d4880891`'s.

### Green, at `d4880891`

| Command | Result | Exit | Transcript |
| --- | --- | --- | --- |
| `verify make test-gascity 'PYTEST_ARGS=-q -p no:cacheprovider'` | 1157 passed, 128 skipped | 0 | [r2-green-test-gascity.txt](r2-green-test-gascity.txt) |
| `verify python3 -m pytest` over the fourteen CI directories `-q -p no:cacheprovider` | 3202 passed, 132 skipped | 0 | [r2-green-full-python.txt](r2-green-full-python.txt) |
| render tests: `python3 -m pytest tests/test_gc_role_prompt_integration.py -q -p no:cacheprovider`, with `GC_TEST_BIN` set | 95 passed | 0 | [r2-green-render.txt](r2-green-render.txt) |
| `verify python3 -m pytest` over the three staged test files | 148 passed, 95 skipped | 0 | [r2-green-three-files.txt](r2-green-three-files.txt) |
| the four staged paragraph tests and the render test, `-v`, with `GC_TEST_BIN` set | 12 passed, 87 deselected | 0 | [r2-green-new-tests.txt](r2-green-new-tests.txt) |

`verify` clears `GC_TEST_BIN`, so the three-file row skips the real-gc render
tests; the render row runs them.

### Old tests (A6)

From `812e3447` to `d4880891`, `git diff --numstat` removes two lines from
test files. Together they are one pinned row of
`tests/test_gc_role_worker_fragment.py`, `STAGED_HAND_BACK`: "add a bead
comment naming the recipient and both errors, and still give the bead back:
the PR handoff's failure close below is for a close, not for a hand-back."
Rider 2 puts the message's text between its two halves. The row is split at
that point into two rows, and both stay pinned in order.

### Mutations

The round 1 harness ran again at `d4880891`, each mutation in a scratch
clone ([r2-mutations-d4880891.txt](r2-mutations-d4880891.txt)). It held round
1's 33 rows (their strings moved where the paragraph was reflowed) and 10 new
rows. All 43 bit and 0 survived.

- P1 to P5, order 1: remove the pool sentence and its form; assign the pool
  by name; clear the pool's routing key; drop the named-session clause; write
  the pool form twice.
- C1 and C2, rider 2: the comment without the message's text; without the
  PR's state.
- D1 and D2, rider 3: remove the close disposition's path; send the close
  down the comment road.
- G3: remove the pool sentence, caught by the real-gc render test.

### Parked by the ruling (no code here)

- Codex 3: a retry after a lost acknowledgement can send the hand-back
  twice. A dedup key belongs to every mail retry in the role at once.
- Codex 5: binding discovery can pick an older direct import that refuses
  `staged`. That is main's loop; select by the `--outcome` choices.
- Codex 6: trailing whitespace in two of round 1's transcripts (verbatim
  pytest output).

## Round 3: the pool form taken out

Round 2's pool form is taken out, because a pool has no mailbox, a route
written by hand must match the pool's own spelling exactly, and a bead given
back to the worker's own pool could be claimed again by that worker; a staged
bead now goes back only to a named session, `mayor` by default.

Round 2's section above no longer names a Beads command on its own (the
repository's bare-command test refused two of its lines), and its heading no
longer carries an id.

- Base of the round: `73bd5ca648a4b0a729fd6a1f38373246dcefe425` (round 2's
  head). Main is still `5f8ec24ac8cd2addc0924dd59d1ac5db98b0be68`, with no file
  in common with this branch, so main was not brought in.
- Test commits, each tests only, red at the fragment of `73bd5ca6` (the
  fragment and this README are the same at all three):
  - order 1: `cf2b3043` (the named-session sentence once and before the
    order; round 2's pool sentence, `--assignee ""` and
    `gc.routed_to=<pool>` nowhere; the named form's assignee is the named
    session the bead goes back to)
  - order 2: `d3c34d36` (the close road's close reason carries the message's
    text and both errors, and the PR URL when there is one)
  - order 1 again: `704c7551` (the sentence reworded so the message and the
    bead have one recipient; pinned in both test files)
- The fix, the role fragment only:
  `8c4f0c69aa8c284e7339cd2d3e5c904dec6f8594`.
- Order 3, this README only: `2941509e08ee39d8c77920b67d7b207570e87c78` (the
  code and test head; the next commit adds only round 3's evidence to this
  folder). Its test, `tests/test_no_bare_bd_commands.py`, is unchanged.

What the staged paragraph says now:

1. **Only a named session.** One sentence, beside "the recipient it names"
   and before the order: when the recipient the bead names is a pool, or one
   the worker cannot tell to be a named session (a role, a route, a name it
   cannot place), or when the bead's own give-back form would leave the bead
   open and unassigned or on a pool's route, the recipient is `mayor`, the
   bead goes back by the named form and not by its own, and the hand-back
   message says so. The named form's assignee is "the named session it goes
   back to (`mayor` when the bead names none)".
2. **The failed close keeps the message.** A bead whose contract says close,
   after two failed sends, closes by the PR handoff's failure close, and its
   close reason carries the hand-back message's text and both errors (and the
   PR URL when there is one).

### Red

| Command | At | Result | Exit | Transcript |
| --- | --- | --- | --- | --- |
| `verify python3 -m pytest tests/test_gc_role_worker_fragment.py -q -p no:cacheprovider -rf --tb=line` | `704c7551` | 3 failed, 38 passed, each on an assertion | 1 | [r3-red-fragment.txt](r3-red-fragment.txt) |
| render test, `-k test_role_prompts_render_public_worker_fragment --tb=line`, with `GC_TEST_BIN` set | `704c7551` | 8 failed, 87 deselected: every rendered role prompt lacks the new sentence (line 293, `assert 0 == 1`) | 1 | [r3-red-render.txt](r3-red-render.txt) |
| `verify python3 -m pytest tests/test_no_bare_bd_commands.py -q -p no:cacheprovider -rf` | `73bd5ca6` | 1 failed, 1 passed: it names this README's lines 172 and 174 | 1 | [r3-red-bare.txt](r3-red-bare.txt) |

The three fragment failures: the named form's row of `STAGED_HAND_BACK`
(line 197), the new sentence's count (line 242) and the close row of
`FAILURE_PATHS` (line 292).

Transcripts are copied as in round 2: the same placeholders, trailing spaces
trimmed. In `r3-red-bare.txt` and `r3-precommit-test-gascity.txt` the text of
this README's old lines 172 and 174, which the failing test prints, is held
back in brackets: quoted as it was, it would make the same test refuse its
own evidence. The file and the line numbers are as the test printed them.

Before the fix commit, `verify make test-gascity 'PYTEST_ARGS=-q -p
no:cacheprovider'` ran on `704c7551` with the fix applied: 1 failed, 1156
passed, 128 skipped, exit 2
([r3-precommit-test-gascity.txt](r3-precommit-test-gascity.txt)). The one
failure is the bare-command test on this README's two lines, which that tree
did not yet change; its role text equals `8c4f0c69`'s.

### Green, at `2941509e`

| Command | Result | Exit | Transcript |
| --- | --- | --- | --- |
| `verify python3 -m pytest tests/test_no_bare_bd_commands.py -q -p no:cacheprovider -rf` | 2 passed | 0 | [r3-green-bare.txt](r3-green-bare.txt) |
| `verify python3 -m pytest` over the two touched test files and the bare-command test | 43 passed, 95 skipped | 0 | [r3-green-three-files.txt](r3-green-three-files.txt) |
| render tests: `python3 -m pytest tests/test_gc_role_prompt_integration.py -q -p no:cacheprovider`, with `GC_TEST_BIN` set | 95 passed | 0 | [r3-green-render.txt](r3-green-render.txt) |
| `verify make test-gascity 'PYTEST_ARGS=-q -p no:cacheprovider'` | 1157 passed, 128 skipped | 0 | [r3-green-test-gascity.txt](r3-green-test-gascity.txt) |
| `verify python3 -m pytest` over the fourteen CI directories `-q -p no:cacheprovider` | 3202 passed, 132 skipped | 0 | [r3-green-full-python.txt](r3-green-full-python.txt) |

`verify` clears `GC_TEST_BIN`, so the three-file row skips the real-gc render
tests; the render row runs them. `gc lint gascity` and `gc lint
gascity/roles` with an installed gc also passed at `2941509e`.

### Old tests (A6)

From `73bd5ca6` to `8c4f0c69`, `git diff --numstat` removes lines from the two
test files, all of them pinned text this round rewrites:

- `tests/test_gc_role_worker_fragment.py`: round 2's pool test (renamed
  `test_staged_give_back_goes_only_to_a_named_session`, asserting the
  opposite), its comment, the named form's row of `STAGED_HAND_BACK`, the
  close row of `FAILURE_PATHS` and the two comments over those rows.
- `tests/test_gc_role_prompt_integration.py`: the pool sentence's count, now
  zero, and its comment.

### Mutations

The harness ran again at `2941509e`, each mutation in a scratch clone
([r3-mutations-2941509e.txt](r3-mutations-2941509e.txt)). It held round 1's
33 rows (one string re-pointed to the named form's new words), round 2's
rider rows C1, C2, D1 and D2 (the close road re-pointed), and 19 new rows.
All 56 bit and 0 survived. Round 2's pool rows P1 to P5 and G3 are gone with
the pool form.

- N1 to N11, order 1: remove the named-session sentence; move it after the
  hand-back message; put round 2's pool form back; drop the recipient the
  worker cannot place; drop the bead's own form; keep a pool as the
  recipient; drop the line saying so; the named form's assignee back to the
  bead's own recipient; the sentence twice; the named form with an empty
  assignee; follow the bead's own form.
- K1 to K4, order 2: the close reason without the message's text; without
  both errors; without the PR URL; the clause twice.
- G3 and G4: remove the new sentence, and put the pool form back, each
  caught by the real-gc render test.
- B1 and B2, order 3: put a bare update or a bare ready list back in this
  README, each caught by the bare-command test.
