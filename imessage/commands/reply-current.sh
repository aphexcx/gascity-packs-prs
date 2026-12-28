#!/bin/sh
set -eu
exec node "$(dirname "$0")/../adapter/cli.mjs" command reply-current "$@"
