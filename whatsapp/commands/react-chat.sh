#!/bin/sh
# gc whatsapp react ID EMOJI --chat p-KEY (react.sh hands over to it)
#
# A reaction on a line of somebody who wrote to the business's own number, by the
# same rules as send, and it counts as a line. ID as read printed it; EMOJI is one
# of the six quick ones or its name (like, love, laugh, wow, sad, thanks), or off.
# Exit 0 done; 2, 3 and 4 nothing went out; 5 UNSURE, do what the line says.
set -eu
WA_VERB=react
. "$(dirname "$0")/common.sh"
wa_require curl
wa_require jq
wa_line clients
WA_SENDS=yes

usage="usage: gc whatsapp react ID EMOJI --chat p-KEY (nothing sent)"
chat=""
id=""
emoji=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --chat) [ "$#" -ge 2 ] || wa_usage_error "$usage"; chat="$2"; shift 2 ;;
    --chat=*) chat="${1#*=}"; shift ;;
    -h|--help) sed -n '2,7p' "$0"; exit 0 ;;
    -*) wa_usage_error "$usage" ;;
    *)
      if [ -z "$id" ]; then id="$1"; elif [ -z "$emoji" ]; then emoji="$1"; else wa_usage_error "$usage"; fi
      shift ;;
  esac
done
if [ -z "$chat" ] || [ -z "$id" ] || [ -z "$emoji" ]; then wa_usage_error "$usage"; fi

WA_EXIT=3
wa_verb POST /verb/react "$(jq -n --arg chat "$chat" --arg id "$id" --arg emoji "$emoji" '{chat: $chat, id: $id, emoji: $emoji}')"
exit "$WA_DONE"
