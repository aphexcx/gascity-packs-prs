#!/bin/sh
set -eu

# shellcheck source-path=SCRIPTDIR source=transport.inc
. "$(dirname "$0")/transport.inc"

# Match run.sh: an explicit missing file is an error even when ambient
# credentials exist. Never source it here or print credential values.
if [ -n "${GC_SLACK_ADAPTER_ENV:-}" ] && [ ! -f "$env_file" ]; then
  echo "GC_SLACK_ADAPTER_ENV does not name an existing env file"
  exit 2
fi

missing=""
transport=$(transport_config)
if [ "$transport" = socket-needs-token ]; then
  missing=" SLACK_APP_TOKEN"
fi
for var in SLACK_WORKSPACE_ID SLACK_BOT_TOKEN SLACK_SIGNING_SECRET GC_CITY_NAME; do
  if [ "$var" = SLACK_SIGNING_SECRET ] && [ "$transport" != http ]; then
    continue
  fi
  if eval "[ -n \"\${$var:-}\" ]"; then
    continue
  fi
  if [ -f "$env_file" ] && grep -q "^\(export \)\{0,1\}${var}=." "$env_file"; then
    continue
  fi
  missing="$missing $var"
done

if [ -n "$missing" ]; then
  echo "missing adapter env vars:$missing"
  if [ -n "$env_file" ]; then
    echo "Export them or add them to $env_file (mode 0600) so the adapter's supervisor inherits them — the adapter Fatals at start without them."
  else
    echo "Export them or set GC_SLACK_ADAPTER_ENV to an env file; no HOME or XDG_CONFIG_HOME is set."
  fi
  exit 2
fi

echo "adapter env vars present"
