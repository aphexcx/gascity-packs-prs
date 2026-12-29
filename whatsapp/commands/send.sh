#!/bin/sh
# gc whatsapp send - --chat p-KEY [--reply-to ID] [--again]
#
# One message to somebody who wrote to the business's own number. Its words come on
# standard input, and no file is taken in their place.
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

form="gc whatsapp send - --chat p-KEY <<'END_OF_WORDS', then the words, then a line with END_OF_WORDS (nothing sent)"
usage="usage: $form. More: [--reply-to ID] [--again]"
words=""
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
    -h|--help) sed -n '2,8p' "$0"; exit 0 ;;
    -) [ -z "$words" ] || wa_usage_error "$usage"; words=here; shift ;;
    -*) wa_usage_error "$usage" ;;
    *) wa_usage_error "the words come on standard input, and no file is taken: $form" ;;
  esac
done
if [ -z "$words" ] || [ -z "$chat" ]; then wa_usage_error "$usage"; fi
# 4096 characters, WhatsApp's most, are never more bytes than this.
wa_words 16384 "4096 characters" "$form"

WA_EXIT=3
wa_verb POST /verb/send "$(jq -n --arg chat "$chat" --arg text "$WA_WORDS" --arg reply_to "$reply_to" --argjson again "$again" \
  '{chat: $chat, text: $text, again: $again} + (if $reply_to != "" then {reply_to: $reply_to} else {} end)')"
exit "$WA_DONE"
