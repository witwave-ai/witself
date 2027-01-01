#!/usr/bin/env bash
# Self-test for scripts/ci-localcell-tests.sh, the helper that deals the
# top-level tests of internal/localcell to the parts of the matrix job
# go-rest-localcell. It needs no network.
#
# First a stand-in `go` first on PATH prints a fixture listing, and can fail
# after printing it. Every row must pass against the helper; then each row runs
# against a scratch copy of the helper broken in the one way the row is about,
# and must fail there. Then the two lines of the workflows that ask the helper
# must end a step when the helper fails. Last the real go command runs the four
# parts of a tiny module, whose tests record that they ran: a part runs each of
# its names exactly once, and the parts together run every test. That holds Go
# to what the helper and the workflows rest on, so they check nothing more.

source_root=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd) || exit 1
helper="$source_root/scripts/ci-localcell-tests.sh"
work_dir=$(mktemp -d "${TMPDIR:-/tmp}/witself-ci-localcell-tests-test.XXXXXX") || exit 1
trap 'rm -rf -- "$work_dir"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

package=github.com/witwave-ai/witself/internal/localcell
tab=$'\t'
ok_line="ok  $tab$package${tab}1.509s"

stop() {
  printf 'ci-localcell-tests regression: FAIL %s\n' "$1" >&2
  exit 1
}

mkdir -- "$work_dir/bin" "$work_dir/fixtures" || exit 1
cat >"$work_dir/bin/go" <<'GO' || exit 1
#!/usr/bin/env bash
# Stand-in for the go command: only the helper's listing is expected.
if [[ "$*" != 'test -race -covermode=atomic -list . github.com/witwave-ai/witself/internal/localcell' ]]; then
  printf 'stand-in go: unexpected arguments\n' >&2
  exit 97
fi
cat -- "$STANDIN_GO_LISTING" || exit 98
exit "$STANDIN_GO_STATUS"
GO
chmod +x "$work_dir/bin/go" || exit 1

fixture() {
  local name=$1
  shift
  printf '%s\n' "$@" >"$work_dir/fixtures/$name" || exit 1
}

# Not in any order, so that a helper that does not sort is seen. TestB1,
# TestBA, TestB_ and TestBa are in bytewise order, which a locale may change.
names=(
  TestZoo TestBa Test_under TestB_ TestAbsent Test TestBA TestB1
  FuzzSpec Example ExampleCell_second
)
fixture full "${names[@]}" BenchmarkCell Benchmark_Ünder "$ok_line"
printf '%s\n' "${names[@]}" | LC_ALL=C sort >"$work_dir/fixtures/expected-names" || exit 1
fixture expected-deal \
  '^(Example|TestAbsent|TestBa)$' \
  '^(ExampleCell_second|TestB1|TestZoo)$' \
  '^(FuzzSpec|TestBA|Test_under)$' \
  '^(Test|TestB_)$'
fixture cached TestA "ok  $tab$package$tab(cached)"
fixture twice TestA TestB TestC TestD TestB "$ok_line"
fixture three TestA TestB TestC BenchmarkA "$ok_line"
fixture no-tests "$ok_line"
fixture unclosed TestA TestB
fixture after-ok TestA "$ok_line" TestB

# Lines that are neither a name of the form, nor a benchmark, nor the package's
# own ok line: a name with another letter, text of TestMain on its own line or
# before a name, a package without tests, another package, a failure, nothing.
foreign=(
  'TestÄpfel' 'TestA/sub' 'starting the fixture' 'starting TestB' ' TestB' 'TestB ' 'BenchmarkA 1'
  "?   $tab$package${tab}[no test files]" "ok  $tab$package/trust${tab}0.1s" "ok $package" 'PASS' 'FAIL' ''
)
for ((i = 0; i < ${#foreign[@]}; i++)); do
  fixture "foreign-$i" TestA "${foreign[i]}" "$ok_line"
done

# A name of N bytes makes a pattern of N + 4.
long=$(printf '%0119992d' 0) || exit 1
fixture at-limit "Test$long" "$ok_line"
fixture over-limit "Test${long}0" "$ok_line"

# run CANDIDATE FIXTURE GO_STATUS [ARG...] runs a helper with the stand-in go
# and leaves its exit status in status and its standard error in err.
run() {
  local candidate=$1 listing=$2 go_status=$3
  shift 3
  status=0
  PATH="$work_dir/bin:$PATH" STANDIN_GO_LISTING="$work_dir/fixtures/$listing" STANDIN_GO_STATUS="$go_status" \
    bash "$candidate" "$@" >"$work_dir/out" 2>"$work_dir/err" || status=$?
  err=$(<"$work_dir/err")
}

# part CANDIDATE FIXTURE PART OF: the helper succeeds silently on standard error
# and prints one line, the pattern in out.
part() {
  run "$1" "$2" 0 "$3" "$4"
  [[ "$status" -eq 0 && -z "$err" && "$(wc -l <"$work_dir/out")" -eq 1 ]]
}

# refused CANDIDATE FIXTURE GO_STATUS TEXT [ARG...]: the helper exits 1 with
# exactly the one line TEXT on standard error and nothing on standard output.
refused() {
  local candidate=$1 listing=$2 go_status=$3 text=$4
  shift 4
  run "$candidate" "$listing" "$go_status" "$@"
  [[ "$status" -eq 1 && ! -s "$work_dir/out" && "$err" == "ci-localcell-tests: FAIL $text" ]]
}

# pattern_names FILE: the names in the patterns of a file, anchored or not.
pattern_names() {
  sed -e 's/^\^*(//' -e 's/)\$*$//' "$1" | tr '|' '\n'
}

# deal CANDIDATE OF: every part of the full listing succeeds; the sorted names
# of all of them are left in dealt and the patterns, in order, in patterns.
deal() {
  local candidate=$1 of=$2 number
  : >"$work_dir/patterns" || return 1
  for ((number = 1; number <= of; number++)); do
    part "$candidate" full "$number" "$of" || return 1
    cat -- "$work_dir/out" >>"$work_dir/patterns" || return 1
  done
  pattern_names "$work_dir/patterns" | LC_ALL=C sort >"$work_dir/dealt"
}

row_order() {
  deal "$1" 4 && cmp -s "$work_dir/patterns" "$work_dir/fixtures/expected-deal"
}

row_union() {
  local of
  for of in 1 2 3 4 5; do
    deal "$1" "$of" || return 1
    LC_ALL=C sort -u "$work_dir/dealt" | cmp -s - "$work_dir/fixtures/expected-names" || return 1
  done
}

row_disjoint() {
  local of
  for of in 1 2 3 4 5; do
    deal "$1" "$of" || return 1
    [[ -z "$(uniq -d "$work_dir/dealt")" ]] || return 1
  done
}

row_benchmark() {
  deal "$1" 4 && ! grep -q '^Benchmark' "$work_dir/dealt"
}

row_cached() {
  part "$1" cached 1 1 && [[ "$(<"$work_dir/out")" == '^(TestA)$' ]]
}

row_argument_count() {
  refused "$1" full 0 'give two arguments, PART and OF' &&
    refused "$1" full 0 'give two arguments, PART and OF' 1 &&
    refused "$1" full 0 'give two arguments, PART and OF' 1 4 4
}

# 18446744073709551617 is 1 in the shell's arithmetic.
row_argument_form() {
  local word
  for word in '' 0 01 -1 +1 1.0 1x ' 1' '1 ' one 'a[0]' 10000 18446744073709551617; do
    refused "$1" full 0 'PART and OF are plain numbers from 1 to 9999' "$word" 4 &&
      refused "$1" full 0 'PART and OF are plain numbers from 1 to 9999' 1 "$word" || return 1
  done
}

row_argument_range() {
  refused "$1" full 0 'PART is greater than OF' 5 4 &&
    refused "$1" full 0 'PART is greater than OF' 2 1
}

row_failed_list() {
  refused "$1" full 1 'go test -list failed' 1 4 &&
    refused "$1" full 2 'go test -list failed' 4 4
}

row_foreign_line() {
  local i
  for ((i = 0; i < ${#foreign[@]}; i++)); do
    refused "$1" "foreign-$i" 0 'line 2 of the listing is not a test name in A-Z, a-z, 0-9 and _' 1 1 || return 1
  done
}

row_unclosed() {
  refused "$1" unclosed 0 'the listing has no closing ok line' 1 1
}

row_after_ok() {
  refused "$1" after-ok 0 'line 3 of the listing follows its closing ok line' 1 1
}

# Each part refuses, and not only a part that holds the name.
row_twice() {
  local number
  for number in 1 2 3 4; do
    refused "$1" twice 0 'TestB is listed twice' "$number" 4 || return 1
  done
}

# Each part refuses, and not only the one that would be empty.
row_empty_part() {
  local number
  for number in 1 2 3 4; do
    refused "$1" three 0 '3 tests leave a part of 4 empty' "$number" 4 || return 1
  done
  part "$1" three 3 3 && refused "$1" no-tests 0 '0 tests leave a part of 1 empty' 1 1
}

row_limit() {
  part "$1" at-limit 1 1 && [[ "$(wc -c <"$work_dir/out")" -eq 120001 ]] &&
    refused "$1" over-limit 0 'the pattern is 120001 bytes, over the limit of 120000' 1 1
}

# Each row, the text it fails with, and the one break of the helper it is
# about: a literal line fragment of the helper and its replacement.
# shellcheck disable=SC2016
rows=(
  order 'the names are not dealt in bytewise order as anchored patterns'
  '"${names[@]}" | sort)' '"${names[@]}" | cat)'
  union 'the parts together are not the listed tests'
  '  if (( index % of == part - 1 )); then' '  if (( index % of == part - 1 && index > 0 )); then'
  disjoint 'a test is in two parts'
  '  if (( index % of == part - 1 )); then' '  if (( index % of == part - 1 || index == 0 )); then'
  benchmark 'a benchmark is in a part'
  '    continue' '    names+=("$line")'
  cached 'a listing that Go kept from an earlier run is refused'
  '$'"'\\t'"'"$package"$'"'\\t'"'*' '$'"'\\t'"'"$package"$'"'\\t'"'[0-9]*'
  argument_count 'other than two arguments are accepted'
  '(( $# == 2 )) ||' 'true ||'
  argument_form 'an argument that is no plain number is accepted'
  "readonly number_rule='^[1-9][0-9]{0,3}\$'" "readonly number_rule='^[1-9][0-9]*\$'"
  argument_range 'a part after the last is accepted'
  '(( part <= of )) ||' 'true ||'
  failed_list 'a failed go test -list is accepted or leaves output'
  "|| fail 'go test -list failed'" '|| true'
  foreign_line 'a line that is no test name is accepted'
  '    fail "line $line_number of the listing is not a test name in A-Z, a-z, 0-9 and _"' '    continue'
  unclosed 'a listing without its ok line is accepted'
  '(( closed == 1 )) ||' 'true ||'
  after_ok 'a line after the ok line is accepted'
  '(( closed == 0 )) ||' 'true ||'
  twice 'a name listed twice is accepted by a part'
  '  [[ "$name" != "$previous" ]] ||' '  [[ "$name" != "$previous" ]] || (( index % of != part - 1 )) ||'
  empty_part 'fewer tests than parts are accepted by a part'
  '(( ${#names[@]} >= of )) ||' '(( ${#names[@]} >= part )) ||'
  limit 'a pattern over the limit is accepted, or one at the limit is not'
  'readonly limit=120000' 'readonly limit=120001'
)

# broken NAME FROM TO: a scratch copy of the helper with its one FROM replaced.
original=$(<"$helper") || exit 1
broken() {
  local name=$1 from=$2 to=$3 without
  without=${original//"$from"/}
  (( ${#original} - ${#without} == ${#from} )) || stop "$name: its break does not name exactly one place in the helper"
  mutant="$work_dir/mutant-$name/scripts/ci-localcell-tests.sh"
  mkdir -p -- "${mutant%/*}" || exit 1
  # Split around the one place instead of substituting: bash 3.2 (macOS) keeps
  # the quotes of a quoted replacement, and bash 5.2 expands an unquoted "&".
  printf '%s%s%s\n' "${original%%"$from"*}" "$to" "${original#*"$from"}" >"$mutant" || exit 1
  bash -n "$mutant" 2>/dev/null || stop "$name: its broken helper is not valid bash"
}

(( ${#rows[@]} % 4 == 0 )) || stop 'row table shape'
passed=0
rejected=0
for ((i = 0; i < ${#rows[@]}; i += 4)); do
  "row_${rows[i]}" "$helper" || stop "${rows[i]}: ${rows[i + 1]}"
  passed=$((passed + 1))
done
for ((i = 0; i < ${#rows[@]}; i += 4)); do
  row=${rows[i]}
  broken "$row" "${rows[i + 2]}" "${rows[i + 3]}"
  # A row that compares the parts must fail against its broken copy at its own
  # comparison: a copy that refuses the full listing would make the row fail
  # before that comparison runs.
  # shellcheck disable=SC2016
  if declare -f "row_$row" | grep -q 'deal "\$1"' && ! deal "$mutant" 4; then
    stop "$row: its broken helper refuses the full listing, so the row cannot fail at its own comparison"
  fi
  ! "row_$row" "$mutant" || stop "$row: the row passes with the helper broken for it"
  rejected=$((rejected + 1))
done

# The two lines of the test step that ask the helper, as both workflows have
# them, in the shell GitHub runs a `shell: bash` step in. Where the helper
# fails, the step must end there.
run_step() {
  # shellcheck disable=SC2016
  printf '%s\nprintf "the tests would run with %%s\\n" "$pattern"\n' "$1" >"$work_dir/step" || exit 1
  (
    cd -- "$source_root" || exit 1
    PATH="$work_dir/bin:$PATH" STANDIN_GO_LISTING="$work_dir/fixtures/full" STANDIN_GO_STATUS="$2" \
      bash --noprofile --norc -eo pipefail "$work_dir/step"
  ) >"$work_dir/out" 2>"$work_dir/err"
}
# shellcheck disable=SC2016
matrix_part='${{ matrix.part }}'
for workflow in ci.yml release.yml; do
  asks=$(sed -n -e 's/^ *\(part=\)/\1/p' -e 's/^ *\(pattern=\)/\1/p' "$source_root/.github/workflows/$workflow") || exit 1
  [[ "$(grep -c '^part=' <<<"$asks")" -eq 1 && "$(grep -c '^pattern=' <<<"$asks")" -eq 1 ]] ||
    stop "$workflow: expected one part= line and one pattern= line"
  asks=${asks//"$matrix_part"/1}
  if ! run_step "$asks" 0 || [[ "$(<"$work_dir/out")" != 'the tests would run with ^(Example|TestAbsent|TestBa)$' ]]; then
    stop "$workflow: the step does not reach its tests with the pattern of part 1 of 4"
  fi
  if run_step "$asks" 1 || [[ -s "$work_dir/out" ]]; then
    stop "$workflow: the step goes on to its tests after the helper failed"
  fi
  # The reversal: an export of the same assignment hides the failure.
  run_step "${asks/pattern=/export pattern=}" 1 || stop "$workflow: this proof does not see a hidden failure"
done

# The real go command on a tiny module of the same module path. Its tests have
# what the real names have: one the start of another, one that differs in the
# last byte, subtests named as other tests, a skip, an example, a fuzz target,
# tests in the external test package and a test that only -race builds.
module="$work_dir/module"
mkdir -p -- "$module/scripts" "$module/internal/localcell" "$module/internal/early" || exit 1
cp -- "$helper" "$module/scripts/" || exit 1
# Go 1.21 and no toolchain line: no go command looks for another one.
printf 'module github.com/witwave-ai/witself\n\ngo 1.21\n' >"$module/go.mod" || exit 1
cat >"$module/internal/localcell/cell.go" <<'GO' || exit 1
// Package localcell stands in for the real one.
package localcell

import "os"

// Record appends one line to the file the run is recorded in.
func Record(name string) {
	file, err := os.OpenFile(os.Getenv("LOCALCELL_TESTS_RECORD"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		panic(err)
	}
	if _, err := file.WriteString(name + "\n"); err != nil {
		panic(err)
	}
	if err := file.Close(); err != nil {
		panic(err)
	}
}
GO
cat >"$module/internal/localcell/cell_test.go" <<'GO' || exit 1
package localcell

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) { os.Exit(m.Run()) }

func Test(t *testing.T)       { Record(t.Name()) }
func TestACell(t *testing.T)  { Record(t.Name()) }
func TestCell(t *testing.T)   { t.Parallel(); Record(t.Name()) }
func TestCellA(t *testing.T)  { t.Parallel(); Record(t.Name()) }
func TestCellB(t *testing.T)  { Record(t.Name()) }
func TestCell_b(t *testing.T) { Record(t.Name()); t.Skip("skipped") }

func TestCellAB(t *testing.T) {
	Record(t.Name())
	for _, name := range []string{"TestCell", "a/b", "a|b", "ä"} {
		t.Run(name, func(t *testing.T) { Record(t.Name()) })
	}
}

func FuzzCell(f *testing.F) {
	Record(f.Name())
	f.Add(1)
	f.Fuzz(func(*testing.T, int) {})
}

func ExampleRecord() {
	Record("ExampleRecord")
	fmt.Println("recorded")
	// Output: recorded
}

// Go only compiles an example without an output comment.
func ExampleRecord_compiled() { Record("ExampleRecord_compiled") }

func BenchmarkCell(*testing.B) { Record("BenchmarkCell") }
GO
cat >"$module/internal/localcell/external_test.go" <<'GO' || exit 1
package localcell_test

import (
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
)

func TestExternal(t *testing.T) { localcell.Record(t.Name()) }
GO
cat >"$module/internal/localcell/race_test.go" <<'GO' || exit 1
//go:build race

package localcell

import "testing"

func TestUnderRace(t *testing.T) { Record(t.Name()) }
GO
cat >"$module/internal/early/early_test.go" <<'GO' || exit 1
package early

import (
	"os"
	"testing"
)

func TestFirst(*testing.T)  { os.Exit(0) }
func TestSecond(*testing.T) {}
GO
printf '%s\n' ExampleRecord FuzzCell Test TestACell TestCell TestCellA TestCellAB TestCellAB/TestCell \
  TestCellAB/a/b 'TestCellAB/a|b' TestCellAB/ä TestCellB TestCell_b TestExternal TestUnderRace |
  LC_ALL=C sort >"$work_dir/fixtures/expected-real" || exit 1

# in_module COMMAND...: a command in the tiny module that reaches no network.
in_module() {
  (cd -- "$module" && GOWORK=off GOPROXY=off GOSUMDB=off GORACE=atexit_sleep_ms=0 "$@")
}

# real_parts: each of the four parts passes, having run each name of its own
# pattern exactly once and no other, and together they ran every test once.
# Otherwise reason says which of these does not hold.
real_parts() {
  local number pattern
  : >"$work_dir/real-all" || return 1
  for number in 1 2 3 4; do
    reason='a part has no pattern'
    pattern=$(in_module bash scripts/ci-localcell-tests.sh "$number" 4 2>"$work_dir/real-log") || return 1
    printf '%s\n' "$pattern" >"$work_dir/real-pattern" || return 1
    : >"$work_dir/real-record" || return 1
    reason='a part fails'
    LOCALCELL_TESTS_RECORD="$work_dir/real-record" in_module go test "$package" -run "$pattern" \
      -race -shuffle=on -timeout=5m -covermode=atomic -coverprofile="$work_dir/real-coverage.out" \
      >"$work_dir/real-log" 2>&1 || return 1
    reason='a part does not run each of its names once and no other test'
    grep -v / "$work_dir/real-record" | LC_ALL=C sort >"$work_dir/real-ran" || return 1
    pattern_names "$work_dir/real-pattern" | cmp -s - "$work_dir/real-ran" || return 1
    cat -- "$work_dir/real-record" >>"$work_dir/real-all" || return 1
  done
  reason='the four parts together do not run every test once'
  LC_ALL=C sort "$work_dir/real-all" | cmp -s - "$work_dir/fixtures/expected-real"
}

if ! real_parts; then
  cat -- "$work_dir/real-log" >&2
  stop "the tiny module with the real go command: $reason"
fi
# Reversals of that proof, each with what it must fail for: a pattern without
# anchors also runs the names that hold one of its own, and a listing without
# -race has no TestUnderRace.
# shellcheck disable=SC2016
real_breaks=(
  unanchored 'pattern="^(${pattern#|})\$"' 'pattern="(${pattern#|})"'
  'a part does not run each of its names once and no other test'
  without-race 'go test -race -covermode' 'go test -covermode'
  'the four parts together do not run every test once'
)
for ((i = 0; i < ${#real_breaks[@]}; i += 4)); do
  broken "${real_breaks[i]}" "${real_breaks[i + 1]}" "${real_breaks[i + 2]}"
  cp -- "$mutant" "$module/scripts/ci-localcell-tests.sh" || exit 1
  ! real_parts || stop "the tiny module passes with the helper broken: ${real_breaks[i]}"
  [[ "$reason" == "${real_breaks[i + 3]}" ]] || stop "the tiny module with the helper broken (${real_breaks[i]}) fails for another reason: $reason"
  rejected=$((rejected + 1))
done
if in_module go test ./internal/early -run '^(TestFirst|TestSecond)$' -race >"$work_dir/real-log" 2>&1; then
  stop 'go test passes a run that a test ended with os.Exit(0)'
fi
grep -q 'unexpected call to os.Exit(0) during test' "$work_dir/real-log" ||
  { cat -- "$work_dir/real-log" >&2; stop 'the run with an early os.Exit(0) failed for another reason'; }

printf 'ci-localcell-tests regression: PASS %s rows, %s broken helpers rejected, 4 real parts ran every test once\n' \
  "$passed" "$rejected"
