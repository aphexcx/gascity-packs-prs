#!/bin/sh
set -eu

fail() {
    printf 'gc tangerine install: %s\n' "$1" >&2
    exit 1
}

pack=${GC_PACK_DIR:-}
state=${GC_PACK_STATE_DIR:-}
[ -n "$pack" ] && [ -n "$state" ] || fail 'run this through gc: gc tangerine install'

node_version=v24.22.3
read -r repository commit <"$pack/assets/source.pin" || fail 'cannot read source pin'
case "$repository" in
    https://github.com/*) ;;
    *) fail 'expected a public GitHub HTTPS URL' ;;
esac
[ "${#commit}" -eq 40 ] || fail 'expected a full commit ID'
case "$commit" in
    *[!0-9a-f]*) fail 'expected a hexadecimal commit ID' ;;
esac

case $(uname -s) in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) fail "unsupported system: $(uname -s)" ;;
esac
case $(uname -m) in
    x86_64 | amd64) arch=x64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) fail "unsupported machine: $(uname -m)" ;;
esac

sha256() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | cut -d ' ' -f 1
    else
        shasum -a 256 "$1" | cut -d ' ' -f 1
    fi
}

# Keep the fetch independent of the caller's Git checkout, helpers and credentials.
source_git() {
    env -i PATH="$PATH" HOME="$work" GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null \
        GIT_TERMINAL_PROMPT=0 GIT_ALLOW_PROTOCOL=https GIT_DIR="$work/source.git" git "$@"
}

mkdir -p "$state"
work=$state/.install.lock
mkdir -m 700 "$work" 2>/dev/null || fail "another install is running; if none is, remove $work"
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM

installed=$(cat "$state/installed-commit" 2>/dev/null || true)
if [ "$installed" != "$commit" ] || [ ! -f "$state/app/dist/cli.js" ]; then
    source_git init --quiet --bare 2>/dev/null || fail 'cannot create source repository'
    source_git fetch --quiet --no-tags --depth=1 "$repository" "$commit" 2>/dev/null ||
        fail "could not fetch Tangerine $commit"
    fetched=$(source_git rev-parse --verify 'FETCH_HEAD^{commit}' 2>/dev/null) ||
        fail 'fetched object is not a commit'
    [ "$fetched" = "$commit" ] || fail "commit mismatch: expected $commit, received $fetched"
    source_git archive --format=tar -o "$work/source.tar" "$commit"
    mkdir "$work/app"
    tar -xf "$work/source.tar" -C "$work/app"
fi

name=node-$node_version-$os-$arch
if [ ! -x "$state/$name/bin/node" ]; then
    expected=$(awk -v file="$name.tar.gz" '$2 == file { print $1 }' "$pack/assets/node-$node_version.sha256")
    [ -n "$expected" ] || fail "no pinned checksum for $name"
    printf 'Downloading %s from nodejs.org\n' "$name"
    curl -fsSL --proto '=https' --tlsv1.2 -o "$work/$name.tar.gz" \
        "https://nodejs.org/dist/$node_version/$name.tar.gz"
    [ "$(sha256 "$work/$name.tar.gz")" = "$expected" ] || fail "checksum mismatch for $name.tar.gz"
    tar -xzf "$work/$name.tar.gz" -C "$work"
    mv "$work/$name" "$state/$name"
fi
ln -sfn "$name" "$state/node"

if [ -d "$work/app" ]; then
    printf 'Building Tangerine %s\n' "$commit"
    (
        cd "$work/app"
        run_pnpm() {
            env -i HOME="$state" PATH="$state/node/bin:$PATH" COREPACK_HOME="$state/corepack" \
                COREPACK_ENABLE_DOWNLOAD_PROMPT=0 corepack pnpm "$@"
        }
        run_pnpm install --frozen-lockfile --store-dir "$state/pnpm-store"
        run_pnpm build
    )
    printf '%s\n' "$commit" >"$work/installed-commit"
    [ ! -d "$state/app" ] || mv "$state/app" "$work/previous"
    mv "$work/app" "$state/app"
    mv "$work/installed-commit" "$state/installed-commit"
fi

mkdir -p "$state/data"
chmod 700 "$state/data"
[ -e "$state/tangerine.env" ] || (umask 077 && : >"$state/tangerine.env")
"$pack/assets/tangerine.sh" "$state" migrate

# The MCP server takes the store's one organization when it starts and cannot write without it.
# Bootstrap only an empty store: on any other it would replace the key an owner may be using.
organizations=$(env -i "$state/node/bin/node" -e '
const { DatabaseSync } = require("node:sqlite");
const db = new DatabaseSync(process.argv[1], { readOnly: true });
console.log(db.prepare("select count(*) as n from organizations").get().n);
' "$state/data/tangerine.db") || fail 'cannot count the organizations in the store'
case "$organizations" in
    0)
        # The new API key goes only to this file, which the exit trap removes with $work.
        "$pack/assets/tangerine.sh" "$state" bootstrap --name 'Default organization' \
            --output-file "$work/organization.json" >/dev/null ||
            fail 'could not make the organization the store needs; run gc tangerine install again'
        ;;
    1) ;;
    *)
        printf '%s\n' 'The store holds more than one organization, so the MCP server cannot start. Install changed none of them.' >&2
        ;;
esac

printf 'Tangerine %s is installed in %s\n' "$commit" "$state"
printf '%s\n' 'Check it with: gc tangerine check'
