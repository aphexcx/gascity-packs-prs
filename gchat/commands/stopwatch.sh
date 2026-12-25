#!/bin/sh
# stopwatch.py is the same file in three packs; the account is this pack's own.
set -eu
: "${GC_PACK_DIR:?missing Gas City pack context}"
# shellcheck source-path=SCRIPTDIR source=accounts.sh
. "$GC_PACK_DIR/commands/accounts.sh"
if [ "${1:-}" = --account ]; then
    [ -n "${2:-}" ] || gchat_no_account '--account requires a value'
    gchat_pick other "$2" '' ''
    shift 2
    # Also for the first one: this shell can hold the other one's folder.
    GC_SERVICE_STATE_ROOT=$GC_CITY_PATH/.gc/services/$gchat_service
    export GC_SERVICE_STATE_ROOT
fi
for arg do [ "$arg" != --account ] || gchat_no_account '--account NAME comes first'; done
exec "$GC_PACK_DIR/commands/stopwatch.py" "$@"
