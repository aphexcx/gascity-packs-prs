#!/bin/sh
# HTTP helpers only: this file never reads the service secrets.
set -eu

teams_die() { printf '%s\n' "gc teams: $*" >&2; exit 1; }
teams_uri() { printf '%s' "$1" | jq -sRr @uri; }
teams_init() {
    command -v jq >/dev/null 2>&1 || teams_die 'jq is required'
    command -v curl >/dev/null 2>&1 || teams_die 'curl is required'
    [ -n "${GC_CITY_NAME:-}" ] || teams_die 'GC_CITY_NAME is required; run through gc teams'
    teams_api=${GC_API_BASE_URL:-http://127.0.0.1:8372}
    teams_service_url=${teams_api%/}/v0/city/$(teams_uri "$GC_CITY_NAME")/svc/teams
}
teams_http() {
    # Keep the server's explanation on errors and never follow a redirect.
    teams_response=$(curl -sS --connect-timeout 5 -w '\n%{http_code}' "$@") || return $?
    teams_newline='
'
    teams_code=${teams_response##*"$teams_newline"}
    teams_body=${teams_response%"$teams_newline"*}
    case $teams_code in
        2??) printf '%s\n' "$teams_body" ;;
        404)
            # A command newer than the running adapter has no route there.
            [ -z "${teams_newer_command:-}" ] || {
                printf '%s\n' "gc teams: HTTP 404: $teams_body: the running gc-teams-adapter may be older than this pack" >&2
                exit 4
            }
            teams_die "HTTP 404: $teams_body" ;;
        *) teams_die "HTTP $teams_code: $teams_body" ;;
    esac
}
teams_get() { teams_http --max-time 15 "$1"; }
