#!/bin/sh
# Every command and the order come through here. Beside gc and the box's own
# gws, Node.js 20 or newer is the only thing this pack needs; there is nothing
# to install.
set -eu
if ! command -v node >/dev/null 2>&1; then
    echo 'gmail-watch: Node.js 20 or newer is needed' >&2
    exit 1
fi
exec node "$(dirname "$0")/../src/cli.js" "$@"
