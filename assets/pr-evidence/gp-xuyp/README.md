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
