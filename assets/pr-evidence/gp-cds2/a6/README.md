# A6: the wait hand-back, start to end, in a scratch city

Run 2026-12-03, 07:40 to 07:43 UTC, in a throwaway city with its own supervisor and an isolated home, port and store. The live city was never touched.
- gc build 895cf97a2d and Beads 1.3.1.
- This pack is imported from a clean clone of the branch by local path: the pack's code at b65af6bc, the same as at 09a0dfc9, which changed tests only. That brings the `wait-sweep` order (`gc order list`: `wait-sweep exec cooldown 2m`) and the `provenance` command.
- The pool agent `worker` uses the default work query and the `subprocess` session provider. Its start command is [`stub-worker.sh`](stub-worker.sh), which runs the role's commands in order, so each session is one run of that script.

W is the work ticket, routed to `worker`. A is the ticket it waits for.

| Event | UTC |
|---|---|
| Session 1 starts for W (by the pool, no sling) | 07:40:40 |
| W claimed | 07:40:46 |
| WAITS comment; bead gate on A; `wait.gate` and `wait.since` set | 07:40:46 to 07:40:47 |
| Give-back: open, no assignee, route kept, not in the ready list | 07:40:48 to 07:40:49 |
| drain-ack, session 1 exits | 07:40:49 to 07:40:51 |
| `wait-sweep` runs with A open: gate left open | 07:40:50 |
| Session 1 gone from the session list | 07:40:56 |
| No session starts for W while A is open (121 s, over 3 patrol ticks) | 07:40:57 to 07:42:59 |
| A closed | 07:43:00 |
| `wait-sweep` runs and resolves W's gate, close reason `wait-sweep: ticket <A> closed` | 07:43:03 to 07:43:05 |
| W ready again | 07:43:06 |
| Session 2 starts for W by itself (5.3 s after the gate closed) | 07:43:11 |
| Session 2 reads the newest WAITS comment, checks A closed, clears `wait.*`, closes W | 07:43:14 to 07:43:17 |

The worker's own transcript is [`worker.log`](worker.log): both sessions, the comment the second one read, and its event check. In it, the scratch city's ids are replaced by W, A, G (the gate), session-1 and session-2, and machine paths by placeholders; nothing else is changed.

**One step failed: the `waits` record.** `provenance record --outcome waits` exited 1. Its read of the store's provenance log answered "storage is nil", and the same read fails for every outcome in that store. That is the store mode a fresh `gc init` makes, proxied-server; in an embedded store the same read returns `[]`. The bead was already blocked at that point. The role's `waits` paragraph therefore says, from commit d00e26cc on, that a failed record does not hold the bead: retry once, then comment the error and still give the bead back.

**The 2.8 s from A's close to the sweep was luck.** The order's 2-minute cooldown had just run out. The worst case is about 2 minutes plus the controller's order rotation.

The controller-side transcript (command lines, supervisor and event-log lines) is kept outside this repository. It quotes Beads commands bare, which `tests/test_no_bare_bd_commands.py` refuses in any tracked file.
