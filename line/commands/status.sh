#!/bin/sh
# gc line status [--json]
#
# The door at a glance: the last webhook, refused signatures, events in
# flight, dead letters in and out, held answers, owners and groups (counts),
# never-silent. No secret, no message text, no LINE id.
set -eu
LINE_VERB=status
. "$(dirname "$0")/common.sh"
line_require curl
line_require jq

json=false
case "${1:-}" in
  -h|--help) printf '%s\n' 'Usage: gc line status [--json]'; exit 0 ;;
  --json) json=true; shift ;;
  '') ;;
  *) line_die 'Usage: gc line status [--json]' ;;
esac
[ "$#" -eq 0 ] || line_die 'Usage: gc line status [--json]'

line_call GET /status
[ "$LINE_STATUS" = 200 ] || line_die "adapter answered HTTP $LINE_STATUS to /status"
if [ "$json" = true ]; then
  printf '%s\n' "$LINE_BODY" | jq .
  exit 0
fi
printf '%s' "$LINE_BODY" | jq -r '
  "Last webhook:        \(.inbound.last_webhook_at // "none since start")",
  "Webhooks taken:      \(.inbound.webhooks) (signatures refused: \(.inbound.signatures_refused))",
  "Events in flight:    \(.inbound.pending) (duplicates dropped: \(.inbound.duplicates))",
  "Dead letters:        \(.inbound.dead_letters) in, \(.outbound_dead_letters) out",
  "Push:                \(if .outbound.push then "on" else "off (late answers wait for the next message)" end)",
  "Held answers:        \(.outbound.held)\(if .outbound.oldest_held_at then " (oldest since \(.outbound.oldest_held_at))" else "" end)",
  "Owners and groups:   \(.access.owners) owners, \(.access.groups) groups, \(.access.invites) live invite codes",
  "Never silent:        \(if .never_silent.enabled then "on" else "off" end)"'
