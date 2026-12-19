#!/bin/sh
set -eu

if [ -z "${GC_PACK_DIR:-}" ]; then
  echo "gc slack drain-unacked: fail-open (missing Gas City pack context); 5s adapter poll will drain"
  exit 0
fi

exec python3 "$GC_PACK_DIR/scripts/slack_chat_ack.py" drain-unacked "$@"
