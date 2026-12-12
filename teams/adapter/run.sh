#!/usr/bin/env bash
set -eu

# Resolve the secrets file (naming it and the required keys when it is
# missing), source it, and name any required key it lacks. The shared
# functions are the same ones the auth and doctor launchers use.
# shellcheck source-path=SCRIPTDIR source=../commands/runtime.sh
. "$(dirname "$0")/../commands/runtime.sh"
teams_load_env

# Resolve before changing directories: PATH and an explicit override may be
# relative to the supervisor's working directory. Ignore shell functions.
GC_PACK_DIR=$(CDPATH='' cd -- "$(dirname "$0")/.." && pwd -P)
adapter_bin=$(teams_adapter_bin)
# A prebuilt binary on PATH (or named by GC_TEAMS_ADAPTER_BIN) runs before
# any build. The shared resolver alone selects the executable.
if [ -n "${GC_TEAMS_ADAPTER_BIN:-}" ] || type -P gc-teams-adapter >/dev/null 2>&1; then
    adapter_version=$("$adapter_bin" version)
    printf '%s\n' "gc-teams-adapter run.sh: using $adapter_bin (version $adapter_version)" >&2
    exec "$adapter_bin" serve
fi

cd "$(dirname "$0")"
exec "$adapter_bin" serve
