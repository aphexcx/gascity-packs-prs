# gp-8yhbb: the acked-delivery temp file a killed save leaves

Base c486716d. Tests 93520cae (red at the base), fix def2deff. Go 1.27.3, darwin/arm64, 32 CPUs, every run with GOMAXPROCS=4 from `slack-full/adapter` inside the verify skill's clean environment. The box was shared with other lanes. Each repeated run's and the subset run's 1-minute load average is in 04-repeated-runs-summary.txt; the other runs recorded none.

## Verdict: a product fault

A save killed between `ackedAtomicSave`'s `CreateTemp` and its `Rename` (acked_delivery.go:583 at c486716d) leaves a `.acked-<n>` file. For the ledger, that file holds the owed rows with their message text: the `replay_inbound` and `replay_parts` copies set at Admit (:744-745), which the replay needs and the ack drops (:1540-1541). Nothing removed the file. The start-up sweep (main.go:1861, tmp_sweep.go) covers only `<name>.tmp` and `<name>-*.tmp`. The text therefore outlived recovery, while the committed ledger beside it was compacted. The test's check did not walk a file it should not, and its kill did nothing a real kill cannot (OOM, power loss, kill -9). The committed ledger also carries an owed row's text until its ack, but that is by design: it is the replay's source.

## Files

- 01-base-failing-run.txt: Scenario 4 at the base, 20 runs with a dump-only probe overlay, 1 failure.
- 01-base-leftover-file-content.txt: from that failure, the directory listing, the leftover file's content (both markers in the owed rows' replay copies) and the committed ledger.json (acked, no marker).
- 02-red-tests-before-fix.txt: the new start-up test and the changed Scenario 4 over the base product code, failing 3 of 3 each.
- 03-green-after-fix.txt: all three named tests at the fix, passing 3 of 3 each.
- 04-*: each named test 50 times, then once with -race, at def2deff. Summary: 50/50, 50/50, 50/50, and 1/1 under -race for each, with no data race reported.
- 05-slow-tail-*: a 100 ms pause injected between a confirmed record write and its durable mark. The base retry test fails 5 of 5 with one verdict still owed ("nothing owed (1), no retry armed (true)"), the failure the bug report describes from another lane's run. The new one passes 5 of 5. This is what the change adds to the retry test: determinism, not new coverage.
- 06-mutant-*: three mutants, each killed. One leaves a timer armed after catching up: the new bounded wait catches it, and so does the base test's 60 ms check (its own file). One keeps the tail's timer entry. One skips the ledger directory's removal.
- 07-touched-area-subset.txt: every test in the files that build the acked-delivery manager or hold the changed tests, plus the race-only wait-helper test, once: 166 passed, 0 failed.
- 08-review-round-1.md: the self-review's first round (the code), CLEAN.
- 09-review-round-2.md: the second round (this folder), one blocking finding, fixed.

Not run locally: the full `slack-full/adapter` suite, which the verify skill leaves to the hosted Check workflow (one registration test's child defaults to a real address).
