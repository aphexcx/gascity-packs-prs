# gp-d23m evidence

START `d9e5647588b52ee2e23f5ff25a557af066e66db9` (main). Commits:

| Commit | What it holds |
|---|---|
| `89f2a24b` | the first tests, red: a teammate's direct chat that Google hides |
| `1a1882ec` | the second tests, red: Google refuses the space read too |
| `6608f72f` | the change, the ledger's tests, and C7's text amended |
| `9fbf5599` | the self-review's tests, red on the code of `6608f72f` |
| `e7047ef6` | the self-review's fixes |
| this commit | this evidence |

Every run went through the verify skill's function. Fakes only: no run
called Google, used a real Workspace or touched any box.

## The cause

On a customer box, a team member opened a direct chat with the box's
mayor. The message arrived as a turn. Then Google refused every call the
identity made in that chat with HTTP 403 PERMISSION_DENIED. That included
the join's first read, the GET of the identity's own membership. The join
mapped that 403 to `google_unknown`, "Google answered HTTP 403
PERMISSION_DENIED. Nothing changed.", and stopped before C7's teammate
test. The base had the same read and the same answer before C7, so a newer
release could not have helped. This is a pack bug: C7's premise U2, that
Google shows such a chat INVITED, is false on a real box.

## Files

| File | Contents |
|---|---|
| `red-1.txt` | The first tests on START's code: 17 fail on the join's answer (`google_unknown`), 8 pass. The 8 are the guard rows, which keep START's answer. |
| `red-2.txt` | The first and second tests on START's code: 21 fail, the same 8 pass. |
| `red-review.txt` | The self-review's tests on the code of `6608f72f`. Two fail: a join under another identity on evidence the first identity received, and a join on a record a restore planted. The inbound coverage test passes, as it must. |
| `green.txt` | Every TestDirectChatAnswer test at `e7047ef6`: 43 pass, in `internal/server` and `internal/ledger`. |
| `module.md` | The whole gchat adapter module, three runs in the lane, and the load-sensitive failures run alone at START's code and at the head. |

## The tests and what each shows

- TestDirectChatAnswerDeliveredTeammateJoinsWithNoCode: reads refused, and
  the sender was a same-domain human. The answer is `no_code_needed` for
  `--request` and `--yes`, then `joined` with one self create and basis
  `teammate_delivered`.
- TestDirectChatAnswerDeliveredEvidenceRefuses: reads refused, and the owner's
  code decides when:
  - the sender is from another domain, or its domain id is empty;
  - the identity's own domain id is empty;
  - the sender is a bot, or has an unknown type, even when its text claims
    one;
  - two different senders wrote;
  - only a later read, not the delivery, gave a domain id.
- TestDirectChatAnswerHiddenChatStillAsksTheTeammateTest: when the members
  read answers, it decides, and a reply of another domain is not overridden.
- TestDirectChatAnswerEveryTeammateReadRefused: Google refuses the space read
  itself, and the evidence decides with no members read. A 503 on the
  members read never lets the evidence decide.
- TestDirectChatAnswerHiddenChatTakesTheOwnersRoad: the plain answer, then
  `--request` and `--yes` join on the owner's code.
- TestDirectChatAnswerHiddenChatWithNoOwner and
  TestDirectChatAnswerRefusalNamesTheHiddenChat: every answer short of a join
  names the hidden chat.
- TestDirectChatAnswerOnlyADeliveredDirectChat: a refused read keeps START's
  answer when:
  - nothing was delivered;
  - the message came in a room, a group chat or another direct chat;
  - the only message was the identity's own;
  - the state names another identity;
  - the read was refused with another status.

  In each case no members read is made and no permission is asked.
- TestDirectChatAnswerEvidenceBelongsToItsIdentity,
  TestDirectChatAnswerRestoreDropsTheEvidence and
  TestDirectChatAnswerInboundRecordsOnlyTheOtherSender: the self-review's
  findings.
- TestDirectChatAnswerPeerRecord and TestDirectChatAnswerPeerCloneAndFile
  (`internal/ledger`): the record's rules, its clone, and its key in the
  state file.

The three tests at START that pin a refused membership read to
`google_unknown` are unchanged. `git diff --numstat START HEAD` shows lines
changed only in the two new test files.

## Self-review

A fresh reviewer on the same model read the whole diff against main. It
found no BLOCKER.

- MAJOR: C7's own sentences in the README and the skill still said the rule
  fires only after an INVITED read. They are amended in place in
  `6608f72f`.
- MINOR: the evidence was not tied to the identity that received it. Fixed
  in `e7047ef6`, with a test red at `9fbf5599`.
- MINOR: a state restore could plant the evidence. Fixed in `e7047ef6`, with
  a test red at `9fbf5599`.
- MINOR: it was unmarked that Google delivers the sender's domain id. It is
  now UNPROVEN in the README and the changelog.
- NIT: the members read and the space read used different 403 rules. Both now
  count HTTP 403.
- NIT: inbound coverage for the identity's own message, an edit and a
  deletion. Test added.
- NIT, left as is: the hidden road counts any delivered message, not only a
  turn, when choosing the road. That only moves a chat to the owner's road.
- NIT, left as is: a create refused on the hidden road keeps the words "An
  invitation exists".

## Handoff, in a clean clone at `e7047ef6`

The verify skill's handoff checks ran in a clean local clone of the branch
at `e7047ef6`, with Python 3.12 (pytest, PyYAML, jsonschema) and Node 24:

| Check | Result |
|---|---|
| the 15 Python directories CI selects (`python.txt`) | 3,352 passed, 154 skipped, 11,049 subtests passed, exit 0 |
| Reachable's Node suite, the archive replay case excluded by name (`reachable.txt`) | 219 tests: 218 pass, 1 skipped, exit 0 |
| `go vet ./...` in `gchat/adapter` | clean, exit 0 |
| `go test -count=1 -json -timeout=30m ./...` in `gchat/adapter` | 50,876 pass, 2 skip, 5 fail: all time limits (see `module.md`) |
| `gofmt -l gchat/` | prints nothing |

The machine was shared and heavily loaded: the load average was 65 when
the Go run ended. Every failure, here and in the lane's runs, is a time
limit in a test this branch does not change. Run alone and interleaved
with START's code, they fail at the same low rate at START as at the head,
as `module.md` records.
