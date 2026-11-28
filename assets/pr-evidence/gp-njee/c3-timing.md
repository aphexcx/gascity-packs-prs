# The whole module's timing failures in this round

The whole-module run (C-3) runs every package at once. Four app tests wait on wall-clock limits of three or five seconds, and in this round each failed once inside a whole-module run. Each passes alone, and none goes near the line this round changed: that line acts only on a pass whose context is already cancelled.

| Run | Failed | Its wait | Alone |
|---|---|---|---|
| C-3 at `21a39ade`, while the lane's Codex round and the self-review ran on the same machine | `TestRevokedTokenReplacementResumes` ("health did not become ready in 5s") and `TestFirstStartHistoryIsReadableAndNeverATurn` (its client's timeout) | 5 s | 3 of 3 passed for each at `21a39ade`, in about 3.1 s and 1.2 s |
| C-3 at the code head `80072f80`, with nothing else running | `TestDeliveryWakeApart` ("held POST did not start") | 3 s | 10 of 10 passed at the code head and 10 of 10 at the round base, each in about 1.3 s |
| C-3 at the merge of main `75b9334a`, with nothing else running | `TestNeverSilentGateLockLoss/credentials-running/replaced` ("health did not become ready in 5s"), and its parent | 5 s | 5 of 5 passed at the merge, each in about 18.2 s; 5 of 5 at main `36899bc9`, in the same time |

The app package alone at the code head, `verify -C gchat/adapter go test -count=1 -json -timeout=30m ./internal/app/`: exit 0, 312 passed, 0 failed, in 594 seconds.

Round 2's own whole-module run at `2b406cd6` had no failure, and round 1's had one. Compared with round 2's run, the code head's run has every test name, and three more: `TestChatOwnerCancelledLookupKeepsTheTurn` and its two rows.
