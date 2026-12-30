#!/bin/sh
# gc whatsapp inbound show [<ref>...]
#
# The messages the adapter has stopped trying to give the assistant (dead
# letters). Alone it lists them, oldest first, without their text; with one or
# more refs it prints each message, its saved file and the reply command. It
# reads the adapter's files and changes nothing, so it also works while the
# adapter is down.
set -eu
WA_VERB="inbound show"
. "$(dirname "$0")/common.sh"
wa_require node

case "${1:-}" in -h|--help) sed -n '2,8p' "$0"; exit 0 ;; esac
for ref in "$@"; do
  case "$ref" in m-*) ;; *) wa_usage_error "usage: gc whatsapp inbound show [<ref>...]" ;; esac
done
exec node "$(dirname "$0")/../adapter/src/show.js" "$@"
