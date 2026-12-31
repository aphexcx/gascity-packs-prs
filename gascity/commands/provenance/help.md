Record or summarize a normal worker's typed close trail (Beads 1.3.1+).

Usage:
  gc <binding> provenance record BEAD --outcome shipped --commit FULL_SHA [--pr URL] [--reviews FILE] [--evidence-dir DIR]
  gc <binding> provenance record BEAD --outcome shipped|staged|ran --artifact PATH --sha256 HEX [--pr URL] [--reviews FILE] [--evidence-dir DIR]
  gc <binding> provenance record BEAD --outcome ran|no-op|blocked|abandoned|staged|waits [--pr URL] [--reviews FILE] [--evidence-dir DIR]
  gc <binding> provenance summary BEAD

In a gc build whose gc help bd lists ran, the close gate (gc bd close) lists
shipped, ran, no-op, blocked and abandoned.
Check gc help bd on older builds, which may omit ran.
staged is not a closing word: it records finished work handed back open, and gc bd close warns on it in a gc build whose gc help bd does not list it (and refuses it where that build enforces the work record).
waits is not a closing word either: it records work handed over and a bead given back open, blocked by a gate until an event that is not the worker's to make.

Use the binding the worker close discovery selects (README, Worker close provenance).
Optional --rig NAME / --rig=NAME goes before record or summary and is preserved
for every nested gc bd call. For a bead in another city, name the city in GC_CITY;
it wins over GC_CITY_PATH and GC_CITY_ROOT. For a bead in that city's repo rig:
  GC_CITY=/path/to/city gc <binding> provenance --rig repo summary BEAD
The working folder selects the city only where no GC_ variable does, so not in a
worker's session.
Without --rig, normal rig routing applies: bead prefix, GC_RIG, and working directory.
To select a city's own store and disable that routing, put --city before the binding:
  gc --city /path/to/city <binding> provenance summary BEAD
A --city or --rig before the binding, used alone, names one store for summary and
for record: a bead that lies in another store is not found, and nothing is
recorded for it. With --city before the binding and --rig before record or
summary, the store is that rig's in that city. For another city than the caller's,
gc 1.6.0 takes this pair only when that city is registered and no other registered
city has a rig of that name.
The command refuses the same flag with two values before it reads anything. A
newer gc takes the last of two before the binding itself, and the command sees
that one alone.
An older gc hands the flag on to the command. A newer one keeps it and says so in
GC_FRONT_SCOPE (city, rig or city,rig); the command then names GC_CITY_PATH, and
GC_RIG for a rig, on every nested gc bd call.
The command refuses a GC_FRONT_SCOPE with any other word than city and rig, an
empty word or one with a space included, and one that is set while GC_CITY_PATH is
empty, or lists rig while GC_RIG is empty.
Do not put --city behind the command: gc 1.6.0 refuses it for another city than the
caller's. It takes --city and --rig together before the binding as it takes the
pair above.
For shipped, staged or ran, pair --artifact with --sha256 and omit --commit.
Supply the absolute path to a regular file and the SHA-256 of its contents in
64 lowercase hex digits. For a staged directory, pass the path to SHA256SUMS
and hash that file. When recording SHA256SUMS, the recorder verifies each
listed digest and rejects any unlisted regular file or link in the folder
tree except the manifest itself. The summary reads only the stored records.
The recorder resolves links before matching SHA256SUMS without regard to
case and checks only the file itself for any other name.
SHA256SUMS must not list itself and must name files relative
to its own folder. A sealed folder holds the sealed files and nothing else. A
note written after the seal, such as STATE, READY or a list of reviews, lies
beside the folder, not in it. When the recorder refuses an older folder for
such a note, move the note beside the folder and run the recorder again with
the unchanged SHA256SUMS and the same digest; do not write the sums again. An
unlisted file that belongs to the work is not moved out: the work is
unfinished until a new seal names it, and a new seal needs its own review.
When the work was sealed before, make the new seal in a fresh folder, or first
keep a copy of the old SHA256SUMS under a new name beside the folder: the
command writes over the old file. Only to make a new seal, run this command
inside the folder.
  find . ! -path ./SHA256SUMS \( -type f -o -type l \) -exec shasum -a 256 {} + > SHA256SUMS
List at least one file, one per line, with 64 lowercase hex
digits, two spaces or a space and a star, and a unique relative path without
.. components. Each path must resolve to a regular file inside the folder.
Blank lines, lines starting with # and CRLF endings are allowed. The seal
covers all bytes, including comments and line endings.
If the artifact is in a Git work tree, Git must ignore it.
The recorder stores the verified path in gc.work_commit. A run can include a
report as evidence. Without a file, use ran alone.
The lane supplies the outcome and commit SHA, and the recorder checks their
form without verifying that a run happened or a commit exists.
Reviews are a JSON file containing an array of objects with stage (codex|gate|read), positive
round, verdict, full reviewed sha, and ref (immutable record path or URL).
Use 40 lowercase hex digits for a Git commit or 64 for a SHA-256 seal of the
reviewed artifact or manifest. --commit still requires a 40-digit Git SHA.
For no reviews, supply a file containing []. BEAD must match its resolved ID exactly.
Record validates inputs, appends known facts, and writes compatibility keys,
clearing omitted commit/PR keys. GC_BIN overrides the default gc executable.
It does not close the bead, detach the work branch, or send a handoff.
Beads 1.3.1 retains provenance only for rows of the issues table, not wisps or
no-history beads. Record checks JSON acknowledgements and re-reads every intended
fact before writing compatibility keys. Missing records fail with "store did not
retain provenance for BEAD" and explain the constraint: close such work by its
workflow-control contract or promote it first. The close recipe stops before
metadata updates, branch release, and close.
Summary reads typed records only. It shows the outcome, verified artifact path
and digest prefix when present. Sealed reviews must match that artifact's digest.
Artifact reviews must match the latest outcome's PR, including an omitted PR.
For staged and ran artifacts, only matching seals count. For shipped artifacts,
Git SHA reviews in the same PR scope also count. The summary names each
qualifying SHA with its latest gate and read verdicts, so a BLOCK at one SHA
stays visible beside a CLEAN at another.
With neither a commit nor an artifact, the summary marks a sealed review
as reported because no deliverable on the record carries that digest.
The seal is the lane's statement.
Missing facts and stale reviews are unknown.
For a read ticket with no commit or artifact, the summary names the reviewed SHA and the
latest gate and read verdicts. Multiple reviewed SHAs are reported as conflicting.
Older commitless records show their historical verdicts with the PR association
marked unknown. A new record uses reviews explicitly scoped to its PR.
Summary prints one plain-text line, not JSON.
A bead with no typed outcome prints PR unknown at unknown, gate unknown, read unknown.
See the pack README, Worker close provenance, for the schema and close recipe.
