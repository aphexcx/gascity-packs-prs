#!/bin/sh
set -eu

: "${GC_PACK_DIR:?gc teams auth: missing Gas City pack context}"
# shellcheck source-path=SCRIPTDIR source=runtime.sh
. "$GC_PACK_DIR/commands/runtime.sh"
teams_load_env
# The box's key holder signs the account in; this pack has no sign-in of its
# own. --check asks the key holder for a token and Graph who it signs in as.
adapter_bin=$(teams_adapter_bin)
exec "$adapter_bin" auth "$@"
