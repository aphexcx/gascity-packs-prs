# gp-tvcx: the independent read before the commit

The Codex hub was cooling down (HTTP 429, model_cooldown, with a reset about
49 hours after 2026-12-07 23:52Z). So before the commit I asked a fresh
Claude subagent for a read. It got the requirements and the uncommitted
diff, not my conclusions, and it had read-only access to the lane.

This read is not the Codex gate and not the mayor's Fable read; both still
follow. The subagent found two MAJOR issues, five MINOR ones and five NITs.

## MAJOR

**1. The bead file was written before the lane was proven.**

- The save comes right after the claim. The fragment already says to prove
  the lane before any write.
- In a session outside a gc-made lane, `$GC_DIR` is the rig root, and three
  of the four rig roots measured have a `.gc` folder. The save would land in
  the rig checkout.
- In a lane two sessions share, one could act on the other's bead.

Fixed:

- The fragment now says to save nothing when `$GC_DIR` is the rig root
  itself; such a session reads the output whole.
- Every projection prints the bead's `id`, and later reads "read the id
  first: a file that names another bead is not yours to act on".

**2. The description read depended on the comment read.**

The fragment itself says some stores do not serve comments. With
`--include-comments` refused, the save failed and the description was never
read. The named fallback ran the same refused command again.

Fixed: when gc refuses `--include-comments` because the store does not
serve comments, save without it and skip the comments `jq`. A fixture test
shows that the comments projection prints nothing, with no error, for a bead
saved without comments.

## MINOR

**3. `pwd -P` depends on the shell's current folder.**

- It gave a wrong pass for a `$GC_DIR` that is a folder inside a lane.
- `git -C ""` runs in the current folder, so an empty `$GC_DIR` passed too.

Fixed:

- The block is now five lines: `printf '%s\n' "$GC_DIR" "$GC_RIG_ROOT"`
  shows an empty variable, and `--show-prefix` prints an empty line only
  when `$GC_DIR` itself is the top level.
- A scratch-rig test runs the five lines and covers both cases.
- `printenv GC_DIR GC_RIG_ROOT`, the subagent's own suggestion, prints only
  its first name on macOS, so it is not used.

**4. Two new sentences clashed with recipes the prompt gives whole.**

"One literal command per call" and "never feed one command's output into
another's arguments" clash with `WORK_COMMIT=$(git rev-parse HEAD)` and
`for candidate in $(gc import list ...)`.

Fixed:

- The comparison sentence now ends "not by feeding one command's output
  into another's arguments", so it speaks of the comparison only.
- The standing git sentence keeps the ticket's words and adds "a recipe
  this prompt gives as one block runs as one call, as written".

**5. A failed save read as an empty bead.**

The redirect empties the file, and `jq` on an empty file prints nothing and
exits 0.

Fixed: "A save that exits non-zero leaves no bead in the file: read nothing
from it."

**6. The tests checked less than their names said.**

- Lines with `;` or `&&` passed the line check.
- So did interpreters written with a path or a version (`/usr/bin/python3`,
  `python3.12`), `awk -f`, `&>` and `<(`.
- The redirect regex missed `2> "$LOG"`.
- No test ran the `jq` filters or the git lines.
- A key check passed on the new paragraph alone.

Fixed:

- The line check allows no shell operator except one `>` into a literal
  path, and it matches interpreters by basename. Each shape above is now in
  `REFUSED_SHAPES` and is caught.
- The regex catches `2>`.
- New tests run every projection on a fixture bead and the boundary block in
  a scratch rig.
- The key check now reads the fragment with the new paragraph taken out.

**7. The evidence README listed logs not yet in the folder.**

They are added with the commit.

## NIT

All five are taken except the fourth, which needs no change:

- **The key list in the projection sentence missed `gc.pr` and `gc.kind`.**
  Both are added.
- **"Two calls" was one save and up to three `jq` calls.** It now says
  "two steps".
- **Only the README said `--path-format` needs git 2.31.** The fragment
  says it too now.
- **A single object instead of an array.** `.[0]` then fails loudly, which
  is acceptable.
- **02-real-use.md quoted the description's first words.** It now names
  them ("the bead spec's heading") without quoting.
