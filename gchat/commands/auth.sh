#!/bin/sh
set -eu

: "${GC_PACK_DIR:?gc gchat auth: missing Gas City pack context}"
# shellcheck source-path=SCRIPTDIR source=runtime.sh
. "$GC_PACK_DIR/commands/runtime.sh"
# shellcheck source-path=SCRIPTDIR source=accounts.sh
. "$GC_PACK_DIR/commands/accounts.sh"
account=
if [ "${1:-}" = --account ]; then
    [ -n "${2:-}" ] || gchat_no_account '--account requires a value'
    account=$2
    shift 2
fi
for arg do [ "$arg" != --account ] || gchat_no_account '--account NAME comes first'; done
# Without a name, a secrets file in the environment says whose sign-in it is.
if [ -n "$account" ] || [ -z "${GC_GCHAT_ADAPTER_ENV:-}${GC_SERVICE_SECRETS_DIR:-}" ]; then
    gchat_pick other "$account" '' ''
    gchat_own_paths
fi
gchat_load_env
# With a key holder (GCHAT_TOKEN_SOURCE=keyholder) there is nothing to sign in
# to here: enrollment belongs to the box. boxboxbox-google enroll prints what
# an admin still has to grant and waits for it; --check stays with the binary,
# which asks the key holder for a token.
if [ "${GCHAT_TOKEN_SOURCE:-oauth}" = keyholder ] && [ "${1:-}" != --check ] && command -v boxboxbox-google >/dev/null 2>&1; then
    exec boxboxbox-google enroll "$@"
fi
adapter_bin=$(gchat_adapter_bin)
exec "$adapter_bin" auth "$@"
