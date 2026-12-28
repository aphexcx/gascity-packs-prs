#!/bin/sh
set -eu
: "${GC_PACK_DIR:?missing Gas City pack context}"
# shellcheck source-path=SCRIPTDIR source=common.sh
. "$GC_PACK_DIR/commands/common.sh"
case ${1:-} in
    '') ;;
    --json) [ "$#" -eq 1 ] || teams_die 'usage: status [--json]' ;;
    -h|--help) printf '%s\n' 'Usage: gc teams status [--json]'; exit 0 ;;
    *) teams_die 'usage: status [--json]' ;;
esac
teams_init
result=$(teams_get "$teams_service_url/status")
if [ "${1:-}" = --json ]; then printf '%s\n' "$result" | jq .; exit; fi
printf '%s\n' "$result" | jq -r '
    def reported: if (. // "") == "" then "not reported by the key holder" else . end;
    "State: \(.state // "unknown") — \(.reason // "")",
    "Since: \(.since // "unknown")",
    "Signed in as: \(if (.subject // "") == "" then "nobody yet" else .subject end)",
    "Client id: \(.client_id | reported)",
    "Tenant: \(.tenant | reported)",
    (if (.lapsed_at // "") != "" then "Lapsed: \(.lapsed_at) (\(.lapsed_error // "no code"))" else empty end),
    (if (.token_expires_at // "") != "" then "Token expires: \(.token_expires_at)" else empty end),
    (.inbound | if . == null then empty
     elif .enabled != true then "Inbound: off (set TEAMS_GATEWAY_URL and TEAMS_GATEWAY_CREDENTIAL)"
     elif .enrolled != true then "Inbound: not enrolled (run gc teams enroll)"
     else "Inbound: enrolled\(if .retrying then ", retrying" else "" end), subscription expires \(.expires // "unknown")",
          "Confirmed with Microsoft: \(.last_confirmed // "none"), last failed renewal: \(if .renewal_failed_at then "\(.renewal_failed_at) (\(.renewal_failure // "no answer"))" else "none" end)",
          "Last notice: \(.last_notice // "none"), last ack: \(.last_ack // "none")",
          "Ingress: held \(.held), dropped \(.dropped).",
          "Reader: \(.waiting // 0) waiting at gc, \(.kept // 0) chats behind a draft, \(.unconfirmed // 0) unconfirmed, \(.rejected // 0) dropped."
     end),
    (.outbound | select(. != null) |
        "Outbound: \(.sent) sent, \(.queued) queued",
        "Last send error: \(if (.last_error // "") == "" then "none" else .last_error end)")
'
