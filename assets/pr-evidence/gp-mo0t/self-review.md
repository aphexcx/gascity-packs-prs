# Independent read of the change (in place of a Codex round)

No Codex seat serves until 2026-12-03, so no Codex round ran. One separate model session (Opus, a fresh context) read the diff 36a90f0b..b0211f69. It got the requirements and the code, not the lane's conclusions, and wrote nothing into the lane. It ran these in its own scratch copy:

- the test file at b0211f69: 59 passed;
- the new tests against the pack of 36a90f0b: 28 failed;
- the step 2, step 5 and start tests with dash as the shell, as on Ubuntu: 26 passed;
- step 2 and step 5 pasted into `zsh -f -i` and `bash --norc -i` on a pty: a failed checkout ends with status 128 and the shell stays alive, and the `!` in the awk line raises no history-expansion error;
- real Go 1.27.3: `-buildvcs=true` on the command line beats `GOFLAGS=-buildvcs=false`, and `vcs.revision` is the full 40-character commit;
- `dcg test --stdin --dialect posix` on the page's 10 blocks: all pass.

It found no blocker and no major: 4 minor findings and 3 notes. Each one's outcome is below. The fixes are in e2e9890f.

| # | Level | Where | Finding | Outcome |
|---|---|---|---|---|
| 1 | MINOR | README step 5 | The awk started over only at `start` and at a line with no time. If gc stops the old agent (it logs `stop`) and then cannot launch the new process, the log ends start, published, stop, and the old published line still shows. | FIXED e2e9890f: it also starts over at `stop`. New case: a log that ends with the stop line shows nothing. |
| 2 | MINOR | tests, BuildStep.run | Nothing checked that the mayor's shell outlives the block. Plain lines with `set -e`, or `|| exit 1`, passed every build-step test, yet either would close the mayor's terminal. | FIXED e2e9890f: a line runs after the block in the same shell and reports its status. A run without that line fails, and so does a clean run that leaves `set -e` on (mutants m10, m11). |
| 3 | MINOR | README step 2 | The pin check ignored `vcs.modified`. A tree that differs from the commit (autocrlf, filters) passed, and "built from the commit" claimed too much. | FIXED e2e9890f: a second check requires `vcs.modified=false`, and the page names it. New case: a program built from changed files prints no help. |
| 4 | MINOR | README step 2 text | "that command says why" is false for the commit check: grep prints nothing. | FIXED e2e9890f: the page says git and go say why, the two checks say nothing, and if nothing prints after the build, the program was not built from that commit unchanged. |
| 5 | NOTE | CI | CI runs on ubuntu-latest and installs only ripgrep, so the zsh cases may be skipped there. dash passed every case. | LEFT: a change to CI is outside this ticket. The zsh cases run on macOS, where zsh is the shell a mayor pastes into; all of them pass there (t-mail-relay.txt). |
| 6 | NOTE | README step 5 | The patterns were not anchored: a filed mail's id with ` published key-id=` inside it would show as the proof line. | FIXED e2e9890f: the line matches the event word, the second field (`$2 == "published"`, `"start"`, `"stop"`). New case for it. |
| 7 | NOTE | gp-dvgf probe.txt | The scrubbed fragment of the scratch key's id stays in main's history at 36a90f0b. | LEFT: the history is not rewritten. It is a scratch key of a made-up city. |

Each fixed finding has a mutant that undoes it, and the tests kill all 18 mutants (mutations.txt).
