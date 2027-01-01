#!/usr/bin/env bash
# Hermetic tests of scripts/check-apple.sh. Each case runs the real script in a small repository
# that has an app folder, a release hook, release script tests, a stand-in for the control plane's
# release snapshot test and, where the case has one, a stand-in Xcode that records how it was
# called. Nothing is built and no simulator is used.
set -euo pipefail
export LC_ALL=C

source_root=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
work_dir=$(mktemp -d "${TMPDIR:-/tmp}/witself-check-apple-test.XXXXXX")
# The physical path: the cases compare it with the working directory a child process reports.
work_dir=$(CDPATH='' cd -- "$work_dir" && pwd -P)
cleanup() { rm -rf -- "$work_dir"; }
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

fail() {
  printf 'check-apple regression: FAIL: %s\n' "$1" >&2
  exit 1
}

command -v git > /dev/null 2>&1 || fail 'git is missing'
command -v node > /dev/null 2>&1 || fail 'node is missing'

summary_ok='Executed 11 tests, with 0 failures (0 unexpected) in 100.012 (100.345) seconds'
no_xcode=$work_dir/no-xcode
iphone='platform=iOS Simulator,name=iPhone 17'
ipad='platform=iOS Simulator,name=iPad Air 11-inch (M4)'

# A stand-in Xcode: it appends one line per call with its arguments and its working directory,
# prints the summary it is told to print, and exits as it is told to.
fake_xcode=$work_dir/xcode
mkdir -p "$fake_xcode/usr/bin"
cat > "$fake_xcode/usr/bin/xcodebuild" << 'FAKE_XCODE'
#!/bin/sh
{
  printf 'cwd=%s developer=%s' "$(pwd)" "${DEVELOPER_DIR:-}"
  for argument in "$@"; do printf ' [%s]' "$argument"; done
  printf '\n'
} >> "$FAKE_XCODE_CALLS"
printf 'Test Suite started\n'
if [ -n "${FAKE_XCODE_SUMMARY:-}" ]; then printf '%s\n' "$FAKE_XCODE_SUMMARY"; fi
if [ -n "${FAKE_XCODE_SECOND_SUMMARY:-}" ] && [ "$(wc -l < "$FAKE_XCODE_CALLS")" -ge 2 ]; then
  printf '%s\n' "$FAKE_XCODE_SECOND_SUMMARY"
fi
exit "${FAKE_XCODE_EXIT:-0}"
FAKE_XCODE
chmod 755 "$fake_xcode/usr/bin/xcodebuild"

# A stand-in Node, for the cases in which the test report says one thing and the exit status
# another: it reports the three release snapshot rows as passed and ends well.
fake_node=$work_dir/fake-node
mkdir "$fake_node"
cat > "$fake_node/node" << 'FAKE_NODE'
#!/bin/sh
printf '%s\n' 'TAP version 13' \
  'ok 1 - tracked repository stays within 75 percent of the snapshot caps' \
  'ok 2 - tracked repository satisfies the tagged snapshot inventory rules' \
  'ok 3 - tracked repository can be checked out on Windows and macOS'
if [ -n "${FAKE_NODE_ROW:-}" ]; then printf '%s\n' "$FAKE_NODE_ROW"; fi
printf '%s\n' '1..3' "# fail ${FAKE_NODE_FAILED:-0}"
FAKE_NODE
chmod 755 "$fake_node/node"

# A stand-in Git, for the cases in which Git's list of line endings is not what it should be:
# it answers that one question as it is told to and hands everything else to the real Git.
real_git=$(command -v git)
fake_git=$work_dir/fake-git
mkdir "$fake_git"
cat > "$fake_git/git" << 'FAKE_GIT'
#!/bin/sh
case " $* " in
  *' --eol '*) printf '%s' "${FAKE_GIT_EOL:-}"; exit 0 ;;
esac
exec "$REAL_GIT" "$@"
FAKE_GIT
chmod 755 "$fake_git/git"

repo_git() {
  git -C "$repo" -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false \
    -c core.hooksPath=/dev/null "$@"
}

# new_repo NAME: a fresh repository in $repo, committed, that passes every row.
new_repo() {
  repo=$work_dir/$1
  mkdir -p "$repo/scripts" "$repo/apps/apple/ci_scripts" "$repo/apps/apple/WitSelf" "$repo/test" "$repo/home"
  git init --quiet "$repo"
  cp "$source_root/scripts/check-apple.sh" "$source_root/scripts/check-conflict-markers.sh" "$repo/scripts/"
  printf '// the app\n' > "$repo/apps/apple/WitSelf/App.swift"
  printf '#!/bin/sh\nexit 0\n' > "$repo/apps/apple/ci_scripts/ci_post_clone.sh"
  chmod 755 "$repo/apps/apple/ci_scripts/ci_post_clone.sh"
  cat > "$repo/apps/apple/ci_scripts/test_release.py" << 'FIXTURE_TESTS'
import os
import unittest


class ReleaseTests(unittest.TestCase):
    def test_portable(self):
        self.assertNotEqual(os.environ.get("FIXTURE_UNITTEST"), "fail")

    @unittest.skipUnless(os.environ.get("FIXTURE_UNITTEST") != "skip-one", "needs a Mac's tools")
    def test_with_tools(self):
        pass


if os.environ.get("FIXTURE_UNITTEST") == "skip-all":
    ReleaseTests = unittest.skip("nothing runs")(ReleaseTests)
FIXTURE_TESTS
  cat > "$repo/test/snapshot.test.mjs" << 'FIXTURE_SNAPSHOT'
import test from 'node:test';

const row = (name, variable) => test(name, t => {
  if (process.env[variable] === 'skip') return t.skip('not a Git work tree');
  if (process.env[variable] === 'fail') throw new Error('outside the rules');
  if (variable === 'FIXTURE_HEADROOM') t.diagnostic('tracked snapshot inventory: 6 files, 600 bytes');
});
test('tagged control-plane inventory accepts exactly 8,192 files', () => {});
row('tracked repository stays within 75 percent of the snapshot caps', 'FIXTURE_HEADROOM');
if (process.env.FIXTURE_INVENTORY !== 'absent') {
  row('tracked repository satisfies the tagged snapshot inventory rules', 'FIXTURE_INVENTORY');
}
if (process.env.FIXTURE_CHECKOUT !== 'absent') {
  row('tracked repository can be checked out on Windows and macOS', 'FIXTURE_CHECKOUT');
}
test('a row the check does not ask for', () => { throw new Error('must not run'); });
FIXTURE_SNAPSHOT
  printf "import test from 'node:test';\n\ntest('another row', () => {});\n" > "$repo/test/renamed.test.mjs"
  repo_git add --all
  repo_git commit --quiet -m fixture
}

cases=0
# run_case NAME EXIT [VAR=VALUE ...]: runs the script in $repo with only the named environment.
# Its output is in $out (stdout) and $err (stderr); the stand-in Xcode's calls are in $calls.
run_case() {
  case_name=$1
  expected=$2
  shift 2
  cases=$((cases + 1))
  out=$work_dir/case-$cases.out
  err=$work_dir/case-$cases.err
  calls=$work_dir/case-$cases.calls
  : > "$calls"
  status=0
  (cd "$repo" && env -i PATH="$PATH" HOME="$repo/home" TMPDIR="$work_dir" DEVELOPER_DIR="$no_xcode" \
    WITSELF_APPLE_SNAPSHOT_TEST=test/snapshot.test.mjs FAKE_XCODE_CALLS="$calls" FAKE_XCODE_SUMMARY="$summary_ok" \
    "$@" bash scripts/check-apple.sh) > "$out" 2> "$err" || status=$?
  if [ "$status" -ne "$expected" ]; then
    cat "$out" "$err" >&2
    fail "$case_name: exit $status, expected $expected"
  fi
}
said() { grep -q -F -x -- "$1" "$out" || { cat "$out" "$err" >&2; fail "$case_name: stdout lacks: $1"; }; }
# passed_on DESTINATION: the line for one simulator. The seconds the run took are not compared:
# a loaded machine takes longer.
passed_on() {
  awk -v want="check-apple: 11 UI tests passed on: $1 (" '
    index($0, want) == 1 && substr($0, length(want) + 1) ~ /^[0-9]+ s\)$/ { found = 1 }
    END { exit !found }' "$out" || { cat "$out" "$err" >&2; fail "$case_name: stdout lacks: check-apple: 11 UI tests passed on: $1 (N s)"; }
}
refused() { grep -q -F -x -- "check-apple: FAIL $1" "$err" || { cat "$out" "$err" >&2; fail "$case_name: stderr lacks the refusal: $1"; }; }
not_passed() { ! grep -q '^check-apple: PASS' "$out" "$err" || { cat "$out" "$err" >&2; fail "$case_name: a failed run printed its PASS line"; }; }
xcode_calls() { [ "$(wc -l < "$calls" | tr -d ' ')" = "$1" ] || { cat "$calls" >&2; fail "$case_name: Xcode was called $(wc -l < "$calls" | tr -d ' ') times, expected $1"; }; }

# Without Xcode: every other row runs, and one loud line says what did not.
new_repo plain
run_case 'no Xcode' 0
said 'check-apple: 3 tracked files below apps/apple, all regular, none signing material by name, none with CR LF line endings'
said 'check-apple: every tracked file fits a product release and a checkout on Windows and macOS: 6 files, 600 bytes'
said 'check-apple: release script tests passed: 2 of 2, 1 hooks executable'
said 'check-apple: PASS without Xcode: see the NOT RUN line'
grep -q -F -x 'NOT RUN check-apple-xcode: no Xcode on this machine; the app was not built, its UI tests did not run and 0 release script tests were skipped' "$err" ||
  fail 'no Xcode: the NOT RUN line is missing or changed'
xcode_calls 0
! grep -q 'PASS with Xcode' "$out" || fail 'no Xcode: claimed a build'

run_case 'no Xcode, tests that need its tools skipped' 0 FIXTURE_UNITTEST=skip-one
said 'check-apple: release script tests passed: 1 of 2, 1 hooks executable'
grep -q -F 'and 1 release script tests were skipped' "$err" || fail 'no Xcode: the NOT RUN line does not count the skipped tests'

run_case 'no Xcode where it is required' 1 WITSELF_TEST_REQUIRE_XCODE=1
refused 'WITSELF_TEST_REQUIRE_XCODE=1 and there is no Xcode on this machine'
grep -q -F 'NOT RUN check-apple-xcode:' "$err" || fail 'required Xcode: the NOT RUN line is missing'
not_passed
# Only the exact value requires it; the local gate sets exactly 1.
for value in 0 true yes ''; do
  run_case "no Xcode, WITSELF_TEST_REQUIRE_XCODE=[$value]" 0 WITSELF_TEST_REQUIRE_XCODE="$value"
  said 'check-apple: PASS without Xcode: see the NOT RUN line'
done

# With Xcode: the build and the UI tests run once for the iPhone and once for the iPad.
run_case 'with Xcode' 0 DEVELOPER_DIR="$fake_xcode" WITSELF_TEST_REQUIRE_XCODE=1
passed_on "$iphone"
passed_on "$ipad"
said 'check-apple: PASS with Xcode'
! grep -q 'NOT RUN' "$out" "$err" || fail 'with Xcode: a NOT RUN line was printed'
xcode_calls 2
for destination in "$iphone" "$ipad"; do
  grep -q -F -- "cwd=$repo/apps/apple developer=$fake_xcode [-project] [WitSelf.xcodeproj] [-scheme] [WitSelf] [-destination] [$destination] [-derivedDataPath] [$repo/home/Library/Caches/witself/check-apple/DerivedData] [-resultBundlePath]" "$calls" ||
    { cat "$calls" >&2; fail "with Xcode: no build and test call for $destination"; }
done
[ "$(grep -c ' \[test\]$' "$calls")" = 2 ] || fail 'with Xcode: a call does not end in the test action'
[ "$(sed -n 1p "$calls" | grep -c -F "[$iphone]")" = 1 ] || fail 'with Xcode: the iPhone is not first'

run_case 'named destinations and build folder' 0 DEVELOPER_DIR="$fake_xcode" WITSELF_APPLE_DERIVED_DATA="$work_dir/derived" \
  WITSELF_APPLE_DESTINATIONS="platform=iOS Simulator,id=AAAA
platform=iOS Simulator,id=BBBB
platform=iOS Simulator,id=CCCC"
xcode_calls 3
grep -q -F -- "[-destination] [platform=iOS Simulator,id=CCCC] [-derivedDataPath] [$work_dir/derived]" "$calls" ||
  fail 'named destinations: the third destination or the build folder was not used'

run_case 'one destination only' 1 DEVELOPER_DIR="$fake_xcode" WITSELF_APPLE_DESTINATIONS="$iphone"
refused 'fewer than two simulator destinations; the app is for iPhone and iPad'
not_passed

run_case 'a failed build or UI test' 1 DEVELOPER_DIR="$fake_xcode" FAKE_XCODE_EXIT=65
refused "the app's build or its UI tests failed on: $iphone"
xcode_calls 1
not_passed

# A run that ends well without having run every test is not a pass.
for summary in 'Executed 0 tests, with 0 failures (0 unexpected) in 0.000 (0.000) seconds' \
  'Executed 11 tests, with 1 test skipped and 0 failures (0 unexpected) in 9.000 (9.100) seconds' \
  'Executed 11 tests, with 0 failures (0 unexpected) and 1 test skipped in 9.000 (9.100) seconds' \
  'Executed 11 tests, with 2 failures (0 unexpected) in 9.000 (9.100) seconds' \
  'Executed 11 tests, with 10 failures (10 unexpected) in 9.000 (9.100) seconds' ''; do
  run_case "an incomplete run [$summary]" 1 DEVELOPER_DIR="$fake_xcode" FAKE_XCODE_SUMMARY="$summary"
  refused "the UI tests did not all run on: $iphone"
  xcode_calls 1
  not_passed
done
# The last summary counts: an earlier clean suite does not hide a later one.
run_case 'a later summary with a failure' 1 DEVELOPER_DIR="$fake_xcode" \
  FAKE_XCODE_SECOND_SUMMARY='Executed 12 tests, with 1 failure (0 unexpected) in 9.000 (9.100) seconds'
refused "the UI tests did not all run on: $ipad"
xcode_calls 2
not_passed

# With Xcode a skipped release script test is a failure: there is no reason to skip one.
run_case 'a skipped release script test on a machine with Xcode' 1 DEVELOPER_DIR="$fake_xcode" FIXTURE_UNITTEST=skip-one
refused '1 release script tests were skipped on a machine with Xcode'
xcode_calls 0
not_passed

run_case 'a failed release script test' 1 FIXTURE_UNITTEST=fail
refused 'the release script tests failed'
not_passed
run_case 'release script tests that all skip' 1 FIXTURE_UNITTEST=skip-all
refused 'the release script tests did not run'
not_passed

# The three release snapshot rows must run and pass; a skipped, missing or failed row is refused.
for variable in FIXTURE_HEADROOM FIXTURE_INVENTORY FIXTURE_CHECKOUT; do
  run_case "a failed snapshot row ($variable)" 1 "$variable=fail"
  refused 'a tracked file is outside what a product release or a checkout on Windows or macOS can take'
  not_passed
done
run_case 'a skipped headroom row' 1 FIXTURE_HEADROOM=skip
refused 'a release snapshot row did not run: tracked repository stays within 75 percent of the snapshot caps'
not_passed
for state in skip absent; do
  run_case "an inventory row that is $state" 1 "FIXTURE_INVENTORY=$state"
  refused 'a release snapshot row did not run: tracked repository satisfies the tagged snapshot inventory rules'
  not_passed
  run_case "a checkout row that is $state" 1 "FIXTURE_CHECKOUT=$state"
  refused 'a release snapshot row did not run: tracked repository can be checked out on Windows and macOS'
  not_passed
done
# The report is what counts, not only how Node ended: a failed row beside the three, and a count
# of failures that is not zero, are refused although Node ended well.
run_case 'a report of the three rows and nothing else' 0 PATH="$fake_node:$PATH"
said 'check-apple: PASS without Xcode: see the NOT RUN line'
run_case 'a failed row beside the three' 1 PATH="$fake_node:$PATH" FAKE_NODE_ROW='not ok 4 - another row'
refused 'a release snapshot row did not run: tracked repository stays within 75 percent of the snapshot caps'
not_passed
run_case 'a count of failures that is not zero' 1 PATH="$fake_node:$PATH" FAKE_NODE_FAILED=1
refused 'a release snapshot row did not run: tracked repository stays within 75 percent of the snapshot caps'
not_passed
run_case 'a snapshot test without the rows' 1 WITSELF_APPLE_SNAPSHOT_TEST=test/renamed.test.mjs
refused 'a release snapshot row did not run: tracked repository stays within 75 percent of the snapshot caps'
not_passed
run_case 'no snapshot test' 1 WITSELF_APPLE_SNAPSHOT_TEST=test/absent.test.mjs
refused 'the release snapshot test is missing: test/absent.test.mjs'
not_passed

# The tracked files.
new_repo link
ln -s App.swift "$repo/apps/apple/WitSelf/Link.swift"
repo_git add --all
run_case 'a tracked link below the app' 1
refused 'a tracked path below apps/apple is not a merged regular file: apps/apple/WitSelf/Link.swift'
not_passed

# A path that a merge left unresolved, and a submodule: neither is a merged regular file.
new_repo unmerged
blob=$(repo_git rev-parse HEAD:apps/apple/WitSelf/App.swift)
printf '100644 %s 1\tapps/apple/WitSelf/Both.swift\n100644 %s 2\tapps/apple/WitSelf/Both.swift\n' "$blob" "$blob" |
  repo_git update-index --index-info
run_case 'an unmerged path below the app' 1
refused 'a tracked path below apps/apple is not a merged regular file: apps/apple/WitSelf/Both.swift'
not_passed
new_repo submodule
repo_git update-index --add --cacheinfo "160000,$(repo_git rev-parse HEAD),apps/apple/Vendor"
run_case 'a submodule below the app' 1
refused 'a tracked path below apps/apple is not a merged regular file: apps/apple/Vendor'
not_passed

# CR LF line endings in the repository's copy of an app file are refused, whatever the file is
# and whether every line or only one ends so. The copy is written to the index as it is: on a
# machine that converts line endings, `git add` would store LF.
# index_blob MODE PATH: stdin becomes the repository's copy of PATH.
index_blob() {
  repo_git update-index --add --cacheinfo "$1,$(repo_git hash-object -w --stdin),$2"
}
for crlf in 'ci_scripts/ci_pre_xcodebuild.sh' 'WitSelf/Crlf.swift'; do
  new_repo "crlf-$cases"
  printf '#!/bin/sh\r\nexit 0\r\n' | index_blob 100755 "apps/apple/$crlf"
  run_case "CR LF line endings ($crlf)" 1
  refused "a tracked file below apps/apple holds CR LF line endings in the repository; store it with LF: apps/apple/$crlf"
  not_passed
done
new_repo crlf-mixed
printf '// one\n// two\r\n// three\n' | index_blob 100644 apps/apple/WitSelf/Mixed.swift
run_case 'CR LF at the end of one line only' 1
refused 'a tracked file below apps/apple holds CR LF line endings in the repository; store it with LF: apps/apple/WitSelf/Mixed.swift'
not_passed
# Git takes a file with a lone CR or a NUL byte for binary and names no line endings for it, but a
# file that .gitattributes calls text is converted all the same, so it is refused.
for hidden in '#!/bin/sh\r\n# notes\r\r\nexit 0\r\n' '#!/bin/sh\r\n# no\0tes\r\nexit 0\r\n'; do
  new_repo "crlf-hidden-$cases"
  printf '*.sh text eol=lf\n' > "$repo/.gitattributes"
  # shellcheck disable=SC2059 # the bytes are written as escapes
  printf "$hidden" | index_blob 100755 apps/apple/ci_scripts/hidden.sh
  run_case 'CR LF line endings in a script Git takes for binary' 1
  refused 'a tracked file below apps/apple is text by its attributes and holds a lone CR or a NUL byte; its line endings cannot be read: apps/apple/ci_scripts/hidden.sh'
  not_passed
done
# A file that is not text, and a file outside the app, are not refused.
new_repo crlf-elsewhere
printf 'PNG\0\r\n\0' | index_blob 100644 apps/apple/WitSelf/icon.png
printf 'one\r\ntwo\r\n' | index_blob 100644 docs/windows.txt
run_case 'CR LF in a file that is not text, and outside the app' 0
said 'check-apple: 4 tracked files below apps/apple, all regular, none signing material by name, none with CR LF line endings'
# Git's list must name every file of the app with a line ending this script knows.
new_repo eol-list
run_case 'a list of line endings that is empty' 1 PATH="$fake_git:$PATH" REAL_GIT="$real_git"
refused 'cannot read the line endings of the tracked files below apps/apple'
not_passed
run_case 'a list of line endings that names one file of three' 1 PATH="$fake_git:$PATH" REAL_GIT="$real_git" \
  FAKE_GIT_EOL="$(printf 'i/lf    w/lf    attr/\tapps/apple/WitSelf/App.swift')
"
refused 'cannot read the line endings of the tracked files below apps/apple'
not_passed
run_case 'a list of line endings with one this script does not know' 1 PATH="$fake_git:$PATH" REAL_GIT="$real_git" \
  FAKE_GIT_EOL="$(printf 'i/lf    w/lf    attr/\tapps/apple/WitSelf/App.swift\ni/      w/lf    attr/\tapps/apple/ci_scripts/ci_post_clone.sh\ni/lf    w/lf    attr/\tapps/apple/ci_scripts/test_release.py')
"
refused 'cannot read the line endings of the tracked files below apps/apple'
not_passed

# Signing material is refused by its name, in any letter case, wherever it lies below the app.
for name in AuthKey_ABC123DEFG.p8 authkey_abc.txt WitSelf/Certs/dist.P12 WitSelf/cert.pem ci_scripts/private.KEY \
  WitSelf/apple.cer WitSelf/WitSelf.mobileprovision 'WitSelf/a b/Signing.Pem'; do
  new_repo "signing-$cases"
  mkdir -p "$(dirname "$repo/apps/apple/$name")"
  printf 'placeholder, not a key\n' > "$repo/apps/apple/$name"
  repo_git add --all
  run_case "signing material by name ($name)" 1
  refused "a tracked file below apps/apple is signing material by its name: apps/apple/$name"
  not_passed
done
# The same names outside the app are not this script's to judge, and a name that only contains
# one of the endings is not refused.
new_repo signing-outside
mkdir -p "$repo/docs"
printf 'placeholder\n' > "$repo/docs/example.pem"
printf 'placeholder\n' > "$repo/apps/apple/WitSelf/keynote.pem.md"
printf 'placeholder\n' > "$repo/apps/apple/WitSelf/MyAuthKey_notes.md"
repo_git add --all
run_case 'the same names outside the app, and names that only contain an ending' 0
said 'check-apple: 5 tracked files below apps/apple, all regular, none signing material by name, none with CR LF line endings'

new_repo marker
printf '<<<<<<< ours\n// one\n=======\n// two\n>>>>>>> theirs\n' > "$repo/apps/apple/WitSelf/App.swift"
run_case 'a conflict marker in a tracked file' 1
refused 'a tracked file holds a conflict marker'
not_passed

new_repo hook-mode
chmod 644 "$repo/apps/apple/ci_scripts/ci_post_clone.sh"
run_case 'a release hook that is not executable' 1
refused 'a release hook is not executable: apps/apple/ci_scripts/ci_post_clone.sh'
not_passed

new_repo hook-syntax
printf '#!/bin/sh\nif true; then\n' > "$repo/apps/apple/ci_scripts/ci_post_clone.sh"
run_case 'a release hook that does not parse' 1
refused 'a release hook does not parse: apps/apple/ci_scripts/ci_post_clone.sh'
not_passed

new_repo no-hook
repo_git rm --quiet apps/apple/ci_scripts/ci_post_clone.sh
run_case 'no release hook' 1
refused 'no release hook below apps/apple/ci_scripts'
not_passed

new_repo empty
repo_git rm --quiet -r apps/apple
run_case 'no tracked app file' 1
refused 'no tracked file below apps/apple'
not_passed

printf 'check-apple regression: PASS (%s cases)\n' "$cases"
