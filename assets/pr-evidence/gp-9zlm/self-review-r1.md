# Round 1: self-review at ff48fdb8

A fresh reviewer on the build's own model (Claude Opus 5.5) read the whole diff
`a67bc498..ff48fdb8` at the SAFETY class, graded by REVIEW.md on main. It ran
the two new test files on macOS (jq 1.7.1, BSD cmp) and on Linux (Ubuntu
24.04 with dash and GNU cmp; Ubuntu 22.04 with jq 1.6; Alpine with busybox
cmp; jq 1.8.1), and the tests against main's script (31 failed, 9 passed).

Verdict: CRITICAL 0, MAJOR 0, MINOR 2, NOTE 4. Every finding was fixed in
1caff82c.

| # | Grade | Finding | Outcome |
| --- | --- | --- | --- |
| 1 | MINOR | The UTF-8 round trip `cmp -s -- - "$body_file"` read the path a second time. When the path named standard input (a file named `-`, `/dev/stdin`, `/dev/fd/0`), GNU cmp compared stdin with itself and sent bytes jq had replaced, and BSD cmp refused valid text. | FIXED 1caff82c. Class: the body file was read more than once, so what was checked could differ from what was sent. jq's `--rawfile` is now the only read, and every check runs on the text jq read. `cmp` is gone. Tests: a file named `-`, `/dev/stdin` and `/dev/fd/0`, valid and not. |
| 2 | MINOR | Every example taught one fixed relative path, `reply.txt`. A failed write, or a shell in another directory, could post an older reply, and the file stayed behind. | FIXED 1caff82c. Every place that teaches the reply now says: a new file for each reply, its absolute path, removed once posted. A test checks all four places. |
| 3 | NOTE | The heredoc in help.md was indented, so copied as shown its `    EOF` never ended it. | FIXED 1caff82c. The heredoc is at the left margin, and the teaching test checks for a bare `EOF` line. |
| 4 | NOTE | A missing jq or cmp was blamed on the file. | FIXED 1caff82c. cmp is gone. A missing jq is named, with exit 127, which is what `set -e` gave before. |
| 5 | NOTE | The path was opened three times: by the checks, by jq and by cmp. | FIXED 1caff82c, by the same change as 1. |
| 6 | NOTE | One existing-error assertion could not tell "--text is required" from the new "--body-file or --text is required". | FIXED 1caff82c. The existing usage errors are asserted as whole stderr lines. |
