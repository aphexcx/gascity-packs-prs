# gp-k1lm: round 2 of the Google Chat adapter's owner part

Round 2 fixes five things a review of round 1 found. A one-time code in the shapes the cut finds no longer reaches the arrival reaction's provider; the shapes it does not find are named in the pack's README and under Open in the pull request. The mayor's own account is not knocked as a sender after a credential change. A removed owner's later acts lose the owner label. No test prints a code's value. And the public self-review names no internal record.

- Round base: `ef21d6aab4cd009700b2e4cba6f6d156ea37fb54` (round 1's head). Main is `926f17912914d9470b4ef477cc65e9fb70792b56` and has not moved, so nothing was merged in.
- Code head: `2b406cd6739ee4610e7407196604b148b1711e38`. The next commit adds this folder only.
- `go version go1.27.3 darwin/arm64`. Python 3.12.13 for the pack's tests.
- The text that rules, in order: the contract (sha256 `41304ce9…`), then the round's order and the mayor's ruling on point 2 of 2026-11-28, then the rulings of round 1.

## Commits

| Commit | What |
|---|---|
| `fed7f9b7` | Point 2, red: one table of texts that carry a made-up code, read at three levels. 20 of its 29 rows fail at each level, and each failure says the provider read the whole code. |
| `9766aa84` | Point 2: `owners.Cut`, applied by `config.AckRedact` after the secret redaction. |
| `3b639190` | Point 3, red: a code from the mayor's own account under a new credential reaches the door. |
| `08b32fb9` | Point 3: who the adapter is gets read at the time of a take. |
| `8e01d95c` | Point 4, red: five ways a removed owner's later act still says owner. |
| `5724d04e` | Point 4: every frame is asked again at the one POST. |
| `d62a99ef` | Point 5: failure messages carry no code, and round 1's evidence shows none. |
| `56d59be3` | The README and the changelog for point 2. |
| `f714e8c6` | Point 6: round 1's self-review names no internal record. |
| `fd6ad2db` | The self-review's fixes: a frame is never raised to owner at delivery, and two rows and a README sentence show the cut taking ordinary words with a code's shape. |
| `26c05f8f` | The lane's Codex round, red: 13 rows across chat, app, token and inbound, with the declarations they need, not yet used. |
| `984baebd` | The lane's Codex round, fixes. |
| `2b406cd6` | The changelog line for the wait. |

## Points 3 and 4: SHOWN

- **Point 3, SHOWN** ([p3-red.txt](p3-red.txt) at `3b639190`, [green.txt](green.txt) at the code head). In the red, the state carried the identity of an earlier credential. A new sign-in that names no account signed in as the mayor's own account. Before any Chat answer showed that account, a code-shaped direct message from it was handed to the door. In the green, `chat.Client.ConfirmedIdentityUserID` vouches only for an identity named by the credential still in use (`bindIdentity` binds it to the credential's generation), or one a create response showed, a notice's included. The key holder forgets the earlier account's identity when a replacement mints (the lane's Codex round, finding 3). Until then, no code-shaped message is handed to the door, whoever sent it. The turn ends with the fixed line that the box could not check the code, and one `gchat owner claim` log line records `result` `no_answer` with `refused` `identity_unconfirmed`. Rows: the mayor's account, and another person, while the identity is carried over (both refused); another person once the credential names the identity, and once a create response shows it (both knocked). `bindIdentity` is the app's one place that tells the client which kind its identity is. A code-shaped message from the account the state carries waits, unacknowledged and unrecorded, until the adapter can tell whether that account is still its own (`TestChatOwnerCarriedAccountCodeWaits`, the Codex round's finding 5).
- **Point 4, SHOWN** ([p4-red.txt](p4-red.txt) at `8e01d95c`). No clause of the contract makes the owner label the one of the original message's time. C5 reads "the frame of an inbound message … call[s] it" (the one owner function). In the red, after the owner's removal, five things still said owner: a deletion without its sender, a reaction deletion without its user, a retry, an operator replay, and held room messages. In the green, `framesNow` asks each frame again before every POST, a repost's included, and every stored turn leaves by that POST. It asks for the sender the stored change records, never one read from the frame's words, and with the sender's address now. A change the adapter did not frame keeps its text (the Codex round's findings 1 and 4). Further rows: only the class word changes; an owner who still is one keeps the label; each member of a merged turn is asked for its own sender; a frame is never raised to owner at delivery (the self-review's finding 1); a frame with no known sender keeps no owner label.

## Point 2: where a message's text can go

- **The arrival reaction's provider** (`ACK_REACTION=jev`) is the only outside service that reads a message's text. `owners.Cut` sits before it, after the secret redaction (`config.AckRedact`), and a text that is all code is cut whole before the redaction reads it.
- **Google Chat** gets the mayor's own replies and the adapter's fixed notices, which are lines chosen by cause. An inbound message's text never goes back to Google.
- **The People directory, the Workspace events API, Pub/Sub and the key holder** get Chat user ids, subscription names, acknowledgements and token requests. None of them gets text.
- **The city** (`gc`) gets the turn with its text, as C2 says: "the owner's message, which the pack delivers and records as any message". The city is not an outside service.
- **Logs** carry no message's text. No log call takes one. The claim, owners and join lines carry Chat ids, message names and results. The stopwatch records ids and times. The operator mail says itself that it "never carries the message's text or its sender". One error path is logged up to 256 characters: the city's own problem title and detail when the city refuses a turn. The adapter puts no message text there.

What the cut costs is in the pull request. The 100 shared redaction cases, in `gchat/adapter/internal/redact/testdata/cases.json`, are unchanged, and so is the secret redaction of every other adapter. This adapter's own test of what the provider reads (`TestJevStateIsRedactedLikeSlack`) now expects the cut after the Slack redaction's output. At the base it matched all 100 cases. At the head it matches 94 exactly, and asserts that the other 6 send nothing, because the cut leaves them blank. 12 expected states changed in all, each a credential-shaped string.

## The commands of record and their counts

The repository's verify skill at the base is the command of record. Its function runs every command. "Tests" counts every test and subtest event.

| Check | Command | Before (the round base) | After (the code head) |
|---|---|---|---|
| C-1 | `verify -C gchat/adapter go test -count=1 -json -run 'ChatOwner\|JoinTeammate' ./...` | 136 passed, 0 failed ([c1-before.txt](c1-before.txt)) | 184 passed, 0 failed; every test of before is there, 48 are new ([green.txt](green.txt)) |
| reds | the same filter at each red commit | n/a | point 2: [p2-red.txt](p2-red.txt); point 3: [p3-red.txt](p3-red.txt); point 4: [p4-red.txt](p4-red.txt) |
| C-2 | `verify -C gchat/adapter go vet ./...` | exit 0 (round 1) | exit 0 |
| C-3 | `verify -C gchat/adapter go test -count=1 -json -timeout=30m ./...` | 50627 passed, 1 failed, 2 skipped (round 1, at `2563f6dc`, whose code `ef21d6aa` keeps) | 50676 passed, 0 failed, 2 skipped ([c3-whole-module.txt](c3-whole-module.txt)) |
| C-4 | `verify -C gchat/adapter go test -race -count=1 -json -run 'ChatOwner\|JoinTeammate' ./...` | 136 passed (round 1) | 184 passed, 0 failed ([c4-race.txt](c4-race.txt)) |
| C-5 | `verify -C gchat/adapter gofmt -l .` | prints nothing | prints nothing |
| C-6 | `verify python3 -m pytest gchat/tests -q -p no:cacheprovider` | 60 passed, 113 subtests passed | 60 passed, 113 subtests passed |

No test was removed. Two existing assertions changed on purpose:

- `TestJevStateIsRedactedLikeSlack` now expects the cut after the Slack redaction.
- Two `DeepEqual`s on the stand-in door's lines compare `[]map[string]string(got)`, because `fakedoor.Requests` now answers the named type `Lines`.

## Reviews

- [The self-review](self-review-r2.md), by a fresh reviewer on the lane's model: 0 BLOCKER, 0 MAJOR, 3 MINOR, 4 NIT, each with its outcome.
- [The lane's Codex round](codex-r3-outcomes.md): BLOCK, 4 CRITICAL, 1 MAJOR, 3 MINOR, 1 NOTE. Its reds are in [cx-red.txt](cx-red.txt) and the outcomes in the file. Two MINORs are left to the mayor.
