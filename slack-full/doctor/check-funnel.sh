#!/bin/sh
set -eu

port=$(python3 -I "$(dirname "$0")/adapter_env.py" funnel)
if [ "$port" = socket ]; then
  echo "Tailscale Funnel not needed (Socket Mode)"
  exit 0
fi

if ! command -v tailscale >/dev/null 2>&1; then
  echo "tailscale not found; skipping Funnel check — public ingress to the adapter's /slack/events listener (:${port}) must be provided another way"
  exit 0
fi

if ! tailscale funnel status 2>/dev/null | grep -q ":${port}\b"; then
  echo "no Tailscale Funnel rule forwarding to adapter port ${port}"
  echo "Re-add it (e.g. tailscale funnel --bg ${port}) — the rule is not declared in the city, so a host reboot or 'tailscale funnel reset' silently stops Slack traffic."
  exit 2
fi

echo "Tailscale Funnel rule to adapter port ${port} present"
