#!/bin/sh
# gc whatsapp day
# gc whatsapp day tz America/Sao_Paulo
# gc whatsapp day empty on|off
#
# For the clients' line: the owner's one short message a day, as it would read now.
# It prints it and sends nothing: at the owner's hour (gc whatsapp door set hour H)
# it goes by itself. tz: the owner's time zone. empty: whether a day on which
# nothing happened gets one line too.
set -eu
WA_VERB=day
. "$(dirname "$0")/common.sh"
wa_require curl
wa_require jq
wa_line clients

usage() { wa_usage_error "$(sed -n '2,4p' "$0" | sed 's/^# //')"; }

case "${1:-}" in
  -h|--help) sed -n '2,9p' "$0"; exit 0 ;;
  "")
    [ "$#" -eq 0 ] || usage
    wa_verb GET /verb/day ;;
  tz|empty)
    wa_not_for_clients
    [ "$#" -eq 2 ] || usage
    wa_verb POST /verb/handover-set "$(jq -n --arg name "$1" --arg value "$2" '{name: $name, value: $value}')" ;;
  *) usage ;;
esac
exit "$WA_DONE"
