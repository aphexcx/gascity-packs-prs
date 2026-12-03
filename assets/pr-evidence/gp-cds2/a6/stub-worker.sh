#!/bin/bash
# A6 stub worker: runs the role text's commands for the wait hand-back, literally,
# in a scratch city. One run = one session. Logs to $A6_LOG.
set -u
LOG=${A6_LOG:-<scratch>}
say() { printf '%s [%s] %s\n' "$(date -u +%FT%TZ)" "${GC_SESSION_ID:-nosession}" "$*" >> "$LOG"; }
run() { say "\$ $*"; "$@" >> "$LOG" 2>&1; local s=$?; say "exit=$s"; return $s; }

say "session start (GC_TRIGGER_BEAD_ID=${GC_TRIGGER_BEAD_ID:-})"
claim=$(gc hook --claim --drain-ack --json 2>>"$LOG")
say "claim: $claim"
action=$(printf '%s' "$claim" | jq -r '.action // empty')
B=$(printf '%s' "$claim" | jq -r '.bead_id // empty')
if [ "$action" != "work" ] || [ -z "$B" ]; then
  say "no work ($action); exit"
  exit 0
fi
show=$(gc bd show "$B" --json 2>>"$LOG")
gate=$(printf '%s' "$show" | jq -r '(if type=="array" then .[0] else . end).metadata["wait.gate"] // empty')

if [ -n "$gate" ]; then
  say "RETURNING SESSION: $B carries wait.gate=$gate"
  comments=$(gc bd show "$B" --json --include-comments 2>>"$LOG")
  newest=$(printf '%s' "$comments" | jq -r '(if type=="array" then .[0] else . end).comments // [] | map(select(.text | startswith("WAITS"))) | last | .text')
  say "newest WAITS comment:"
  printf '%s\n' "$newest" | sed 's/^/    | /' >> "$LOG"
  event=$(printf '%s\n' "$newest" | sed -n 's/^waits for: ticket //p')
  status=$(gc bd show "$event" --json 2>>"$LOG" | jq -r '(if type=="array" then .[0] else . end).status')
  say "event check: ticket $event is $status"
  run gc bd update "$B" --unset-metadata wait.gate --unset-metadata wait.since --unset-metadata wait.missed_at
  if [ "$status" = "closed" ]; then
    first=$(printf '%s\n' "$newest" | sed -n 's/^first step: //p')
    say "event came; first step: $first"
    run gc bd update "$B" --set-metadata 'gc.outcome=pass' --set-metadata 'gc.work_outcome=no-op'
    run gc bd close "$B" --reason "A6: came back from the wait, read the WAITS comment, event checked ($event closed)"
  else
    say "event did not come; would wait again"
  fi
  run gc runtime drain-ack
  say "session end"
  exit 0
fi

say "FIRST SESSION: $B; work done, only next step is another ticket's close"
AWAITS=$(printf '%s' "$show" | jq -r '(if type=="array" then .[0] else . end).metadata["a6.awaits"] // empty')
# (a) the WAITS comment, one line each
cat > "${LOG%.log}.comment.txt" <<EOF
WAITS
done: nothing to commit in this scratch run (A6)
waits for: ticket $AWAITS
first step: read the awaited ticket's close reason, then close this bead
held: none
EOF
run gc bd comment "$B" --file "${LOG%.log}.comment.txt"
# (b) nothing was started
# (c) block before letting go: one gate, then the keys
G=$(gc bd gate create --type=bead --await-id "$AWAITS" --blocks "$B" --json 2>>"$LOG" | jq -r '.id // empty')
say "gate=$G"
run gc bd update "$B" --set-metadata "wait.gate=$G" --set-metadata "wait.since=$(date -u +%FT%TZ)"
# (d) record the wait, give the bead back open on its own route
ALIAS=
for candidate in $(gc import list | awk -F '\t' '$1 != "(transitive)" && $2 ~ /\/gascity\/?(#.*)?$/ { print $1 }') gc; do
  if gc "$candidate" provenance --help 2>/dev/null | grep -Fq "Record or summarize a normal worker's typed close trail"; then
    ALIAS=$candidate; break
  fi
done
say "provenance binding: ${ALIAS:-none}"
[ -n "$ALIAS" ] && run gc "$ALIAS" provenance record "$B" --outcome waits
run gc bd update "$B" --status open --assignee ""
say "given back; bead now: $(gc bd show "$B" --json 2>/dev/null | jq -c '(if type=="array" then .[0] else . end) | {status, assignee, routed: .metadata["gc.routed_to"], wait_gate: .metadata["wait.gate"], work_outcome: .metadata["gc.work_outcome"]}')"
run gc runtime drain-ack
say "session end"
exit 0
