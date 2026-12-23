# gc slack publish-to-channel

Publish a message into a Slack channel by explicit channel id, bypassing
gc's binding lookup. Used by mayor / chief-of-staff to reply into channels
they have no binding for, after receiving a `Slack address-by-handle`
system reminder via the cross-channel `@mayor:` / `@cos:` routing.

## How it differs from `gc slack publish`

`gc slack publish` resolves the target channel from the session's active
binding. If the session has no binding, the call fails fast.

`gc slack publish-to-channel` takes the channel id directly. No binding
required. The session id still flows through so the adapter applies the
matching identity override (so mayor's reply still appears as "Mayor"
with the configured avatar).

## Usage

```
gc slack publish-to-channel --conversation-id <chan-id> \
                            [--thread-ts <ts>] \
                            [--session <sid>] \
                            [--kind room|dm|thread] \
                            (--body "..." | --body-file <path>)
```

## Flags

- `--conversation-id ID` (required) — Slack channel id (`C…`, `G…`, `D…`).
- `--thread-ts TS` — message ts to thread under (optional).
- `--session SID` — session id to attribute the publish to. Defaults
  to `$GC_SESSION_ID`.
- `--kind` — conversation kind for the envelope (`room` default).
- `--idempotency-key KEY` — caller-supplied dedup key (optional).
- `--body STR` / `--body-file PATH` — message body. One required.

## Typical mayor / cos reply flow

After receiving a system reminder like:

```
Slack address-by-handle: @mayor addressed you from channel C0B1NSK4N3T (Slack ts 1234.5678) by user U0B1N5KD6HF.
```

Reply with:

```bash
tmpfile=$(mktemp); cat > "$tmpfile" <<EOF
ack — looking now
EOF
gc slack publish-to-channel \
  --conversation-id C0B1NSK4N3T \
  --thread-ts 1234.5678 \
  --body-file "$tmpfile"
```

The reply threads under the human's message and posts as your
registered Slack identity.

Formatting guard: tildes that would accidentally pair into Slack
strikethrough (e.g. "~$58.5k … ~$16.5k" — tilde as "approximately") are
neutralized by default with a visually identical substitute (U+223C).
Deliberate tight-wrapped `~word~` strikethrough, code spans, lone
tildes, and every other formatting character pass through untouched.
"Lone" counts per line, though: two home-relative paths on one line
(`rsync ~/a ~/b`) can pair, so both are substituted — put twin paths in
a code span, or pass --raw to send the body byte-for-byte verbatim.

Receipt: on success the command prints a terse JSON receipt — delivered
flag, message_id, conversation_id, and thread_ts when threaded (gp-9e7).
A delivered=false receipt adds failure_kind, plus an error message when
the failing layer supplied one (direct-chat failure receipts often
carry only failure_kind). Pass
--verbose to print the full result envelope (the raw receipt, including
gc's transcript entry) instead.

Own-app posting and thread follow-ups: a session that resolves to a seat
(matched via `dm_bindings.json` or `company_bindings.json` to a loaded
directory agent with a valid bot token) posts through that seat's own Slack
app with no name or icon override; when Slack refuses with `ok: false` (for
example `not_in_channel` or `channel_not_found`), the adapter posts once on
the switchboard (mayor) app with the session's stored override, while
non-seats post on the switchboard as before. The receipt metadata reports
`posted_as` (the agent name or `switchboard`) and `posted_app_id`, plus
`own_app` with Slack's error word on fallback (`session_lookup_failed` when gc
did not say in time which session this is), alongside one plain sentence
on stderr explaining the fallback without changing the exit code. Untagged
human replies in a thread the seat started reach that seat, subject to two
limits: in a company room, enrolment from an own-app root or reply lasts only
as long as ingress receipts are retained (seven days), and a post that fell
back to the switchboard enrols nobody (top-level file uploads also write no
thread row).
