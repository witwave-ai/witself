#!/usr/bin/env bash

source_root=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd) || exit 1
checker="$source_root/scripts/check-store-ledger.sh"
work_dir=$(mktemp -d "${TMPDIR:-/tmp}/witself-store-ledger-test.XXXXXX") || exit 1
trap 'rm -rf -- "$work_dir"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
ledger="$work_dir/ledger with spaces.txt"
package='package github.com/witwave-ai/witself/internal/store'

check() {
  local expected_status=$1 expected_text=$2 status=0 output
  output=$(bash "$checker" "$ledger" 2>&1) || status=$?
  if [[ "$status" != "$expected_status" || "$output" != "$expected_text" ]]; then
    printf 'store-ledger regression: FAIL expected exit %s and %s\n' "$expected_status" "$expected_text" >&2
    exit 1
  fi
}

check 1 'store-ledger: FAIL absent'

printf '%s\n' 'package example.test/other' "$package" \
  'store-runner: listed=1 pass=1 skip=0 fail=0' > "$ledger" || exit 1
check 1 'store-ledger: FAIL not the store package'

: > "$ledger" || exit 1
check 1 'store-ledger: FAIL empty'
printf '%s\n' "$package" 'store-runner: listed=0 pass=0 skip=0 fail=0' > "$ledger" || exit 1
check 1 'store-ledger: FAIL empty'

printf '%s\n' "$package" \
  'store-runner: listed=3 pass=1 skip=1 fail=0 subtests=1 subtest-pass=1 subtest-skip=0 subtest-fail=0' \
  > "$ledger" || exit 1
check 1 'store-ledger: FAIL tests missing'
printf '%s\n' "$package" 'store-runner: listed=3 pass=1 skip=1 fail=0garbage' > "$ledger" || exit 1
check 1 'store-ledger: FAIL tests missing'

printf '%s\n' "$package" \
  'store-runner: listed=3 pass=1 skip=1 fail=1 subtests=0 subtest-pass=0 subtest-skip=0 subtest-fail=0 blocks=3 statements=5 covered-statements=4 seed=42 worker-wall=1s' \
  'TestSkip: (no reason)' 'worker 0: wall=1s exit=1 names=TestPass,TestSkip,TestFail' > "$ledger" || exit 1
check 0 'store-ledger: PASS'

printf '%s\n' "$package" 'store-runner: listed=9007199254740993 pass=9007199254740992 skip=0 fail=0' > "$ledger" || exit 1
check 1 'store-ledger: FAIL tests missing'
printf '%s\n' "$package" 'store-runner: listed=1000000000 pass=1000000000 skip=0 fail=0' > "$ledger" || exit 1
check 1 'store-ledger: FAIL tests missing'
printf '%s\n' "$package" 'store-runner: listed=999999999 pass=999999998 skip=1 fail=0' > "$ledger" || exit 1
check 0 'store-ledger: PASS'
printf 'store-ledger regression: PASS (10 cases)\n'
