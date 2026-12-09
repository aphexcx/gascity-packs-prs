# Evidence for gp-kdqx

This change adds the postmortem note's lines to the end of the `blocked` or `abandoned` bullet in `gc-role-worker`'s Close section.

- Base: origin/main 0f5ec0a7.
- Head of the change: f53b5d84. The evidence commit adds only this folder.
- Model: claude-opus-5-5.

## Commits

| Commit | What |
| --- | --- |
| 43d5b9ec | Tests first, for the staged twelve lines. |
| b185529a | The staged twelve lines, word for word. |
| 4b318f65 | Two tests tightened after the self-review (NIT 5). |
| 25eef602 | Tests for the two phrases the mayor's ruling changed. |
| f53b5d84 | The two ruled phrases. |

## Diffs (`--unified=0`)

- `template-diff-base-head-u0.txt`: the template, base to head. It adds 15 lines after line 287 and removes none.
- `staged-vs-ruled-u0.txt`: the city's staged twelve lines against the lines in the template. Only the two ruled phrases differ.

## Runs

Every run below used the verify skill's function from main, copied verbatim into a bash script. Each ran in a clean clone of the lane branch with:

- Node 24 and Python 3.12 (with pytest, PyYAML and jsonschema) first on PATH;
- `GC_TEMPLATE` unset.

Run lines show `verify ...` as the skill writes it. The real-gc render runs add `env GC_TEST_BIN=<gc>` inside the function's clean environment.

Local paths in these files are replaced by placeholders (`<home>`, `<tmp>`, `<lane>`, `<clone ...>`).

The static invocation is `verify python3 -m pytest tests/test_gc_role_worker_fragment.py gascity/tests/test_guard_block_fragment.py -q -p no:cacheprovider -rf`. The render invocation is `verify env GC_TEST_BIN=<gc> python3 -m pytest tests/test_gc_role_prompt_integration.py -q -p no:cacheprovider -rf`, run alone.

Red runs:

| File | Tree | Invocation | Result |
| --- | --- | --- | --- |
| `runs/red-static-43d5b9ec.txt` | 43d5b9ec: first tests, base template | static | 9 failed, 60 passed. Each new row fails because the note text is missing. |
| `runs/red-render-43d5b9ec.txt` | 43d5b9ec | render | 17 failed, 78 passed. All 17 fail at `tests/test_gc_role_prompt_integration.py:268`, the lines check, in every pack's worker render. |
| `runs/red-static-base-overlay-4b318f65.txt` | 4b318f65 tests with the base template laid over (sha256 bc2869b2e380) | static | 9 failed, 60 passed. |
| `runs/red-static-staged-words-25eef602.txt` | 25eef602: ruled tests, staged words | static | 13 failed, 59 passed. The 12 postmortem rows fail, plus the guard-block test, which now reads the bullet up to the ruled opener. |
| `runs/red-static-base-overlay-25eef602.txt` | 25eef602 tests with the base template laid over | static | 12 failed, 60 passed. All 12 new rows fail; the guard-block test passes at the base. |
| `runs/red-render-staged-words-25eef602.txt` | 25eef602 | render | 17 failed, 78 passed, all at `:268`. |

Green runs:

| File | Tree | Invocation | Result |
| --- | --- | --- | --- |
| `runs/green-static-4b318f65.txt` | 4b318f65 (staged words, staged tests) | static | 69 passed. |
| `runs/green-static-f53b5d84.txt` | f53b5d84 | static | 72 passed. |
| `runs/gascity-f53b5d84.txt` | f53b5d84 | `verify make test-gascity 'PYTEST_ARGS=-q -p no:cacheprovider'` | 1228 passed, 149 skipped, 10807 subtests passed, exit 0. |
| `runs/full-python-f53b5d84.txt` | f53b5d84 | `verify python3 -m pytest tests contributing-to-gascity/tests gascity/tests discord/tests github/tests oversight-rig/tests slack-full/tests slack-channel/tests pr-pipeline/tests profiler/tests whatsapp/tests gchat/tests scripts/tests follow-through/tests -q -p no:cacheprovider` | 3274 passed, 153 skipped, 11049 subtests passed, exit 0. |
| `runs/reachable-f53b5d84.txt` | f53b5d84 | `verify -C reachable/test node --test --test-skip-pattern '^review 4: archive replay advances in bounded chunks without dropping rows$'` | 219 tests: 218 pass, 0 fail, 1 skipped (the excluded case), exit 0. |
| `runs/green-render-f53b5d84.txt` | f53b5d84 | render | 95 passed, exit 0. |

A first run of the long checks at 4b318f65 was stopped part-way when the mayor's ruling arrived. It is not kept, and every long check above ran again at f53b5d84.

## Reviews

- `self-review.md`: the same-model self-review, with every finding and its outcome, and the delta read after the ruling.
- `codex-r1.txt` and `codex-r1-429.txt`: the Codex round. The hub answered HTTP 429 (all seats cooling down until about 2026-12-10), so the round gave no verdict and the lane ended it at 14:14:11Z. The mayor's gate at the READY stands in for it.
