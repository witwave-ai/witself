#!/usr/bin/env bash

source_root=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd) || exit 1
checker="$source_root/scripts/check-store-ledger.sh"
work_dir=$(mktemp -d "${TMPDIR:-/tmp}/witself-store-ledger-test.XXXXXX") || exit 1
trap 'rm -rf -- "$work_dir"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
ledger="$work_dir/ledger with spaces.txt"
package='package github.com/witwave-ai/witself/internal/store'
receipt='store-runner-accounting: listed=3 started=3 completed=3 duplicate=0 missing=0 unexpected=0 wrong-worker=0 parallel-workers=2 exclusive-workers=1'
cases=0

check() {
  local name=$1 expected_status=$2 expected_text=$3 status=0 output
  output=$(bash "$checker" "$ledger" 2>&1) || status=$?
  if [[ "$status" != "$expected_status" || "$output" != "$expected_text" ]]; then
    printf 'store-ledger regression: FAIL %s expected exit %s and %s, got exit %s and %s\n' \
      "$name" "$expected_status" "$expected_text" "$status" "$output" >&2
    exit 1
  fi
  cases=$((cases + 1))
}

check absent 1 'store-ledger: FAIL absent'

printf '%s\n' 'package example.test/other' "$package" \
  'store-runner: listed=1 pass=1 skip=0 fail=0' > "$ledger" || exit 1
check wrong-package 1 'store-ledger: FAIL not the store package'

: > "$ledger" || exit 1
check empty-file 1 'store-ledger: FAIL empty'
printf '%s\n' "$package" 'store-runner: listed=0 pass=0 skip=0 fail=0' > "$ledger" || exit 1
check empty-summary 1 'store-ledger: FAIL empty'

printf '%s\n' "$package" \
  'store-runner: listed=3 pass=1 skip=1 fail=0 subtests=1 subtest-pass=1 subtest-skip=0 subtest-fail=0' \
  > "$ledger" || exit 1
check incomplete-summary 1 'store-ledger: FAIL tests missing'
printf '%s\n' "$package" 'store-runner: listed=3 pass=1 skip=1 fail=0garbage' > "$ledger" || exit 1
check malformed-summary 1 'store-ledger: FAIL tests missing'
printf '%s\n' "$package" 'store-runner: listed=3 pass=1 skip=1 fail=1garbage' > "$ledger" || exit 1
check balanced-malformed-summary 1 'store-ledger: FAIL tests missing'

printf '%s\n' "$package" \
  'store-runner: listed=3 pass=1 skip=1 fail=1 subtests=0 subtest-pass=0 subtest-skip=0 subtest-fail=0 blocks=3 statements=5 covered-statements=4 seed=42 worker-wall=1s' \
  'TestSkip: (no reason)' 'worker 0: wall=1s exit=1 names=TestPass,TestSkip,TestFail' > "$ledger" || exit 1
check old-ledger 1 'store-ledger: FAIL accounting receipt absent'
printf '%s\n' 'listed TestPass' 'listed TestSkip' 'listed TestFail' \
  'assigned parallel 0 TestPass' 'assigned parallel 0 TestSkip' 'assigned parallel 0 TestFail' \
  'observed parallel 0 TestPass 1 1 pass' 'observed parallel 0 TestSkip 1 1 skip' 'observed parallel 0 TestFail 1 1 fail' \
  'store-runner-accounting: listed=3 started=3 completed=3 duplicate=0 missing=0 unexpected=0 wrong-worker=0 parallel-workers=1 exclusive-workers=0' \
  >> "$ledger" || exit 1
check one-worker 0 'store-ledger: PASS'

printf '%s\n' "$package" 'store-runner: listed=9007199254740993 pass=9007199254740992 skip=0 fail=0' > "$ledger" || exit 1
check precision-overflow 1 'store-ledger: FAIL tests missing'
printf '%s\n' "$package" 'store-runner: listed=1000000000 pass=1000000000 skip=0 fail=0' > "$ledger" || exit 1
check ten-digit-summary 1 'store-ledger: FAIL tests missing'

summary='store-runner: listed=3 pass=2 skip=1 fail=0'
printf '%s\n' "$package" "$summary" \
  'listed TestA' 'listed TestB' 'listed TestC' \
  'assigned exclusive 0 TestA' 'assigned parallel 0 TestB' 'assigned parallel 1 TestC' \
  'observed exclusive 0 TestA 1 1 pass' 'observed parallel 0 TestB 1 1 pass' 'observed parallel 1 TestC 1 1 skip' \
  "$receipt" > "$work_dir/valid" || exit 1
cp -- "$work_dir/valid" "$ledger" || exit 1
check two-workers-and-exclusive 0 'store-ledger: PASS'

check_byte_edit() {
  local name=$1 before=$2 after=$3 line
  while IFS= read -r line; do
    if [[ "$line" == "$before" ]]; then
      printf '%b\n' "$after" || exit 1
    else
      printf '%s\n' "$line" || exit 1
    fi
  done < "$work_dir/valid" > "$ledger" || exit 1
  check "$name" 1 'store-ledger: FAIL invalid bytes'
}

check_byte_edit nul-name 'listed TestB' 'listed TestB\0000Extra'
check_byte_edit nul-start-count 'observed parallel 1 TestC 1 1 skip' 'observed parallel 1 TestC 1\00002 1 skip'
check_byte_edit nul-terminal-count 'observed parallel 1 TestC 1 1 skip' 'observed parallel 1 TestC 1 1\00002 skip'
check_byte_edit nul-status 'observed parallel 1 TestC 1 1 skip' 'observed parallel 1 TestC 1 1 skip\0000junk'
check_byte_edit carriage-return 'observed parallel 1 TestC 1 1 skip' 'observed parallel 1 TestC 1 1 skip\r'
awk '{ printf "%s\r\n", $0 }' "$work_dir/valid" > "$ledger" || exit 1
check crlf 1 'store-ledger: FAIL invalid bytes'

# Each edit begins with a complete, passing ledger.
alter() {
  local name=$1 failure=$2 before=$3 after=${4:-}
  # The texts go through the environment: an awk -v assignment cannot carry a newline in every awk.
  before="$before" after="$after" awk '
    $0 == ENVIRON["before"] { if (ENVIRON["after"] != "") print ENVIRON["after"]; changed++; next }
    { print }
    END { if (changed != 1) exit 1 }
  ' "$work_dir/valid" > "$ledger" || exit 1
  check "$name" 1 "store-ledger: FAIL $failure"
}

alter nine-digit-summary 'listed count mismatch' "$summary" 'store-runner: listed=999999999 pass=999999998 skip=1 fail=0'
alter padded-listed 'tests missing' "$summary" 'store-runner: listed=0000000003 pass=2 skip=1 fail=0'
alter padded-pass 'tests missing' "$summary" 'store-runner: listed=3 pass=0000000002 skip=1 fail=0'
alter padded-skip 'tests missing' "$summary" 'store-runner: listed=3 pass=2 skip=0000000001 fail=0'
alter padded-fail 'tests missing' "$summary" 'store-runner: listed=3 pass=2 skip=1 fail=0000000000'

alter malformed-listed 'invalid accounting row' 'listed TestA' 'listed TestA extra'
alter malformed-assigned 'invalid accounting row' 'assigned exclusive 0 TestA' 'assigned exclusive 0 TestA extra'
alter malformed-observed 'invalid accounting row' 'observed exclusive 0 TestA 1 1 pass' 'observed exclusive 0 TestA 1 1 pass extra'
alter invalid-phase 'invalid accounting row' 'assigned exclusive 0 TestA' 'assigned serial 0 TestA'
alter nonzero-exclusive 'invalid accounting row' 'assigned exclusive 0 TestA' 'assigned exclusive 1 TestA'
alter noncanonical-worker 'invalid accounting row' 'observed parallel 1 TestC 1 1 skip' 'observed parallel 01 TestC 1 1 skip'
alter oversized-worker 'invalid accounting row' 'assigned parallel 1 TestC' 'assigned parallel 1000000000 TestC'

alter missing-listed 'listed count mismatch' 'listed TestA'
alter duplicate-listed 'duplicate listed name' 'listed TestA' $'listed TestA\nlisted TestA'
alter missing-assignment 'missing assignment' 'assigned parallel 1 TestC'
alter duplicate-assignment 'duplicate assignment' 'assigned parallel 1 TestC' $'assigned parallel 1 TestC\nassigned parallel 1 TestC'
alter unlisted-assignment 'unlisted assignment' 'assigned parallel 1 TestC' $'assigned parallel 1 TestC\nassigned parallel 1 TestExtra'
alter missing-observation 'missing observation' 'observed parallel 1 TestC 1 1 skip'
alter duplicate-observation 'duplicate observation' 'observed parallel 1 TestC 1 1 skip' $'observed parallel 1 TestC 1 1 skip\nobserved parallel 1 TestC 1 1 skip'
alter duplicate-substitution 'duplicate observation' 'observed parallel 1 TestC 1 1 skip' 'observed parallel 1 TestB 1 1 skip'
alter unlisted-observation 'unlisted observation' 'observed parallel 1 TestC 1 1 skip' $'observed parallel 1 TestC 1 1 skip\nobserved parallel 1 TestExtra 1 1 pass'
alter wrong-worker 'wrong worker' 'observed parallel 1 TestC 1 1 skip' 'observed parallel 0 TestC 1 1 skip'
alter wrong-phase 'wrong worker' 'observed exclusive 0 TestA 1 1 pass' 'observed parallel 0 TestA 1 1 pass'
awk '/^(assigned|observed) parallel 1 / { sub(/parallel 1 /, "parallel 2 ") } { print }' \
  "$work_dir/valid" > "$ledger" || exit 1
check worker-gap 1 'store-ledger: FAIL invalid worker slots'
awk '/^(assigned|observed) parallel 0 / { sub(/parallel 0 /, "parallel -1 ") } { print }' \
  "$work_dir/valid" > "$ledger" || exit 1
check negative-parallel-slot 1 'store-ledger: FAIL invalid accounting row'

alter no-start 'start count is not one' 'observed parallel 1 TestC 1 1 skip' 'observed parallel 1 TestC 0 1 skip'
alter two-starts 'start count is not one' 'observed parallel 1 TestC 1 1 skip' 'observed parallel 1 TestC 2 1 skip'
alter no-terminal 'terminal count is not one' 'observed parallel 1 TestC 1 1 skip' 'observed parallel 1 TestC 1 0 -'
alter two-terminals 'terminal count is not one' 'observed parallel 1 TestC 1 1 skip' 'observed parallel 1 TestC 1 2 skip'
alter invalid-status 'invalid terminal status' 'observed parallel 1 TestC 1 1 skip' 'observed parallel 1 TestC 1 1 skipped'
alter status-mismatch 'terminal status totals mismatch' 'observed parallel 1 TestC 1 1 skip' 'observed parallel 1 TestC 1 1 pass'

alter missing-receipt 'accounting receipt absent' "$receipt"
alter early-receipt 'accounting receipt not last' "$receipt" "$receipt"$'\nworker 0: wall=1s exit=0 names=TestB'
alter extra-receipt-field 'accounting receipt mismatch' "$receipt" "$receipt trailing"
alter padded-receipt-count 'accounting receipt mismatch' "$receipt" "${receipt/started=3/started=0000000003}"
for field in listed=3 started=3 completed=3 duplicate=0 missing=0 unexpected=0 wrong-worker=0 parallel-workers=2 exclusive-workers=1; do
  key=${field%=*}
  alter "wrong-receipt-$key" 'accounting receipt mismatch' "$receipt" "${receipt/"$field"/"$key=4"}"
done

printf 'store-ledger regression: PASS (%s cases)\n' "$cases"
