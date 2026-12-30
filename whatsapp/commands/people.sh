#!/bin/sh
# gc whatsapp people
#
# Who wrote to the business's own number and waits for an answer, one line each:
# p- and the last four digits, how many lines nobody has read, since when. It
# opens nothing.
set -eu
WA_VERB=people
. "$(dirname "$0")/common.sh"
wa_require curl
wa_require jq
wa_line clients

case "${1:-}" in -h|--help) sed -n '2,6p' "$0"; exit 0 ;; esac
[ "$#" -eq 0 ] || wa_usage_error "usage: gc whatsapp people (it takes no argument)"
wa_verb GET /verb/people
exit "$WA_DONE"
