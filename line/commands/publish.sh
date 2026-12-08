#!/bin/sh
# gc line publish --to <conversation_id> --text-file <path> [--reply-to <message_id>]
# gc line publish --to <conversation_id> --text "..."
#
# Text to an owner's one-to-one chat or to an admitted group, through gc's
# /svc/line proxy to the running adapter. The adapter sends it free by a live
# reply token when the conversation has one, by push otherwise, and holds it
# when a push is refused or switched off (README, "Reply, push and hold").
set -eu
LINE_VERB=publish
. "$(dirname "$0")/common.sh"
line_require curl
line_require jq

to=""
text=""
text_file=""
text_set=false
text_file_set=false
reply_to=""
idempotency_key=""
session="${GC_SESSION_ID:-}"
while [ "$#" -gt 0 ]; do
  case "$1" in
    --to) [ "$#" -ge 2 ] || line_usage_error "--to needs a value"; to="$2"; shift 2 ;;
    --to=*) to="${1#*=}"; shift ;;
    --text) [ "$#" -ge 2 ] || line_usage_error "--text needs a value"; text="$2"; text_set=true; shift 2 ;;
    --text=*) text="${1#*=}"; text_set=true; shift ;;
    --text-file) [ "$#" -ge 2 ] || line_usage_error "--text-file needs a value"; text_file="$2"; text_file_set=true; shift 2 ;;
    --text-file=*) text_file="${1#*=}"; text_file_set=true; shift ;;
    --reply-to) [ "$#" -ge 2 ] || line_usage_error "--reply-to needs a value"; reply_to="$2"; shift 2 ;;
    --reply-to=*) reply_to="${1#*=}"; shift ;;
    --idempotency-key) [ "$#" -ge 2 ] || line_usage_error "--idempotency-key needs a value"; idempotency_key="$2"; shift 2 ;;
    --idempotency-key=*) idempotency_key="${1#*=}"; shift ;;
    --session) [ "$#" -ge 2 ] || line_usage_error "--session needs a value"; session="$2"; shift 2 ;;
    -h|--help) cat "$(dirname "$0")/publish/help.md"; exit 0 ;;
    *) line_usage_error "unknown argument $1" ;;
  esac
done

[ -n "$to" ] || line_usage_error "--to <conversation_id> is required"
if [ "$text_set" = true ] && [ "$text_file_set" = true ]; then line_usage_error "use --text or --text-file, not both"; fi
if [ "$text_file_set" = true ]; then
  [ -n "$text_file" ] || line_usage_error "--text-file needs a non-empty path"
  [ -f "$text_file" ] || line_usage_error "--text-file $text_file not found"
fi
[ "$text_set" = true ] || [ "$text_file_set" = true ] || line_usage_error "--text or --text-file is required"

[ -n "$idempotency_key" ] || idempotency_key=$(line_new_key)
# The resume key reaches the operator before any network I/O.
echo "gc line publish: idempotency key $idempotency_key (rerun with --idempotency-key $idempotency_key to resume without duplicating)" >&2

city="${GC_CITY_NAME:-}"
account="${LINE_ACCOUNT_ID:-main}"
# The text is read by jq from the file as UTF-8 bytes; it never passes
# through a shell variable when it comes from a file, so Japanese text and
# every other character arrive as written.
if [ "$text_file_set" = true ]; then
  body=$(jq -n --rawfile text "$text_file" --arg city "$city" --arg account "$account" --arg to "$to" --arg key "$idempotency_key" --arg session "$session" --arg reply_to "$reply_to" \
    '{conversation: {scope_id: $city, provider: "line", account_id: $account, conversation_id: $to, kind: "dm"},
      text: ($text | sub("\\n+$"; "")), idempotency_key: $key, metadata: {origin: "cli"}}
     + (if $session != "" then {session_id: $session} else {} end)
     + (if $reply_to != "" then {reply_to_message_id: $reply_to} else {} end)')
else
  body=$(jq -n --arg text "$text" --arg city "$city" --arg account "$account" --arg to "$to" --arg key "$idempotency_key" --arg session "$session" --arg reply_to "$reply_to" \
    '{conversation: {scope_id: $city, provider: "line", account_id: $account, conversation_id: $to, kind: "dm"},
      text: $text, idempotency_key: $key, metadata: {origin: "cli"}}
     + (if $session != "" then {session_id: $session} else {} end)
     + (if $reply_to != "" then {reply_to_message_id: $reply_to} else {} end)')
fi
line_call POST /publish "$body"
line_finish_send
