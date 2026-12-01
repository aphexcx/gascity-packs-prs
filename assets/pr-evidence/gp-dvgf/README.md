# gp-dvgf evidence: the mail-relay pack

- START: f45e6e5675317d91af2bd6fccf7f0a2018f28f63 (main at claim)
- Last commit before this evidence: adcefc1cfe630c4ba0cb2ac0520668e1dec72694
- Commits: 28a1931c (tests, red), 66d54c2b (the pack), adcefc1c (self-review fixes), then this folder.
- The agent the pack runs: gc-mail-relay of the gc fork at 895cf97a2d6993e791003dc1cb8f0d16a1130e69, the commit the install page names.

## The three files

- `mail-relay/pack.toml`: declares one private proxy_process service, mail-relay, whose command is the start script and whose health path is /healthz.
- `mail-relay/run.sh`: finds the program and its settings file (the variables, else the service's own folder, else PATH for the program) and execs `gc-mail-relay run --config <settings>`, or prints one line naming what is missing and exits 1.
- `mail-relay/README.md`: the install page a city's mayor follows alone, each step with the line that shows it worked.

## Checks of record

Python 3.12.13 with pytest 9.2.0; checks run through the verify skill's `verify` function, copied from `.claude/skills/verify/SKILL.md` at START. "Clean clone" is a fresh local clone of the branch: the lane worktree holds old ignored copies of the repository under `.gc/`, which one repository test walks (see lane-test-gascity.txt).

| Command | Where, at | Result | Transcript |
|---|---|---|---|
| `python -m pytest tests/test_mail_relay_pack.py -q -p no:cacheprovider` (red, before the pack) | lane, tests of 28a1931c | 4 failed, 15 errors, exit 1: every case, the pack absent | red.txt |
| `verify python3 -m pytest tests/test_mail_relay_pack.py -q -p no:cacheprovider` | clean clone, adcefc1c | 26 passed, exit 0 | t-mail-relay.txt |
| `python mutate.py` (20 mutants of run.sh, each one string replacement; the git-tracking test deselected in the copies) | lane, adcefc1c | 20 of 20 killed | mutations.txt |
| `verify make test-gascity 'PYTEST_ARGS=-q -p no:cacheprovider'` | clean clone, adcefc1c | 1166 passed, 128 skipped, 10806 subtests passed, exit 0 | test-gascity.txt |
| `verify python3 -m pytest tests contributing-to-gascity/tests gascity/tests discord/tests github/tests oversight-rig/tests slack-full/tests slack-channel/tests pr-pipeline/tests profiler/tests whatsapp/tests gchat/tests scripts/tests follow-through/tests -q -p no:cacheprovider` | clean clone, adcefc1c | 3211 passed, 132 skipped, 11046 subtests passed, exit 0 (10m49s) | full-python.txt |
| `verify make registry-format-validate` | clean clone, adcefc1c | `registry.toml: ok`, exit 0 | registry-format.txt |
| `verify python3 validate_registry.py --require-git` | clean clone, adcefc1c | `registry.toml: ok`, exit 0 | registry-git.txt |
| `verify make test-gascity 'PYTEST_ARGS=-q -p no:cacheprovider'` | lane, 66d54c2b | 1 failed, 2616 passed, exit 2: `test_the_superseded_pipeline_is_gone_from_every_asset` walks every file under the root and found 81 old ignored copies of that test file under the lane's `.gc/`, left there by earlier tickets; the same test passes in the clean clone (7 passed, default-branch-clean.txt) | lane-test-gascity.txt |
| `gc lint mail-relay` (gc of the fork at 895cf97a2d) | lane, adcefc1c | ok, exit 0 | gc-lint.txt |
| A4: `git grep -n -E 'curl\|wget\|git clone\|go build\|go install\|sudo' -- mail-relay/run.sh` | lane, adcefc1c | prints nothing, exit 1 | a4-grep.txt |
| C5: `git diff --stat START..HEAD` | lane, adcefc1c | 4 files: mail-relay/README.md, mail-relay/pack.toml, mail-relay/run.sh, tests/test_mail_relay_pack.py; at the branch head C5 adds this folder, assets/pr-evidence/gp-dvgf/, and nothing else | c5.txt |

The verify skill names no check for a shell script or a pack's README beyond the root tests; the lint, the A4 grep and the page checks below are this ticket's own.

## The real program

The agent, built offline at 895cf97a2d with `CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off go build ./cmd/gc-mail-relay` (Go 1.27.3, darwin/arm64), run through the start script as gc runs a service: from a copy of the pack folder with the GC_SERVICE_* and GC_CITY variables set. Loopback only: the relay and city API addresses are 127.0.0.1 ports nothing listens on.

- probe.txt (run.sh of 66d54c2b): the refusal line with nothing in place; `--help` lists keygen, run and send; keygen makes a 0600 `.key` and a `.statement`, and refuses a second time; the started process becomes `gc-mail-relay run --config <svc>/settings.toml` (exec); `GET /healthz` on GC_SERVICE_SOCKET answers 200; the log's start line.
- pagecheck-zsh.txt and pagecheck-bash.txt (README.md and run.sh of adcefc1c): the page's step 3 and step 4 blocks as written, under zsh and under bash, in a scratch city folder, with only the two `/path/to/` placeholders swapped for scratch keys; settings.toml at 0600 with full paths, a second run of step 3 leaves it as it was, the peer key loads (`peers=1`), and the service then answers `/healthz` 200.

## A5, the install page, read line by line

- a5-page-blocks.txt: each of the page's ten shell blocks through the shell guard's own tester (`dcg test --stdin --dialect posix`): all allowed. No `sudo` on the page.
- a5-settings.txt: the twelve keys of the page's table and the nine of its settings file are all the agent's settings by the same name; the agent's thirteenth, `config`, is what the start script passes as `--config`, and the page says so.
- Every command on the page is a gc, git, go, shell or the agent's own command run as the city's user in the city's folder; none writes a launchd or systemd file.
- public-scan.txt: no added line and no commit message matches one pattern of our city, box, person and host names, home and temp paths, chat ids and timestamps, tokens and private keys (the pattern is kept outside this repository, since it names them). The page names only `https://relay.example.com`, the loopback API address and the two public repositories it must name.

## Review

- self-review.md: the self-review's sixteen findings (0 blocker, 0 major, 5 minor, 11 notes), one outcome each, all fixed in adcefc1c.
- Codex round: not run. Two tries, at 06:38Z and 06:57Z, both stalled at the start: the Codex account was at its usage limit until about 2026-12-03 21:08Z. The trailer carries the substitute form.

## Not checked

- The pack imported into a city and started by gc's controller (lanes never import a pack into a city; installs are tickets 9 and 11). CI's `gc lint` loop and the maintained-pack stand-up do not list mail-relay.
- A real relay: no `published key-id=` line was seen.
- Step 2's clone from GitHub and its module download.
- Linux, locally.
