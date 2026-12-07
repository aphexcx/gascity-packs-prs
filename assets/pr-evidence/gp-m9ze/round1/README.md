# Office upload transfer checks

The transfer-size test sends the same 4 MiB ZIP-prefixed payload through the SDK twice. Its transport reads the multipart pipe with a fixed 64 KiB buffer. A pipe read cannot span writes, so the number of nonempty reads exposes small writes without a timing threshold. The fake server checks the Word and ZIP media types and compares both stored files with the source.

| Adapter | Reads for `.docx` | Reads for `.bin` | Result |
| --- | ---: | ---: | --- |
| Original PR head `5af11135`, with the regression test | 262,148 | 133 | FAIL, above twice the control |
| 32 KiB buffer in `b94d869a` | 132 | 133 | PASS |

The separate 32 MiB loopback HTTP/2 probe used TLS and an unthrottled connection. Both calls succeeded.

| Name | Seconds | Media bytes | Wire bytes | Wire / media |
| --- | ---: | ---: | ---: | ---: |
| `big.docx` | 0.049048 | 33,554,432 | 33,665,441 | 1.003308 |
| `big.bin` | 0.049838 | 33,554,432 | 33,665,361 | 1.003306 |

## Growing files

All four combinations of `large-limit.bin` and `large-limit.docx` with and without growth passed. The ZIP prefix takes the Office case through the buffered reader. A file already over the limit sends zero requests. A file that grows during transfer returns a permanent error and no attachment reference.

A scratch mutation fed the Office reader from the file directly. Only the growing Office case failed.

```text
PASS: TestLargeUploadClientByteLimit/large-limit.docx/grow=true
FAIL: TestLargeUploadClientByteLimit/large-limit.docx/grow=true
      stored 17825792 bytes against a limit of 17825791
```

## Compatibility

The final comparison matched **66 of 66** prior-head rows (52 file-type cases and 14 limit, retry, read-error and upload-root cases). The comparison checked media type, byte equality and count, request count and upload type, error kind and text, local-error status and stored part count. The probe substitutes a common label for the fixture directory.

One row, `read-error-first-read .txt`, varied in two earlier runs. The first matched every field except the ephemeral loopback port printed by the HTTP client. The next bound that fake to the reference port and matched the error text, but stored zero parts where the reference stored one. Repeating with the same port matched the full row. In 50 control runs at the original PR head the fake stored one part 49 times and zero once. In every case the client made one multipart request and returned a transient error. The other 65 rows matched on every comparison.

## Reproducing the checks

Run the repository Go commands in [the adapter module](../../../../gchat/adapter) with `GC_BIN` unset. The HTTP/2, compatibility and mutation runs used scratch copies with the read's supplemental probes. The first timing build lacked a shared fixture helper. Adding the story probe and its pre-stream hook completed the timing harness. Only the closed-file fixture needed a fixed port for the exact error-text comparison.

The [command results](checks.tsv) use `$COMPARE_ROWS` for the field comparison, `$HEAD_ROWS` for the sealed prior-head table and `$PROBE_LOG` for each run's observations. The comparison exits 1 for any difference. The two regression failures and the path scan's no-match exit are expected.

Go 1.27.3 passed vet and the three focused packages (116 chat, 445 server and 110 fake-server tests and subtests). All eight original MIME cases passed. The full module passed 50,801 tests and subtests with zero failures. It skipped the two opt-in real-GC contracts.

## Self-review

The STANDARD self-review covered the delta from `5af11135`. The four-byte signature check reads through the per-attempt size-limited stream. The same reader then delivers its buffered prefix and remaining bytes to the SDK. The transfer-size regression, growth mutation and compatibility probes exercise that behavior. The help line describes content detection for encrypted and other non-ZIP files, and the evidence scan found zero machine-local paths. Verdict **CLEAN**.
