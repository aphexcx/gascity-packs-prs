#!/bin/bash
# build.sh SCRATCH: builds imsg-line from the pinned imsg source and our patch.
# SCRATCH is a new folder. Nothing is installed and nothing outside it is written.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
[ $# -eq 1 ] || { echo 'Usage: build.sh SCRATCH' >&2; exit 2; }
mkdir "$1"
scratch=$(cd "$1" && pwd -P)
. "$here/source.sh"
contain "$scratch"
fetch "$scratch/imsg"
git -C "$scratch/imsg" apply --check "$here/line.patch"
git -C "$scratch/imsg" apply "$here/line.patch"
swift_run "$scratch" build --package-path "$scratch/imsg" --scratch-path "$scratch/build" \
  -c release --product imsg-line
cp "$scratch/build/release/imsg-line" "$scratch/imsg-line"
echo "Built $scratch/imsg-line"
shasum -a 256 "$scratch/imsg-line" | cut -d ' ' -f 1
