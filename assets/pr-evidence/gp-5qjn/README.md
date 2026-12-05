# gp-5qjn: why a thread reply was delivered, in one line

The change is in the gchat pack. The base is `0b1af736` (main) and the head is `95b1e2a9`.

1. **SKILL.md, after a join.** Setting the space to `mentions` delivers messages that @mention the agent, and a person's reply in a thread where it posted earlier. Before, the skill said "mentions only".
2. **The line.** A space set to `mentions` delivers some turns only as an untagged reply in the identity's thread. Those turns now end with `[reply in your thread]`.
   - An untagged edit of such a reply carries the line too, while the space is still set to `mentions`.
   - The change records `thread_line`, and `gc gchat read` leaves the line out.
   - A saved turn that ends with the line but does not record it is not used for history: the message is read from Chat instead.
   - A tag, a DM and a space set to `all` keep their turn text byte for byte.
3. **The arrival scan.** The acknowledgement's own-thread scan in `observeArrivals` now runs only for a message with no tag of the identity, outside a DM.
   - A space set to `all` still scans, because the acknowledgement reads the setting after the scan.
   - The wake gate scans exactly where it did.

## Files

| File | What it holds |
| --- | --- |
| `red.txt` | The four red runs. Run 1: tests A and B at the base. Run 2: test C at the seam commit. Run 3: the edit rows at `07dfa91f`. Run 4: the second edit and the history fallback at `64c605e5`. Each run lists every row and the output of every failure. |
| `green.txt` | The full `gchat/adapter` module at the head, the reruns of each timing failure alone (at the head and at the base), and the packages run before each commit. |
| `vet.txt` | `go vet ./...` at the head. |
| `python.txt` | The gchat Python suite at the head, and why the fourteen-directory check is not run here. |
| `mutations.txt` | Fourteen one-line mutants, each caught by a named test: 9 at the head and 5 before the Codex round. |
| `self-review.md` | The fresh Claude reviewer's findings at `07dfa91f`, with the outcome of each. |
| `codex-r1.md` | The Codex QUICK round at `64c605e5`, graded under REVIEW.md, with the outcome of each finding. |

Every run used the verify function of `.claude/skills/verify/SKILL.md` on main, in a clean clone, unless the file says otherwise. The mutants ran through plain `go test -overlay` in the lane.

## Left for the mayor

- **A sender can type the line** (Codex finding 1, the self-review's MINOR 1). This changes how only their own message reads. `codex-r1.md` lists the three structural fixes and the line each one crosses.
- **Point 3 stops short of a space set to `all`.** A skip there could drop an acknowledgement while the setting changes, and that is a change the ticket holds OPEN.
