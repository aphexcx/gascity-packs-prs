# Self-review, round 1

A fresh reviewer on the lane's model (Claude Opus 5.5) read the spec and the whole diff against `origin/main` 4479855b. It was told to stay read-only and run no suites (the full suite was running). It ran no tests. It found 0 BLOCKER, 1 MAJOR, 2 MINOR and 6 NIT. Every finding has an outcome below. The fixes are in the same head.

The review read the code before Codex round 1. That round then changed the rule to count each of the identity's messages in its own thread (finding 4, codex-r1.md). The "two scans" in the table below are its earlier form: one over sends, one over observed messages.

The reviewer confirmed:

- The wake gate checks the rule only after "room set to mentions, not a DM, not tagged", so delivery in rooms set to `all` and in DMs is unchanged.
- The rule adds no second delivery path. A redelivery, a second transport ID or a catch-up pass hits the existing change record, and an edit goes through the existing follow-up rule.
- The test's send record has the same shape as the server's send path writes it. `SentAt` is Chat's create time, the same clock as a reply's `createTime`.
- A failed send has no `SentAt`, and reactions write no send record, so neither counts.
- Thread names include the space.
- The values in the tests and docs are invented.

| # | Severity | Where | Finding | Outcome |
| --- | --- | --- | --- | --- |
| 1 | MAJOR | inbound.go, `observeArrivals` | `threaded` was ORed into `Addressed` in every room. A room set to `all` (the default) under the default `addressed` acknowledgement scope would react to every untagged reply in the identity's thread. Before, those replies were not reacted to. That is a change outside the spec's "as today" for `all` rooms, and the changelog hid it. | Fixed. `Addressed` takes the rule only in a room set to `mentions` (`threaded && s.Wake == "mentions"`), so it mirrors the wake gate. `TestIdentitysThreadReplyIsAcknowledgedAsAddressed/all_as_today` pins today's `all` behavior with the scope that observes every arrival. Mutant M16 (the wide form) fails it. The wide form is one term, left to the mayor. |
| 2 | MINOR | own_thread_test.go, the cost test | The test is red at the base only because nothing is delivered there, not because of the request comparison. It ran without the acknowledgement, so it could not see that path. | Fixed. The test now installs the acknowledgement (its sender is the test's own, not a Google call) and waits for the reaction in the `mentions` room, so both uses of the rule run. Its comment and the evidence say plainly that it is red at the base on delivery, and that the request comparison (0 = 0) is the cost check at the head. |
| 3 | MINOR | inbound.go, the messages scan | An observed message's `Revision` moves forward when the message is edited. An identity post with no timed send record (sent before `SentAt` existed, posted outside the adapter, or a crash between create and the ledger write), edited after the reply but processed before it, does not count. | Left as it is, and stated in the PR. It can only miss a wake, which is today's behavior. A full fix needs a new create-time field in the ledger. |
| 4 | NIT | inbound.go, both scans | A deleted identity post still counts. | Left as it is, and stated in the PR. The identity did post in that thread, and the Slack adapter's own-thread registry does not drop deleted posts either. |
| 5 | NIT | inbound.go, `observeArrivals` | The scan ran before the `known` check, so a redelivery paid for it. | Fixed: `threaded := !known && ownThreadReply(l, m)`. The batch-order case (the identity's untimed post earlier in the same event) is left. It loses only a reaction, not the delivery. |
| 6 | NIT | performance | The scans are O(sends + messages) under the ledger mutex. Neither map is pruned. | Left as it is. That is the same order as the snapshot copy each change already makes, and the gate runs the scan only for untagged room messages in a room set to `mentions`. |
| 7 | NIT, unverified | inbound.go, the thread test | The rule does not read `threadReply`. If Google gave every message in an unthreaded group chat one shared thread name, one identity post would make that chat wake on everything. | Left as it is, and stated in the PR as unverified. The coalescer's shipped own-thread rule makes the same assumption. Requiring `threadReply` would silently disable the fix if event payloads leave the field out, which is also unverified. Missing a delivery is the worse failure here. |
| 8 | NIT | README | Never-silent's "addressed" still means DMs and tags. | Fixed in the changelog line: never-silent notices are unchanged. |
| 9 | NIT | README | A short line was left after the inserted sentence. | Fixed: the paragraph is reflowed. |
