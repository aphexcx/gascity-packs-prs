# gp-jekz evidence

In a Google Chat space set to wake on `mentions`, the adapter recorded every untagged room message as `wake_policy` and never delivered it. That included a person's reply in a thread where the adapter's identity had just posted. This change delivers that reply as one turn, as a space set to `all` already does and as the Slack adapter does in its mention-only rooms. In a space set to `mentions`, the acknowledgement treats the reply as addressed.

The code and tests are at `657db044`, on main `4479855bdad372b7d87eff4d1aba0293f7a47f6d`. Every command ran from the repository root through the verify skill's `verify` function, with GNU Bash 5 and Go 1.27. `<scratch>` stands for the lane's scratch folder outside the repository.

| File | What it shows |
| --- | --- |
| red.txt | The new tests at main's `inbound.go`, run through an overlay, so the new test file is the only difference from main. 7 tests fail (10 FAIL lines including parent tests): the table rows `mentions_sent_earlier`, `mentions_observed_earlier` and `mentions_group_chat`, then `TestIdentitysThreadReplyIsOneTurn/mentions`, `TestIdentitysThreadReplyGoesAtOnceWithTheWindow`, `TestIdentitysThreadReplyIsAcknowledgedAsAddressed/mentions` and `TestIdentitysThreadRuleMakesNoGoogleCall`. Each fails because nothing is delivered or acknowledged. The 19 tests that pass there are guards (listed below). |
| green.txt | The same tests at the head: 29 of 29 pass (5 top-level tests, 24 subtests). |
| module.md | vet, then the whole gchat/adapter module at the head: exit 0, 993 top-level tests pass and 2 skip, 49535 subtests pass. It also notes an earlier run's single load failure, in another package, which passed in this run. |
| mutants.txt | 17 mutants, each removing one term of the rule or one of its two uses. Every mutant fails at least one test. |
| self-review-r1.md | The lane's self-review: 0 BLOCKER, 1 MAJOR, 2 MINOR, 6 NIT, with an outcome for each. |

These tests pass at main and are kept as guards:

- In `TestUntaggedReplyInTheIdentitysThread`:
  - `all_sent_earlier`, `all_other_thread`
  - `mentions_other_thread`, `mentions_observed_other_thread`, `mentions_person_earlier`, `mentions_no_post`
  - `mentions_sent_later`, `mentions_observed_later`, `mentions_sent_same_time`, `mentions_sent_untimed`
  - `mentions_reply_without_thread`, `mentions_reply_with_empty_thread`
  - `mentions_identity_own`, `mentions_chat_app`, `mentions_tagged`
  - `dm_sent_earlier`, `dm_no_post`
- `TestIdentitysThreadReplyIsOneTurn/all`
- `TestIdentitysThreadReplyIsAcknowledgedAsAddressed/all_as_today`

`TestIdentitysThreadRuleMakesNoGoogleCall` is red at main because main delivers nothing. Its cost check is the comparison at the head: the reply makes 0 Google requests in a space set to `mentions`, where both the gate and the acknowledgement run the rule, and 0 in a space set to `all`. The ledger holds 50 other posts by the identity. The rule's function takes only the ledger and the message, so it has no client to call Google with.

The tests are in `gchat/adapter/internal/inbound/own_thread_test.go`. Their send records have the same shape as the server's send path writes them (`Mine`, `SendKey` and `Thread` on the message, no `Revision`, the Chat create time on the send's part). Their observed posts go through inbound as the identity's own message events.
