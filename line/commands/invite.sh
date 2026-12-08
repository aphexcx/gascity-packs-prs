#!/bin/sh
# gc line invite
#
# Mints a 6-digit invite code (24 hours, used once) and prints what the
# person is told. Sending the code in the one-to-one chat with the account
# binds that LINE user as an owner; until then nothing they write reaches
# the mayor.
set -eu
LINE_VERB=invite
. "$(dirname "$0")/common.sh"
line_require curl
line_require jq

case "${1:-}" in
  -h|--help) sed -n '2,7p' "$0"; exit 0 ;;
  '') ;;
  *) line_usage_error "unknown argument $1" ;;
esac

line_call POST /invite '{}'
if [ "$LINE_STATUS" -ge 400 ] 2>/dev/null; then
  line_die "adapter answered HTTP $LINE_STATUS: $(line_error_of "$LINE_BODY")"
fi
code=$(printf '%s' "$LINE_BODY" | jq -r '.code')
expires=$(printf '%s' "$LINE_BODY" | jq -r '.expires_at')
echo "Invite code: $code (expires $expires; one person, one use)"
echo
echo "Tell the person:"
echo "  1. Add the account as a friend on LINE (its QR code or link)."
echo "  2. Send this number in the chat with it: $code"
echo
echo "日本語:"
echo "  1. LINEでこのアカウントを友だちに追加します（QRコードまたはリンク）。"
echo "  2. そのトークに、この番号を送ります： $code"
