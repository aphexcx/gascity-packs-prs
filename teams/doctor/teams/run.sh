#!/bin/sh
set -eu
# gc doctor reserves exit 2 for a failed check (exit 1 is only a warning).
trap 'if [ "$?" -ne 0 ]; then exit 2; fi' 0
: "${GC_PACK_DIR:?teams doctor: missing Gas City pack context}"
# shellcheck source-path=SCRIPTDIR source=../../commands/runtime.sh
. "$GC_PACK_DIR/commands/runtime.sh"
# shellcheck source-path=SCRIPTDIR source=../../commands/common.sh
. "$GC_PACK_DIR/commands/common.sh"

# Names a missing secrets file or required key.
teams_load_env
adapter_bin=$(teams_adapter_bin)
# A fresh token from the key holder, and Graph's /me with it.
if check=$("$adapter_bin" auth --check 2>&1); then
    : # Keep successful output out of the first-failure headline.
else
    teams_die "sign-in check failed: $check"
fi
teams_init
status=$(teams_get "$teams_service_url/status") || teams_die 'could not read the service state from /status'
state=$(printf '%s' "$status" | jq -r '.state // "unknown"')
reason=$(printf '%s' "$status" | jq -r '.reason // "no reason given"')
# not-hearing is one of these states: the sign-in is good, and messages may not
# arrive. Microsoft has not confirmed the subscription for long, for example, or
# its notices fail a check of the box.
[ "$state" = ready ] || teams_die "the service is $state; expected ready: $reason (see gc teams status)"
printf '%s\n' 'teams: secrets valid, key holder token accepted by Graph, service ready'
