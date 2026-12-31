#!/bin/sh
set -eu
: "${GC_PACK_DIR:?missing Gas City pack context}"
# shellcheck source-path=SCRIPTDIR source=common.sh
. "$GC_PACK_DIR/commands/common.sh"
verb=$1
shift
usage() { head -n 1 "$GC_PACK_DIR/commands/$verb/help.md"; }
invalid() { usage >&2; exit 2; }

chat='' item='' body='' file='' key=''
while [ "$#" -gt 0 ]; do
    case $1 in
        --help|-h) usage; exit 0 ;;
    esac
    [ "$#" -ge 2 ] && [ -n "$2" ] || invalid
    case $1 in
        --to) [ "$verb" = reply-current ] && [ -z "$item$chat" ] || invalid; item=$2 ;;
        # gc's own line under a message names the chat, for reply-current too.
        --conversation-id) [ -z "$item$chat" ] || invalid; chat=$2 ;;
        --body) [ -z "$body$file" ] || invalid; body=$2 ;;
        --body-file) [ -z "$body$file" ] && [ -f "$2" ] && [ -s "$2" ] && [ -r "$2" ] || invalid; file=$2 ;;
        --idempotency-key) [ -z "$key" ] || invalid; key=$2 ;;
        *) invalid ;;
    esac
    shift 2
done
[ -n "$body$file" ] || invalid
if [ -n "$item" ]; then
    case $item in teams:*/*) ;; *) invalid ;; esac
    target=${item#teams:}
    chat=${target%/*}
    case ${target##*/} in ''|.|..|*[!a-zA-Z0-9._-]*) invalid ;; esac
fi
case $chat in ''|.|..|*[!a-zA-Z0-9._:@+-]*) invalid ;; esac
teams_init
if [ -z "$key" ]; then
    key=teams-$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
    [ "${#key}" -eq 38 ] || teams_die 'could not generate an idempotency key'
fi
printf 'Idempotency key: %s\n' "$key" >&2
payload() {
    jq -Rs --arg chat "$chat" --arg key "$key" \
        '{conversation_id:$chat,text:.,idempotency_key:$key}'
}
send() {
    teams_http --max-time 30 -H 'X-GC-Request: 1' -H 'Content-Type: application/json' --data-binary @- \
        "$teams_service_url/commands/publish"
}
if [ -n "$file" ]; then
    result=$(payload < "$file" | send)
else
    result=$(printf '%s' "$body" | payload | send)
fi
if printf '%s' "$result" | jq -e '.delivered == true and (.message_id | length > 0)' >/dev/null; then
    printf '%s' "$result" | jq -r '.message_id'
else
    teams_die "$(printf '%s' "$result" | jq -r '.reason // .error // "no delivery receipt; retry with the same key"')"
fi
