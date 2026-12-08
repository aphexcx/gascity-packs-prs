#!/bin/sh
# gc line signal --to <conversation_id> --message <message_id> --emoji <mark>
#
# LINE gives a bot no reaction on a message. This sends the mark and its one
# fixed line (signals.json: the reaction catalog's meanings in words), as a
# short message that quotes the message it is about. It is a message like
# any other: free inside the reply window, a counted push after it.
set -eu
LINE_VERB=signal
. "$(dirname "$0")/common.sh"
line_require curl
line_require jq

to=""
message=""
emoji=""
idempotency_key=""
session="${GC_SESSION_ID:-}"
while [ "$#" -gt 0 ]; do
  case "$1" in
    --to) [ "$#" -ge 2 ] || line_usage_error "--to needs a value"; to="$2"; shift 2 ;;
    --to=*) to="${1#*=}"; shift ;;
    --message) [ "$#" -ge 2 ] || line_usage_error "--message needs a value"; message="$2"; shift 2 ;;
    --message=*) message="${1#*=}"; shift ;;
    --emoji) [ "$#" -ge 2 ] || line_usage_error "--emoji needs a value"; emoji="$2"; shift 2 ;;
    --emoji=*) emoji="${1#*=}"; shift ;;
    --idempotency-key) [ "$#" -ge 2 ] || line_usage_error "--idempotency-key needs a value"; idempotency_key="$2"; shift 2 ;;
    --idempotency-key=*) idempotency_key="${1#*=}"; shift ;;
    --session) [ "$#" -ge 2 ] || line_usage_error "--session needs a value"; session="$2"; shift 2 ;;
    -h|--help) cat "$(dirname "$0")/signal/help.md"; exit 0 ;;
    *) line_usage_error "unknown argument $1" ;;
  esac
done

[ -n "$to" ] || line_usage_error "--to <conversation_id> is required"
[ -n "$message" ] || line_usage_error "--message <message_id> is required"
[ -n "$emoji" ] || line_usage_error "--emoji <mark> is required"
[ -n "$idempotency_key" ] || idempotency_key=$(line_new_key)

body=$(jq -n --arg to "$to" --arg message "$message" --arg emoji "$emoji" --arg key "$idempotency_key" --arg session "$session" \
  '{to: $to, message_id: $message, emoji: $emoji, idempotency_key: $key} + (if $session != "" then {session_id: $session} else {} end)')
line_call POST /signal "$body"
line_finish_send
