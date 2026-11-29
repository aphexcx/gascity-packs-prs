DEEP code review of committed changes in this repository: ONE SMALL ROUND (round 2b) of pull request 138, the Google Chat adapter's owner part.

THE DELTA: git diff 91cdfd16e9e10675b7a3df2f784ffd85f5acc142 dc1c115b40ffbd8158858948a02fab875a667c6e (three commits: 03cc6fff red test, 21a39ade fix, dc1c115b words). Review only that delta; the immutable round base and head are those two commits. Read every changed file whole; trace each changed function to its callers, its tests and the data it reads or writes; check the delta against the repository's existing conventions and error paths. The rest of the branch (everything at or before the round base) is NOT under review.

THE ROUND HAS EXACTLY TWO POINTS, as the round's order gives them:

1. THE STRANDED TURN. Round 2's new directory lookup (framesNow, which asks the owner function again for each frame of a stored turn before its POST, and can wait on the directory) waits before the send is recorded, so a recovery pass that is cancelled at that moment leaves the turn neither sent nor waiting, and the message is lost. Show it first with a red test (a cancel during the lookup in a recovery pass), then close it the smallest way: the turn is recorded as waiting before anything that can be cancelled, or the lookup's result is not needed before the record. A lost message is the one cost this adapter may never have.

2. THE PUBLIC RECORD SAYS TOO MUCH. The changelog, or any other file on the branch, that says a one-time code is cut at every place it could leave is brought into line with what is true: some shapes still pass (a code its writer split inside a sentence into pieces that are not fours, and the last four characters of a code glued to a secret-shaped token). Words only: no behaviour change.

WHAT TO GRADE. Grade (CRITICAL, MAJOR, MINOR, NOTE) only findings about these two points and about anything this delta itself breaks:
- Point 1: is the loss closed for every way a cancel can land in that wait, on every path that reaches it (a recovery pass, an operator replay, a later retry, the first POST from Handle, a merged turn)? Does the change leave a turn waiting that should have ended, post twice, change attempts, reasons or never-silent notices wrongly, or break a repost? Is the red test a real red at the round base (its transcript is in the evidence) and does it test what it says?
- Point 2: is every changed sentence true of the code at the head? Is any file in the repository at the head still saying that a code is cut at every place it could leave, or saying more than the code does? Does any new sentence claim a gap that is not real?
- Any regression the delta makes, in code, tests or documents.

FINDINGS OUTSIDE THE TWO POINTS: list them under a separate heading "OUTSIDE THE ROUND (listed, not graded)", one line each with file:line, and give them no severity. They do not count toward the verdict.

ALREADY PARKED BY NAME (known, named in the pull request's Open section; do not grade them, at most list them as outside the round): in the short window after the agent's sign-in is swapped, a code-shaped message from that account is still handed to the door; an owner named by email keeps the label after the address moves to another person (settings mode, a retry in the same process); a record replayed from an older adapter can carry an owner label this adapter never wrote; startup stalls until new traffic when the backlog begins with a code-shaped message from the agent's former account; rebuilding the client discards identity proof for the same credential; revocation discards verified Workspace membership (a revoked member falls to external, not organization); reclassification can push a merged turn a few bytes past the 32,000-byte limit; a test prints its claim log before its secret check; the code shapes the cut does not find (pieces not of four, compatibility-folded letters, a code glued to a secret-shaped token keeping its last four characters).

EVIDENCE: the round's test transcripts are outside the repository in the evidence directory the contract names (c1-before.txt at the round base, p1-red.txt at the red commit 03cc6fff, c1-green-at-21a39ade.txt for the fix's tree). The whole-module run is not in it yet; say so.

THE REPOSITORY'S REVIEW RULES (its REVIEW.md on the base branch main at 926f17912914d9470b4ef477cc65e9fb70792b56, not the head's copy; apply them: what MAJOR means here, what not to report, the triggers):

(REVIEW.md from main 926f17912914d9470b4ef477cc65e9fb70792b56 followed here whole, then the line END OF THE REVIEW RULES., then the gate helper's read-only contract.)
