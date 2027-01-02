#!/usr/bin/env bash
# Prints one part of the top-level tests of the package internal/localcell as
# one anchored -run pattern, ^(TestA|TestB)$, for the test step of the matrix job
# go-rest-localcell in ci.yml and release.yml and for the race line of make check.
#
#   bash scripts/ci-localcell-tests.sh PART OF    with 1 <= PART <= OF
#
# The names come from `go test -list` of the package, built with the flags of
# the test step that change the build, so the step reuses the compiled package
# and runs what was listed. They are sorted bytewise and dealt by index modulo
# OF: together the parts are the whole list, and no test is in two of them.
#
# Go runs every test that an exact anchored pattern names, and fails a run in
# which a test calls os.Exit(0) before the others ran, so a green part has run
# each of its names; the self-test holds Go to that. But Go passes a pattern
# that names no test, having run nothing. So every doubt about the list fails
# here, with one line on standard error and nothing on standard output: a wrong
# argument, a listing that fails (even after printing names), a line in it that
# is no name, no closing ok line, a name listed twice, fewer tests than parts,
# or a pattern over the size limit. Go's own build errors come before that line.
# Self-test: scripts/test-ci-localcell-tests.sh.

# Bytewise order, byte counts, and ranges such as A-Z that hold only ASCII.
export LC_ALL=C

readonly package='github.com/witwave-ai/witself/internal/localcell'
readonly number_rule='^[1-9][0-9]{0,3}$'
readonly name_rule='^(Test|Example|Fuzz)[A-Za-z0-9_]*$'
# -run never runs a benchmark, so its name need only be one word.
readonly benchmark_rule='^Benchmark[^[:space:]]*$'
# Linux takes at most 131072 bytes in one argument.
readonly limit=120000

fail() {
  printf 'ci-localcell-tests: FAIL %s\n' "$1" >&2
  exit 1
}

(( $# == 2 )) || fail 'give two arguments, PART and OF'
part=$1 of=$2
[[ "$part" =~ $number_rule && "$of" =~ $number_rule ]] || fail 'PART and OF are plain numbers from 1 to 9999'
(( part <= of )) || fail 'PART is greater than OF'

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." || fail 'cannot enter the repository root'
listing=$(go test -race -covermode=atomic -list . "$package") || fail 'go test -list failed'

names=()
line_number=0
closed=0
while IFS= read -r line; do
  line_number=$((line_number + 1))
  (( closed == 0 )) || fail "line $line_number of the listing follows its closing ok line"
  if [[ "$line" =~ $name_rule ]]; then
    names+=("$line")
  elif [[ "$line" =~ $benchmark_rule ]]; then
    continue
  elif [[ "$line" == "ok  "$'\t'"$package"$'\t'* ]]; then
    closed=1
  else
    fail "line $line_number of the listing is not a test name in A-Z, a-z, 0-9 and _"
  fi
done <<<"$listing"
(( closed == 1 )) || fail 'the listing has no closing ok line'
(( ${#names[@]} >= of )) || fail "${#names[@]} tests leave a part of $of empty"

sorted=$(printf '%s\n' "${names[@]}" | sort) || fail 'sort failed'
pattern=''
previous=''
index=0
while IFS= read -r name; do
  [[ "$name" != "$previous" ]] || fail "$name is listed twice"
  previous=$name
  if (( index % of == part - 1 )); then
    pattern+="|$name"
  fi
  index=$((index + 1))
done <<<"$sorted"
pattern="^(${pattern#|})\$"
(( ${#pattern} <= limit )) || fail "the pattern is ${#pattern} bytes, over the limit of $limit"
printf '%s\n' "$pattern"
