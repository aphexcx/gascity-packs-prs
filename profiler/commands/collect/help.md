# gc profiler collect

Assemble a durable profile capture for one formula run, retroactively, from
sources that already survive. Works on any workflow root bead id — including
runs that crashed, were never marked for profiling, or are still in flight.

## Usage

```bash
gc profiler collect <root-bead-id> [--rig <name|path>] [--city <path>] [--out <dir>]
```

Name the run's rig with `--rig`, behind the command or in front of it
(`gc --rig <path> profiler collect <root-bead-id>`). Without it the rig is the
one in `GC_RIG_ROOT`, as in an agent's session, and then the one that holds the
working folder. The root bead must be in that rig's store. Output defaults to
`<city>/.gc/runtime/profiles/<root-bead-id>/`.

Run in a git worktree of a rig, the command reads that rig. As `--rig`, gc 1.6.0
takes only a rig's name or a folder inside the rig. For a run in the city's own
store, run the command in the city's folder with `GC_RIG_ROOT` empty. A folder
that belongs to no rig of the city reads the city's own store too, and the
manifest's `gaps` say so.

A checkout of its own inside a rig, or a worktree of another repository there,
keeps its own Git history: the beads come from the rig that holds the folder,
`git.json` from the folder. The manifest names that folder under `sources.git`.
A gc that keeps a `--rig` in front of the command names the rig alone and not the
folder that was typed, and `GC_RIG_ROOT` is the rig's folder too: the capture then
holds the Git history of the rig's own folder. For the inner checkout's, put
`--rig` behind the command.

## What it captures

`manifest.json` (schema `gc.profile.capture.v1`) plus the run's bead closure,
the city's session and nudge beads for the run window, the run's slice of the
durable event log, resolvable provider transcripts, the run's slice of the
usage sink, formula provenance, and rig git evidence.

## Read-only and best-effort

Every source is read only; nothing about the profiled run is mutated. A source
that is missing, unreadable, or unresolvable is recorded in the manifest's
`gaps` list rather than failing the capture. The exceptions are the rig bead
store and the lookup of the rig (`gc rig list`, and git for a folder that lies in
no rig), without which there is no run to profile.

Two collects of the same closed run produce byte-identical `beads.json`, so the
per-file hashes in the manifest are comparable.
