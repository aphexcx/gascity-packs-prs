#!/bin/sh
# gc whatsapp send FILE --chat p-KEY [--reply-to ID] [--again]
#
# One message with FILE's text to somebody who wrote to the business's own number.
# It goes only where a read has shown their newest line, and the gateway asks every
# rule once more. A refusal is final: nothing is tried again.
# Exit 0 sent; 2, 3 and 4 nothing went out; 5 UNSURE, do what the line says.
set -eu
WA_VERB=send
. "$(dirname "$0")/common.sh"
wa_require curl
wa_require jq
wa_line clients
WA_SENDS=yes

usage="usage: gc whatsapp send FILE --chat p-KEY [--reply-to ID] [--again] (nothing sent)"
file=""
chat=""
reply_to=""
again=false
while [ "$#" -gt 0 ]; do
  case "$1" in
    --chat) [ "$#" -ge 2 ] || wa_usage_error "$usage"; chat="$2"; shift 2 ;;
    --chat=*) chat="${1#*=}"; shift ;;
    --reply-to) [ "$#" -ge 2 ] && [ -n "$2" ] || wa_usage_error "$usage"; reply_to="$2"; shift 2 ;;
    --reply-to=?*) reply_to="${1#*=}"; shift ;;
    --again) again=true; shift ;;
    -h|--help) sed -n '2,7p' "$0"; exit 0 ;;
    -*) wa_usage_error "$usage" ;;
    *) [ -z "$file" ] || wa_usage_error "$usage"; file="$1"; shift ;;
  esac
done
if [ -z "$file" ] || [ -z "$chat" ]; then wa_usage_error "$usage"; fi
[ -f "$file" ] || wa_usage_error "cannot read the file $file (nothing sent)"
# 4096 characters, WhatsApp's most, are never more bytes than this.
[ "$(wc -c < "$file")" -le 16384 ] || wa_usage_error "the text is longer than WhatsApp takes (4096 characters): make it shorter (nothing sent)"

WA_EXIT=3
wa_verb POST /verb/send "$(jq -n --arg chat "$chat" --arg text "$(cat "$file")" --arg reply_to "$reply_to" --argjson again "$again" \
  '{chat: $chat, text: $text, again: $again} + (if $reply_to != "" then {reply_to: $reply_to} else {} end)')"
exit "$WA_DONE"
