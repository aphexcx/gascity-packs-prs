#!/bin/sh
# gc whatsapp read [N] --chat p-KEY
#
# The talk with one person who wrote to the business's own number: every line that
# no read has shown, and the newest N in any case (30 without N, and at most). What
# it printed counts as read; a command that is stopped before that leaves the
# person as one who waits.
set -eu
WA_VERB=read
. "$(dirname "$0")/common.sh"
wa_require curl
wa_require jq
wa_line clients

usage="usage: gc whatsapp read [N] --chat p-KEY"
chat=""
lines=30
while [ "$#" -gt 0 ]; do
  case "$1" in
    --chat) [ "$#" -ge 2 ] || wa_usage_error "$usage"; chat="$2"; shift 2 ;;
    --chat=*) chat="${1#*=}"; shift ;;
    -h|--help) sed -n '2,7p' "$0"; exit 0 ;;
    ''|*[!0-9]*) wa_usage_error "$usage" ;;
    *) [ "${#1}" -le 4 ] || wa_usage_error "$usage"; lines="$1"; shift ;;
  esac
done
[ -n "$chat" ] || wa_usage_error "$usage"

wa_verb POST /verb/read "$(jq -n --arg chat "$chat" --arg lines "$lines" '{chat: $chat, lines: ($lines | tonumber)}')"
[ "$WA_DONE" -eq 0 ] || exit "$WA_DONE"
# Only now, when the lines stand in front of the reader, do they count as read.
wa_call POST /seen "$(printf '%s' "$WA_BODY" | jq '{chat, called, who, upto}')"
[ "$WA_STATUS" = 200 ] || wa_die "the lines above could not be marked as read, so this person waits on: $(wa_error_of "$WA_BODY") (HTTP $WA_STATUS)"
