# Google Chat upload verification

The wire tests ran with Go 1.27.3 against a local fake Chat server. Each case checks the media part’s Content-Type and compares its bytes with the source fixture.

- `red.log` records the regression tests against the upload code at `4d2c6f6b901c754b4c6e929641a0798ab4aed532`. All three Office cases arrived as `application/zip`. The five controls passed.
- `green.log` records the same eight cases against the implementation at `25a942a263c48fca5076667d37b712ae53a4236b`.
- `checks.tsv` lists the verification commands and exit codes. `suite.tsv` lists the standard suite’s result for each package, including test and subtest counts.
- `$OVERLAY_FILE` supplied the versions of the changed Go sources from base commit `4d2c6f6b901c754b4c6e929641a0798ab4aed532` for the real-GC contract run.

The first full-suite invocation used the default 10-minute package timeout and had `GC_BIN` set. Startup and recovery checks missed their deadlines, and the 3,000-message catch-up fixture exhausted its time budget. The standard suite uses the 30-minute package timeout documented in `gchat/README.md`. The optional real-GC contract runs separately with `GC_BIN` set.

The standard suite passed 50,798 tests and subtests and skipped the two opt-in contracts. With those contracts enabled, `TestRealGCReplyReminder` passed. `TestRealGCContract` failed at the inbound routing assertion in `test/contract/contract_test.go:150`. It recorded `local` and expected `no_route`. Running that test with the claim-base Go sources reproduced the same result using the same installed GC binary.

## Review

The implementation self-review checked the extension table, the multipart headers and bytes, the upload root and byte limits, the retry path, the help text, and the test evidence. Each attempt peeks at its own bounded stream and sends the buffered prefix with the rest of the file. A short prefix falls through to SDK detection, and a read error propagates. The review found no outstanding issues in the change.
