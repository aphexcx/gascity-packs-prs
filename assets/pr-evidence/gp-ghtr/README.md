# gp-ghtr evidence: the guard-block fragment

Base: main at `4479855b`. Commits on the branch:

- `86a103b8`: the fragment, the gc-role-worker wiring, the bounded-wait clause, the CHANGELOG line, the tests.
- `07539057`: self-review folds. One block is reported or mailed, never both. The left-out reasons are now true.
- `869cf11d`: Codex round 1 folds. A failed mail still closes the ticket. Secrets in a blocked command go as placeholders. Two test fixes.

Machine paths in the logs are replaced by `[home]`, `[tmp]`, `[checkout]`, `[python]` and `[user]`.

## Runs

| File | Tree | Command | Result |
| --- | --- | --- | --- |
| `red-static.txt` | base + the new tests | `python -m pytest gascity/tests/test_guard_block_fragment.py` | 6 failed, 1 passed (the census of non-prompt templates holds at base by design) |
| `red-render.txt` | base + the new tests | `GC_TEST_BIN=<gc> python -m pytest tests/test_gc_role_prompt_integration.py` | 17 failed on `assert 0 == 1` (the words absent from every rendered worker prompt), 78 passed |
| `green-gascity-suite.txt` | `86a103b8` | `verify make test-gascity` (the verify skill) | 1139 passed, 128 skipped, exit 0 |
| `green-render.txt` | `86a103b8` | real-gc render + static | 102 passed, exit 0 |
| `fold-red-static.txt` | `86a103b8` + the self-review fold test | static | 1 failed (the close clause), 7 passed |
| `green-full-python.txt` | `07539057` | `verify python3 -m pytest` over the fourteen CI directories | 3183 passed, 132 skipped, exit 0 |
| `codex-r1-07539057.txt` | `07539057` | `codex review --base origin/main` (STANDARD) | 3 P2, 2 P3; outcomes below |
| `codex-fold-red-static.txt` | `07539057` + the Codex fold tests | static | 2 failed (the redaction sentence, the failed-send close), 6 passed |
| `green-full-python-final.txt` | `869cf11d` | `verify python3 -m pytest` over the fourteen CI directories | 3183 passed, 132 skipped, exit 0 |
| `green-render-final.txt` | `869cf11d` | real-gc render + static | 103 passed, exit 0 |

The real-gc render tests ran against a local gc build. CI runs the same file with gc installed from upstream.

`test_city_claim_command_bounds_ambiguous_hook_failures_without_drain_ack` (2-second subprocess timeout) failed in one lane run under a load average near 35. It also failed three times out of three at the base under that load. It passed in every suite run recorded here.

## Which prompts carry the fragment

`git ls-files '*prompt.template.md'` lists 83 prompts. 75 carry the fragment through `gc-role-worker`:

- the 14 Gas City roles;
- bmad 10, compound-engineering 28, gstack 13, profiler 1, superpowers 9.

Each of their packs imports `../gascity`.

The other 8, plus the crew template outside that glob, are left out, each with its reason in `gascity/tests/test_guard_block_fragment.py`. Gastown and oversight-rig import no pack, so a city can run them without the Gas City pack. There a plain template call renders the raw prompt and a `templateFirst` call renders nothing. Whether those roles carry the words is a question of reach for the mayor. Some roles also have rules the words do not fit:

- the four patrol roles (boot, deacon, witness, refinery) work patrol wisps, not tickets;
- the polecat escalates to its witness first and never closes its implementation bead;
- the gastown mayor would mail itself;
- the crew template, `gastown/assets/prompts/crew.template.md`, works with its human Overseer;
- the project lead raises a human decision as a rollup bead.

## Reviews

Self-review (a fresh Claude reviewer on Opus 5.5, over `86a103b8`): CLEAN, 0 blocker, 0 major, 3 minor, 4 nit.

- MINOR 1, the left-out reasons: fixed in `07539057`.
- MINOR 2, mail goes to the mayor and not the bead's escalation recipient: left to the mayor. These are the mayor's words.
- MINOR 3, a mail and then a close reason report the block twice: fixed in `07539057`.
- NIT: the CHANGELOG now names the wait and close changes.
- NITs declined: a second copy of the words in the render test (it keeps the red a render failure, not a missing file); a README section (the ticket names the CHANGELOG as the doc); "the immediate-close instruction above" (its meaning is unchanged).

Codex STANDARD round 1, over `07539057`:

- P2, a failed send: fixed in `869cf11d`.
- P2, secrets in the reported command: fixed in `869cf11d`, outside the mayor's words.
- P2, report and mail destinations: the close reason and any step report now cite the mail; the words themselves are left to the mayor.
- P3, a transitive import: fixed in `869cf11d`.
- P3, the CHANGELOG test pinned to Unreleased: fixed in `869cf11d`.

## Round 2 (the shepherd's round, gp-p6wb)

The mayor's Codex gate round 1 over `fac3ad70` (STANDARD, the whole change) blocked on four findings; a Fable read of the same head was clean (0 critical, 0 major, 4 minor, 6 notes). This round takes one finding, the gate's finding 1: the rendered prompt never said what "your report" is, so a step whose own report is posted publicly (issue triage with automatic posting copies its analysis onto the issue) could carry a blocked command, and the placeholder sentence covered secrets only. The Fable read graded the same point minor and named the same fix.

The fix, in gc-role-worker beside the call and outside the mayor's words: the report is the READY or close reason (the ticket's own definition), never a file or comment the step publishes; in it, in the mail and in any error text it quotes, a secret or a message's words in the blocked command go as placeholders. The CHANGELOG line says the same. The guard-block words are unchanged.

Not taken in this round: the mail's recipient (the mayor, as the mayor's words say; the bead's escalation recipient is a ruling for the mayor), the retry's dedup key (needs a send cut off before its answer), and the trailing whitespace in three older evidence logs. The new logs below carry none.

| File | Tree | Command | Result |
| --- | --- | --- | --- |
| `round2-red-static.txt` | `fac3ad70` + the round's test change | `python -m pytest gascity/tests/test_guard_block_fragment.py` | 1 failed (the sentence after the call), 7 passed |
| `round2-green-static.txt` | `fac3ad70` + the round's change | static | 8 passed, exit 0 |
| `round2-green-render.txt` | `fac3ad70` + the round's change | `GC_TEST_BIN=<gc> python -m pytest tests/test_gc_role_prompt_integration.py` | 94 passed, 1 failed: `test_registered_claim_command_dispatches_store_aware_show_and_normalizes_json` |
| `round2-claim-test-at-head-and-main.txt` | `fac3ad70`, main `dc563d77`, the round | that one test alone | fails the same way on all three (`CLAIM_REJECTED route mismatch`): the local gc build, not this change; CI runs it with gc from upstream |
| `round2-green-full-python.txt` | `fac3ad70` + the round's change | `verify python3 -m pytest` over the fourteen CI directories | 3183 passed, 132 skipped, exit 0 |
