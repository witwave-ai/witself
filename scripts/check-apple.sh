#!/usr/bin/env bash
# The WitSelf iPhone and iPad app's own checks (apps/apple): `make check-apple`, which is the app
# lane of `make check-local` and of CI.
#
#   1. every tracked path below apps/apple is a regular file: no link, no submodule; none is
#      signing material by its name (the repository is public); and none holds CR LF line endings
#      in the repository
#   2. no conflict marker in a tracked file
#   3. every tracked file is one a product release can take: inside the release snapshot's rules
#      for a name, a kind and a size, and inside its file and byte headroom; and one Windows and
#      macOS can check out: no name Windows reserves or cannot store, and no two names that
#      differ only in the case of their letters
#   4. the release hooks are executable and parse, and the release script tests pass
#   5. with Xcode, on a Mac: the app builds and its UI tests pass on an iPhone and an iPad simulator
#
# Rows 1 to 3 are the product's own checks that read the app's files. Nothing else outside apps/apple
# does, which is why a change of app files alone may take this lane instead of the application gates.
#
# Without Xcode, row 5 and the tests of row 4 that need Xcode's tools do not run. One NOT RUN line on
# stderr says so, and WITSELF_TEST_REQUIRE_XCODE=1, which the local gate sets for the app lane, makes
# it fatal. CI's runners have no Xcode: there the build and the UI tests are Xcode Cloud's, for every
# beta.
#
#   DEVELOPER_DIR                the Xcode to use (default /Applications/Xcode.app/Contents/Developer)
#   WITSELF_APPLE_DESTINATIONS   simulator destinations, one per line, at least two
#   WITSELF_APPLE_DERIVED_DATA   Xcode's build folder for this check
#   WITSELF_APPLE_SNAPSHOT_TEST  for this script's own tests only: another file to take row 3's
#                                rows from. The local gate does not hand it on.
set -euo pipefail
export LC_ALL=C

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"
app=apps/apple
snapshot_test=${WITSELF_APPLE_SNAPSHOT_TEST:-infra/cloudflare/control-plane/test/control-plane-release-snapshot.test.mjs}
headroom_row='tracked repository stays within 75 percent of the snapshot caps'
inventory_row='tracked repository satisfies the tagged snapshot inventory rules'
checkout_row='tracked repository can be checked out on Windows and macOS'

fail() {
  printf 'check-apple: FAIL %s\n' "$1" >&2
  exit 1
}
say() { printf 'check-apple: %s\n' "$1"; }

work=$(mktemp -d "${TMPDIR:-/tmp}/witself-check-apple.XXXXXX")
cleanup() { rm -rf -- "$work"; }
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# Xcode is the developer folder that holds xcodebuild. A Mac with only the command line tools
# selected has none here, and neither has a Linux host. Only the build and the release script tests
# are handed that folder: on a Mac, git and python3 in /usr/bin are launchers that follow
# DEVELOPER_DIR, and a folder that is not a whole Xcode must not stop them.
developer=${DEVELOPER_DIR:-/Applications/Xcode.app/Contents/Developer}
unset DEVELOPER_DIR
xcode=''
if [ -x "$developer/usr/bin/xcodebuild" ]; then xcode=$developer; fi

# 1. The macOS job's workspace guard refuses a tracked path that is not a regular file, anywhere.
git ls-files --stage -z -- "$app" > "$work/tracked" || fail "cannot list the tracked files below $app"
#    A signing key, certificate or provisioning profile is refused by its name, in any letter case.
#    This is a guard against a slip, not a scan: it does not read what a file holds.
#    GitHub's secret scanning with push protection, which is on for this repository, does.
files=0
while IFS= read -r -d '' entry; do
  meta=${entry%%$'\t'*}
  path=${entry#*$'\t'}
  case "${meta%% *} ${meta##* }" in
    '100644 0' | '100755 0') files=$((files + 1)) ;;
    *) fail "a tracked path below $app is not a merged regular file: $path" ;;
  esac
  name=$(printf '%s' "${path##*/}" | tr '[:upper:]' '[:lower:]')
  case $name in
    *.p8 | *.p12 | *.pem | *.key | *.cer | *.mobileprovision | authkey_*)
      fail "a tracked file below $app is signing material by its name: $path"
      ;;
  esac
done < "$work/tracked"
[ "$files" -gt 0 ] || fail "no tracked file below $app"
#    A file whose copy in the repository holds CR LF line endings: where an attribute asks for
#    LF, as .gitattributes does for every *.sh, a fresh checkout of it reads as changed, and the
#    product's checks that need a clean checkout then fail for every later change. No file of the
#    app needs CR LF, so none may hold it. Git names the line endings of each file in its index;
#    a list that does not name every file is refused.
git ls-files --eol -- "$app" > "$work/eol" || fail "cannot read the line endings of the tracked files below $app"
[ "$(grep -c -E '^i/(lf|crlf|mixed|-text|none)[[:space:]]' "$work/eol")" = "$files" ] ||
  fail "cannot read the line endings of the tracked files below $app"
crlf=$(awk '$1 == "i/crlf" || $1 == "i/mixed" { sub(/^[^\t]*\t/, ""); print; exit }' "$work/eol")
[ -z "$crlf" ] || fail "a tracked file below $app holds CR LF line endings in the repository; store it with LF: $crlf"
#    Git names no line endings for a file it takes for binary (a lone CR or a NUL byte is enough),
#    but an attribute that calls the file text converts it all the same. So that one is refused too.
forced=$(awk '$1 == "i/-text" && $3 == "attr/text" { sub(/^[^\t]*\t/, ""); print; exit }' "$work/eol")
[ -z "$forced" ] || fail "a tracked file below $app is text by its attributes and holds a lone CR or a NUL byte; its line endings cannot be read: $forced"
say "$files tracked files below $app, all regular, none signing material by name, none with CR LF line endings"

# 2. The full gate's own first row; it reads every tracked file.
bash scripts/check-conflict-markers.sh || fail 'a tracked file holds a conflict marker'

# 3. A product release packs every tracked file into the control plane's snapshot, which has rules
#    for a name (no space, for one), a kind and a size, and a file and a byte cap. Its own test
#    holds them, and beside them the names Windows and macOS cannot check out: the product's jobs
#    on those machines do not run for a change of the app alone. This runs those three rows and
#    refuses a row that did not run.
command -v node > /dev/null 2>&1 || fail 'node is missing; the release snapshot rows need it'
[ -f "$snapshot_test" ] || fail "the release snapshot test is missing: $snapshot_test"
if ! node --test --test-reporter=tap --test-name-pattern "^(${headroom_row}|${inventory_row}|${checkout_row})\$" "$snapshot_test" > "$work/snapshot.tap" 2>&1; then
  sed -n '1,80p' "$work/snapshot.tap" >&2
  fail 'a tracked file is outside what a product release or a checkout on Windows or macOS can take'
fi
# Each row's own line, with nothing after its name: a skipped row ends in "# SKIP". Older Node
# versions report the rows the pattern left out as skipped, so the totals are not compared.
for snapshot_row in "$headroom_row" "$inventory_row" "$checkout_row"; do
  if ! grep -q -E -x "ok [0-9]+ - ${snapshot_row}" "$work/snapshot.tap" || grep -q -E '^not ok ' "$work/snapshot.tap" ||
    ! grep -q -x '# fail 0' "$work/snapshot.tap"; then
    sed -n '1,80p' "$work/snapshot.tap" >&2
    fail "a release snapshot row did not run: $snapshot_row"
  fi
done
say "every tracked file fits a product release and a checkout on Windows and macOS$(sed -n 's/^# tracked snapshot inventory:\(.*\)$/:\1/p' "$work/snapshot.tap" | head -n 1)"

# 4. Xcode Cloud runs the hooks itself, so they must be executable; the tests hold the release rules.
hooks=0
for hook in "$app"/ci_scripts/*.sh; do
  [ -f "$hook" ] || continue
  hooks=$((hooks + 1))
  [ -x "$hook" ] || fail "a release hook is not executable: $hook"
  sh -n "$hook" || fail "a release hook does not parse: $hook"
done
[ "$hooks" -gt 0 ] || fail "no release hook below $app/ci_scripts"
#    The hooks run /usr/bin/python3. On a Mac that is a launcher: name the interpreter it starts, so
#    that the tests can be handed the Xcode folder for the Xcode tools that two of them drive.
python=/usr/bin/python3
if [ -x /usr/bin/xcrun ] && found=$(/usr/bin/xcrun --find python3 2> /dev/null) && [ -x "$found" ]; then
  python=$found
fi
if [ ! -x "$python" ]; then
  python=$(command -v python3) || fail 'python3 is missing; the release script tests need it'
fi
release_tests() {
  cd "$app/ci_scripts" || return 1
  if [ -n "$xcode" ]; then
    DEVELOPER_DIR=$xcode "$python" -B -m unittest
  else
    "$python" -B -m unittest
  fi
}
if ! (release_tests) > "$work/unittest.out" 2>&1; then
  cat "$work/unittest.out" >&2
  fail 'the release script tests failed'
fi
ran=$(sed -n 's/^Ran \([0-9][0-9]*\) tests\{0,1\} in .*$/\1/p' "$work/unittest.out" | tail -n 1)
skipped=$(sed -n 's/^OK (skipped=\([0-9][0-9]*\))$/\1/p' "$work/unittest.out" | tail -n 1)
skipped=${skipped:-0}
if [ -z "$ran" ] || [ "$ran" -le "$skipped" ] || ! grep -q -E '^OK( \(skipped=[0-9]+\))?$' "$work/unittest.out"; then
  cat "$work/unittest.out" >&2
  fail 'the release script tests did not run'
fi
if [ -n "$xcode" ] && [ "$skipped" -ne 0 ]; then
  cat "$work/unittest.out" >&2
  fail "$skipped release script tests were skipped on a machine with Xcode"
fi
say "release script tests passed: $((ran - skipped)) of $ran, $hooks hooks executable"

# 5. The build and the UI tests.
if [ -z "$xcode" ]; then
  printf 'NOT RUN check-apple-xcode: no Xcode on this machine; the app was not built, its UI tests did not run and %s release script tests were skipped\n' "$skipped" >&2
  if [ "${WITSELF_TEST_REQUIRE_XCODE:-}" = 1 ]; then
    fail 'WITSELF_TEST_REQUIRE_XCODE=1 and there is no Xcode on this machine'
  fi
  say 'PASS without Xcode: see the NOT RUN line'
  exit 0
fi
destinations=${WITSELF_APPLE_DESTINATIONS:-$'platform=iOS Simulator,name=iPhone 17\nplatform=iOS Simulator,name=iPad Air 11-inch (M4)'}
derived=${WITSELF_APPLE_DERIVED_DATA:-$HOME/Library/Caches/witself/check-apple/DerivedData}
runs=0
while IFS= read -r destination; do
  [ -n "$destination" ] || continue
  runs=$((runs + 1))
  log=$work/xcodebuild-$runs.log
  started=$(date +%s)
  if ! (cd "$app" && DEVELOPER_DIR=$xcode "$xcode/usr/bin/xcodebuild" -project WitSelf.xcodeproj -scheme WitSelf \
    -destination "$destination" -derivedDataPath "$derived" -resultBundlePath "$work/result-$runs.xcresult" test) > "$log" 2>&1; then
    tail -n 60 "$log" >&2
    fail "the app's build or its UI tests failed on: $destination"
  fi
  # The last summary line counts the whole run. No test and a skipped test are both refused.
  summary=$(grep -E 'Executed [0-9]+ tests?, with ' "$log" | tail -n 1 || true)
  executed=$(printf '%s\n' "$summary" | sed -n 's/^.*Executed \([0-9][0-9]*\) tests\{0,1\}, with .*$/\1/p')
  complete=false
  case $summary in
    *skipped*) ;;
    *', with 0 failures'*) [ -n "$executed" ] && [ "$executed" -ge 1 ] && complete=true ;;
  esac
  if [ "$complete" != true ]; then
    tail -n 60 "$log" >&2
    fail "the UI tests did not all run on: $destination"
  fi
  say "$executed UI tests passed on: $destination ($(($(date +%s) - started)) s)"
done << DESTINATIONS
$destinations
DESTINATIONS
[ "$runs" -ge 2 ] || fail 'fewer than two simulator destinations; the app is for iPhone and iPad'
say 'PASS with Xcode'
