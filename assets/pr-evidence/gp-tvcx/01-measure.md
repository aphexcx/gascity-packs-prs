# gp-tvcx: measure first

Measured 2026-12-08 in a packs lane on citadel. Most of it ran between 11:15Z
and 11:50Z, before the fragment changed. The forms the independent read
changed (03-review.md) were measured at about 12:00Z. Base: `origin/main` at
`0f5ec0a7`. Home paths are written as `<lane>` (the lane worktree) and
`<rig root>`.

The guard is dcg 0.17.2, installed as the shell hook for both agents on this
host. Each verdict below comes from two sources:

- `dcg test --stdin --dialect posix -f json --agent codex`, then again with
  `--agent claude-code`. The command is read from a file. `posix` is the
  dialect the Bash hook evaluates.
- Where the table says "ran", this lane also ran the line through its own
  live hook (02-real-use.md).

## (a) Each candidate form under the installed guard

### The boundary test

| form | codex | claude-code | in this lane |
|---|---|---|---|
| `printf '%s\n' "$GC_DIR" "$GC_RIG_ROOT"` | allow | allow | ran (in the block) |
| `git -C "$GC_DIR" rev-parse --show-prefix` | allow | allow | ran (in the block) |
| `git -C "$GC_DIR" rev-parse --show-toplevel` | allow | allow | ran (in the block) |
| `git -C "$GC_RIG_ROOT" rev-parse --show-toplevel` | allow | allow | ran (in the block) |
| `git -C "$GC_DIR" rev-parse --path-format=absolute --git-common-dir` | allow | allow | ran (in the block) |
| `pwd -P` | allow | allow | ran; not in the block (below) |
| `git -C "$GC_DIR" rev-parse --git-common-dir` | allow | allow | not used: prints a bare `.git` in the rig root |
| `cd "$GC_DIR" && pwd -P`, and the same in a subshell | allow | allow | not used: the Workspace section is pinned to hold no `cd` |
| `realpath "$GC_DIR"` | allow | allow | not used |
| `printenv GC_DIR GC_RIG_ROOT` | not tested | not tested | not used: macOS `printenv` prints only its first name |
| `test '<a>' = '<b>' && echo same` | allow | allow | ran |
| `case '<a>/' in '<b>/'*) echo inside ;; *) echo outside ;; esac` | allow | allow | ran |

Why the block has no `cd` and no `pwd -P`:

- The test that pins the Workspace section,
  `test_workspace_section_never_names_the_rig_root_as_a_place_to_work`,
  allows no `cd` in it. So the rig root's resolved path comes from git
  (`--show-toplevel`).
- A first version compared `pwd -P` with the lane's top level. The
  independent read (03-review.md) showed two wrong passes: `pwd -P` prints the
  shell's current folder, not `$GC_DIR`, and `git -C ""` runs in the current
  folder too.
- `--show-prefix` prints an empty line only when `$GC_DIR` itself is the top
  level, wherever the shell stands. The `printf` line shows an empty
  variable as an empty line.

`tests/test_gc_role_worker_fragment.py::test_the_boundary_block_passes_in_a_lane_and_fails_everywhere_else`
runs the five lines in a scratch rig. They pass in a lane, including one
reached through a symlink. They fail in each of these:

- the rig root;
- a folder inside the rig root;
- another repository;
- a folder inside the lane;
- an empty `$GC_DIR`;
- an empty `$GC_RIG_ROOT`.

### The bead read

| form | codex | claude-code | in this lane |
|---|---|---|---|
| `gc bd show "$CLAIMED_BEAD_ID" --json --include-comments > .gc/claimed-bead.json` | allow | allow | ran |
| `jq -r '.[0].description' .gc/claimed-bead.json` | allow | allow | ran |
| `jq '.[0] \| {id, status, assignee, metadata}' .gc/claimed-bead.json` | allow | allow | ran |
| `jq -r '.[0].comments[]? \| "\(.created_at) \(.author): \(.text)"' .gc/claimed-bead.json` | allow | allow | ran |
| `jq '.[0] \| {id, status, assignee, "gc.session_id": .metadata["gc.session_id"]}' .gc/claimed-bead.json` | allow | allow | ran |
| `gc bd show "$CLAIMED_BEAD_ID" --json > .gc/claimed-bead.json` (the save without comments) | allow | allow | not run |
| `gc bd show "$CLAIMED_BEAD_ID" --json \| jq '.[0].status'` | allow | allow | not used |

The two projections first read without `id` (`{status, assignee, ...}`).
Both forms get `allow`.

The one-call pipe into `jq` also passes. The ticket rules the two-call form,
and that form reads the bead once for three projections.

### The refused shapes

Four of my own commands were refused by the live hook while I built this
table. The hook also scans heredoc bodies, so a file that only holds a
refused command is refused when it is written.

- For the two fixtures, I recorded the refusal and wrote no such fixture.
- For the other two, I used the literal form the guard itself suggests: no
  output file per verdict, and the venv's literal path.

| what I ran | rule |
|---|---|
| a heredoc writing a fixture: a Python program calling `subprocess.check_output` with git's arguments built at run time | `heredoc.python:subprocess_check_output.argv_unverified` |
| a heredoc writing a fixture: `gc bd show ... > "$GC_DIR/.gc/..."` | `core.filesystem:redirect-truncate-dynamic-path` |
| my verdict loop, which wrote each answer to `../$f.$ag.json` | `core.filesystem:redirect-truncate-dynamic-path` |
| a Python launched from a venv path held in a variable | `heredoc.posix:inline-launcher-unverified` |

These match the cuts on the ticket. They are also why the mayor ruled the
literal-redirect sentence in (scope option (b), 2026-12-08 11:25Z).

### Path facts

I built a scratch rig and lane under `/tmp`, which is a symlink to
`/private/tmp` on macOS:

- `--show-toplevel` prints the resolved path (`/private/tmp/...`), for both
  the lane and the rig root.
- `--git-common-dir` without `--path-format` prints a bare `.git` when run in
  the rig root. With `--path-format=absolute` it prints the resolved absolute
  path. When run in a directory inside the rig, `--show-toplevel` prints the
  rig root, so the first part of the test fails, as it should.
- `--path-format` needs git 2.31 or later. Citadel has git 2.54. The hosted
  box image is built on Ubuntu 24.04, which ships git 2.43.

The values in this lane are in 02-real-use.md.

### What `gc bd show` prints

`gc bd show <id> --json --include-comments`:

- writes its store notice (`gc bd: answering from the rig "<rig>" store`) to
  stderr. Stdout holds the JSON alone. Measured as rc 0, with the notice
  alone in the stderr file.
- prints a JSON array of one object. The object's keys: `assignee`,
  `comment_count`, `comments`, `created_at`, `created_by`,
  `dependency_count`, `dependent_count`, `description`, `heartbeat_at`, `id`,
  `issue_type`, `labels`, `lease_expires_at`, `lease_granted_node`,
  `metadata`, `owner`, `priority`, `revision`, `started_at`, `status`,
  `title`, `updated_at`.
- gives each comment as `author`, `created_at`, `id`, `issue_id` and `text`,
  oldest first.

## (b) The fields a worker takes at each read

| where the fragment orders the read (base line) | fields | projection |
|---|---|---|
| Claim, 35-38: "for the description and result contract", and the root and continuation keys | `description`; `metadata["gc.root_bead_id"]`, `metadata["gc.continuation_group"]` | `.[0].description`; `.[0] \| {id, status, assignee, metadata}` |
| Claim, 44-57: comments are part of the spec; after a refused heartbeat, re-read the status and assignee | `comments`; `status`, `assignee` | the comments projection; the metadata projection |
| Claim, 64-74: a bead back from a wait | `metadata["wait.gate"]`; the newest `WAITS` comment and after | the metadata projection; the comments projection |
| BOUNDED WAIT, 100-104: on entry, every 2 minutes, at the deadline | `status`, `assignee`, `metadata["gc.session_id"]`, `comments` | `.[0] \| {id, status, assignee, "gc.session_id": .metadata["gc.session_id"]}`; the comments projection |
| Workspace, 183: a held branch's PR | `metadata["gc.pr"]` | the metadata projection |
| Workspace, 225: compare and restamp the branch | `metadata["gc.work_branch"]` | the metadata projection |
| Close, `waits` (d), 372: read the route before giving the bead back | `metadata["gc.routed_to"]` | the metadata projection |
| Invariants: latch and control beads | `metadata["gc.kind"]` | the metadata projection |

Every projection also prints the bead's `id`. A lane can then see when the
saved file holds another bead, for example in a lane that a second session
shares.

The fragment gives the full block once, at the claim read, and a sentence
that every later read takes the same two calls. The bounded wait, which the
ticket names, gets its own block. That block sits in a new paragraph after
the wait paragraph, because the wait paragraph is pinned byte for byte by
`test_staged_hand_back_and_bounded_wait_are_unchanged_byte_for_byte`. The
`waits` paragraph is not touched; its route read is the metadata projection.

## (c) jq

- Citadel: `/usr/bin/jq`, `jq-1.7.1-apple`.
- The hosted box image: its install script's apt package list includes
  `jq`. I checked this in that image's own repository.
- The fallback the fragment names: when `jq` is not on PATH, or the save
  fails, read the `gc bd show` output whole, still never through an
  interpreter. The save fails where there is no `.gc` folder. One of the four
  rig roots measured has none; every lane does, because `pre_start` writes
  its log there.
- `.gc/` is git-ignored in the lanes of all four rigs measured: two through
  their `.gitignore` and two through `.git/info/exclude`. So
  `.gc/claimed-bead.json` never shows as an untracked file.

## (d) Which roles render the fragment, and which tests pin it

75 role prompts include `{{ template "gc-role-worker" . }}`:

| pack | role prompts |
|---|---|
| gascity | 14 |
| compound-engineering | 28 |
| gstack | 13 |
| bmad | 10 |
| superpowers | 9 |
| profiler | 1 |

These tests pin the fragment's text or its render:

- `tests/test_gc_role_worker_fragment.py`: static, on the fragment's source.
- `tests/test_gc_role_prompt_integration.py`: renders with a real gc
  (`GC_TEST_BIN`). Hosted CI runs it.
- `tests/test_gc_standing_notes_fragment.py`
- `gascity/tests/test_guard_block_fragment.py`
- `gascity/tests/test_worker_provenance.py`
- `gascity/tests/test_codex_gate.py`
- `gascity/tests/test_derived_pack_compatibility.py`
- `gascity/tests/test_formula_assets.py`
- `profiler/tests/test_profiler_pack_structure.py`
