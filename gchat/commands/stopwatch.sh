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
    if [ "$gchat_service" != gchat ]; then
        GC_SERVICE_STATE_ROOT=$GC_CITY_PATH/.gc/services/$gchat_service
        export GC_SERVICE_STATE_ROOT
    fi
fi
exec "$GC_PACK_DIR/commands/stopwatch.py" "$@"
