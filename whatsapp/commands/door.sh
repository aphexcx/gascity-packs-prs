#!/bin/sh
# gc whatsapp door owner --to CONVERSATION --lang en|pt|es
# gc whatsapp door owner --linked /path/to/wa.py [--line NAME] --lang en|pt|es
# gc whatsapp door open | close | list
# gc whatsapp door keep | back | stop | allow WHO
# gc whatsapp door set lines N | day N|none | quiet-days N|off | hour H
# gc whatsapp door move FILE
#
# For the clients' line, on the owner's word. WHO is p-1234, 1234 or a whole
# number. Exit: 0 done; 2 it cannot be asked so; 3 it could not be done; 4 no
# line of the owner's says it.
set -eu
WA_VERB=door
. "$(dirname "$0")/common.sh"
wa_require curl
wa_require jq
wa_line clients

usage() { wa_usage_error "$(sed -n '2,7p' "$0" | sed 's/^# //')"; }

verb="${1:-}"
[ "$#" -eq 0 ] || shift
# Somebody who asks not to be written to is stopped by the session itself.
case "$verb" in stop|-h|--help) ;; *) wa_not_for_clients ;; esac
case "$verb" in
  -h|--help) sed -n '2,12p' "$0"; exit 0 ;;
  open|close|list)
    [ "$#" -eq 0 ] || usage
    # Whose words the question is, in the owner's chat on the Dynasty number.
    body=$(jq -n --arg session "${GC_SESSION_ID:-}" '{session_id: $session}') ;;
  keep|back|stop|allow)
    [ "$#" -gt 0 ] || usage
    body=$(jq -n --arg who "$*" '{who: $who}') ;;
  set)
    [ "$#" -eq 2 ] || usage
    body=$(jq -n --arg name "$1" --arg value "$2" '{name: $name, value: $value}') ;;
  move)
    [ "$#" -eq 1 ] || usage
    # The line's own process reads it, and has another working folder.
    case "$1" in /*) file="$1" ;; *) file="$PWD/$1" ;; esac
    WA_MAX_TIME=600
    body=$(jq -n --arg file "$file" '{file: $file}') ;;
  owner)
    to="" linked="" line="" lang=""
    while [ "$#" -gt 0 ]; do
      [ "$#" -ge 2 ] || usage
      case "$1" in
        --to) to="${2#whatsapp/}" ;;
        --linked) linked="$2" ;;
        --line) line="$2" ;;
        --lang) lang="$2" ;;
        *) usage ;;
      esac
      shift 2
    done
    body=$(jq -n --arg to "$to" --arg linked "$linked" --arg line "$line" --arg lang "$lang" '{to: $to, linked: $linked, line: $line, lang: $lang}') ;;
  *) usage ;;
esac

wa_call POST "/door/$verb" "$body"
if [ "$WA_STATUS" != 200 ]; then
  why=$(wa_error_of "$WA_BODY")
  # Only a 404 says that the act never began.
  [ "$WA_STATUS" != 404 ] || wa_die "NOTHING WAS DONE: ${why:-the process of this line does not run} (HTTP 404): gc service list"
  wa_die "nobody can tell from here what was done: ${why:-no reason was given} (HTTP $WA_STATUS). How it stands: gc whatsapp door list"
fi
code=$(printf '%s' "$WA_BODY" | jq -r '.code')
case "$code" in
  0) printf '%s' "$WA_BODY" | jq -r '.say[]' ;;
  2|3|4) printf '%s' "$WA_BODY" | jq -r '.say[]' >&2; exit "$code" ;;
  *) wa_die "the line's process gave no answer that can be read" ;;
esac
