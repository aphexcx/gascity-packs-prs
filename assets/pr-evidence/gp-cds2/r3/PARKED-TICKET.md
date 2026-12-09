# Parked from packs pull request 147's gate round 1 (draft ticket text)

The mayor creates this ticket; the lane creates no bead. Findings are numbered
as in the mayor's Codex gate round 1 on a763edeeeb8d0e421118e268bf20b7a7ecbb3e79
and its labels. Lines are at the round 3 head on `gp-cds2`.

## TITLE candidates

1. [CHOSEN] gascity waits, parked from packs 147's gate: the merge wait keeps a bead's own `repo`, the bead-gate recipe names its rig, the recovery mail names only a gate that blocks the bead, the committed evidence and render fixture carry no lane address, and the two probe scripts run
2. packs 147 leftovers: five MINOR findings of the mayor's gate round 1 (1, 5, 8, 9, 10), each with a red test first
3. gascity wait-sweep and waits paragraph: the five small fixes the one-line rule left out of round 3

## WHY

Round 3 of pull request 147 (gp-f4g8) fixed the three findings that counted
toward the gate's BLOCK (2, 3, 7) and took findings 4 and 6, whose fixes were
one line each. The ruling parked 5, 9 and 10, and every ride-along that was
more than one line; 1 and 8 were. None of these strands a wait on its own:
each is MINOR (or TEST-ONLY) in the labels. Each is real at the head, and each
fix is small, so one ticket takes them all.

## The findings

**1. The committed evidence shows the lane's address, and the render fixture spreads the outer environment.** (MINOR, ORDINARY: a public repository.)
- `assets/pr-evidence/gp-cds2/runs/red-render.txt` and `assets/pr-evidence/gp-cds2/r2/runs/red-at-base.txt`: 34 lines each carry the address of the worker lane that ran them, because the render fixture builds its env from `os.environ` and pytest prints the prompt on a red assertion.
- `tests/test_gc_role_prompt_integration.py:81` (`**os.environ` in `_write_workspace_scaffold`; it predates this pull request).
- Why not round 3: the redaction alone is 68 lines in two files, plus the fixture change.
- Fix shape (labels): redact the address in both files (or drop the prompt reprs), and set `GC_AGENT`, `GC_ALIAS`, `GC_SESSION_ID` and the other GC_ identity values to fixture values in `_write_workspace_scaffold`.
- Red test: render with `GC_AGENT=leak-probe` (and the other identity keys) in the outer env and assert `leak-probe` is not in the prompt.
- Also, not from this pull request: `assets/pr-evidence/gp-0g2s/*.txt` on main carries home-directory paths; worth the same scrub.

**5. A merge wait overwrites the bead's own `repo` metadata.** (MINOR, ORDINARY.)
- `gascity/template-fragments/gc-role-worker.template.md:354` sets `repo=<OWNER/REPO>` on the bead before the gh:pr gate is made (the gate copies it at create time); the return at `:70` clears only the `wait.*` keys, so a bead that carried another `repo` keeps the PR's. No reader of a bead's `repo` key other than the sweep was found.
- Fix shape (labels): the return step unsets `repo` (or restores the old value) when the WAITS comment says the wait set it; or the wait records the old value first.
- Red test: a fragment pin that the return step names the `repo` key it set, after the `wait.*` unset.

**8. The recovery mail can name a gate that is not this bead's.** (MINOR, ORDINARY, contrived.)
- `gascity/assets/scripts/wait_sweep.py:187-188`: the default step line of `mail_once` prints `gc bd gate resolve <wait.gate>` even when `wait.gate` names a gate that does not block this bead (the no-event mail), which would release another bead early.
- Why not round 3: the honest fix names the gate id once and uses it twice (one line added, one changed); a single line needs an assignment expression inside a nested f-string. Round 3's R3 gave `mail_once` a `step` argument, so the fix can now pass a step from `sweep_bead`.
- Fix shape (labels): print the resolve line only when `blocking_gate()` found the gate; otherwise "inspect the bead's dependencies".
- Red test: the `gate not blocking` and `no such gate` rows of `test_a_waiting_ticket_that_names_no_event_is_reported_and_left_blocked` assert the mail body does not contain `gc bd gate resolve <the named id>`.

**9. The bead-gate recipe is unscoped.** (MINOR, ORDINARY; PARTLY confirmed.)
- `gascity/template-fragments/gc-role-worker.template.md:356`: `gc bd gate create --type=bead --await-id <bead id> --blocks "$CLAIMED_BEAD_ID"` has no `--rig`. gc picks a store from the first argument that is a bead of a bound rig, so a rig bead waiting on another rig's ticket goes to the awaited ticket's rig and `--blocks` fails (loudly, before the give-back). A rig bead waiting on a city ticket works.
- Fix shape (labels): add `--rig <the claimed bead's rig>` to the recipe.
- Red test: a fragment pin that the bead-gate recipe carries `--rig`; a real-gc check of the cross-rig case if a scratch city with two rigs can run it.

**10. Two committed probe scripts do not run.** (MINOR, TEST-ONLY.)
- `assets/pr-evidence/gp-cds2/first-mail/probe-lease.sh:4` (`W=<scratch>`) and `assets/pr-evidence/gp-cds2/first-mail/probe-lane.sh:6`: the redaction placeholder is shell redirection syntax.
- Fix shape (labels): `W=${1:?scratch dir}` (or `mktemp -d`), keeping the scripts' text otherwise.
- Red test: `bash -n` on both scripts (syntax only, nothing run).

## OUT OF SCOPE

- Findings 2, 3, 4, 6 and 7 (fixed in round 3) and the four readings of round 2.
- Any install, pin move or import on any city; the role-text card.
- A new wait kind, a new metadata key, or a change to how the sweep decides.

## DONE WHEN

- Each finding above has its red test, red at the round 3 head, then its fix, green.
- The two evidence files carry no lane address, and the render fixture's env names fixture identities only.
- The full Python suite, the Gas City check, the real-gc render set and the real-store sweep set are green, with counts before and after.
