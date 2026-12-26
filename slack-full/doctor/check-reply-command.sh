#!/bin/sh
set -eu

# The adapter checks each Slack-bound agent's rendered prompt for the slack-v0
# reply command (gc prime <agent> --strict): channel recipients as gc's
# receipts name them, company seats from their bindings. An agent without it
# still gets the whole Reply command on every reminder, so this is a warning:
# compose slack-v0 into that agent's prompt (append_fragments).
if [ -z "${GC_PACK_DIR:-}" ]; then
  echo "reply-command check skipped: missing Gas City pack context"
  exit 0
fi

if out=$(python3 "$GC_PACK_DIR/scripts/slack_chat_status.py" --reply-check 2>&1); then
  echo "$out"
  exit 0
fi
echo "$out"
echo "Compose the slack-v0 fragment into each agent named above (append_fragments), then restart the agent."
exit 1
