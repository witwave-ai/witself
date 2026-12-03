#!/usr/bin/env bash
# Hermetic self-test for scripts/ci-go-rest-packages.sh, the helper that lists
# the two sides of CI's non-store Go package split (go-rest and
# go-rest-localcell). A stand-in `go` first on PATH prints a fixture listing,
# and can fail after printing it; the real go command never runs. Every row
# must pass against the helper; then each row runs against a scratch copy of
# the helper broken in the one way the row is about, and must fail there.

source_root=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd) || exit 1
helper="$source_root/scripts/ci-go-rest-packages.sh"
work_dir=$(mktemp -d "${TMPDIR:-/tmp}/witself-ci-go-rest-packages-test.XXXXXX") || exit 1
trap 'rm -rf -- "$work_dir"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

module=github.com/witwave-ai/witself
split="$module/internal/localcell"
store="$module/internal/store"
below_store="$module/internal/store/storetest"

mkdir -- "$work_dir/bin" "$work_dir/fixtures" || exit 1
cat >"$work_dir/bin/go" <<'GO' || exit 1
#!/usr/bin/env bash
# Stand-in for the go command: only `go list ./...` is expected.
if [[ $# -ne 2 || "$1" != list || "$2" != ./... ]]; then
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

# Not in import-path order, so that a helper that sorts is seen. The decoys
# storefront, tools/storetest and localcellx match neither rule; trust and
# later sit below the split-out package and belong to rest.
full=(
  "$module/internal/tools/storetest"
  "$module/cmd/witself"
  "$store"
  "$split"
  "$module/internal/localcell/trust"
  "$below_store"
  "$module/internal/storefront"
  "$module/internal/localcellx"
  "$module/internal/localcell/later"
  "$module/internal/export"
)
fixture full "${full[@]}"
fixture expected-rest \
  "$module/internal/tools/storetest" \
  "$module/cmd/witself" \
  "$module/internal/localcell/trust" \
  "$module/internal/storefront" \
  "$module/internal/localcellx" \
  "$module/internal/localcell/later" \
  "$module/internal/export"
fixture expected-localcell "$split"
grep -vxF -e "$store" -e "$below_store" "$work_dir/fixtures/full" | LC_ALL=C sort >"$work_dir/fixtures/expected-union" || exit 1
fixture absent "$module/cmd/witself" "$store" "$module/internal/localcell/trust" "$module/internal/export"
fixture twice "${full[@]}" "$split"
fixture localcell-and-store "$store" "$split" "$below_store"
fixture blank-line "$module/cmd/witself" "$split" '' "$module/internal/export"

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

# side CANDIDATE FIXTURE MODE OUTPUT: the helper succeeds silently on standard
# error and its standard output is copied to OUTPUT.
side() {
  run "$1" "$2" 0 "$3"
  [[ "$status" -eq 0 && -z "$err" ]] || return 1
  cp -- "$work_dir/out" "$4"
}

# refused CANDIDATE FIXTURE GO_STATUS TEXT [ARG...]: the helper exits 1 with
# exactly the one line TEXT on standard error and nothing on standard output.
refused() {
  local candidate=$1 listing=$2 go_status=$3 text=$4
  shift 4
  run "$candidate" "$listing" "$go_status" "$@"
  [[ "$status" -eq 1 && ! -s "$work_dir/out" && "$err" == "ci-go-rest-packages: FAIL $text" ]]
}

# both_sides CANDIDATE: both modes succeed on the full listing.
both_sides() {
  side "$1" full rest "$work_dir/rest" && side "$1" full localcell "$work_dir/localcell"
}

row_disjoint() {
  both_sides "$1" || return 1
  [[ -z "$(LC_ALL=C comm -12 <(LC_ALL=C sort "$work_dir/rest") <(LC_ALL=C sort "$work_dir/localcell"))" ]]
}

row_union() {
  both_sides "$1" || return 1
  LC_ALL=C sort "$work_dir/rest" "$work_dir/localcell" >"$work_dir/union" || return 1
  cmp -s "$work_dir/union" "$work_dir/fixtures/expected-union"
}

row_order() {
  both_sides "$1" || return 1
  cmp -s "$work_dir/rest" "$work_dir/fixtures/expected-rest" &&
    cmp -s "$work_dir/localcell" "$work_dir/fixtures/expected-localcell"
}

row_store() {
  both_sides "$1" || return 1
  ! grep -qxF -- "$store" "$work_dir/rest" "$work_dir/localcell"
}

row_below_store() {
  both_sides "$1" || return 1
  ! grep -qxF -- "$below_store" "$work_dir/rest" "$work_dir/localcell"
}

row_store_decoys() {
  both_sides "$1" || return 1
  grep -qxF -- "$module/internal/storefront" "$work_dir/rest" &&
    grep -qxF -- "$module/internal/tools/storetest" "$work_dir/rest"
}

row_trust() {
  both_sides "$1" || return 1
  grep -qxF -- "$module/internal/localcell/trust" "$work_dir/rest" &&
    grep -qxF -- "$module/internal/localcell/later" "$work_dir/rest" &&
    grep -qxF -- "$module/internal/localcellx" "$work_dir/rest" &&
    cmp -s "$work_dir/localcell" "$work_dir/fixtures/expected-localcell"
}

row_absent() {
  refused "$1" absent 0 "$split is listed 0 times, not once" rest &&
    refused "$1" absent 0 "$split is listed 0 times, not once" localcell
}

row_twice() {
  refused "$1" twice 0 "$split is listed 2 times, not once" rest &&
    refused "$1" twice 0 "$split is listed 2 times, not once" localcell
}

row_empty_rest() {
  refused "$1" localcell-and-store 0 'the rest side is empty' rest || return 1
  side "$1" localcell-and-store localcell "$work_dir/localcell" &&
    cmp -s "$work_dir/localcell" "$work_dir/fixtures/expected-localcell"
}

row_failed_list() {
  refused "$1" full 1 'go list ./... failed' rest &&
    refused "$1" full 1 'go list ./... failed' localcell
}

row_unknown_mode() {
  refused "$1" full 0 'unknown mode; give one mode, rest or localcell' both &&
    refused "$1" full 0 'unknown mode; give one mode, rest or localcell' REST
}

row_no_mode() {
  refused "$1" full 0 'no mode; give one mode, rest or localcell' &&
    refused "$1" full 0 'no mode; give one mode, rest or localcell' ''
}

row_extra_argument() {
  refused "$1" full 0 'more than one argument; give one mode, rest or localcell' rest localcell
}

row_blank_line() {
  refused "$1" blank-line 0 'go list ./... printed an empty line' rest &&
    refused "$1" blank-line 0 'go list ./... printed an empty line' localcell
}

# Each row, the text it fails with, and the one break of the helper it is
# about: a literal line fragment of the helper and its replacement.
# shellcheck disable=SC2016
rows=(
  disjoint 'the two sides share a package'
  '    count=$((count + 1))' '    count=$((count + 1)); rest+=("$package")'
  union 'the two sides together are not the listing without the store packages'
  "  printf '%s\n' \"\${rest[@]}\"" "  printf '%s\n' \"\${rest[@]:1}\""
  order 'rest is not in the listing'"'"'s order or localcell is not the one package'
  "  printf '%s\n' \"\${rest[@]}\"" "  printf '%s\n' \"\${rest[@]}\" | LC_ALL=C sort"
  store 'a store package is on a side'
  '  if [[ "$package" =~ $store_rule ]]; then' '  if false; then'
  below_store 'a package below the store is on a side'
  "readonly store_rule='/internal/store(/|\$)'" "readonly store_rule='/internal/store\$'"
  store_decoys 'a package that only resembles the store is dropped'
  "readonly store_rule='/internal/store(/|\$)'" "readonly store_rule='/internal/store'"
  trust 'internal/localcell/trust or another package below or beside the split-out one is not in rest'
  '  rest+=("$package")' '  [[ "$package" == "$split_package"* ]] || rest+=("$package")'
  absent 'a listing without the split-out package is accepted'
  '(( count == 1 )) ||' '(( count <= 1 )) ||'
  twice 'a listing with the split-out package twice is accepted'
  '(( count == 1 )) ||' '(( count >= 1 )) ||'
  empty_rest 'an empty rest side is accepted, or localcell fails beside it'
  "  (( \${#rest[@]} > 0 )) ||" '  true ||'
  failed_list 'a failed go list is accepted or leaves output'
  "listing=\$(go list ./...) || fail 'go list ./... failed'" "listing=\$(go list ./...) || true"
  unknown_mode 'an unknown mode is accepted'
  "  *) fail 'unknown mode; give one mode, rest or localcell' ;;" '  *) ;;'
  no_mode 'no mode is accepted'
  "  '') fail 'no mode; give one mode, rest or localcell' ;;" "  '') mode=rest ;;"
  extra_argument 'a second argument is accepted'
  '(( $# <= 1 )) ||' 'true ||'
  blank_line 'an empty line in the listing is accepted'
  "  [[ -n \"\$package\" ]] || fail 'go list ./... printed an empty line'" "  [[ -n \"\$package\" ]] || continue"
)

(( ${#rows[@]} % 4 == 0 )) || { printf 'ci-go-rest-packages regression: FAIL row table shape\n' >&2; exit 1; }
original=$(<"$helper") || exit 1
passed=0
rejected=0
for ((i = 0; i < ${#rows[@]}; i += 4)); do
  row=${rows[i]} text=${rows[i + 1]}
  if ! "row_$row" "$helper"; then
    printf 'ci-go-rest-packages regression: FAIL %s: %s\n' "$row" "$text" >&2
    exit 1
  fi
  passed=$((passed + 1))
done
for ((i = 0; i < ${#rows[@]}; i += 4)); do
  row=${rows[i]} from=${rows[i + 2]} to=${rows[i + 3]}
  without=${original//"$from"/}
  if (( ${#original} - ${#without} != ${#from} )); then
    printf 'ci-go-rest-packages regression: FAIL %s: its break does not name exactly one place in the helper\n' "$row" >&2
    exit 1
  fi
  mutant="$work_dir/mutant-$row/scripts/ci-go-rest-packages.sh"
  mkdir -p -- "${mutant%/*}" || exit 1
  # Split around the one place instead of substituting: bash 3.2 (macOS) keeps
  # the quotes of a quoted replacement, and bash 5.2 expands an unquoted "&".
  printf '%s%s%s\n' "${original%%"$from"*}" "$to" "${original#*"$from"}" >"$mutant" || exit 1
  if ! bash -n "$mutant" 2>/dev/null; then
    printf 'ci-go-rest-packages regression: FAIL %s: its broken helper is not valid bash\n' "$row" >&2
    exit 1
  fi
  # A row that compares the two sides must fail against its broken copy at its
  # own comparison: a copy that refuses the full listing would make the row
  # fail before that comparison runs.
  # shellcheck disable=SC2016
  if declare -f "row_$row" | grep -q 'both_sides "\$1"' && ! both_sides "$mutant"; then
    printf 'ci-go-rest-packages regression: FAIL %s: its broken helper refuses the full listing, so the row cannot fail at its own comparison\n' "$row" >&2
    exit 1
  fi
  if "row_$row" "$mutant"; then
    printf 'ci-go-rest-packages regression: FAIL %s: the row passes with the helper broken for it\n' "$row" >&2
    exit 1
  fi
  rejected=$((rejected + 1))
done
printf 'ci-go-rest-packages regression: PASS %s rows, %s broken helpers rejected\n' "$passed" "$rejected"
