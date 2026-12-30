# gp-9zlm evidence: slack-mini post-message takes its text from a file

- START (main): `a67bc49869f5ad119fc3a350b2cc6e19f40ff29c`. Main had not moved
  at the claim, so the branch starts there. By the push, main was at
  `0b1af736090a408d0070f61c6df481f09eaee68f` (#146). That commit touches
  only slack-full and its own evidence, so the two share no file, and
  `git merge-tree` found no conflict. CI runs on the merge commit, so no
  merge was made.
- Commit 1, tests only (red): `7a160b44addc09dead544be577a5a6019ea5ac66`
- Commit 2, the change: `ff48fdb8a46521c70b5c1299c5d817ddbf10cd93`
- Commit 3, round 1 fixes (self-review): `1caff82c23b89a19b383a6775d4261800bfe6f9f`
- Commit 4, round 2 fixes (Codex): `ac771f49bbdc015a0f4f5eae84d052787d826091`
- Commit 5, round 3 fixes (Codex): `f2c19c4034212c30a370aeefeafe0a5e47b207a0`
- Commit 6, round 4 fix (Codex): `0c0e2e79146780474ea04365a213eccdfdd4df91`
- Commit 7, one more test: `324c93c2e0038ad4f3d7e72a7f9b3cdcfbb95db0` (the
  code and test head; the next commit adds only this folder)

Each check of record ran from a fresh `git clone` of the branch through the
`verify` function of `.claude/skills/verify/SKILL.md`, with Python 3.12
(pytest, PyYAML, jsonschema) and Node 24 first on PATH. macOS `/bin/sh` is
Bash in POSIX mode, and jq is 1.7.1. Machine paths in the transcripts read
`[checkout]`, `[tmp]`, `[home]` and `[node]`. Spaces at the ends of
lines and trailing blank lines were removed.

## What the tests run

`tests/test_slack_mini_post_message_body_file.py` runs the real command
with `sh`, the real jq and the real curl against a local HTTP server that
stands in for the adapter. Every program the command runs goes through a
logging shim on an otherwise empty PATH. The shim records each program's
arguments and environment (`export -p`). A marker in the awkward text must
appear in none of them. The PATH has no `printf`, so a shell that used an
external one would fail every test.

`tests/test_slack_mini_reply_taught_with_body_file.py` reads the README's
Outbound bullet and its "Replying in a thread" section, `help.md` and the
script's usage header.

## Red: commit 1

The two new test files at commit 1, where the command is still main's:
**31 failed, 9 passed** (exit 1; [red-7a160b44.txt](red-7a160b44.txt)).

- T1, byte for byte: every `--body-file` case failed. main answers
  `unknown argument: --body-file` with exit 2.
- T2, refusals: every case failed. main exits 2 here too, but its message
  names neither the path nor both flags, and the tests ask for both.
- T3, nothing else changes: the 9 that passed. These are `--text` (the same
  request bytes), the default URL route, the adapter error and the existing
  usage errors.
- T4, the teaching: every case failed. The first example is `--text` in all
  four places, and no place has the never-on-a-command-line sentence.

## Green at the head

- The two files at 324c93c2: **68 passed** (exit 0;
  [green-324c93c2.txt](green-324c93c2.txt)).
- The command file under dash, Homebrew Bash 5 and ksh93: **50 passed**
  each ([shells-324c93c2.txt](shells-324c93c2.txt)).
- `make test` at 324c93c2: Python **3297 passed, 132 skipped**. That is
  main's 3229 plus the 68 new tests, with no other change. Reachable failed
  the same one case as at main, the load-sensitive archive replay that the
  verify skill excludes; the machine was busy with other runs. With that case skipped,
  Reachable passed ([final-make-test.txt](final-make-test.txt),
  [final-reachable-skip.txt](final-reachable-skip.txt)). Runs at ff48fdb8,
  1caff82c and ac771f49 passed Reachable whole, that case included.

One run under ksh at f2c19c40 printed `1 failed, 46 passed` while three
other heavy runs shared the machine (load average above 60). Its name was
not captured. The next 27 runs did not fail: 9 under ksh alone, then 18 in
a loop of sh, dash and ksh ([flake-loop-r3.txt](flake-loop-r3.txt)).

## Each round's own red

Each round's new tests were also run against the code from before that
round, to show they catch what the round fixed:

| Transcript | Code under test | Failed | What failed |
| --- | --- | --- | --- |
| [r2-class-red-on-r1-script.txt](r2-class-red-on-r1-script.txt) | ff48fdb8 | 5 | a file named `-`, `/dev/stdin`, `/dev/fd/0`, U+FFFD, a missing jq (`cmp` was put back on the test PATH so that only the behaviour failed) |
| [r3-class-red-on-r2-script.txt](r3-class-red-on-r2-script.txt) | 1caff82c | 7 | 40,001 characters, exported names, the private-directory teaching |
| [r4-class-red-on-r3-script.txt](r4-class-red-on-r3-script.txt) | ac771f49 | 6 | allexport and xtrace from SHELLOPTS and from flags, the bounded read, a missing head |
| [r5-class-red-on-r4-script.txt](r5-class-red-on-r4-script.txt) | f2c19c40 | 2 | a read error after part of the file, a missing cat |

## Mutations

Each mutation run starts with the unmutated head, which must pass. A
mutation counts as killed only when a test fails by name.

- At 324c93c2: **20 of 20 killed** ([mutations-324c93c2.txt](mutations-324c93c2.txt)).
  The mutations: the body passed to curl as an argument; no U+FFFD check;
  the file read by the shell (`$(cat)`, and through `eval`); empty text
  accepted; both flags accepted; a directory or an unreadable file not
  checked; `--text` sent as compact JSON; the checks reading the path a
  second time; no length check; length counted in code points; no `unset`;
  `set +a +x` removed, or only one half kept; the file read whole; head's
  result ignored; a jq failure taken as a read error; no jq check.
- Earlier heads: [mutations-ff48fdb8.txt](mutations-ff48fdb8.txt) (7 of 9;
  the two survivors led round 1 to assert each refusal's reason),
  [mutations-1caff82c.txt](mutations-1caff82c.txt) (11 of 11),
  [mutations-ac771f49.txt](mutations-ac771f49.txt) (14 of 14) and
  [mutations-f2c19c40.txt](mutations-f2c19c40.txt) (18 of 18).

## Reviews

The class is SAFETY: the review is clean only with no finding at any
severity. Rounds:

1. A fresh reviewer on the build's own model at ff48fdb8: 0 CRITICAL, 0
   MAJOR, 2 MINOR, 4 NOTE, all fixed in 1caff82c
   ([self-review-r1.md](self-review-r1.md)).
2. Codex (gpt-6.2-astra, `codex review --base origin/main`) at 1caff82c:
   P1, P2, P2, P3 ([codex-r2-review.txt](codex-r2-review.txt)).
   - P1, Slack cuts a text past 40,000 characters short: FIXED ac771f49.
   - P2, reply files readable by others: FIXED ac771f49 (the teaching).
   - P3, an exported `body` handed the reply to child environments: FIXED
     ac771f49.
   - P2, a FIFO swapped in between the regular-file check and the read
     makes the read wait: NOT FIXED, a ruling is asked. A POSIX shell
     cannot open a file without blocking. To swap the file, someone needs
     write access to the reply's directory, which the teaching now makes
     the user's own; that user can already change the reply itself.
3. Codex at ac771f49: P1, P1, P2, P3 ([codex-r3-review.txt](codex-r3-review.txt)).
   - P1, inherited allexport: FIXED f2c19c40.
   - P1, inherited xtrace: FIXED f2c19c40.
   - P2, the file was read whole before the length check: FIXED f2c19c40.
   - P3, the missing-tool test failed on a host with no jq: FIXED f2c19c40.
   - The two P1 are the same class as round 2's P3: shell state the caller
     hands down. That P3 was not blocking, and one test now covers the
     whole class.
4. Codex at f2c19c40: P1, P2 ([codex-r4-review.txt](codex-r4-review.txt)).
   - P2, a read error after part of the file posted that part: reproduced
     by a test and in this round's own change, so FIXED 0c0e2e79.
   - P1, a `/bin/sh` whose `printf` is not a builtin would put the body in
     an argument list: PRECONDITION, not fixed. The `/bin/sh` of macOS
     (Bash) and of Debian and Ubuntu (dash) have a builtin `printf`, and
     so do ksh93 and busybox ash. The tests prove it for the shells they
     run, since their PATH has no `printf`. The lines are from rounds 0
     and 1, not round 4.

From round 4 on, the review rules allow no fifth round without the
mayor, so none was run.

## Main itself

`make test` at START in a clean clone: Python **3229 passed, 132 skipped**.
Reachable failed one case, `review 4: archive replay advances in bounded
chunks without dropping rows` (spawnSync ETIMEDOUT). The verify skill
excludes that case because it times out on the unchanged base, and CI does
not run Reachable. With that case skipped, Reachable passed at START
([base-make-test.txt](base-make-test.txt),
[base-reachable-skip.txt](base-reachable-skip.txt)).

## Version line

`tests/test_pack_release_compat.py` tests the registry's latest releases,
not pack content, and no check asks for a version line when a pack
changes. Earlier slack-mini changes (#283, #492) added CHANGELOG entries
under `[Unreleased]` without a bump. This change does the same: one
Security entry, and `pack.toml` stays at 0.1.0.

## Other reply commands

None in this repository takes outside text only on a command line. Each
has a file form: gchat (`--body-file`), slack-channel and slack-full
(`--body-file`), discord (`--body-file`), github `comment-issue`
(`--body-file`), wecom (`--text-file`) and whatsapp (`--text-file`,
`--caption-file`).
