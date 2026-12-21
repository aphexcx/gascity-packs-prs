# Review round 1

Reviewer: a fresh subagent on the builder's model (claude-opus-5-5), read-only, given only the brief.
Reviewed: c486716d..def2deff (tree 70f1929b). Review rules: REVIEW.md at origin/main.
Verdict: CLEAN. No blocking finding, no minor finding, four style notes.

What the reviewer ran (module directory, GOMAXPROCS=4; as it reported them, its transcripts are not kept):

- At def2deff: the new start-up test and Scenario 4 passed 6 of 6, the retry-pass test 200 of 200, gofmt and go vet clean.
- The base `acked_delivery.go` swapped in by overlay: the start-up test fails at acked_delivery_test.go:1189 (both temp files remain) and Scenario 4 at :711 (the planted file keeps both markers).
- The r16 fault put back (the pass's tail trusting its own tally): the retry-pass test fails 3 of 3 at inbound_rejection_ladder_test.go:2605, the wait this change leaves as it was.

What it checked:

- Can the removal delete a file a live writer still needs? No. Only `ackedAtomicSave` uses the `.acked-` prefix (the ledger save and the health save). Every other writer in `.gc/slack` uses a different prefix. The manager is built once at start-up, before its poll loop runs. Symlinks and directories are skipped. Two adapters on one city would race, but they already overwrite each other's ledger, and the README already lists that setup as a known foot-gun.
- Does the Scenario 4 barrier prove a whole poll pass after both acks? Yes. `tick` runs only from `run`'s one goroutine and probes each target once at the start of its pass. After both acks only the policy's default target remains. The other probe callers need a new event or the start hook, and this test has neither. Inbound recovery holds only lines without an acked-delivery id.
- Is the planted file a fair stand-in for a real kill? Yes: same name shape, mode, directory and timing. Its content is the committed ledger rather than the interrupted save's bytes, which the removal does not depend on.
- Anything private? No. The diff and messages carry only invented ids.

Style notes and their outcomes:

1. The retry test's own 3 s loop could be `waitFor` if the closure kept the last values. INTENDED: the loop keeps the last owed and armed values for the failure message, as the old check printed them.
2. The barrier's comment leaves out that it relies on one target per pass after the acks. DOES NOT MATTER for this test, which has one target. A test that adds a target needs two probes per target.
3. The planted names `.acked-1492655768` and `.acked-937266969` look like real `CreateTemp` output. INTENDED: they are copied from the failing run's leftover (01-base-leftover-file-content.txt).
4. The removal runs only with acked delivery on. DOES NOT MATTER: a city that turns it off keeps `ledger.json` with the same owed text, as before.
