#!/bin/sh
# One row of the clients' line: check.sh ROW. The judge is in the whatsapp pack
# beside this one, where `gc whatsapp status --line clients` asks it too.
set -eu
judge="$(dirname "$0")/../../whatsapp/doctor/clients.mjs"
if [ ! -f "$judge" ]; then
  echo 'the whatsapp pack is not beside this one; import both from the same commit'
  exit 2
fi
if ! command -v node >/dev/null 2>&1; then
  echo 'node not found; install Node.js 20 or newer'
  exit 2
fi
exec node "$judge" "$1"
