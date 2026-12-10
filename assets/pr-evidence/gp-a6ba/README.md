# Evidence for gp-a6ba

In the WhatsApp skill's section on the 24-hour window, the rule on the update template ended with "Never a nudge, never a reminder, never a check-in." Read alone, that sentence forbade the nudges the window-keeper section asks for. A founder picked the new words: the line now reads "A template is never a nudge, a reminder or a check-in."

- Base: origin/main c8ca883f.
- Head of the change: ad2e7018. The evidence commit adds only this folder.
- Model: claude-opus-5-5.

## Commits

| Commit | What |
| --- | --- |
| 8e7c2b3c | Tests first: the rule row and the keeper row. |
| 4dd39712 | The skill's one line, and the changelog section. |
| ad2e7018 | The rule row tightened after the self-review: one MINOR and three NITs (`self-review.md`). |

## Diffs (`--unified=0`)

- `skill-diff-base-head-u0.txt`: the skill, base to head. One line changes, line 151.
- `changelog-diff-base-head-u0.txt`: one section added at the top.

`git diff --name-only c8ca883f ad2e7018` lists three files: `tests/test_texting_rules.py`, `whatsapp/CHANGELOG.md` and `whatsapp/skills/whatsapp/SKILL.md`. The template fragment, the adapter, the gateway, the doctor, `pack.toml` and the README do not change.

## Runs

Every run below used the verify skill's function from main, copied verbatim into a bash script. Each ran in a clean clone of this branch with:

- Node 24 and Python 3.12 (with pytest, PyYAML and jsonschema) first on PATH;
- `GC_TEMPLATE` unset.

Local paths in these files are replaced by placeholders (`<home>`, `<work>`, `<clone ...>`, `<tmpdir>`, `<venv>`, `<toolchain>`).

The rows invocation is `verify python3 -m pytest tests/test_texting_rules.py::test_whatsapp_the_rule_on_the_update_template_is_the_templates tests/test_texting_rules.py::test_whatsapp_the_window_keeper_still_sends_its_nudges -v -p no:cacheprovider`. The file invocation is `verify python3 -m pytest tests/test_texting_rules.py -q -p no:cacheprovider`.

Red runs:

| File | Tree | Invocation | Result |
| --- | --- | --- | --- |
| `runs/red-rows-8e7c2b3c.txt` | 8e7c2b3c: the first rows, the base skill | rows | 1 failed, 1 passed. The rule row names both problems: the new sentence stands 0 times, and the old one is still there. The keeper row passes, by design. |
| `runs/red-file-8e7c2b3c.txt` | 8e7c2b3c | file | 1 failed, 84 passed. |
| `runs/red2-rows-ad2e7018-base-skill.txt` | ad2e7018's rows with the base skill laid over (blob b3a68470) | rows | 1 failed, 1 passed. The rule row names all four problems. |
| `runs/red2-file-ad2e7018-base-skill.txt` | the same | file | 1 failed, 84 passed. |

Green runs:

| File | Tree | Invocation | Result |
| --- | --- | --- | --- |
| `runs/green-rows-ad2e7018.txt` | ad2e7018 | rows | 2 passed. |
| `runs/green-file-ad2e7018.txt` | ad2e7018 | file | 85 passed. |
| `runs/probes-ad2e7018.txt` | ad2e7018 with 16 mutations of the skill, one at a time | the two rows, by the same Python and pytest, outside the function | 16 of 16 caught: each mutation turns the expected row red, and the unmutated skill passes both rows before and after. Each mutation is listed in `runs/probes-script.txt`. |
| `runs/full-python-ad2e7018.txt` | ad2e7018 | `verify python3 -m pytest tests contributing-to-gascity/tests gascity/tests discord/tests github/tests oversight-rig/tests slack-full/tests slack-channel/tests pr-pipeline/tests profiler/tests whatsapp/tests gchat/tests scripts/tests follow-through/tests marketplace/tests -q -p no:cacheprovider` | 3361 passed, 154 skipped, 11049 subtests passed, exit 0. |
| `runs/gascity-1-ad2e7018.txt` | ad2e7018 | `verify make test-gascity 'PYTEST_ARGS=-q -p no:cacheprovider'` | 1 failed, 1229 passed, 149 skipped, 10807 subtests passed, exit 2, in 14 minutes. The one failure is `test_city_claim_command_preserves_unreadable_claim_after_bounded_retries`: its subprocess deadline of 2 seconds expired. |
| `runs/claim-alone-{1..5}-ad2e7018.txt` | ad2e7018 | `verify python3 -m pytest gascity/tests/test_formula_assets.py::FormulaAssetTests::test_city_claim_command_preserves_unreadable_claim_after_bounded_retries -q -p no:cacheprovider`, five times | 1 passed each time, in 0.97 to 1.20 seconds. |
| `runs/gascity-2-ad2e7018.txt` | ad2e7018 | `verify make test-gascity 'PYTEST_ARGS=-q -p no:cacheprovider'`, again | 1230 passed, 149 skipped, 10807 subtests passed, exit 0, in 10 minutes. |
| `runs/reachable-1-ad2e7018.txt` | ad2e7018 | `verify -C reachable/test node --test --test-skip-pattern '^review 4: archive replay advances in bounded chunks without dropping rows$'` | 219 tests: 215 pass, 3 fail, 1 skipped (the excluded case), exit 1. The failures are `chunked archive` (its state file was not yet written, at 2.3 seconds), its parent test, and `review: the archive row budget excludes the bytes used to identify the old cursor` (2.5 seconds). |
| `runs/reachable-two-files-alone-ad2e7018.txt` | ad2e7018 | the same, naming `empty-replay.test.cjs retention-review.test.cjs` | 35 tests: 35 pass, exit 0. |
| `runs/reachable-2-ad2e7018.txt` | ad2e7018 | the Reachable invocation, again | 219 tests: 218 pass, 0 fail, 1 skipped, exit 0. |

The first Gas City and Reachable runs went at a host load average of about 53 on 32 cores, while other work ran on the host. The load at each rerun is in `runs/log-1-head-records.txt` and `runs/log-2-isolation-reruns.txt`. The `reachable/` and `gascity/` trees are the same objects at the base and the head (`reachable` 3dc9c7dd, `gascity` 7396ccca), so this change cannot reach either failure. The verify skill calls Reachable load-sensitive. The claim test's 2-second deadline has timed out under load before.

## The sibling change on the same files

A sibling change, gp-dlr3 (draft #165 at d53d0c42), also adds rows to `tests/test_texting_rules.py`, changes other lines of the skill, and adds its own section at the top of `whatsapp/CHANGELOG.md`. `git merge-tree` of ad2e7018 and d53d0c42 conflicts only in `whatsapp/CHANGELOG.md`; the test file and the skill merge cleanly. In a scratch clone, with the conflict resolved by keeping both sections byte for byte, the merged tree passes `verify python3 -m pytest tests/test_texting_rules.py whatsapp/tests -q -p no:cacheprovider`: 192 passed (`runs/merge-with-gp-dlr3-texting-and-whatsapp.txt`). That merge is not part of this branch.

## Review

`self-review.md`: a fresh reviewer on the builder's own model read the whole diff at 4dd39712. It found 0 BLOCKER, 0 MAJOR, 1 MINOR and 4 NIT, and the file gives the outcome of each. A review by another model family follows the pull request.
