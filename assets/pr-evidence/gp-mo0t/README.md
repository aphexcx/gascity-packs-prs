# gp-mo0t evidence: the mail-relay install page's build step

- START: 36a90f0bf5b22e4762264d34ac3f71f25ed24f26 (main at claim: #144 merged)
- Code head: e2e9890f (the last commit before this folder)
- Commits:
  - e84a0850: tests, red.
  - 6b5d601f: the page, run.sh, and one line of gp-dvgf's probe.txt.
  - b0211f69: two more step 5 cases.
  - e2e9890f: fixes from the independent read.
  - Then this folder.
- e2e9890f's message says "the 13 new cases". The file gained 21 cases in that commit; 13 is how many of them fail against the page at b0211f69. History is not rewritten.

## What it fixes

The second read of #144 found one minor problem (finding 1) and several notes. In step 2 of mail-relay/README.md, the clone, the checkout of the pinned commit and the build were three separate lines. A failed checkout still built a program and put it in the service's folder, and the step's check passed. Step 2 is now one `&&` chain:

1. clone;
2. checkout;
3. `go build -buildvcs=true`;
4. `go version -m` of the program in the service's folder, grepped for `vcs.revision=$GC_FORK_REV`;
5. the same for `vcs.modified=false`;
6. the help.

Notes taken:

- 2: the start tests' stand-in records `$0`.
- 3: step 5's line reads only after the newest start.
- 4: run.sh names a `GC_MAIL_RELAY_BIN` path that is there but cannot run as "not an executable file".
- 6: probe.txt.

Note 5 (`exec --`) was not asked for and is left as it was.

## Checks of record

Python 3.12.13 with pytest 9.2.0. Checks ran through the verify skill's `verify` function, copied from `.claude/skills/verify/SKILL.md` at START. "Clean clone" is a fresh local clone of the branch.

| Command | Where, at | Result | Transcript |
|---|---|---|---|
| `python -m pytest tests/test_mail_relay_pack.py -q -p no:cacheprovider --tb=no -rf` (red) | clone, e84a0850 | 25 failed, 28 passed, exit 1. With the checkout failing, the old block exits 0 and prints the help. | red.txt |
| the same, with the two cases of b0211f69 against the page of e84a0850 | clone | 3 failed (the program's refusal, under sh, bash and zsh) | red.txt |
| the tests of e2e9890f against mail-relay/ of b0211f69 | scratch copy | 13 failed, 66 passed, exit 1 | red-r2.txt |
| `verify python3 -m pytest tests/test_mail_relay_pack.py -q -p no:cacheprovider` | clean clone, e2e9890f | 80 passed, exit 0 | t-mail-relay.txt |
| `python mutate.py`: 18 mutants, each one string replacement in mail-relay/; the git-tracking test deselected in the copies | lane, e2e9890f | 18 of 18 killed | mutations.txt |
| `verify make test-gascity 'PYTEST_ARGS=-q -p no:cacheprovider'` | clean clone, e2e9890f | 1220 passed, 128 skipped, 10806 subtests passed, exit 0 (7m43s) | test-gascity.txt |
| `verify python3 -m pytest tests contributing-to-gascity/tests gascity/tests discord/tests github/tests oversight-rig/tests slack-full/tests slack-channel/tests pr-pipeline/tests profiler/tests whatsapp/tests gchat/tests scripts/tests follow-through/tests -q -p no:cacheprovider` | clean clone, e2e9890f | 3265 passed, 132 skipped, 11046 subtests passed, exit 0 (14m24s) | full-python.txt |
| every sh block of the page through `dcg test --stdin --dialect posix` | lane, e2e9890f | 10 of 10 ALLOWED; no `sudo` on the page | page-blocks.txt |

The first Gas City run, at b0211f69 while other jobs loaded the machine, failed one test: `gascity/tests/test_formula_assets.py::FormulaAssetTests::test_city_claim_command_bounds_ambiguous_hook_failures_without_drain_ack`, a two-second subprocess timeout in the claim command's test, outside mail-relay. Run alone it passed at main (36a90f0b) and at b0211f69 (claim-alone-main.txt, claim-alone-head.txt), and it passed in both full runs at e2e9890f above.

The root Go package embeds only gastown and gascity, so it has no Go check here. No registry or pack manifest changed.

## The real block

Step 2's block was taken from the page by the same rule the tests use and run as written: a real clone from GitHub and a real build with Go 1.27.3 on darwin/arm64. It ran in a fresh scratch folder laid out as a city's folder. That folder is not a city, and nothing was installed on any city.

- realbuild-zsh.txt and realbuild-bash.txt: under zsh and under bash, the block prints `vcs.revision=895cf97a2d6993e791003dc1cb8f0d16a1130e69`, then `vcs.modified=false`, then the help listing keygen, run and send. Exit 0.
- realfail-zsh.txt: the same block with one line changed, `GC_FORK_REV` set to a commit the clone cannot have, and a program from an earlier build already in the service's folder. The run stops at the checkout (`fatal: unable to read tree`, exit 128). Nothing is built, nothing prints after that line, and the earlier program's sha256 is the same before and after.

## Review

- self-review.md: one independent read by a separate model session, with no blocker and no major: 4 minor findings and 3 notes. Five were fixed in e2e9890f. Two were left, with reasons.
- Codex round: NOT RUN. No Codex seat serves until 2026-12-03.

## Public repository

public-scan.txt covers this folder's files, every added line and every commit message. It matches them against one pattern kept outside the repository, because the pattern names our city, box and person names, home and temp paths, chat ids, tokens and private keys. 0 matches.

## Not checked

- An install on a city, or the service started by gc's controller. Both are out of scope.
- Linux, locally. The independent read ran the page and start tests with dash; CI runs the tests on Ubuntu, where the zsh cases may be skipped.
- A real relay: step 5's line was checked only on written logs.
