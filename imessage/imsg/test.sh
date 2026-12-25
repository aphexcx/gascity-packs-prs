#!/bin/bash
# test.sh SCRATCH [SOURCE]: the limits, run on imsg's own code. Needs a Mac with Xcode.
# SCRATCH is a new folder. SOURCE is an existing clone at the pinned commit, copied and not changed.
#
# 1. The unpatched source: every test in LimitTests.swift must fail.
# 2. The patched source: every test must pass.
# 3. The same Node door tests as in CI, now against the patched program.
#
# Both builds get a script runner that only writes to a file or a closure. The tests run with the
# network, every system program and the real home library denied, on made-up stores.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
[ $# -ge 1 ] || { echo 'Usage: test.sh SCRATCH [SOURCE]' >&2; exit 2; }
source=${2:-}
[ -z "$source" ] || source=$(cd "$source" && pwd)
library="$HOME/Library"
mkdir "$1"
scratch=$(cd "$1" && pwd -P)
node=$(node -p process.execPath)
. "$here/source.sh"
contain "$scratch"

if [ -n "$source" ]; then
  [ "$(git -C "$source" rev-parse HEAD)" = "$COMMIT" ] || { echo 'Refused. Not the pinned commit.' >&2; exit 1; }
  git clone --quiet --no-hardlinks "$source" "$scratch/stock"
else
  fetch "$scratch/stock"
fi
cp -R "$scratch/stock" "$scratch/patched"
git -C "$scratch/patched" apply "$here/line.patch"

# prepare TREE TESTS...: our tests in place of imsg's own, some of which start system programs.
prepare() {
  tree=$1
  shift
  mkdir "$tree/Tests/LineTests"
  for name in MadeUpStore LimitTests "$@"; do cp "$here/tests/$name.swift" "$tree/Tests/LineTests/"; done
  cat >> "$tree/Package.swift" <<'EOF'
package.targets.removeAll { $0.type == .test }
package.targets.append(
  .testTarget(
    name: "LineTests",
    dependencies: ["IMsgCore", .product(name: "SQLite", package: "SQLite.swift")]))
EOF
}
prepare "$scratch/stock" StockLine
prepare "$scratch/patched" PatchedLine PatchedTests
# The test program is another product: another name, and no file that can start a script.
cp "$here/tests/FileRunner.swift" "$scratch/patched/Sources/IMsgCore/AppleScriptSendTransport.swift"
sed -i '' 's/"imsg-line"/"imsg-line-test"/g' "$scratch/patched/Package.swift"

cat > "$scratch/closed.sb" <<EOF
(version 1)
(allow default)
(deny network*)
(deny file-read* file-write* (subpath "$library"))
(deny process-exec (subpath "/usr/bin") (subpath "/bin") (subpath "/usr/sbin") (subpath "/sbin"))
(allow process-exec (literal "/usr/bin/xcrun") (literal "/bin/sh") (literal "/bin/bash"))
EOF

build() {
  swift_run "$scratch" build --package-path "$scratch/$1" --scratch-path "$scratch/build-$1" \
    --build-tests -j "${JOBS:-4}" > "$scratch/build-$1.log" 2>&1 ||
    { grep -E 'error' "$scratch/build-$1.log" >&2; exit 1; }
}
# The bundle is started directly. The variables are set inside, because sandbox-exec drops them.
run() {
  DEVELOPER=$(xcode-select -p) BUNDLE="$scratch/build-$1/out/Products/Debug/LineTests.xctest/Contents/MacOS/LineTests" \
    sandbox-exec -f "$scratch/closed.sb" /bin/bash -c '
      library="$DEVELOPER/Platforms/MacOSX.platform/Developer"
      export DYLD_FRAMEWORK_PATH="$library/Library/Frameworks" DYLD_LIBRARY_PATH="$library/usr/lib"
      export NO_COLOR=1
      exec "$DEVELOPER/Toolchains/XcodeDefault.xctoolchain/usr/libexec/swift/pm/swiftpm-testing-helper" \
        --test-bundle-path "$BUNDLE" "$BUNDLE" --testing-library swift-testing' > "$scratch/$1.log" 2>&1
}
# tests LOG MARK: how many tests ended with this mark, and how many there were.
tests() { grep -cE "^$2 Test [a-z][A-Za-z]*\\(.*(passed|failed) after" "$scratch/$1.log" || true; }
total() { sed -nE 's/.*Test run with ([0-9]+) tests? .*/\1/p' "$scratch/$1.log"; }

build stock
build patched
run stock || true
red=$(tests stock ✘) all=$(total stock)
if [ -z "$all" ] || [ "$all" -eq 0 ] || [ "$red" -ne "$all" ]; then
  echo "Only $red of ${all:-no} tests fail on the unpatched source:" >&2
  grep -E '^✔ Test [a-z]|error' "$scratch/stock.log" >&2 || true
  exit 1
fi
echo "Unpatched source: $red of $all tests fail, as they must."
run patched || true
green=$(tests patched ✔) every=$(total patched)
if [ -z "$every" ] || [ "$every" -le "$all" ] || [ "$green" -ne "$every" ]; then
  echo "$green of ${every:-no} tests pass on the patched source:" >&2
  grep -E '^✘|error' "$scratch/patched.log" >&2 || true
  exit 1
fi
echo "Patched source: $green of $every tests pass, the same $all among them."

program="$scratch/build-patched/out/Products/Debug/imsg-line-test"
cd "$here/../adapter/test"
IMSG_LINE_TEST_BUILD="$program" sandbox-exec -f "$scratch/closed.sb" \
  "$node" --test --test-reporter=tap door.test.mjs > "$scratch/door.log" 2>&1 ||
  { grep -E '^not ok' "$scratch/door.log" >&2; exit 1; }
echo "Door tests on the patched program: $(sed -n 's/^# pass //p' "$scratch/door.log") passed."
