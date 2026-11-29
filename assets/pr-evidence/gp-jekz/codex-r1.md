# Codex round 1 (STANDARD, against main)

The launcher's audit header and the answer as codex wrote them. Temporary-folder paths are cut to repository paths. The lane's outcomes follow.

```text
# codex-gate review: base 4479855bdad372b7d87eff4d1aba0293f7a47f6d (merge base of --base origin/main = 4479855bdad372b7d87eff4d1aba0293f7a47f6d and the head) head cd961b2ea6cbcea253a32d2a671e3560e2638baa; 10 file(s) (6 under assets/pr-evidence/, outside the --max-files cap; 4 counted); class STANDARD; model gpt-6.2-astra; 2026-11-29T02:13:51Z
# codex route: the hub (CODEX_HOME <the hub home>; the hub rotates its Codex seats)
# reviewed in a pristine detached worktree at the head (HEAD of the lane worktree; 0 untracked entr(ies) there ignored)
# verdict rule: CLEAN with no CRITICAL or MAJOR finding (MINORs are reported, deferred by the lane, never blocking)
# review rules: REVIEW.md from main 4479855bdad372b7d87eff4d1aba0293f7a47f6d (11755 bytes; the base branch, never the head)
#  assets/pr-evidence/gp-jekz/README.md              |  29 ++++++
#  assets/pr-evidence/gp-jekz/green.txt              |  66 ++++++++++++++
#  assets/pr-evidence/gp-jekz/module.md              |  23 +++++
#  assets/pr-evidence/gp-jekz/mutants.txt            |  21 +++++
#  assets/pr-evidence/gp-jekz/red.txt                |  74 ++++++++++++++++
#  assets/pr-evidence/gp-jekz/self-review-r1.md      |  24 +++++
#  gchat/CHANGELOG.md                                |   2 +
#  gchat/README.md                                   |  13 +--
#  gchat/adapter/internal/inbound/inbound.go         |  38 +++++++-
#  gchat/adapter/internal/inbound/own_thread_test.go | 297 ++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++++
#  10 files changed, 580 insertions(+), 7 deletions(-)

1. **CRITICAL · UNKNOWN · NEW — A previous Google identity can authorize delivery under its replacement.** **Class:** Both timed sends and inbound records marked `Mine` survive an identity change. Neither lookup checks which Google user posted. **Sequence:** In a `mentions` room shared by accounts A and B, let A post in a thread. Reauthorize the adapter as B using the same ledger, then deliver a fresh, untagged human reply before B has posted there. The adapter delivers the reply as addressed to B. With `ACK_REACTION=jev` configured, it also sends the reply text to the acknowledgement provider. Test both an adapter send and a post observed only through inbound. Scope participation records to the authenticated Google user. [inbound.go:1787](gchat/adapter/internal/inbound/inbound.go:1787) · [identity change:39](gchat/adapter/internal/app/operations.go:39) · [provider request:211](gchat/adapter/internal/ack/choice.go:211)

2. **MAJOR · UNKNOWN · NEW — Batch order can lose the acknowledgement or the entire reply.** **Class:** The arrival observer decides participation before processing any batch item, while delivery sees only items already processed. **Sequence:** Enable `eyes` in an established `mentions` room with no recorded participation. Submit one fresh `message.v1.batchCreated` containing the identity’s post from Chat followed by a human’s untagged reply one second later. The agent gets one turn and the person gets zero reactions. Reverse the array while preserving the timestamps and the reply is committed as `wake_policy`. Redelivery cannot recover it. Use the earlier post in the validated batch for both decisions and test both orders. [inbound.go:246](gchat/adapter/internal/inbound/inbound.go:246) · [delivery gate:1073](gchat/adapter/internal/inbound/inbound.go:1073)

3. **MAJOR · UNKNOWN · NEW — The wake decision compares timestamps that can describe different events.** **Class:** An edit time can replace the identity post’s creation time, and a batch envelope time can replace the human message’s creation time. **Sequence:** During catch-up, supply an identity post created at `t0` and edited at `t2`, followed by an untagged reply created at `t1`, with no outbound send record. The adapter compares `t2` with `t1` and permanently skips the reply. The reverse error occurs in a bounded room when a human message created before the identity posted lacks `createTime` and arrives in a batch stamped after the post. `historyTime` supplies the batch timestamp and the gate delivers it. Preserve provider creation times independently of revision and history-bound timestamps. [inbound.go:1797](gchat/adapter/internal/inbound/inbound.go:1797) · [reply comparison:1786](gchat/adapter/internal/inbound/inbound.go:1786) · [history.go:63](gchat/adapter/internal/inbound/history.go:63)

4. **MAJOR · UNKNOWN · NEW — A multipart send can lose participation in its first thread.** **Class:** The lookup pairs every part’s `SentAt` with the send’s last returned thread. **Sequence:** Let part one land in thread A and hold part two for retry. A person replies in A. Before that event is processed, A becomes unavailable and the retried part falls back to thread B. Process the delayed reply before the identity’s own create event. The ledger has part one’s timestamp and its message’s thread A, but the lookup tests thread B and drops the reply. Match each part through its own `MessageName`. [inbound.go:1788](gchat/adapter/internal/inbound/inbound.go:1788) · [per-part ledger write:692](gchat/adapter/internal/server/server.go:692)

5. **MAJOR · UNKNOWN · NEW — The shipped agent instructions still classify these replies as room chatter.** **Class:** The README updates the delivery rule, while the Google Chat skill still says only tags arrive in `mentions` rooms and directs the agent to stay silent when unsure about other room messages. **Sequence:** Have the agent ask for a detail needed to continue a task, then have the person answer in-thread without a tag. The new gate delivers the answer, but the skill classifies it as ambient conversation. Update both “What reaches you” and “When to speak” to cover this addressed follow-up. [SKILL.md:40](gchat/skills/google-chat/SKILL.md:40) · [response instruction:47](gchat/skills/google-chat/SKILL.md:47)

Deployment is **UNKNOWN** because the repository does not identify which cities use Google Chat `mentions` rooms or their acknowledgement settings. At the base, the gate skipped untagged replies in those rooms.

Tests not run (sandbox). Worker evidence records all 29 focused tests passing, `go vet` passing, and the full adapter suite finishing with 993 top-level tests passed, 2 skipped, and 0 failed. [Focused results](assets/pr-evidence/gp-jekz/green.txt:63) · [Module results](assets/pr-evidence/gp-jekz/module.md:15)

VERDICT: BLOCK
```

## Outcomes

The verdict was BLOCK on 1 CRITICAL and 4 MAJOR, all UNKNOWN for deployment. Findings 4 and 5 are fixed in the same head. Findings 1, 2 and 3 are not fixed. The lane grades each MINOR under REVIEW.md, with the reason below, and leaves the grade to the mayor. Each finding names its class.

| # | Codex grade | Class | Outcome |
| --- | --- | --- | --- |
| 1 | CRITICAL, UNKNOWN | The identity's records outlive an identity change. | Not fixed. Lane grade MINOR: "a narrow race an operator must cause". See below. |
| 2 | MAJOR, UNKNOWN | Order within one event batch. | Not fixed. Lane grade MINOR. See below. |
| 3 | MAJOR, UNKNOWN | The two compared times can describe different events. | Not fixed. Lane grade MINOR. See below. |
| 4 | MAJOR, UNKNOWN | A send's parts paired with the send's last thread. | Fixed. Each of the identity's messages now counts in its own thread (`MessageState.Thread`), at the create time its own send part recorded (matched by `MessageName`), else at its observed revision. New rows: `mentions_split_send_first_part` (the first part's thread) and `mentions_split_send_later_part` (only a later part is in the reply's thread). Both fail at the round-1 code, in opposite directions (`codex-r1-split-red.txt`): a missed wake and a wrong wake. Mutants M4 and M9 cover them. |
| 5 | MAJOR, UNKNOWN | The shipped skill's wake and speaking rules. | Fixed in `gchat/skills/google-chat/SKILL.md`. "What reaches you" now says that a space set to `mentions` also delivers a person's reply in a thread where the agent posted earlier. "When to speak" says such a reply is addressed to the agent when it answers it or asks it something. Both bullet leads are kept, since `tests/test_texting_rules.py` anchors on them. The root and gchat Python suites pass (609 passed, 128 skipped, 263 subtests) in a clean clone of the branch with the round's files. |

**1, the identity change.** The fault needs the operator to reauthorize the adapter as a different Google user over the same ledger. Even then the reply goes to the same city's bound agent, and the new identity is a member of the room, since it receives the room's events. So the reply reaches no one who could not already read the room. The acknowledgement provider gets the text only under the setting that sends it a tag's text. `Mine` already outlives an identity change on main: a reaction to a `Mine` message is delivered (`reaction()` in `inbound.go`, `local` is empty when `state.Mine`), and the coalescer's own-thread rule sends at once (`coalesce.go`, `admit`). Two fixes exist, and both are outside this ticket: give each record an identity, which is a ledger change, or reset `Mine` when the identity changes, which is in `internal/app`.

**2, batch order.** The case needs an identity post that the adapter did not send. The adapter's own sends write their thread and Chat create time to the ledger before any reply to them can arrive, so batch order does not matter for them. For a post known only from its own message event:

- In batch order, the reply is delivered, because the post is recorded first, and only the arrival reaction is missed.
- In reversed order, the reply is recorded `wake_policy`, which is what main does with every such reply.

A fix needs a second, batch-aware source for both decisions.

**3, the two times.**

- (a) An observed post's revision moves forward when the post is edited. This is self-review MINOR 3. Since finding 4's fix, a post the adapter sent always uses its send's create time, never the revision. The case is left to posts with no timed send record, and the fault is a missed wake, as on main. A fix needs a create-time field in the ledger. The spec says to use what the ledger already holds.
- (b) A message without `createTime` gets the event's time (`historyTime`) in a bounded space. That can only cause an extra wake, and only for an event that Chat sends without a create time.
