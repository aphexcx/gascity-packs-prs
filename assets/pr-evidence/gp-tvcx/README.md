# gp-tvcx evidence

The ticket: the worker fragment gives the lane boundary test and the claimed
bead's read as literal commands that the shell guard passes.

| file | what it holds |
|---|---|
| `01-measure.md` | The measure-first pass. (a) each candidate form under the installed guard, with its verdict; (b) the fields read at each place the fragment orders a read, with their projections; (c) jq on citadel and in the box image, and the fallback; (d) the roles that render the fragment and the tests that pin it. |
| `02-real-use.md` | The block and the projections run in a lane as written, one call per line, under the live hook. |
| `03-review.md` | The independent read before the commit (a fresh Claude subagent; the Codex hub was cooling down), its findings and what changed for each. |
| `red-static.txt` | Before: the new tests against the base fragment (`0f5ec0a7`). 7 failed and 56 passed; each failure is an assertion that names the missing text. |
| `red-render.txt` | Before: the role render cases of the real-gc render test against the base fragment. 8 failed, each on the missing claim-read block. |
| `green-test-gascity.txt` | After: `make test-gascity` through the verify function, in a clean clone of the working copy. 1227 passed, 149 skipped, rc 0. |
| `green-python.txt` | After: the verify skill's full Python suite (fourteen directories), in a clean clone at `b8d1f568`. 3273 passed, 153 skipped, rc 0. |
| `green-render.txt` | After: the real-gc render tests (`GC_TEST_BIN`), in a clean clone at `b8d1f568`. 95 passed, rc 0. |

The Codex gate (class STANDARD) on `b8d1f568` gave no verdict. The hub
answered HTTP 429 (model_cooldown), and the lane stopped the run after 13
minutes. The record is kept with the city's private evidence.

Home and temporary paths in the logs are written as `<work>`, `<home>`,
`<lane>`, `<rig root>` or `<tmp>`.

In the two red logs, every line where pytest printed the repr of an expected
block is cut after the block's opening fence and marked `[repr trimmed]`:
8 lines in `red-render.txt` and 4 in `red-static.txt`. The repr writes the
fence's newline as a backslash and an `n`, written right before the `gc` of
`gc bd show`. `tests/test_no_bare_bd_commands.py` reads that as a bare `bd`
command and fails on the evidence itself. The text those lines held is the claim-read
block, which the tests pin.
