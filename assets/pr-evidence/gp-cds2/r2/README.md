# gp-cds2 round 2 evidence: a card wait goes the mail road

Round 2 (ticket gp-zhf6) changes who ends a card wait, and nothing else. The worker mails `mayor` the card id, the bead and the gate. Whoever answers puts the answer on the bead as a comment and resolves the gate, as for a mail. This round was done by a worker session that did not build round 1.

- START, the round's base: `e6ebcd8fa72f36ac2d67c332feadbf32b493b0d4` (round 1's head)
- main had moved to `0b1af736090a408d0070f61c6df481f09eaee68f` (#146, which touches only `slack-full/` and no file of this pull request). It was merged without conflicts as `36e5cdff811d59aac4aa2b37aa780c0dd9620473`. That merge's `gascity/` and `tests/` are byte for byte the same as START's.
- `b2bf54bc7c419bde5be1608e35f9a3fa03762596`: the tests, first (red below)
- `f42ebdf32ec00a96c882d9b7632c2ad2cd56faa7`: the change, the code head
- The evidence commit after it adds this folder only.

Every run is in a fresh local clone (never the lane), with Python 3.12, pytest, PyYAML and jsonschema. The suites run through the repository's `verify` function. The rendered-prompt runs instead run the real gc (`GC_TEST_BIN`), as round 1's did.

## What changed

| Where | Before | Now |
| --- | --- | --- |
| role text, `waits` paragraph, after the mail sentence | (nothing for a card) | For a card, take the same road: mail `mayor` one mail naming the card id, the bead and the gate, asking that whoever answers the card put the answer on the bead as a comment and then run `gc bd gate resolve <gate id>`. |
| role text, `waits` paragraph, who ends each wait | The city's card service resolves a card's gate when the card is answered; | Whoever answers a card or a mail resolves its gate, after putting the answer on the bead as a comment; |
| role text, the returning session's check | (the PR merged, the ticket closed, the card answered, or the answer to the mail on the bead) | (the PR merged, the ticket closed, or the answer to the card or the mail on the bead) |
| README, Waiting beads table, the card row | the city's card service | whoever answers, after putting the answer on the bead as a comment; the worker first mails `mayor` the card id, the bead and the gate |
| `wait_sweep.py`, module docstring | closed by the city's card service or by whoever answers the mail | closed by whoever answers the card or the mail |

The rest of the `waits` paragraph reads as it did, including the sweep's 24-hour mail. No line of the sweep's code changed. [`runs/code-same.txt`](runs/code-same.txt) parses `wait_sweep.py` at START and at the change: once the docstring is removed the module is the same, lines 26 to the end are byte for byte the same, and the one diff hunk is inside the docstring.

## Red: the tests at START

The run puts the two test files of `b2bf54bc` on START's own tree (`e6ebcd8f`) and changes nothing else: [`runs/red-at-base.txt`](runs/red-at-base.txt).

- Each changed pin, read alone, is absent: the 1a row (who ends a wait), the 1b row (the mail sentence and the card sentence) and the 1c row (the returning session's check). `test_no_card_service_is_said_to_end_a_card_wait` fails on the role fragment.
- `tests/test_gc_role_worker_fragment.py`: 3 failed, 48 passed (exit 1). The three are `test_waits_paragraph_names_each_step_in_order`, `test_no_card_service_is_said_to_end_a_card_wait` and `test_returning_session_reads_the_newest_waits_comment_and_checks_the_event`.
- One line of that log is held back, with a note in its place. It was pytest's short repr of the 1c row, which cut off the gc in front of the store command, and `tests/test_no_bare_bd_commands.py` refuses that text in any tracked file. The line just above it carries the whole row.
- `tests/test_gc_role_prompt_integration.py` through the real gc: 17 failed, 78 passed (exit 1). All 17 stop at the new assertion that the rendered prompt carries the card sentence once.
- Why the new test flattens the text: at START the fragment breaks "card" and "service" across two lines, so a raw search does not find it. [`runs/raw-vs-flat-e6ebcd8f.txt`](runs/raw-vs-flat-e6ebcd8f.txt) shows the fragment's raw search False and its flattened search True.

## Green: the change

- Each changed pin is present, and the "card service" test passes: [`runs/rows-green.txt`](runs/rows-green.txt). Neither search finds "card service" in any of the three texts: [`runs/raw-vs-flat-green.txt`](runs/raw-vs-flat-green.txt).
- The Gas City check (`make test-gascity`, root tests and `gascity/tests`): 1209 passed, 142 skipped (exit 0): [`runs/green-gascity.txt`](runs/green-gascity.txt). It ran on the tests commit with the change applied, the same tree as `f42ebdf3` (tree `79a5b3393bbc52cf7d304507fa0e648805f60191`). Round 1's last run had 1208 passed. The difference is the one new test.
- The rendered prompt through the real gc: 95 passed (exit 0): [`runs/green-render.txt`](runs/green-render.txt). The rendered prompt carries the paragraph once, the card sentence once, and still no literal mail command to the mayor. The staged hand-back and the bounded wait are still byte for byte the same: `test_staged_hand_back_and_bounded_wait_are_unchanged_byte_for_byte` passed in the Gas City check and in the full suite.
- The fourteen Python directories CI selects. Before, at `36e5cdff` (START's `gascity/` and `tests/`): 3254 passed, 146 skipped (exit 0): [`runs/before-full.txt`](runs/before-full.txt). That is round 1's last count. After, at `f42ebdf3`: 3255 passed, 146 skipped (exit 0): [`runs/green-full.txt`](runs/green-full.txt). No test failed in either run.
- Reachable's Node suite, with the archive replay case left out by name as the `verify` skill says: 219 tests, 218 pass, 0 fail, 1 skipped (exit 0): [`runs/green-reachable.txt`](runs/green-reachable.txt).

## Mutations

[`runs/mutations.txt`](runs/mutations.txt) runs at the change, in a scratch clone. Each mutation is applied alone, the named tests run, and the file is restored. 9 of 9 were caught:

- M1 to M6 put the old sentences back, or take one part out of a new one: the card service sentence, the answer put on the bead, the card sentence itself, its recipient `mayor`, its gate resolve, and the returning check's "card answered". The 1a, 1b and 1c pins catch them.
- M7 to M9 plant "card service" broken across a line, once in capitals: in the fragment, in the README's prose and in the sweep's docstring. The new test fails on each planted copy and passes on the clean tree (the baseline line).

[`runs/mutations-render.txt`](runs/mutations-render.txt) writes the card sentence a second time into the role text. All eight rendered-worker cases catch it. Read with `-x`, one case stops at the new once-count.

## Not run

- The wait-sweep tests on a real Beads store (`GC_TEST_BEADS_BIN`, opt-in). No line of the sweep's code changed, and its shaped-store tests ran in the Gas City check above.
- A scratch-city run like round 1's A6. This round changes words only.
- Hosted CI runs at the pushed head.
