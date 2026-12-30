#!/bin/sh
# gc whatsapp send-file PATH --chat p-KEY [--caption-file FILE] [--again]
#
# One picture, PDF or other file to somebody who wrote to the business's own
# number, by the same rules as send. It has to lie in the city's folder .wa-media,
# or in one under it, and so has the file with the caption.
# Exit 0 sent; 2, 3 and 4 nothing went out; 5 UNSURE, do what the line says.
set -eu
WA_VERB=send-file
. "$(dirname "$0")/common.sh"
wa_require curl
wa_require jq
wa_line clients
WA_SENDS=yes

usage="usage: gc whatsapp send-file PATH --chat p-KEY [--caption-file FILE] [--again] (nothing sent)"
file=""
chat=""
caption_file=""
again=false
while [ "$#" -gt 0 ]; do
  case "$1" in
    --chat) [ "$#" -ge 2 ] || wa_usage_error "$usage"; chat="$2"; shift 2 ;;
    --chat=*) chat="${1#*=}"; shift ;;
    --caption-file) [ "$#" -ge 2 ] && [ -n "$2" ] || wa_usage_error "$usage"; caption_file="$2"; shift 2 ;;
    --caption-file=?*) caption_file="${1#*=}"; shift ;;
    --again) again=true; shift ;;
    -h|--help) sed -n '2,7p' "$0"; exit 0 ;;
    -*) wa_usage_error "$usage" ;;
    *) [ -z "$file" ] || wa_usage_error "$usage"; file="$1"; shift ;;
  esac
done
if [ -z "$file" ] || [ -z "$chat" ]; then wa_usage_error "$usage"; fi
# The path goes, never the bytes: the adapter checks where the file lies and what it is.
case "$file" in /*) ;; *) file="$(pwd -P)/$file" ;; esac
case "$caption_file" in ""|/*) ;; *) caption_file="$(pwd -P)/$caption_file" ;; esac

# The file goes up to WhatsApp first, which can take its time.
WA_MAX_TIME=240
WA_EXIT=3
wa_verb POST /verb/send-file "$(jq -n --arg chat "$chat" --arg file "$file" --arg caption_file "$caption_file" --argjson again "$again" \
  '{chat: $chat, file: $file, again: $again} + (if $caption_file != "" then {caption_file: $caption_file} else {} end)')"
exit "$WA_DONE"
