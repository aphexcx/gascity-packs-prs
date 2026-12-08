# gp-tvcx evidence

The ticket: the worker fragment gives the lane boundary test and the claimed
bead's read as literal commands that the shell guard passes.

| file | what it holds |
|---|---|
| `01-measure.md` | The measure-first pass. (a) each candidate form under the installed guard, with its verdict; (b) the fields read at each place the fragment orders a read, with their projections; (c) jq on citadel and in the box image, and the fallback; (d) the roles that render the fragment and the tests that pin it. |
| `02-real-use.md` | The block and the projections run in a lane as written, one call per line, under the live hook. |
| `03-review.md` | The independent read before the commit (a fresh Claude subagent; the Codex hub was cooling down), its findings and what changed for each. |
| `red-static.txt` | Before: the new tests against the base fragment (`0f5ec0a7`), 7 failed and 54 passed. |
| `red-render.txt` | Before: the real-gc render test against the base fragment. |
| `green-test-gascity.txt` | After: `make test-gascity` through the verify function, in a clean clone. |
| `green-python.txt` | After: the full Python suite of the verify skill, in a clean clone. |
| `green-render.txt` | After: the real-gc render tests (`GC_TEST_BIN`), in a clean clone. |

Home and temporary paths in the logs are written as `<work>`, `<lane>`,
`<rig root>` or `<tmp>`.
