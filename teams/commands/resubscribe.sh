#!/bin/sh
# The running service does the work: it has the sign-in and the state.
set -eu
: "${GC_PACK_DIR:?missing Gas City pack context}"
# shellcheck source-path=SCRIPTDIR source=common.sh
. "$GC_PACK_DIR/commands/common.sh"
usage='Usage: gc teams resubscribe'
case "$#${1:-}" in
    0) ;;
    1-h|1--help) printf '%s\n' "$usage"; exit 0 ;;
    *) printf '%s\n' "$usage" >&2; exit 2 ;;
esac
teams_init
teams_newer_command=1
# Longer than the service takes in all, so that its own words arrive.
result=$(teams_http --max-time 90 -X POST -H 'X-GC-Request: 1' -H 'Content-Type: application/json' \
    --data-binary '{}' "$teams_service_url/commands/resubscribe") || {
    # 4: the service has no such command, so nothing was asked of Microsoft.
    [ "$?" -ne 4 ] || exit 1
    teams_die 'no answer from the Teams service, so the outcome is unknown. gc teams status shows when Microsoft last confirmed a subscription'
}
said() { printf '%s' "$result" | jq -e "$1 == true" >/dev/null 2>&1; }
if said .ended; then echo "Ended: the box's old subscription with Microsoft"; fi
if said .done; then
    printf '%s' "$result" | jq -r '"Made new: a subscription until \(.expires)"'
else
    reason=$(printf '%s' "$result" | jq -r '.reason // ""' 2>/dev/null) || reason=''
    teams_die "${reason:-the Teams service named no outcome; look with gc teams status}"
fi
