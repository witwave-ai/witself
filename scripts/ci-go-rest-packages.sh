#!/usr/bin/env bash
# Prints one side of CI's split of the non-store Go packages, one import path
# per line, for the test steps of the jobs go-rest and go-rest-localcell.
#
#   bash scripts/ci-go-rest-packages.sh rest       every non-store package but one
#   bash scripts/ci-go-rest-packages.sh localcell  that one package
#
# Both sides come from one checked `go list ./...`, with the store packages
# dropped by the rule the release workflow's go-rest applies inline
# (grep -vE '/internal/store(/|$)'). The split is by whole import path: the
# packages below internal/localcell (its trust package and any later one)
# belong to rest. rest keeps the listing's order.
#
# A listing that fails (even after printing some lines), an empty line in it,
# the split-out package absent or listed more than once, an empty side, or a
# mode other than rest or localcell fails with one line on standard error and
# nothing on standard output, so a caller that tests the printed list cannot
# pass having tested nothing. Self-test: scripts/test-ci-go-rest-packages.sh.

readonly split_package='github.com/witwave-ai/witself/internal/localcell'
readonly store_rule='/internal/store(/|$)'

fail() {
  printf 'ci-go-rest-packages: FAIL %s\n' "$1" >&2
  exit 1
}

(( $# <= 1 )) || fail 'more than one argument; give one mode, rest or localcell'
mode=${1-}
case "$mode" in
  rest | localcell) ;;
  '') fail 'no mode; give one mode, rest or localcell' ;;
  *) fail 'unknown mode; give one mode, rest or localcell' ;;
esac

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." || fail 'cannot enter the repository root'
listing=$(go list ./...) || fail 'go list ./... failed'

rest=()
count=0
while IFS= read -r package; do
  [[ -n "$package" ]] || fail 'go list ./... printed an empty line'
  if [[ "$package" =~ $store_rule ]]; then
    continue
  fi
  if [[ "$package" == "$split_package" ]]; then
    count=$((count + 1))
    continue
  fi
  rest+=("$package")
done <<<"$listing"

(( count == 1 )) || fail "$split_package is listed $count times, not once"
if [[ "$mode" == localcell ]]; then
  printf '%s\n' "$split_package"
else
  (( ${#rest[@]} > 0 )) || fail 'the rest side is empty'
  printf '%s\n' "${rest[@]}"
fi
