# gp-tvcx: one real use

Run on 2026-12-08 at about 12:05Z, with the final text. The lane ran each
line as written, one tool call per line, under the live shell hook (dcg
0.17.2, the Claude Code hook). Every call below ran; the hook refused none.

Each exact line also has the guard's verdict for the Codex agent profile in
01-measure.md, and every verdict there is `allow`. Home paths are written as
`<lane>` and `<rig root>`.

## The boundary block

| call | printed |
|---|---|
| `printf '%s\n' "$GC_DIR" "$GC_RIG_ROOT"` | `<lane>` and `<rig root>`, two lines |
| `git -C "$GC_DIR" rev-parse --show-prefix` | one empty line (`od -c`: a single `\n`) |
| `git -C "$GC_DIR" rev-parse --show-toplevel` | `<lane>` |
| `git -C "$GC_RIG_ROOT" rev-parse --show-toplevel` | `<rig root>` |
| `git -C "$GC_DIR" rev-parse --path-format=absolute --git-common-dir` | `<rig root>/.git` |

The pass rule, read off the printed values:

- The first line printed two lines, and neither is empty.
- The second printed an empty line.
- `<lane>` is neither `<rig root>` nor under it.
- The fifth line is the fourth followed by `/.git`.

The lane passes.

The comparison can also be made by the shell's own `test` and `case`, on
the printed values pasted in as literals. With the first version of the
block, which ran the same three `git` calls with `pwd -P` before them, this
one call printed `part1-pass`, `part2-pass` and `part3-pass`:

```
test '<lane>' = '<lane>' && echo part1-pass
case '<lane>/' in '<rig root>/'*) echo part2-FAIL-under-rig ;; *) echo part2-pass ;; esac
test '<rig root>/.git' = '<rig root>/.git' && echo part3-pass
```

## The claim read

| call | result |
|---|---|
| `CLAIMED_BEAD_ID=gp-tvcx; gc bd show "$CLAIMED_BEAD_ID" --json --include-comments > .gc/claimed-bead.json; echo "save rc=$?"` | stderr: `gc bd: answering from the rig "<rig>" store`; `save rc=0`; the file is JSON |
| `jq -r '.[0].description' .gc/claimed-bead.json \| head -c 300` | the first 300 bytes of the description: the bead spec's heading |
| `jq '.[0] \| {id, status, assignee, metadata}' .gc/claimed-bead.json` | `id` `gp-tvcx`, `status` `in_progress`, `assignee` this lane's agent, then the metadata (14 keys, among them `gc.routed_to`, `gc.session_id` and `gc.claimed_at`) |
| `jq -r '.[0].comments[]? \| "\(.created_at) \(.author): \(.text)"' .gc/claimed-bead.json \| grep -c '^20[0-9][0-9]-.*Z [a-z]*: '` | `16`: one header line per comment |

The variable is set in the same call, as it is for a lane whose shell keeps
its variables. A Codex lane substitutes the saved id instead; the fragment
already says so.

Three calls carry something added for this record:

- `head -c 300` and `grep -c` keep the long description and the 16 comments
  out of this log.
- `echo "save rc=$?"` shows the save's exit status.

The hook allowed each whole call. The exact lines, with nothing added, have
their own `allow` for both agents in 01-measure.md.

## The wait read

| call | printed |
|---|---|
| `jq '.[0] \| {id, status, assignee, "gc.session_id": .metadata["gc.session_id"]}' .gc/claimed-bead.json` | `{"id": "gp-tvcx", "status": "in_progress", "assignee": "<this lane's agent>", "gc.session_id": "<this session>"}` |

Its save line is the claim read's save line, above.
