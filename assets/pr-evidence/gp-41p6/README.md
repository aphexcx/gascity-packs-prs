# gp-41p6: delivered versus ingested

Base: ec42f23490a123903fd284eec6d08752d6b29a92. Local record:
`/Users/example-user/city/assets/ops/records/slack-ingestion-20261030/gp-41p6/`.
The full claimed spec, selected original journal rows, structured transcript
evidence, validation logs and completion manifest are retained there.

## Measurement before changing code

| Slack message | gc receipt | tmux receipt | bytes | harness enqueue/render |
| --- | --- | --- | --- | --- |
| 1700010660.000100 | ir-93767-158 | nr-93767-177 | 2373 | absent |
| 1700010720.000100 | ir-93767-172 | nr-93767-191 | 1963 | absent |
| 1700010780.000100 | ir-93767-173 | nr-93767-192 | 693 | both present |
| 1700010840.000100 | ir-93767-174 | nr-93767-193 | 1210 | absent |
| 1700010900.000100 | ir-93767-175 | nr-93767-194 | 3526 | both present |
| 1700010960.000100 | ir-93767-176 | nr-93767-195 | 628 | both present |
| 1700011020.000100 | ir-93767-177 | nr-93767-196 | 1841 | absent |

All seven transport receipts report complete payloads and `submitted=true`.
The adapter used `POST /v0/city/{city}/extmsg/inbound` with
`X-GC-Delivery-Receipt: require`. The raw inbound journal is the relevant
receipt surface for these events, not the separate company-room ingress store.

The two mayor transcripts were
`87275b55-c774-4c9d-9013-898e1c0f7b3c.jsonl` and
`1a4163cb-9eb3-4b65-a431-0f8e2f6ca888.jsonl`, under the city Claude project.
The three surviving lines have enqueue, `absorbed_mid_turn` removal, rendered
`queued_command` attachments, and user API text. The four missing lines appear only
in later diagnostic/manual tool reads. Those are excluded from ingestion proof.
The current nudge state had no mayor pending items; it is not a historical
snapshot and cannot prove the past queue contents. `gc session peek` likewise
shows the present pane, not the missing historical input.

The fourth loss, reported by the mayor at 00:34Z, is included in
`incident-journal.jsonl`. Its 22:42:07.635513Z adapter row reports 1,679 payload
bytes and one quoted-context line. The transport reports 1,963 framed bytes.
The only transcript hits are a 22:50:28 manual tool result and its API snapshot;
neither is ingestion. The local record retains `journal-fourth.jsonl`,
`transport-fourth.log`, `transcript-fourth.json` and the extraction script.

Supervisor evidence is in `~/.gc/supervisor.log`, and adapter evidence in
`.gc/services/slack/logs/service.log`. The loss is between a tmux transport write
and harness enqueue. No historical evidence distinguishes an input-loop loss
from an unsubmitted draft. gc's `submitEnterAndConfirm` accepts any busy sample
after Enter, without establishing a new transition; it can therefore falsely
confirm a new paste while the target was already busy. Fork bead `gf-b78` owns
that change and was routed by the mayor. GitHub issue creation was attempted,
but aphexcx/gascity has issues disabled (papercut pc_e351afea85e3).

## Adapter change

The journal stores a complete payload SHA-256 and proof format, never message
text. The observer accepts actual rendered Claude/Codex user records, matches
the complete payload and extmsg coordinates, and writes `ingested` with entry
evidence. After three minutes without proof it writes `delivered_unseen`, sends
a deduplicated mayor mail, and records completion. Disk journal reconstruction
preserves restart recovery. The test reproduces three lines inside thirty
seconds with quoted-context windows, the missing middle input, a later manual
read that must not count, and exactly one alert across observer restart.

The first completed Codex gate found four major gaps: concluded pending/mixed
fanouts, held-alias fingerprint format, session-name resolution, and proof
hidden by compaction pagination. Four regressions failed before the fixes and
passed afterward. Handoff eligibility is now retained per member; direct
reminders share their recording path; canonical targets are pinned in the
journal; transcript reads follow older pages within one shared budget.

The second completed gate found lifetime name caching and receipt updates
overwriting earlier ingestion/timing. Additional regressions reproduce name
reassignment, repeated conclusions after ingestion, postponed unseen alerts,
and delayed confirmation of input already rendered. Resolution is now fresh
for new deliveries, while journal reconstruction retains each delivery's
canonical pin, original interval and terminal ingestion result.

The third completed gate found that native Codex records have no ordinal and
that mention-only confirmation can finish long after input was rendered.
Both regressions failed before the fixes. Native records now get a stable
SHA-256 evidence identifier, and actual direct send paths preserve their send
timestamp through confirmation before writing their first journal row.

The fourth completed gate found a recovery handoff that returned without
enrolling complete pending members. The regression connects the existing
recovery path to the observer: a rendered recovery must become `ingested`,
while a missing one must produce one durable unseen alert. Both cases failed
before the fix. The recovery branch now notifies the journal before returning.

The fifth completed gate found a hardcoded provider in the rendered-header
matcher. A regression with `slack-secondary` failed before the fix. The journal
now preserves the message's actual provider, independent of later config,
and matching rejects another provider's otherwise identical payload. Rows
written before provider recording retain the default `slack` interpretation.

The sixth completed gate found that one-day retention could delete pending
observations at midnight. The new regression failed before the fix. Pruning
now uses the same reconstruction as the observer and preserves the oldest
unresolved delivery's day and later segments until ingestion or a successful
alert. Tests cover midnight rollover, an alert outage across another day, and
normal pruning resuming once the observation settles.

The seventh completed gate found the related initial-pending case: timing
must survive midnight even before a handoff becomes eligible for observation.
That regression failed before the fix. Pruning now retains unresolved receipt
timing separately and releases it when the receipt concludes. Its actor-label
parsing finding is also fixed: complete payload hashes select among ambiguous
sender separators. An adjacent mixed-fanout regression additionally proved that
complete pending members must enroll on the initial receipt, without waiting
for a callback that may never run; both initial and concluded receipts do so.

The eighth completed gate found that abandoned pending receipts could pin
retention forever. Regressions now include the original acceptance before
recovery under a new receipt ID, timeout and both shutdown paths, and restart
without a terminal callback. Follow-ups ending without a gc conclusion record
an adapter-only `follow_up_ended` / `unverified` disposition. Orphan timing is
protected for at most 23 minutes (the existing recovery ladder plus a margin);
actual handoff observations and failed alerts retain their independent protection.

The observer never replays a message. No peer-city delivery, company receipt
state machine, dead-letter semantics, production binary, or founder-gap-watch
manifest is changed. Bounds and unsupported-format behavior are documented in
`slack-full/docs/inbound-ingestion.md`.

## Validation

Go 1.27.3 darwin/arm64; Python 3.13 in an isolated uv pytest environment.
No Node or pnpm commands were used.

- Before implementation: `go test -run '^TestInboundJournalCarriesSessionProofIdentity$' -count=1 .`
  in `slack-full/adapter` failed because the delivered row lacked proof identity.
- `go test -race -json -count=1 ./...` in `slack-full/adapter`: exit 0,
  1,427 top-level tests / 12,822 tests including subtests passed; two skipped
  (`TestIngestionLiveBusySessionProof` and `TestMinimalReplayMeasurement`).
- Same command in `slack-full/cli`: exit 0, 199 top-level tests / 237 including
  subtests passed; none skipped.
- `uv run --no-project --python 3.13 --with pytest --with PyYAML --with jsonschema python -m pytest tests -q`
  in `slack-full`: exit 0, 907 passed, two skipped. Two existing fork-in-thread
  deprecation warnings in `test_slack_company_outbound.py`.
- After all thirteen major review fixes and the actor-parsing minor:
  `go test -race -json -run '^Test(Ingestion|InboundJournal|ReceiptFollowUp)' -count=1 .`
  in `slack-full/adapter`: exit 0, 84 passes including subtests, one intentionally
  skipped live test.
- `go vet ./...` in `slack-full/adapter`: exit 0.

## Controlled live proof

The mayor authorized synthetic events in C0EXAMPLE12 / 1793403453.255169 with
the explicit prefix `[gp-41p6 synthetic test N of 3, not Afik]`. The actual
foreground tool ran from 01:25:16Z to 01:28:30Z on 2026-10-31. Events were sent
at 01:26:05Z, 01:26:35Z and 01:27:05Z. All three surfaced as rendered
`queued_command` attachments when that tool returned; the mayor independently
confirmed them. Their receipt summaries remained `pending` despite complete
byte counts: submit confirmation was a false negative in this run.

| Message | Receipt | Session entry UUID |
| --- | --- | --- |
| 1700011080.000100 | ir-93767-207 | f3a01ef3-ff3f-48e2-83be-43375c914b51 |
| 1700011140.000100 | ir-93767-208 | e01ac4dc-a649-4f75-bd31-e7cb7ea1679b |
| 1700011200.000100 | ir-93767-209 | 3b3ef04c-7a82-48eb-b0e3-90739e87fd12 |

The original observer skipped the concluded-pending rows, and its test run
timed out because the scheduled wait consumed the command budget. After the
fix, a **readback-only** run checked those same events and wrote all three
`ingested` receipts. No event was resent. Payload fingerprints came from gc's
external transcript, independently of the session transcript; imported rows
are explicitly marked `proof_import`. `live-journal.jsonl` contains the full
rows and `live-session-facts.json` contains the tool/input facts. This proves
the matching logic against a real busy session; it is not a claim that the
production adapter has been upgraded or that its continuous observer ran.

`live-proof-readback.log` and the completion manifest record exit 0 for
`go test -v -run '^TestIngestionLiveBusySessionProof$' -count=1 -timeout=2m .`
from `slack-full/adapter`, with the readback spec in
`GC_SLACK_INGESTION_PROOF_SPEC`. The mayor alone retires the founder gap watch
after a week with zero unseen rows.
