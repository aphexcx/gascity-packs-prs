#!/bin/sh
set -eu

if [ -z "${GC_PACK_DIR:-}" ]; then
  echo "gc slack context-reset: fail-open (missing Gas City pack context); the next reminder may count lines as delivered"
  exit 0
fi

exec python3 "$GC_PACK_DIR/scripts/slack_chat_ack.py" context-reset "$@"
