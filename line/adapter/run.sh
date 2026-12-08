#!/usr/bin/env bash
#
# run.sh — start the gc-line-adapter in the foreground.
#
# Reads its env from the file selected by env-file.sh, also used by the
# doctor rows.
#
# Required env keys (in the file; never a value in the pack):
#   LINE_CHANNEL_ID        # the Messaging API channel's id
#   LINE_CHANNEL_SECRET    # the channel secret: signs webhooks, mints tokens
#   LINE_WEBHOOK_LISTEN    # host:port of the public listener, e.g. 0.0.0.0:8453
#   LINE_WEBHOOK_PATH      # /line/webhook/<16 or more random letters and digits>
#   GC_CITY_NAME           # the gc city the adapter posts to
#   GC_API_BASE_URL        # gc API base, e.g. http://127.0.0.1:8372
#
# Optional env keys: see src/index.js and the README's Env table
# (LINE_PUSH, LINE_LANGUAGE, LINE_ACCOUNT_ID, NEVER_SILENT, ...).

set -euo pipefail

deps_only=false
if [[ "${1:-}" == "--deps-only" ]]; then
  deps_only=true
fi

adapter_dir="$(cd "$(dirname "$0")" && pwd)"
env_file="$(sh "$adapter_dir/env-file.sh")"
cd "$adapter_dir"

if ! command -v node >/dev/null 2>&1; then
  echo "gc-line-adapter: node not found; install Node.js 20 or newer" >&2
  exit 1
fi
if ! node -e 'process.exit(Number(process.versions.node.split(".")[0]) >= 20 ? 0 : 1)'; then
  echo "gc-line-adapter: Node.js 20 or newer is required (found $(node --version))" >&2
  exit 1
fi

# The adapter has no runtime dependency (plain fetch, node: builtins), so the
# pre-warm step is the runtime check above; --deps-only needs no env file.
if [[ "$deps_only" == true ]]; then
  echo "gc-line-adapter: dependencies ready (node $(node --version); no packages to install)"
  exit 0
fi

if [[ ! -f "$env_file" ]]; then
  cat <<EOF >&2
gc-line-adapter: env file not found at $env_file
Create it (mode 0600) with at minimum:

  LINE_CHANNEL_ID=...
  LINE_CHANNEL_SECRET=...
  LINE_WEBHOOK_LISTEN=0.0.0.0:8453
  LINE_WEBHOOK_PATH=/line/webhook/<16 or more random letters and digits>
  GC_CITY_NAME=...
  GC_API_BASE_URL=http://127.0.0.1:8372

See the pack's README, "Setup for a city".
EOF
  exit 1
fi

# shellcheck disable=SC1090
set -a; source "$env_file"; set +a

exec node src/index.js
