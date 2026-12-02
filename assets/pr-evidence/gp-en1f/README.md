# gp-en1f evidence: the join accepts a teammate's direct chat with no code (C7)

- START: f45e6e5675317d91af2bd6fccf7f0a2018f28f63 (main; fetched again before the pull request, not moved).
- Red commit: 03c20aa56f4d61aab2fb0c17680fecf2ad8cd5c8 (tests, the fake's list read, and two declarations: a ReadMembers stub and an untagged Basis field).
- Implementation: d478877fa924d2d07427da928eb08e5980abf046.
- Self-review folds: ffa5f5b3c3ae9691cd12b8dd404a9eb85d62bd5c (the code head). This folder is committed on top of it.
- go version go1.27.3 darwin/arm64. Python 3.12.13 for the Python suite.
- Every test uses fakes only. No run of the lane called Google, a real Workspace, a real gc or a box.

## Files

- `a0.txt`: A0, the three start facts.
- `a1-red.txt`: every TestJoinTeammate row at the red commit: 56 rows, 18 fail on assertions, 38 pass, no build error and no panic.
- `added-rows-at-red.txt`: the two rows added after the red commit (`teammate_road_short_lived_permission`, `empty_yes`), each failing on a copy of the red commit.
- `green.txt`: every TestJoinTeammate row at the code head: 58 rows, 58 pass, with the count per test.
- `scratch/`: the 27 scratch changes, one transcript each, and `SUMMARY.txt`. Each takes one condition out of the fixed code on a copy of the module outside the worktree, runs every TestJoinTeammate test and names the rows that must fail. All 27 bite at ffa5f5b3. None was committed.
- `full-suite.md`: the whole gchat/adapter module at d478877f and at ffa5f5b3, its one load-sensitive failure in each run, and those tests run alone.
- `race.txt`, `vet-gofmt.txt`, `python-gchat.txt`: the race run of the TestJoinTeammate tests, vet and gofmt, and the gchat Python suite.
- `self-review-r1.md`: the self-review's two answers, its six findings and what was done with each.

## Commands and results (gchat/adapter unless said; `verify` is the verify skill's function)

| Command | At | Exit | Counts |
| --- | --- | --- | --- |
| `verify -C gchat/adapter go test -count=1 -json -run '^TestJoinTeammate' ./...` | 03c20aa5 | 1 | 56 rows: 18 fail, 38 pass |
| the same | ffa5f5b3 | 0 | 58 rows: 58 pass |
| `verify -C gchat/adapter go test -race -count=1 -run '^TestJoinTeammate' ./...` | ffa5f5b3 | 0 | chat, fakegoogle, ledger, server ok |
| `verify -C gchat/adapter go vet ./...` | ffa5f5b3 | 0 | |
| `gofmt -l gchat/adapter` | ffa5f5b3 | 0 | nothing printed |
| `verify -C gchat/adapter go test -count=1 -json -timeout=30m ./...` | ffa5f5b3 | 1 | 1056 top-level pass, 2 skip, 1 fail (load-sensitive, see full-suite.md); 49732 subtests pass |
| `verify python3 -m pytest gchat/tests -q -p no:cacheprovider` (repository root) | ffa5f5b3 | 0 | 61 passed, 115 subtests passed |

Not run by the lane: the root Python suite of every pack (the verify skill says it can invoke the real gc on PATH, which this ticket forbids; the hosted Check runs it) and Reachable (untouched).

## Tests and rows (every new top-level Go test begins with TestJoinTeammate)

- `internal/server/join_teammate_test.go`: TestJoinTeammateRoadOpens (A1, 1 row); TestJoinTeammateEachConditionRefuses (A2's 10 rows and 5 more: both domain ids empty, the learned domain id is another account's, a second other member who is only invited, a Google Group member, members on more than one page); TestJoinTeammateNotInvitedIsUntouched (A3, 4 rows); TestJoinTeammateNoCodeTaken (A4, 3 rows: request, empty_yes, yes); TestJoinTeammateOtherOrganizationKeepsTheCode (A5, 8 rows: request, no yes, bad yes and good yes for another domain's direct chat and for a room); TestJoinTeammateIdentityBeforeWrite (A6, 2 rows: the identity changes at the members read, and at the permission); TestJoinTeammateNoSettingDecides (A7, 2 rows); TestJoinTeammateNoOwnerConfigured (ruling 1, 3 rows); TestJoinTeammateBasisOnlyOnARoad (G6, 6 rows).
- `internal/ledger/join_teammate_test.go`: TestJoinTeammateBasisStateFile (A8, 2 rows). The 0.5.0 state file alone has no join attempt, so its row also adds one of the released shape: that attempt is what could gain a basis key.
- `internal/chat/join_teammate_test.go`: TestJoinTeammateMembersRead (6 rows: the read, two refusal shapes, the space check, the body limit, a further page).
- `internal/fakes/fakegoogle/join_teammate_test.go`: TestJoinTeammateMemberListModel (6 rows: the fake's own list read).
- `gchat/tests/test_commands.py`: test_join_teammate_bare_form_and_no_code_needed (join.sh sends the bare form, and counts no_code_needed as a good answer).
- The HTTP answer carries no basis: every server row checks it through the helper `basis`.

## The rows that passed at the red commit, and their scratch changes

| Row that passed at 03c20aa5 | Why it passed there | Scratch change(s) that make it fail |
| --- | --- | --- |
| `chat TestJoinTeammateMembersRead/invalid_space_sends_nothing` | the ReadMembers stub refuses every read | M19-space-check |
| `chat TestJoinTeammateMembersRead/oversized_answer_fails` | the ReadMembers stub refuses every read | M20-body-limit |
| `fakegoogle TestJoinTeammateMemberListModel/everyone` | the red commit carries the fake whole; these rows test the fake | F3-fake-list |
| `fakegoogle TestJoinTeammateMemberListModel/joined_people_only` | the red commit carries the fake whole; these rows test the fake | F1-fake-invited, F2-fake-groups |
| `fakegoogle TestJoinTeammateMemberListModel/scripted_failure` | the red commit carries the fake whole; these rows test the fake | F5-fake-failure |
| `fakegoogle TestJoinTeammateMemberListModel/unscripted_space` | the red commit carries the fake whole; these rows test the fake | F4-fake-unscripted |
| `fakegoogle TestJoinTeammateMemberListModel/with_groups` | the red commit carries the fake whole; these rows test the fake | F1-fake-invited |
| `fakegoogle TestJoinTeammateMemberListModel/with_invited` | the red commit carries the fake whole; these rows test the fake | F2-fake-groups |
| `server TestJoinTeammateBasisOnlyOnARoad/owner_road_identity_changes_before_the_yes_is_used` | no record has a basis at the red commit | M16-basis-unused-yes |
| `server TestJoinTeammateBasisOnlyOnARoad/owner_road_permission_missing_before_the_yes_is_used` | no record has a basis at the red commit | M15-basis-before-use |
| `server TestJoinTeammateEachConditionRefuses/both_domains_empty` | START's answer: a condition fails, and START has no teammate road | M09-both-empty |
| `server TestJoinTeammateEachConditionRefuses/domains_differ` | START's answer: a condition fails, and START has no teammate road | M06-other-domain, M07-equal |
| `server TestJoinTeammateEachConditionRefuses/group_chat` | START's answer: a condition fails, and START has no teammate road | M01-type |
| `server TestJoinTeammateEachConditionRefuses/group_member_present` | START's answer: a condition fails, and START has no teammate road | M12-show-groups |
| `server TestJoinTeammateEachConditionRefuses/members_on_more_than_one_page` | START's answer: a condition fails, and START has no teammate road | M02-read-fails, M13-one-page |
| `server TestJoinTeammateEachConditionRefuses/members_read_empty` | START's answer: a condition fails, and START has no teammate road | M03-no-other |
| `server TestJoinTeammateEachConditionRefuses/members_read_fails` | START's answer: a condition fails, and START has no teammate road | M02-read-fails |
| `server TestJoinTeammateEachConditionRefuses/no_other_member` | START's answer: a condition fails, and START has no teammate road | M03-no-other |
| `server TestJoinTeammateEachConditionRefuses/other_domain_empty` | START's answer: a condition fails, and START has no teammate road | M06-other-domain |
| `server TestJoinTeammateEachConditionRefuses/other_is_a_bot` | START's answer: a condition fails, and START has no teammate road | M05-human |
| `server TestJoinTeammateEachConditionRefuses/own_domain_empty` | START's answer: a condition fails, and START has no teammate road | M08-own-domain |
| `server TestJoinTeammateEachConditionRefuses/own_domain_learned_for_another_account` | START's answer: a condition fails, and START has no teammate road | M10-own-account |
| `server TestJoinTeammateEachConditionRefuses/room` | START's answer: a condition fails, and START has no teammate road | M01-type |
| `server TestJoinTeammateEachConditionRefuses/second_other_member_only_invited` | START's answer: a condition fails, and START has no teammate road | M04-exactly-one, M11-show-invited |
| `server TestJoinTeammateEachConditionRefuses/two_other_members` | START's answer: a condition fails, and START has no teammate road | M04-exactly-one |
| `server TestJoinTeammateNoOwnerConfigured/other_organization_refused` | START's answer: a condition fails, and START has no teammate road | M07-equal |
| `server TestJoinTeammateNoOwnerConfigured/room_refused` | START's answer: a condition fails, and START has no teammate road | M01-type |
| `server TestJoinTeammateNoSettingDecides/matching_mail_domain_does_not_open` | START's answer: a condition fails, and START has no teammate road | M07-equal, M17-mail-domain |
| `server TestJoinTeammateNotInvitedIsUntouched/already_member` | START's answer: the read is not INVITED | M14-invited |
| `server TestJoinTeammateNotInvitedIsUntouched/membership_read_fails` | START's answer: the read is not INVITED | M14-invited |
| `server TestJoinTeammateNotInvitedIsUntouched/no_invitation` | START's answer: the read is not INVITED | M14-invited |
| `server TestJoinTeammateNotInvitedIsUntouched/no_membership_at_all` | START's answer: the read is not INVITED | M14-invited |
| `server TestJoinTeammateOtherOrganizationKeepsTheCode/other_domain_direct_chat/bad_yes` | START's answer: a condition fails, and START has no teammate road | M07-equal |
| `server TestJoinTeammateOtherOrganizationKeepsTheCode/other_domain_direct_chat/no_yes` | START's answer: a condition fails, and START has no teammate road | M07-equal |
| `server TestJoinTeammateOtherOrganizationKeepsTheCode/other_domain_direct_chat/request` | START's answer: a condition fails, and START has no teammate road | M07-equal |
| `server TestJoinTeammateOtherOrganizationKeepsTheCode/room/bad_yes` | START's answer: a condition fails, and START has no teammate road | M01-type |
| `server TestJoinTeammateOtherOrganizationKeepsTheCode/room/no_yes` | START's answer: a condition fails, and START has no teammate road | M01-type |
| `server TestJoinTeammateOtherOrganizationKeepsTheCode/room/request` | START's answer: a condition fails, and START has no teammate road | M01-type |

The scratch changes:

- F1-fake-invited: the fake's filter of invited members taken out
- F2-fake-groups: the fake's filter of group members taken out
- F3-fake-list: the fake's scripted list not served
- F4-fake-unscripted: the fake answers an unscripted space
- F5-fake-failure: the fake's scripted failure not served
- M01-type: the type condition (DIRECT_MESSAGE) taken out
- M02-read-fails: a failed members read opens the road
- M03-no-other: the condition that another member exists taken out
- M04-exactly-one: the condition of exactly one other member taken out
- M05-human: the human condition taken out
- M06-other-domain: the other member's domain conditions (not empty, equal) taken out
- M07-equal: the equality of the two domain ids taken out
- M08-own-domain: the identity's own domain conditions (not empty, equal) taken out
- M09-both-empty: both not-empty conditions taken out
- M10-own-account: the check that the learned domain id is the identity's own taken out
- M11-show-invited: the read no longer asks for invited members
- M12-show-groups: the read no longer asks for group members
- M13-one-page: a list with a further page is taken as the whole list
- M14-invited: the INVITED condition taken out: the teammate test runs on every read
- M15-basis-before-use: the owner's basis written before the yes is used (at the permission)
- M16-basis-unused-yes: the owner's basis written when the yes was not used (identity changed)
- M17-mail-domain: a set mail-domain setting opens the road
- M18-omitempty: the record's basis is written even when empty
- M19-space-check: the members read's space check taken out
- M20-body-limit: the 64 KiB body limit taken out of a membership answer's decode
- M21-identity-before-write: the teammate road's identity read before the write taken out
- M22-empty-yes: an empty yes taken as no yes (the value read instead of its presence)

M06 and M08 each take out two conditions together: one not-empty check and the equality. A not-empty check alone never decides a row, because the equality also fails whenever exactly one side is empty. The row `both_domains_empty` is where the two not-empty checks decide, and M09 takes them both out. M21 and M22 are for rows that fail at the red commit; they show that the identity read before the write (F5) and the empty-yes fix are each pinned.

## Names chosen

- `chat.Client.ReadMembers`, the one members read, and `membershipRequest`, the shared call that `membershipCall` now uses.
- In `internal/server`: `teammateDirect` (the five conditions), `joinTeammate` (the road), `joinWrite` (the one write and its answer, shared by both roads), `onRoad`, `basisOwnerYes` and `basisTeammate`, `joinUnknownIdentity` (START's words, now a package constant), `joinNoCodeNeeded`, `joinInput.yesGiven`, and `joinResult.basis`. `basis` is unexported, so the HTTP answer never encodes it.
- `ledger.JoinAttempt.Basis`, JSON key `basis`, `omitempty`.
- The fake: `MemberLists`, `MemberListError` and `MemberListQueries`. In `join_test.go`, `joinFixture.onMint` is a hook the key holder runs while it answers the join's permission request.

## Choices made by the nearest rule

- An attempt on the teammate's road keeps `teammate_direct` whatever comes after the five conditions held with the bare form: a refused permission, an unusable permission, a changed identity, or Google's answer to the write. `no_code_needed` reaches no road and carries none. On the owner's road, `owner_yes` is written only after the yes is saved as used.
- The learned domain id counts as the identity's own only while the state's `identity_user_id` is the identity the join read.
- "Other members" are every listed membership that is not the identity. There must be exactly one, it must carry a user (a Google Group member counts as another member and refuses), and that user must be HUMAN. The read asks for invited and group members (`showInvited`, `showGroups`) and refuses a further page.
- The teammate's road's answer when the permission cannot be used is START's without its owner's-yes clause: "The permission could not be used to join. Nothing changed; run it again."
- A6's refusal uses START's words for an identity that is not known safely ("The identity is not known safely yet. Nothing changed; ..."), because no yes was used.
- Any `yes` the request names, even an empty one, is `--yes` on a teammate's direct chat.

## Fixtures and comments that carry a premise, each marked UNPROVEN (C7 premise Un)

- U2 (a teammate's new direct chat shows the identity INVITED): `gchat/adapter/internal/server/join_teammate_test.go:75`, the INVITED membership of `spaces/AAA`.
- U3 (one members read answers an invited identity and carries each member's domain id): `gchat/adapter/internal/server/join_teammate_test.go:42, :78, :237, :396, :523`; `gchat/adapter/internal/chat/join_teammate_test.go:19`; `gchat/adapter/internal/fakes/fakegoogle/join_teammate_test.go:15`; the fake's `MemberLists` and `memberList` (`gchat/adapter/internal/fakes/fakegoogle/fakegoogle.go:66`, `gchat/adapter/internal/fakes/fakegoogle/membership.go:91`); and the read itself (`gchat/adapter/internal/chat/membership.go:61`).
- U4 (a box has learned its own domain id): `gchat/adapter/internal/server/join_teammate_test.go:81, :88`, the learned domain id `domain-a`.

## Lines removed from test files that exist at START

None. `git diff --numstat f45e6e5675317d91af2bd6fccf7f0a2018f28f63 HEAD -- gchat` shows `join_test.go` with 7 lines added and 0 removed (the `onMint` hook), and `test_commands.py` with 15 added and 0 removed.
