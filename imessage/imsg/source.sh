# Sourced by build.sh and test.sh. imsg is pinned by tag and by commit.
TAG=v0.22.3
COMMIT=44083727c6179bd30695b5180ea09c42aec21117
URL=https://github.com/openclaw/imsg.git

# Everything that the Swift tools write stays under the scratch folder.
contain() {
  mkdir -p "$1/home" "$1/tmp"
  export HOME="$1/home" CFFIXED_USER_HOME="$1/home" TMPDIR="$1/tmp/" CLANG_MODULE_CACHE_PATH="$1/modules"
  export GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
}

# fetch FOLDER: the source at the pinned commit, or nothing.
fetch() {
  git clone --quiet --depth 1 --branch "$TAG" -c advice.detachedHead=false "$URL" "$1"
  head=$(git -C "$1" rev-parse HEAD)
  if [ "$head" != "$COMMIT" ]; then
    echo "Refused. $TAG is $head and not the pinned commit $COMMIT." >&2
    return 1
  fi
}

# swift_run SCRATCH COMMAND...: only the locked dependency versions.
swift_run() {
  scratch=$1 verb=$2
  shift 2
  swift "$verb" --cache-path "$scratch/cache" --config-path "$scratch/config" \
    --security-path "$scratch/security" --only-use-versions-from-resolved-file "$@"
}
