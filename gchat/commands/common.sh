#!/bin/sh
# HTTP helpers only: this file never reads the service secrets.
set -eu
# shellcheck source-path=SCRIPTDIR source=accounts.sh
. "$GC_PACK_DIR/commands/accounts.sh"
account=
gchat_asked= # the service, when a script knows it: two can share an account name

gchat_die() { printf '%s\n' "gc gchat: $*" >&2; exit 1; }
gchat_value() { [ "$#" -ge 2 ] && [ -n "$2" ] || gchat_die "$1 requires a value"; }
gchat_uri() { printf '%s' "$1" | jq -sRr @uri; }
# gchat_init [send|other [MESSAGE [SPACE]]] also picks the account.
gchat_init() {
    command -v jq >/dev/null 2>&1 || gchat_die 'jq is required'
    command -v curl >/dev/null 2>&1 || gchat_die 'curl is required'
    [ -n "${GC_CITY_NAME:-}" ] || gchat_die 'GC_CITY_NAME is required; run through gc gchat'
    gchat_api=${GC_API_BASE_URL:-http://127.0.0.1:8372}
    gchat_city_url=${gchat_api%/}/v0/city/$(gchat_uri "$GC_CITY_NAME")
    if [ -n "$gchat_asked" ]; then
        gchat_service=$gchat_asked
    else
        gchat_pick "${1:-other}" "$account" "${2:-}" "${3:-}"
    fi
    gchat_service_url=$gchat_city_url/svc/$gchat_service
}
gchat_http() {
    # Keep the server's explanation on errors, and never follow a redirect or
    # mistake its response for a successful mutation. No automatic retries.
    gchat_response=$(curl -sS --connect-timeout 5 --max-time "${gchat_http_timeout:-45}" -w '\n%{http_code}' "$@") || return $?
    gchat_newline='
'
    gchat_code=${gchat_response##*"$gchat_newline"}
    gchat_body=${gchat_response%"$gchat_newline"*}
    case $gchat_code in
        2??) printf '%s\n' "$gchat_body" ;;
        503 | [!5]??) gchat_die "HTTP $gchat_code: $gchat_body" ;;
        *)
            printf '%s\n' "gc gchat: HTTP $gchat_code: $gchat_body" >&2
            exit "${gchat_broken_status:-1}"
            ;;
    esac
}
gchat_get() { gchat_http "$1"; }
gchat_post() {
    gchat_http -X POST \
        -H 'Content-Type: application/json' -H 'X-GC-Request: gc-gchat' \
        --data-binary "$2" "$gchat_service_url/$1"
}
gchat_post_stream() {
    gchat_http -X POST \
        -H 'Content-Type: application/json' -H 'X-GC-Request: gc-gchat' \
        --data-binary @- "$gchat_service_url/$1"
}
# Every send ends in one of four outcomes, each with its own line and exit
# code. "Not delivered" promises that nothing was posted, so what does not
# prove that is unknown. gc holds the key of a send whose end it did not see
# for 2 minutes, and answers a try in that time without sending.
gchat_outcome() {
    case $1 in
        recorded) printf '%s\n' 'Delivered and recorded.' >&2; exit 0 ;;
        unrecorded) printf '%s\n' 'Delivered, not recorded: do not send it again.' >&2; exit 3 ;;
        refused) printf '%s\n' "Not delivered: safe to send again with --idempotency-key $2" >&2; exit 1 ;;
        *)
            printf '%s\n' "Unknown: look in the room first. The message may be there, or still arrive. If it is not there after 2 minutes, send it again with --idempotency-key $2" >&2
            exit 4
            ;;
    esac
}
gchat_send_result() {
    gchat_word=$(printf '%s' "$1" | jq -r '
        if .delivered == true then (if .recorded == true then "recorded" else "unrecorded" end)
        elif .delivered == false and ((.failure_kind // "unknown") | . != "" and . != "unknown") then "refused"
        else "unknown" end') || gchat_word=unknown
    printf '%s\n' "$1" | jq . || : # the outcome stands, also when nobody reads this
    gchat_outcome "$gchat_word" "$2"
}
