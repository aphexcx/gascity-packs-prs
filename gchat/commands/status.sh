#!/bin/sh
set -eu
: "${GC_PACK_DIR:?missing Gas City pack context}"
# shellcheck source-path=SCRIPTDIR source=common.sh
. "$GC_PACK_DIR/commands/common.sh"
case ${1:-} in
    '') ;;
    --json) [ "$#" -eq 1 ] || gchat_die 'usage: status [--json]' ;;
    -h|--help) printf '%s\n' 'Usage: gc gchat status [--json]'; exit 0 ;;
    *) gchat_die 'usage: status [--json]' ;;
esac
gchat_init
result=$(gchat_get "$gchat_service_url/status")
if [ "${1:-}" = --json ]; then printf '%s\n' "$result" | jq .; exit; fi
printf '%s\n' "$result" | jq -r '
    def age: if . >= 3600 then "\(./3600|floor)h\((.%3600)/60|floor)m" elif . >= 60 then "\(./60|floor)m\(.%60)s" else "\(.)s" end;
    def waiting: .status == "intent" or .status == "pending";
    "Health: \(.health.state) — \(.health.reason // "")",
    "Subscription: \(.subscription.state // "unknown") \(.subscription.name // "")",
    "Expiry: \(.subscription.expiry // "unknown")",
    "Last event: \(.last_event_time // "none")",
    (if .history_floor then "History: first start skipped messages written before \(.history_floor); gc gchat read still reads them" else empty end),
    (if .coalesce_window then "Coalescing: \(.coalesce_window); held acts: \(.held_acts // 0)" else empty end),
    (if .never_silent then "Never silent: \(.never_silent | tojson)" else empty end),
    "Backlog: \(.backlog // 0); pending: \(.pending // 0); unresolved: \(.unresolved // 0); unrecorded: \(.unrecorded // 0); quarantine: \(.quarantine // 0)" +
        (if .stuck != null then "; stuck: \(.stuck)" else "" end) +
        (if (.queued // 0) > 0 then "; queued: \(.queued) of the pending (held by gc for the agent, not lost)" else "" end) +
        (if (.unanswered // 0) > 0 then "; unanswered: \(.unanswered) of the pending (gc gave no answer; the adapter looks for proof and posts again)" else "" end),
    (if .subscription_retry then "Subscription retry: \(.subscription_retry | tojson)" else empty end),
    "Counters:", ((.counters // {}) | to_entries | sort_by(.key)[] | "  \(.key): \(.value)"),
    "Deliveries (only unresolved IDs can be resolved):",
    ((.deliveries // [])[] | "  \(.status) \(.id): \(.reason // "")" +
        (if (.members // 0) > 0 then "; members \(.members)" else "" end) +
        (if .age_seconds != null then "; age \(.age_seconds | age)" else "" end) +
        (if (.cause // "") != "" then "; cause \(.cause)" else "" end) +
        (if waiting and (.next_attempt // "") != "" then "; next attempt \(.next_attempt)" else "" end) +
        (if waiting and .created != null then "; posts \(.attempts // 0)" else "" end) +
        (if .queued_at then "; held in the gc queue since \(.queued_at)" else "" end) +
        (if .unanswered_at then "; a POST got no answer from gc at \(.unanswered_at)" else "" end) +
        (if .repeat then "; posted again, marked as a possible repeat" else "" end) +
        (if .raised then "; raised \(.raised)" + (if .raised_to then " to \(.raised_to)" else "" end) else "" end) +
        (if .raised_end then "; ended mail \(.raised_end)" else "" end) +
        (if .fragment then "; fragment in input box" else "" end)),
    "Spaces:", ((.spaces // {}) | to_entries | sort_by(.key)[] |
        "  \(.key): wake=\(.value.wake) backlog=\(.value.backlog_count // ((.value.backlog // []) | length))",
        ((.value.page_token // "" | fromjson?) // {} |
            if (.unavailable // "") != "" then
                "    History held: \(.unavailable); retry at the first inventory refresh after \(.access_retry_after // "one hour"), after an observed rejoin, on restart, or after subscription recovery"
            else empty end)),
    "Retained unavailable records are counted under unavailable:<space>; resolve cannot replay them."
'
