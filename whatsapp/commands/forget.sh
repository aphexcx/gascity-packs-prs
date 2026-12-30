#!/bin/sh
# gc whatsapp forget p-KEY | --all [--yes]
#
# On the owner's word: what is kept on this box of one person who wrote to the
# business's own number, or of everybody, goes at once and for good. A stop they
# said stands. --all alone does nothing yet: it says how many people that are.
set -eu
WA_VERB=forget
. "$(dirname "$0")/common.sh"
wa_require curl
wa_require jq
wa_line clients
case "${1:-}" in -h|--help) ;; *) wa_not_for_clients ;; esac

all=false
yes=false
chat=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --all) all=true; shift ;;
    --yes) yes=true; shift ;;
    -h|--help) sed -n '2,6p' "$0"; exit 0 ;;
    p-*) [ -z "$chat" ] || wa_usage_error "one person at a time"; chat="$1"; shift ;;
    *) wa_usage_error "unknown argument $1" ;;
  esac
done
if [ "$all" = true ] && [ -n "$chat" ]; then wa_usage_error "one person or --all, not both"; fi
if [ "$all" = false ] && [ -z "$chat" ]; then wa_usage_error "usage: gc whatsapp forget p-KEY | --all [--yes]"; fi

# A 5xx after the word was given says itself what is gone and what is not.
wa_asked() {
  case "$WA_STATUS" in
    200) ;;
    4*) wa_die "$(wa_error_of "$WA_BODY") (HTTP $WA_STATUS; nothing was forgotten)" ;;
    *) wa_die "$(wa_error_of "$WA_BODY") (HTTP $WA_STATUS)" ;;
  esac
}

if [ "$all" = true ] && [ "$yes" = false ]; then
  wa_call GET /status
  wa_asked
  wa_die "this forgets everybody who wrote to the business's own number ($(printf '%s' "$WA_BODY" | jq -r .people) people) and every talk with them, for good. Nothing was forgotten yet. On your owner's yes: gc whatsapp forget --all --yes"
fi
if [ "$all" = true ]; then body='{"all": true}'; else body=$(jq -n --arg chat "$chat" '{chat: $chat}'); fi
wa_call POST /forget "$body"
wa_asked
echo "forgotten: $(printf '%s' "$WA_BODY" | jq -r .forgotten). Their talk is gone from this box; a stop that somebody said stands."
if [ "$(printf '%s' "$WA_BODY" | jq -r .whole)" = false ]; then
  echo "But what still lies at the gateway could not be taken in, and a line there brings them back. Look with gc whatsapp people in a few minutes, and forget them again."
fi
