#!/bin/sh
# gc whatsapp handover p-KEY --lang en|pt|es --matter - [--no-answer] [--urgent]
# gc whatsapp handover team --linked /path/to/wa.py [--line NAME] --group KEY | team off
# gc whatsapp handover hours "Mon-Fri 08:00-18:00" | all-day
#
# For the clients' line. The person reads one fixed line in their language, the
# chat is the office's from then on, and the team is told. On standard input: one line
# on what they want, in the owner's language. --no-answer: no approved answer fits.
# --urgent: somebody is in danger, and the team hears of it at once.
# Exit: 0 done; 2, 3 and 4 the line says what stands; 5 UNSURE, run it again.
set -eu
WA_VERB=handover
. "$(dirname "$0")/common.sh"
wa_require curl
wa_require jq
wa_line clients

usage() { wa_usage_error "$(sed -n '2,4p' "$0" | sed 's/^# //')"; }

case "${1:-}" in
  -h|--help) sed -n '2,10p' "$0"; exit 0 ;;
  team)
    wa_not_for_clients
    shift
    tool="" line="" group=""
    if [ "$*" = off ]; then
      body='{"name": "team"}'
    else
      while [ "$#" -gt 0 ]; do
        [ "$#" -ge 2 ] || usage
        case "$1" in
          --linked) tool="$2" ;;
          --line) line="$2" ;;
          --group) group="$2" ;;
          *) usage ;;
        esac
        shift 2
      done
      if [ -z "$tool" ] || [ -z "$group" ]; then usage; fi
      body=$(jq -n --arg tool "$tool" --arg line "$line" --arg group "$group" '{name: "team", tool: $tool, group: $group} + (if $line != "" then {line: $line} else {} end)')
    fi ;;
  hours)
    wa_not_for_clients
    [ "$#" -eq 2 ] || usage
    body=$(jq -n --arg value "$2" '{name: "hours", value: $value}') ;;
  p-*)
    chat="$1" lang="" matter="" question=false urgent=false
    shift
    while [ "$#" -gt 0 ]; do
      case "$1" in
        --lang) [ "$#" -ge 2 ] || usage; lang="$2"; shift 2 ;;
        --matter) [ "$#" -ge 2 ] || usage; matter="$2"; shift 2 ;;
        --matter=*) matter="${1#*=}"; shift ;;
        --no-answer) question=true; shift ;;
        --urgent) urgent=true; shift ;;
        *) usage ;;
      esac
    done
    if [ -z "$lang" ] || [ -z "$matter" ]; then usage; fi
    form="gc whatsapp handover p-KEY --lang en|pt|es --matter - <<'END_OF_WORDS', then one line on what they want, then a line with END_OF_WORDS (nothing handed over)"
    [ "$matter" = - ] || wa_usage_error "that line comes on standard input, and no file is taken: $form"
    # One line of 160 characters is never more bytes than this.
    wa_words 4096 "one line of 160 characters" "$form"
    WA_EXIT=3
    WA_SENDS=yes
    wa_verb POST /verb/handover "$(jq -n --arg chat "$chat" --arg lang "$lang" --arg matter "$WA_WORDS" --argjson question "$question" --argjson urgent "$urgent" \
      '{chat: $chat, lang: $lang, matter: $matter, question: $question} + (if $urgent then {urgent: true} else {} end)')"
    exit "$WA_DONE" ;;
  *) usage ;;
esac

wa_verb POST /verb/handover-set "$body"
exit "$WA_DONE"
