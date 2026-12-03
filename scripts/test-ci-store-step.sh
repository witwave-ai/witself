#!/usr/bin/env bash
# Hermetic self-test for the step `test store` of CI's go-store job
# (.github/workflows/ci.yml, ruling T118): two workers through the allocator.
# The step's run text and environment are read from the parsed workflow and
# run as the hosted runner runs them, from a scratch workspace with
# RUNNER_TEMP set, under `bash -e` (a step without a shell key) and under
# `bash --noprofile --norc -eo pipefail` (shell: bash). A stand-in `go` first
# on PATH plays the two builds, the converter's resolution, go test and go
# tool cover; the runner and the allocator it "builds" are stand-ins that
# record their calls; the real scripts/check-store-ledger.sh checks the
# ledger the stand-in go test writes. Nothing is built, no database is used.
# Every row must pass against the step; then each row runs against a copy of
# the step's text broken in the one way the row is about, and must fail
# there with the row's own reason.

source_root=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd) || exit 1
workflow="$source_root/.github/workflows/ci.yml"
checker="$source_root/scripts/check-store-ledger.sh"
work_dir=$(mktemp -d "${TMPDIR:-/tmp}/witself-ci-store-step-test.XXXXXX") || exit 1
trap 'rm -rf -- "$work_dir"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

fail() {
  printf 'ci-store-step regression: FAIL %s\n' "$1" >&2
  exit 1
}

placeholder='@RUNNER_TEMP@'
# shellcheck disable=SC2016
# The step's run text, and its environment as NAME=VALUE lines in which the
# one supported expression, ${{ runner.temp }}, is the placeholder.
ruby -ryaml -e '
  data = YAML.safe_load(File.read(ARGV[0]), aliases: false)
  steps = ((data["jobs"] || {}).dig("go-store", "steps") || []).select { |step| step["name"] == "test store" }
  abort "go-store has not exactly one step test store" unless steps.length == 1
  run = steps[0]["run"]
  abort "the step has no run text" unless run.is_a?(String) && !run.empty?
  abort "the run text holds a workflow expression" if run.include?("${{")
  File.write(ARGV[1], run)
  lines = (steps[0]["env"] || {}).map do |name, value|
    value = value.to_s
    abort "unsupported environment name" unless name.to_s.match?(/\A[A-Z_][A-Z0-9_]*\z/)
    abort "the environment holds a line break or the placeholder" if value.include?("\n") || value.include?(ARGV[3])
    abort "an environment value holds more than one expression" if value.scan("${{").length > 1
    value = value.sub("${{ runner.temp }}", ARGV[3])
    abort "an environment value holds an unsupported expression" if value.include?("${{")
    "#{name}=#{value}\n"
  end
  File.write(ARGV[2], lines.join)
' "$workflow" "$work_dir/step.sh" "$work_dir/step.env" "$placeholder" ||
  fail 'cannot read the step test store from .github/workflows/ci.yml'
step_text=$(<"$work_dir/step.sh") || exit 1
step_env=()
while IFS= read -r assignment; do
  step_env+=("$assignment")
done <"$work_dir/step.env"

standin="$work_dir/standin"
mkdir -- "$work_dir/bin" "$standin" || exit 1

cat >"$work_dir/bin/go" <<'GO' || exit 1
#!/usr/bin/env bash
# Stand-in for the go command of the step test store.
case "$1" in
  build)
    if [[ $# -ne 4 || "$2" != -o ]]; then
      printf 'stand-in go: unexpected build arguments\n' >&2
      exit 97
    fi
    case "$4" in
      ./internal/tools/storetest) name=storetest ;;
      ./internal/tools/storealloc) name=storealloc ;;
      *) printf 'stand-in go: unexpected package\n' >&2; exit 97 ;;
    esac
    printf 'build %s %s\n' "$name" "$3" >>"$STANDIN_CALLS"
    if [[ "$STANDIN_FAIL_BUILD" == "$name" ]]; then exit 1; fi
    cp -- "$STANDIN_DIR/$name" "$3" && chmod +x "$3"
    ;;
  tool)
    if [[ $# -eq 3 && "$2" == -n && "$3" == test2json ]]; then
      printf '%s\n' "$STANDIN_DIR/test2json"
    elif [[ $# -eq 3 && "$2" == cover && "$3" == -func=* ]]; then
      printf 'cover %s\n' "${3#-func=}" >>"$STANDIN_CALLS"
      [[ -f "${3#-func=}" ]]
    else
      printf 'stand-in go: unexpected tool arguments\n' >&2
      exit 97
    fi
    ;;
  test)
    printf 'test\n' >>"$STANDIN_CALLS"
    printf '%s\n' "$@" >"$STANDIN_RECORD/test.args"
    previous='' runner='' profile=''
    for argument in "$@"; do
      if [[ "$previous" == -exec ]]; then runner=$argument; fi
      case "$argument" in -coverprofile=*) profile=${argument#-coverprofile=} ;; esac
      previous=$argument
    done
    # The allocation file the runner is given, as it is while the tests run.
    allocation=$(printf '%s\n' "$runner" | sed -n 's/.* -allocation "\([^"]*\)".*/\1/p')
    if [[ -n "$allocation" && -f "$allocation" ]]; then
      cp -- "$allocation" "$STANDIN_RECORD/allocation.seen" || exit 98
    fi
    if [[ -n "$profile" ]]; then printf 'mode: atomic\n' >"$profile" || exit 98; fi
    # A ledger the real check accepts, written whatever the tests' status, so
    # that a step that checks the ledger after failing tests is seen.
    printf '%s\n' 'package github.com/witwave-ai/witself/internal/store' \
      'store-runner: listed=3 pass=2 skip=1 fail=0' \
      'listed TestA' 'listed TestB' 'listed TestC' \
      'assigned exclusive 0 TestA' 'assigned parallel 0 TestB' 'assigned parallel 1 TestC' \
      'observed exclusive 0 TestA 1 1 pass' 'observed parallel 0 TestB 1 1 pass' 'observed parallel 1 TestC 1 1 skip' \
      'store-runner-accounting: listed=3 started=3 completed=3 duplicate=0 missing=0 unexpected=0 wrong-worker=0 parallel-workers=2 exclusive-workers=1' \
      >"$WITSELF_STORE_TEST_LEDGER" || exit 98
    exit "$STANDIN_TEST_STATUS"
    ;;
  *)
    printf 'stand-in go: unexpected command\n' >&2
    exit 97
    ;;
esac
GO

cat >"$standin/storealloc" <<'ALLOC' || exit 1
#!/usr/bin/env bash
# Stand-in allocator: records each call. create refuses a directory that
# already holds a receipt or an allocation, as the allocator does, and
# otherwise writes both, the allocation naming this run; drop removes them.
case "$1" in
  create)
    if [[ $# -ne 5 || "$2" != -dir || "$4" != -workers ]]; then
      printf 'store-allocation: FAIL invalid arguments\n' >&2
      exit 1
    fi
    state=new
    if [[ ! -d "$3" ]]; then
      state=missing
    elif [[ -e "$3/receipt" || -e "$3/allocation" ]]; then
      state=in-use
    fi
    printf 'create %s %s %s\n' "$3" "$5" "$state" >>"$STANDIN_CALLS"
    if [[ "$state" != new ]]; then
      printf 'store-allocation: FAIL allocation directory already in use\n' >&2
      exit 1
    fi
    if [[ "$STANDIN_CREATE_STATUS" != 0 ]]; then
      printf 'store-allocation: FAIL cannot connect to catalog\n' >&2
      exit "$STANDIN_CREATE_STATUS"
    fi
    printf 'store-allocation-receipt v1\nslot 1 %s created\n' "$STANDIN_RUN" >"$3/receipt" || exit 1
    printf 'store-runner-allocation v1\nslot 1 %s\n' "$STANDIN_RUN" >"$3/allocation" || exit 1
    ;;
  drop)
    if [[ $# -ne 3 || "$2" != -dir ]]; then
      printf 'store-allocation: FAIL invalid arguments\n' >&2
      exit 1
    fi
    printf 'drop %s\n' "$3" >>"$STANDIN_CALLS"
    if [[ "$STANDIN_DROP_STATUS" != 0 ]]; then
      printf 'store-allocation: FAIL cannot drop database\n' >&2
      exit "$STANDIN_DROP_STATUS"
    fi
    rm -f -- "$3/receipt" "$3/allocation"
    ;;
  *)
    printf 'store-allocation: FAIL invalid arguments\n' >&2
    exit 1
    ;;
esac
ALLOC

cat >"$standin/storetest" <<'RUNNER' || exit 1
#!/usr/bin/env bash
# Stand-in runner: the stand-in go test records its arguments instead.
exit 99
RUNNER

cat >"$standin/test2json" <<'CONVERTER' || exit 1
#!/usr/bin/env bash
exit 99
CONVERTER

cat >"$standin/check-store-ledger.sh" <<'LEDGER' || exit 1
#!/usr/bin/env bash
# Stand-in for scripts/check-store-ledger.sh in the workspace: records the
# call, then runs the real check.
printf 'ledger %s\n' "$1" >>"$STANDIN_CALLS"
exec bash "$STANDIN_CHECKER" "$@"
LEDGER
chmod +x "$work_dir/bin/go" "$standin/storealloc" "$standin/storetest" "$standin/test2json" || exit 1

# What a row asks of the stand-ins.
test_status=0 create_status=0 drop_status=0 fail_build='' stale=''
runs=0

# run_step SCRIPT SHELL runs the step's text from file SCRIPT as the runner
# does, under SHELL (e: bash -e; pipefail: bash --noprofile --norc -eo
# pipefail). It leaves the exit status in status, standard error in err, the
# calls in calls, the run's RUNNER_TEMP in temp, its record directory in
# record and its name in run.
run_step() {
  local script=$1 shell=$2 assignment name before after
  runs=$((runs + 1))
  run="run-$runs"
  local run_dir="$work_dir/$run"
  temp="$run_dir/temp"
  record="$run_dir/record"
  mkdir -p -- "$temp" "$record" "$run_dir/workspace/scripts" || exit 1
  cp -- "$standin/check-store-ledger.sh" "$run_dir/workspace/scripts/check-store-ledger.sh" || exit 1
  : >"$run_dir/calls" || exit 1
  if [[ -n "$stale" ]]; then
    # What an earlier attempt of the job would have left.
    for name in store-allocation store-allocation.Earl1r; do
      mkdir -- "$temp/$name" || exit 1
      printf 'stale %s\n' "$name" >"$temp/$name/receipt" || exit 1
      printf 'stale %s\n' "$name" >"$temp/$name/allocation" || exit 1
    done
  fi
  status=0
  (
    for assignment in "${step_env[@]}"; do
      if [[ "$assignment" == *"$placeholder"* ]]; then
        before=${assignment%%"$placeholder"*}
        after=${assignment#*"$placeholder"}
        assignment="$before$temp$after"
      fi
      export "${assignment?}"
    done
    export PATH="$work_dir/bin:$PATH" RUNNER_TEMP="$temp" STANDIN_DIR="$standin" \
      STANDIN_CALLS="$run_dir/calls" STANDIN_RECORD="$record" STANDIN_RUN="$run" \
      STANDIN_CHECKER="$checker" STANDIN_TEST_STATUS="$test_status" \
      STANDIN_CREATE_STATUS="$create_status" STANDIN_DROP_STATUS="$drop_status" \
      STANDIN_FAIL_BUILD="$fail_build"
    cd -- "$run_dir/workspace" || exit 1
    if [[ "$shell" == e ]]; then exec bash -e "$script"; fi
    exec bash --noprofile --norc -eo pipefail "$script"
  ) >"$run_dir/out" 2>"$run_dir/err" || status=$?
  err=$(<"$run_dir/err")
  calls=$(<"$run_dir/calls")
}

# Helpers over the last run.
kinds() { printf '%s\n' "$calls" | awk '{ printf "%s%s", (NR > 1 ? " " : ""), $1 }'; }
called() { printf '%s\n' "$calls" | awk -v kind="$1" '$1 == kind { found = 1 } END { exit !found }'; }
created_dir() { printf '%s\n' "$calls" | sed -n 's/^create \(.*\) [^ ]* [^ ]*$/\1/p'; }
created_count() { printf '%s\n' "$calls" | sed -n 's/^create .* \([^ ]*\) [^ ]*$/\1/p'; }
created_state() { printf '%s\n' "$calls" | sed -n 's/^create .* [^ ]* \([^ ]*\)$/\1/p'; }
dropped_dir() { printf '%s\n' "$calls" | sed -n 's/^drop //p'; }
has_line() { printf '%s\n' "$err" | grep -qxF -- "$1"; }

# Every row runs the step under each shell in shells and leaves the reason
# it fails with in reason.
shells='e pipefail'
both_shells() {
  local script=$1 check=$2 shell
  for shell in $shells; do
    run_step "$script" "$shell"
    if ! "$check"; then
      reason_shell=$shell
      return 1
    fi
  done
}

check_pass() {
  local dir runner prefix rest expected
  [[ "$status" -eq 0 ]] || { reason='the step failed with everything passing'; return 1; }
  [[ "$(kinds)" == 'build build create test drop ledger cover' ]] ||
    { reason='the calls are not the two builds, create, go test, drop, the ledger check and the coverage summary in that order'; return 1; }
  [[ "$(created_count)" == 2 ]] || { reason='create is not given the count 2'; return 1; }
  dir=$(created_dir)
  expected=$(printf '%s\n' test ./internal/store/... -race -shuffle=on -timeout=60m -covermode=atomic \
    "-coverprofile=$temp/go-coverage-store.out" -exec)
  [[ "$(sed -n '1,8p' "$record/test.args")" == "$expected" ]] ||
    { reason='go test is not given the store packages, the four flags and the profile'; return 1; }
  runner=$(sed -n '9,$p' "$record/test.args")
  prefix="\"$temp/storetest\" -converter \"$standin/test2json\" "
  [[ "$runner" == "$prefix"* ]] ||
    { reason='the runner is not the built runner with the resolved converter'; return 1; }
  rest=" ${runner:${#prefix}} "
  [[ "$rest" == *' -workers 2 '* && "${rest#* -workers }" != *' -workers '* ]] ||
    { reason='the runner is not given -workers 2'; return 1; }
  [[ "$rest" == *" -allocation \"$dir/allocation\" "* && -f "$record/allocation.seen" &&
    "$(<"$record/allocation.seen")" == "$(printf 'store-runner-allocation v1\nslot 1 %s' "$run")" ]] ||
    { reason='the runner is not given the allocation file create wrote for this run'; return 1; }
  [[ "$(dropped_dir)" == "$dir" && ! -e "$dir/receipt" && ! -e "$dir/allocation" ]] ||
    { reason='drop does not remove what create wrote in its directory'; return 1; }
  [[ "$runner" == "${prefix}-workers 2 -allocation \"$dir/allocation\"" ]] ||
    { reason='the runner is given other arguments'; return 1; }
}
row_pass() {
  test_status=0 create_status=0 drop_status=0 fail_build='' stale=''
  both_shells "$1" check_pass
}

check_create_fails() {
  ! called test || { reason='go test ran after a failed create'; return 1; }
  [[ "$status" -ne 0 ]] || { reason='the step passed after a failed create'; return 1; }
}
row_create_fails() {
  test_status=0 create_status=1 drop_status=0 fail_build='' stale=''
  both_shells "$1" check_create_fails
}

check_tests_fail() {
  [[ -n "$(created_dir)" && "$(dropped_dir)" == "$(created_dir)" ]] || { reason='drop was not called after failing tests'; return 1; }
  if called ledger || called cover; then
    reason='the ledger check or the coverage summary ran after failing tests'
    return 1
  fi
  [[ "$status" -eq "$test_status" ]] || { reason='the step did not end with the status of the failed tests'; return 1; }
}
row_tests_fail_1() {
  test_status=1 create_status=0 drop_status=0 fail_build='' stale=''
  both_shells "$1" check_tests_fail
}
row_tests_fail_2() {
  test_status=2 create_status=0 drop_status=0 fail_build='' stale=''
  both_shells "$1" check_tests_fail
}

check_drop_fails() {
  has_line 'store-allocation: FAIL drop failed' || { reason='a failed drop does not print its line'; return 1; }
  [[ "$status" -ne 0 ]] || { reason='the step passed after a failed drop'; return 1; }
  if called ledger || called cover; then
    reason='the ledger check or the coverage summary ran after a failed drop'
    return 1
  fi
}
row_drop_fails() {
  test_status=0 create_status=0 drop_status=1 fail_build='' stale=''
  both_shells "$1" check_drop_fails
}

check_both_fail() {
  [[ -n "$(created_dir)" && "$(dropped_dir)" == "$(created_dir)" ]] || { reason='drop was not called after failing tests'; return 1; }
  has_line 'store-allocation: FAIL drop failed' || { reason='a failed drop does not print its line'; return 1; }
  [[ "$status" -eq 2 ]] || { reason='the step did not end with the status of the failed tests when drop failed too'; return 1; }
}
row_both_fail() {
  test_status=2 create_status=0 drop_status=1 fail_build='' stale=''
  both_shells "$1" check_both_fail
}

check_runner_build_fails() {
  ! called create || { reason='create ran after a failed runner build'; return 1; }
  has_line 'store-runner: FAIL build failed' || { reason='a failed runner build does not print its line'; return 1; }
  [[ "$status" -ne 0 ]] || { reason='the step passed after a failed runner build'; return 1; }
}
row_runner_build_fails() {
  test_status=0 create_status=0 drop_status=0 fail_build=storetest stale=''
  both_shells "$1" check_runner_build_fails
}

check_allocator_build_fails() {
  ! called create || { reason='create ran after a failed allocator build'; return 1; }
  has_line 'store-allocation: FAIL build failed' || { reason='a failed allocator build does not print its line'; return 1; }
  [[ "$status" -ne 0 ]] || { reason='the step passed after a failed allocator build'; return 1; }
}
row_allocator_build_fails() {
  test_status=0 create_status=0 drop_status=0 fail_build=storealloc stale=''
  both_shells "$1" check_allocator_build_fails
}

check_stale() {
  local name
  [[ "$(created_state)" == new ]] || { reason='create was given a directory that already held an allocation'; return 1; }
  [[ "$status" -eq 0 ]] || { reason='the step failed beside an earlier attempt'"'"'s allocation directory'; return 1; }
  [[ -f "$record/allocation.seen" && "$(<"$record/allocation.seen")" == "$(printf 'store-runner-allocation v1\nslot 1 %s' "$run")" ]] ||
    { reason='the runner did not read this run'"'"'s allocation'; return 1; }
  for name in store-allocation store-allocation.Earl1r; do
    [[ "$(<"$temp/$name/receipt")" == "stale $name" && "$(<"$temp/$name/allocation")" == "stale $name" ]] ||
      { reason='the step changed an earlier attempt'"'"'s allocation directory'; return 1; }
  done
}
row_stale() {
  test_status=0 create_status=0 drop_status=0 fail_build='' stale=1
  both_shells "$1" check_stale
}

# Each row, the reason it must fail with against its broken step, and the
# one break of the step it is about: a literal fragment of the step's text
# and its replacement.
# shellcheck disable=SC2016
rows=(
  pass 'the calls are not the two builds, create, go test, drop, the ledger check and the coverage summary in that order'
  'if ! "$RUNNER_TEMP/storealloc" drop' 'bash scripts/check-store-ledger.sh "$WITSELF_STORE_TEST_LEDGER"; if ! "$RUNNER_TEMP/storealloc" drop'
  pass 'create is not given the count 2'
  '-workers 2 || exit $?' '-workers 3 || exit $?'
  pass 'go test is not given the store packages, the four flags and the profile'
  "-race \\" "\\"
  pass 'the runner is not given -workers 2'
  '-workers 2 -allocation' '-workers 1 -allocation'
  pass 'the runner is not given the allocation file create wrote for this run'
  '-allocation \"$allocation_dir/allocation\"' '-allocation \"$RUNNER_TEMP/allocation\"'
  pass 'drop does not remove what create wrote in its directory'
  'drop -dir "$allocation_dir"' 'drop -dir "$RUNNER_TEMP"'
  create_fails 'go test ran after a failed create'
  '-workers 2 || exit $?' '-workers 2 || true'
  tests_fail_1 'drop was not called after failing tests'
  '|| test_status=$?' '|| exit $?'
  tests_fail_1 'the ledger check or the coverage summary ran after failing tests'
  'if [[ $test_status -ne 0 ]]; then exit "$test_status"; fi' ':'
  tests_fail_2 'the step did not end with the status of the failed tests'
  'then exit "$test_status"; fi' 'then exit 1; fi'
  drop_fails 'a failed drop does not print its line'
  "echo 'store-allocation: FAIL drop failed' >&2" ':'
  drop_fails 'the step passed after a failed drop'
  'then test_status=1; fi' 'then :; fi'
  both_fail 'the step did not end with the status of the failed tests when drop failed too'
  'if [[ $test_status -eq 0 ]]; then test_status=1; fi' 'test_status=1'
  runner_build_fails 'create ran after a failed runner build'
  './internal/tools/storetest >/dev/null 2>&1; then' './internal/tools/storetest >/dev/null 2>&1 && false; then'
  allocator_build_fails 'a failed allocator build does not print its line'
  './internal/tools/storealloc >/dev/null 2>&1; then' './internal/tools/storealloc >/dev/null 2>&1 && false; then'
  stale 'create was given a directory that already held an allocation'
  'allocation_dir="$(mktemp -d "$RUNNER_TEMP/store-allocation.XXXXXX")" || exit $?' 'allocation_dir="$RUNNER_TEMP/store-allocation"'
)

(( ${#rows[@]} % 4 == 0 )) || fail 'row table shape'
passed=0
rejected=0
for ((i = 0; i < ${#rows[@]}; i += 4)); do
  row=${rows[i]}
  reason='' reason_shell=''
  if ! "row_$row" "$work_dir/step.sh"; then
    fail "$row: $reason (bash $reason_shell, exit $status)"
  fi
  passed=$((passed + 1))
done
for ((i = 0; i < ${#rows[@]}; i += 4)); do
  row=${rows[i]} text=${rows[i + 1]} from=${rows[i + 2]} to=${rows[i + 3]}
  without=${step_text//"$from"/}
  if (( ${#step_text} - ${#without} != ${#from} )); then
    fail "$row: its break does not name exactly one place in the step"
  fi
  mutant="$work_dir/mutant-$((i / 4)).sh"
  # Split around the one place instead of substituting: bash 3.2 (macOS) keeps
  # the quotes of a quoted replacement, and bash 5.2 expands an unquoted "&".
  printf '%s%s%s\n' "${step_text%%"$from"*}" "$to" "${step_text#*"$from"}" >"$mutant" || exit 1
  bash -n "$mutant" 2>/dev/null || fail "$row: its broken step is not valid bash"
  # The broken step must fail the row under each shell on its own.
  for shells in e pipefail; do
    reason='' reason_shell=''
    if "row_$row" "$mutant"; then
      fail "$row: the row passes with the step broken for it under bash $shells ($text)"
    fi
    if [[ "$reason" != "$text" ]]; then
      fail "$row: the row fails with the step broken for it under bash $shells, but not at its own assertion: $reason"
    fi
  done
  shells='e pipefail'
  printf 'ci-store-step: broken for %s, rejected under bash -e and under pipefail: %s\n' "$row" "$reason"
  rejected=$((rejected + 1))
done
printf 'ci-store-step regression: PASS %s rows, %s broken steps rejected at their own assertion\n' "$passed" "$rejected"
