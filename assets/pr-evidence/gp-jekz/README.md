# gp-jekz evidence

In a Google Chat space set to wake on `mentions`, the adapter recorded every untagged room message as `wake_policy` and never delivered it. That included a person's reply in a thread where the adapter's identity had just posted. This change delivers that reply as one turn, as a space set to `all` already does and as the Slack adapter does in its mention-only rooms. In a space set to `mentions`, the acknowledgement treats the reply as addressed. The shipped Google Chat skill says what such a space now delivers.

The code and tests are at `b63f36e3`, on main `4479855bdad372b7d87eff4d1aba0293f7a47f6d`. Every command ran from the repository root through the verify skill's `verify` function, with GNU Bash 5 and Go 1.27. `<scratch>` stands for the lane's scratch folder outside the repository.

| File | What it shows |
| --- | --- |
| red.txt | The new tests at main's `inbound.go`, run through an overlay, so the new test file is the only difference from main. 9 tests fail (12 FAIL lines with their parents): the table rows `mentions_sent_earlier`, `mentions_observed_earlier`, `mentions_group_chat`, `mentions_sent_untimed_then_observed` and `mentions_split_send_first_part`, plus `TestIdentitysThreadReplyIsOneTurn/mentions`, `TestIdentitysThreadReplyGoesAtOnceWithTheWindow`, `TestIdentitysThreadReplyIsAcknowledgedAsAddressed/mentions` and `TestIdentitysThreadRuleMakesNoGoogleCall`. Each fails because nothing is delivered or acknowledged. The 20 that pass there are guards (listed below). |
| green.txt | The same tests at the head: 32 of 32 pass (5 top-level tests, 27 subtests). |
| module.md | vet and the whole gchat/adapter module at the head. Two full runs (the tree just before the commit, then the commit itself) failed with different load waits, 2 and 3 tests, in packages where the change edits no file. The earlier full runs are listed too, including an exit 0 before Codex round 1. |
| load-failures-alone.txt | The first of those runs' two failures, each passing three times alone at the head and at main. Its "head" line is `cd961b2e` with the three files of `b63f36e3` in the working tree. |
| load-failures-alone-2.txt | The second run's three failures, each passing three times alone at `b63f36e3` and at main. |
| python.md | The root and gchat Python suites, which read the Google Chat skill: 609 passed, 128 skipped. |
| mutants.txt | 16 mutants, each removing or changing one term of the rule or one of its two uses. Each fails at least one test. |
| self-review-r1.md | The lane's self-review: 0 BLOCKER, 1 MAJOR, 2 MINOR, 6 NIT, with an outcome for each. |
| codex-r1.md | The Codex STANDARD round against main: BLOCK on 1 CRITICAL and 4 MAJOR. Findings 4 and 5 are fixed. The lane grades 1, 2 and 3 MINOR with reasons and leaves them to the mayor. |
| codex-r1-split-red.txt | The two rows added for Codex finding 4, failing at the round-1 code in both directions. |

These tests pass at main and are kept as guards:

- In `TestUntaggedReplyInTheIdentitysThread`:
  - `all_sent_earlier`, `all_other_thread`
  - `mentions_other_thread`, `mentions_observed_other_thread`, `mentions_person_earlier`, `mentions_no_post`
  - `mentions_sent_later`, `mentions_observed_later`, `mentions_sent_same_time`, `mentions_sent_untimed`, `mentions_split_send_later_part`
  - `mentions_reply_without_thread`, `mentions_reply_with_empty_thread`
  - `mentions_identity_own`, `mentions_chat_app`, `mentions_tagged`
  - `dm_sent_earlier`, `dm_no_post`
- `TestIdentitysThreadReplyIsOneTurn/all`
- `TestIdentitysThreadReplyIsAcknowledgedAsAddressed/all_as_today`

`TestIdentitysThreadRuleMakesNoGoogleCall` is red at main because main delivers nothing. Its cost check is the comparison at the head. In a space set to `mentions`, where both the gate and the acknowledgement run the rule, the reply makes 0 Google requests. In a space set to `all` it also makes 0. The ledger holds 50 other posts by the identity. The rule's function takes only the ledger and the message, so it has no client to call Google with.

The tests are in `gchat/adapter/internal/inbound/own_thread_test.go`. Their send records have the same shape the server's send path writes: `Mine`, `SendKey` and `Thread` on each part's message, no `Revision`, and the Chat create time on each part. Their observed posts go through inbound as the identity's own message events.
