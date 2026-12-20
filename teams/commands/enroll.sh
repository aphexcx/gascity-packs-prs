#!/bin/sh
set -eu
: "${GC_PACK_DIR:?gc teams enroll requires Gas City pack context}"
# shellcheck source-path=SCRIPTDIR source=runtime.sh
. "$GC_PACK_DIR/commands/runtime.sh"
teams_load_env
adapter_bin=$(teams_adapter_bin)
exec "$adapter_bin" enroll "$@"
