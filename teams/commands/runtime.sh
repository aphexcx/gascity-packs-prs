#!/bin/sh
# Shared by the service, auth, enrollment and doctor.
set -eu

teams_required_keys=TEAMS_KEYHOLDER_SOCKET

# Preserve only settings that may come from the process. The key holder's
# socket belongs to the secrets file, which the box writes.
teams_source_env() {
    teams_override_keys='TEAMS_GRAPH_API_BASE TEAMS_STATE_FILE TEAMS_AGENT
GC_TEAMS_ADAPTER_ENV GC_SERVICE_SECRETS_DIR GC_CITY_PATH GC_SERVICE_SOCKET GC_SERVICE_URL_PREFIX HOME'
    for teams_key in $teams_override_keys; do
        # The key is from the fixed list above. Values expand in assignment
        # context, so quotes, newlines and literal $() are never re-evaluated.
        eval "teams_saved_$teams_key=\${$teams_key-}"
    done
    unset TEAMS_KEYHOLDER_SOCKET TEAMS_GATEWAY_URL TEAMS_GATEWAY_CREDENTIAL TEAMS_OWNERS_FILE
    set -a
    # shellcheck disable=SC1090
    . "$1"
    set +a
    for teams_key in $teams_override_keys; do
        eval "teams_saved_value=\${teams_saved_$teams_key}"
        if [ -n "$teams_saved_value" ]; then
            export "$teams_key=$teams_saved_value"
        fi
        unset "teams_saved_$teams_key"
    done
    unset teams_saved_value teams_key teams_override_keys
    for teams_key in $teams_required_keys; do
        if [ -z "$(printenv "$teams_key" || :)" ]; then
            printf '%s\n' "secrets $1: missing required key $teams_key (the box's key holder socket); required keys: $teams_required_keys" >&2
            exit 1
        fi
    done
    unset teams_key
}

# Print the secrets file's absolute path, or name it and the keys when it is
# missing. A supervised service gets its secrets directory from gc; a pack
# command gets GC_CITY_PATH and resolves the same per-city file.
teams_env_file() {
    if [ -z "${GC_TEAMS_ADAPTER_ENV:-}" ] && [ -z "${GC_SERVICE_SECRETS_DIR:-}" ] && [ -n "${GC_CITY_PATH:-}" ]; then
        GC_SERVICE_SECRETS_DIR=$GC_CITY_PATH/.gc/services/teams/secrets
        export GC_SERVICE_SECRETS_DIR
    fi
    if [ -n "${GC_TEAMS_ADAPTER_ENV:-}" ]; then
        teams_file=$GC_TEAMS_ADAPTER_ENV
    elif [ -n "${GC_SERVICE_SECRETS_DIR:-}" ]; then
        teams_file=$GC_SERVICE_SECRETS_DIR/env
    else
        teams_file=${HOME:?HOME is not set; set GC_TEAMS_ADAPTER_ENV or GC_SERVICE_SECRETS_DIR}/.config/gc-teams-adapter/env
    fi
    if [ ! -f "$teams_file" ]; then
        printf '%s\n' "Missing secrets file: $teams_file; required keys: $teams_required_keys" >&2
        exit 1
    fi
    teams_file=$(cd "$(dirname "$teams_file")" && pwd)/$(basename "$teams_file")
    if [ -n "${GC_TEAMS_ADAPTER_ENV:-}" ]; then
        GC_TEAMS_ADAPTER_ENV=$teams_file
        export GC_TEAMS_ADAPTER_ENV
    elif [ -n "${GC_SERVICE_SECRETS_DIR:-}" ]; then
        GC_SERVICE_SECRETS_DIR=$(dirname "$teams_file")
        export GC_SERVICE_SECRETS_DIR
    fi
    env_file=$teams_file
    unset teams_file
}

teams_load_env() {
    teams_env_file
    teams_source_env "$env_file"
}

# Print only the selected absolute path; build diagnostics belong on stderr.
# A subshell keeps PATH splitting and glob settings out of the caller.
teams_adapter_bin() (
    if [ -n "${GC_TEAMS_ADAPTER_BIN:-}" ]; then
        teams_bin=$GC_TEAMS_ADAPTER_BIN
        if [ ! -f "$teams_bin" ] || [ ! -r "$teams_bin" ] || [ ! -x "$teams_bin" ]; then
            printf '%s\n' "ERROR: GC_TEAMS_ADAPTER_BIN=$teams_bin is not an executable file" >&2
            return 1
        fi
    else
        teams_bin=
        # The extra delimiter preserves a final empty entry (current directory).
        teams_search_path=${PATH-}:
        IFS=:
        set -f
        for teams_path_dir in $teams_search_path; do
            teams_candidate=${teams_path_dir:-.}/gc-teams-adapter
            if [ -f "$teams_candidate" ] && [ -x "$teams_candidate" ]; then
                teams_bin=$teams_candidate
                break
            fi
        done
        if [ -z "$teams_bin" ]; then
            teams_build >&2 || return
            teams_bin=$GC_PACK_DIR/adapter/gc-teams-adapter
        fi
    fi
    case "$teams_bin" in
        /*) printf '%s\n' "$teams_bin" ;;
        *) printf '%s/%s\n' "$(pwd -P)" "$teams_bin" ;;
    esac
)

teams_build() {
    (
        cd "$GC_PACK_DIR/adapter" || return
        if [ ! -x ./gc-teams-adapter ]; then
            ./build.sh
        elif [ -n "$(find .. -maxdepth 1 -name pack.toml -newer ./gc-teams-adapter -print -quit)" ] ||
             [ -n "$(find . -type f \( -name '*.go' -o -name go.mod -o -name build.sh \) -newer ./gc-teams-adapter -print -quit)" ]; then
            ./build.sh
        fi
    )
}
