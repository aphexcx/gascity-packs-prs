#!/bin/sh
set -eu
# gc doctor reserves exit 2 for a failed check (exit 1 is only a warning).
trap 'if [ "$?" -ne 0 ]; then exit 2; fi' 0
: "${GC_PACK_DIR:?gchat doctor: missing Gas City pack context}"
# shellcheck source-path=SCRIPTDIR source=../../commands/runtime.sh
. "$GC_PACK_DIR/commands/runtime.sh"
# shellcheck source-path=SCRIPTDIR source=../../commands/common.sh
. "$GC_PACK_DIR/commands/common.sh"

# The pack gchat-2 asks for its own service; the account follows from it.
if [ "${1:-}" = --service ]; then gchat_service=$2; fi
gchat_asked=$gchat_service
# shellcheck disable=SC2034 # accounts.sh reads it
gchat_all=$(gchat_accounts '')
# shellcheck disable=SC2154 # accounts.sh sets it
if [ -f "$gchat_accounts_dir/$gchat_asked.json" ]; then account=$(gchat_names "$(gchat_line 1 "$gchat_asked")"); fi
if [ "$gchat_asked" != gchat ] && [ -z "$account" ]; then
    gchat_die "the service $gchat_asked has not started; see gc service list and its log"
fi
if [ "$gchat_asked" != gchat ] && [ -z "$(gchat_running "$(gchat_line 1 "$gchat_asked")")" ]; then
    gchat_die "the service $gchat_asked does not run: it was refused, waits for the first one, or has stopped; see gc service list and its log"
fi
gchat_own_paths
gchat_load_env
credential=GCHAT_OAUTH_CLIENT_FILE
[ "${GCHAT_TOKEN_SOURCE:-oauth}" = keyholder ] && credential=GCHAT_KEYHOLDER_SOCKET
for key in GCHAT_PROJECT_ID GCHAT_PUBSUB_TOPIC GCHAT_PUBSUB_SUBSCRIPTION "$credential" GC_CITY_NAME GC_API_BASE_URL; do
    value=$(printenv "$key" || :)
    [ -n "$value" ] || gchat_die "secrets $env_file: missing required key $key"
done
adapter_bin=$(gchat_adapter_bin)
# The binary resolves identity.token_file overrides, checks the token exists,
# and forces a refresh even when its cached access token is still valid.
if check=$("$adapter_bin" auth --check 2>&1); then
    : # Keep successful auth output out of the first-failure headline.
else
    gchat_die "token check failed: $check"
fi
gchat_init
status=$(gchat_get "$gchat_service_url/status") || gchat_die 'could not read subscription state from /status'
state=$(printf '%s' "$status" | jq -r '.subscription.state // "unknown"')
[ "$state" = ACTIVE ] || gchat_die "subscription is $state; expected ACTIVE (see gc gchat status)"
if [ -n "${GC_CITY_PATH:-}" ]; then cd "$GC_CITY_PATH"; fi
configuration=$("${GC_BIN:-gc}" config show --json) || gchat_die 'gc config show failed'
if ! printf '%s' "$configuration" | jq -e --arg account "$account" '
    (.config // .) |
    [(.ExtMsg.DefaultRoutes // .extmsg.default_route // [])[] |
     select(((.Provider // .provider // "") | ascii_downcase) == "gchat") |
     select((.AccountID // .account_id // "") | . == "" or $account == "" or . == $account) |
     select((.Agent // .agent // "") != "")] | length > 0' >/dev/null; then
    gchat_die 'missing provider = "gchat" with an agent (and this account, if the route names one) under extmsg.default_route; paste city-fragment.toml into city.toml'
fi
printf '%s\n' "$gchat_asked: secrets valid, token ready, subscription ACTIVE, default route configured"
