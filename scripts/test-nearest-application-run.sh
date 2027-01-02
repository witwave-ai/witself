#!/usr/bin/env bash
# Hermetic tests of scripts/nearest-application-run.sh. Each case runs the real script, and the
# real change classifier, in a small repository whose main has one application commit below fifty
# commits that change only the WitSelf app, the brochure or the research documents. GitHub is a
# stand-in that answers from a table of runs and records how it was called.
#
# The commit ids c1 to c51 are assigned by name in commit_change, and sha in a loop over them.
# shellcheck disable=SC2154
set -euo pipefail
export LC_ALL=C

source_root=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
work_dir=$(mktemp -d "${TMPDIR:-/tmp}/witself-nearest-run-test.XXXXXX")
work_dir=$(CDPATH='' cd -- "$work_dir" && pwd -P)
cleanup() { rm -rf -- "$work_dir"; }
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

fail() {
  printf 'nearest-application-run regression: FAIL: %s\n' "$1" >&2
  exit 1
}

for tool in git jq node; do
  command -v "$tool" > /dev/null 2>&1 || fail "$tool is missing"
done

export GIT_AUTHOR_NAME='Run Fixture' GIT_AUTHOR_EMAIL='run@example.invalid'
export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null

# The repository: the script, the classifier it asks, and a main of 52 commits.
repo=$work_dir/repo
mkdir -p "$repo/scripts" "$repo/internal/store" "$repo/apps/apple/WitSelf" "$repo/web/product" "$repo/docs/research/local-cell"
cp "$source_root/scripts/nearest-application-run.sh" "$source_root/scripts/ci-product-scope.mjs" \
  "$source_root/scripts/docs-scope.mjs" "$source_root/scripts/local-roll-scope.mjs" "$repo/scripts/"
printf 'package store\n' > "$repo/internal/store/store.go"
printf 'export const content = 0;\n' > "$repo/web/product/content.mjs"
printf '# Documents\n' > "$repo/docs/README.md"
git -C "$repo" init -q -b main
git -C "$repo" add .
git -C "$repo" commit -q -m root
root=$(git -C "$repo" rev-parse HEAD)

# commit_change NAME PATH: one commit that changes exactly PATH; its id is in the variable NAME.
commit_change() {
  printf '%s\n' "$1" >> "$repo/$2"
  git -C "$repo" add -- "$2"
  git -C "$repo" commit -q -m "$1"
  eval "$1=\$(git -C \"\$repo\" rev-parse HEAD)"
}
commit_change c1 internal/store/store.go
commit_change c2 apps/apple/WitSelf/Now.swift
commit_change c3 web/product/content.mjs
commit_change c4 docs/research/local-cell/note.md
number=5
while [ "$number" -le 51 ]; do
  commit_change "c$number" apps/apple/WitSelf/Now.swift
  number=$((number + 1))
done
[ "$(git -C "$repo" rev-list --count HEAD)" = 52 ] || fail 'the fixture does not have 52 commits'
before=$(git -C "$repo" rev-parse HEAD)

# The table of runs: one successful ci push run on main for every commit, run 100+N for cN. Only
# the run of the application commit ran go-rest; the lanes skipped it, and so did the first
# commit's run.
base=$work_dir/base
mkdir "$base"
printf '%s 100 push main completed success\n' "$root" > "$base/runs"
number=1
while [ "$number" -le 51 ]; do
  eval "sha=\$c$number"
  printf '%s %s push main completed success\n' "$sha" "$((100 + number))" >> "$base/runs"
  printf '{"jobs":[{"name":"changes","conclusion":"success"},{"name":"go-rest","conclusion":"skipped"},{"name":"go","conclusion":"success"}]}\n' \
    > "$base/jobs-$((100 + number))"
  number=$((number + 1))
done
ran='{"jobs":[{"name":"changes","conclusion":"success"},{"name":"go-rest","conclusion":"success"},{"name":"go-rest-localcell (1)","conclusion":"success"},{"name":"go-rest-localcell (2)","conclusion":"success"},{"name":"go","conclusion":"success"}]}'
cp "$base/jobs-102" "$base/jobs-100"
printf '%s\n' "$ran" > "$base/jobs-101"

bin=$work_dir/bin
mkdir "$bin"
cat > "$bin/gh" << 'FAKE_GH'
#!/usr/bin/env bash
set -euo pipefail
line=gh
for argument in "$@"; do line="$line <$argument>"; done
printf '%s\n' "$line" >> "$FAKE_GH_DATA/calls"
case "${1:-} ${2:-}" in
  'run list')
    [ "${FAKE_GH_FAIL:-}" != list ] || { printf 'transport refused\n' >&2; exit 1; }
    [ "${FAKE_GH_MALFORMED:-}" != list ] || { printf '{}\n'; exit 0; }
    shift 2
    commit='' branch='' event='' workflow='' repository=''
    while [ "$#" -gt 0 ]; do
      case "$1" in
        --commit) commit=$2 ;; --branch) branch=$2 ;; --event) event=$2 ;; --workflow) workflow=$2 ;;
        --repo) repository=$2 ;; --limit | --json) ;;
        *) exit 97 ;;
      esac
      shift 2
    done
    [ "$workflow" = ci.yml ] && [ "$repository" = fixture/repo ] || exit 96
    separator=''
    printf '['
    while read -r sha id run_event run_branch status conclusion; do
      # As GitHub does, unless the case has it ignore what was asked.
      if [ "${FAKE_GH_UNFILTERED:-}" != true ]; then
        [ "$sha" = "$commit" ] && [ "$run_event" = "$event" ] && [ "$run_branch" = "$branch" ] || continue
      fi
      case "$conclusion" in none) conclusion='""' ;; null) ;; *) conclusion="\"$conclusion\"" ;; esac
      printf '%s{"databaseId":%s,"headSha":"%s","headBranch":"%s","event":"%s","status":"%s","conclusion":%s}' \
        "$separator" "$id" "$sha" "$run_branch" "$run_event" "$status" "$conclusion"
      separator=,
    done < "$FAKE_GH_DATA/runs"
    printf ']\n' ;;
  'run view')
    [ "${FAKE_GH_FAIL:-}" != view ] || { printf 'transport refused\n' >&2; exit 1; }
    [ "${FAKE_GH_MALFORMED:-}" != view ] || { printf '[]\n'; exit 0; }
    [ "$#" = 7 ] && [ "$4 $5 $6 $7" = '--repo fixture/repo --json jobs' ] || exit 95
    cat "$FAKE_GH_DATA/jobs-$3" ;;
  *) exit 98 ;;
esac
FAKE_GH
chmod 755 "$bin/gh"

# A stand-in classifier for the cases where the real one must not be believed or cannot answer.
fake_node=$work_dir/fake-node
mkdir "$fake_node"
cat > "$fake_node/node" << 'FAKE_NODE'
#!/usr/bin/env bash
[ "${FAKE_NODE_EXIT:-0}" = 0 ] || exit "$FAKE_NODE_EXIT"
printf '%s\n' "$FAKE_NODE_ANSWER"
FAKE_NODE
chmod 755 "$fake_node/node"

cases=0
data=''
# new_data: a fresh copy of the table for the next cases; edit_run SHA FIELDS replaces a commit's
# run; drop_run SHA removes it; add_run adds one.
new_data() {
  data=$work_dir/data-$cases-$RANDOM
  mkdir "$data"
  cp "$base"/* "$data/"
}
drop_run() { grep -v "^$1 " "$data/runs" > "$data/runs.new" && mv "$data/runs.new" "$data/runs"; }
add_run() { printf '%s\n' "$1" >> "$data/runs"; }
edit_run() {
  drop_run "$1"
  add_run "$1 $2"
}

# run_case NAME EXIT [VAR=VALUE ...] -- ARGUMENTS: stdout in $out, stderr in $err, GitHub calls in $calls.
run_case() {
  case_name=$1
  expected=$2
  shift 2
  cases=$((cases + 1))
  out=$work_dir/case-$cases.out
  err=$work_dir/case-$cases.err
  calls=$data/calls
  : > "$calls"
  path=$bin:$PATH
  settings=()
  while [ "$1" != -- ]; do
    case "$1" in
      PATH=*) path=${1#PATH=} ;;
      *) settings+=("$1") ;;
    esac
    shift
  done
  shift
  status=0
  env ${settings[@]+"${settings[@]}"} PATH="$path" FAKE_GH_DATA="$data" \
    bash "$repo/scripts/nearest-application-run.sh" "$@" > "$out" 2> "$err" || status=$?
  [ "$status" = "$expected" ] || {
    cat "$out" "$err" >&2
    fail "$case_name: exit $status, expected $expected"
  }
}
passed() {
  [ "$(cat "$out")" = "nearest-application-run: PASS $1" ] || { cat "$out" "$err" >&2; fail "$case_name: stdout is not exactly the PASS line: $1"; }
}
refused() {
  grep -q -F -x -- "nearest-application-run: FAIL $1" "$err" || { cat "$out" "$err" >&2; fail "$case_name: stderr lacks the refusal: $1"; }
  [ ! -s "$out" ] || { cat "$out" >&2; fail "$case_name: a refused run wrote to stdout"; }
}
call_count() {
  [ "$(grep -c -- "$1" "$calls" || true)" = "$2" ] || { cat "$calls" >&2; fail "$case_name: expected $2 calls matching: $1"; }
}

# The application commit itself: its own run is the proof, and nothing is stepped over.
new_data
run_case 'an application commit' 0 -- "$c1" --repo fixture/repo
passed "commit=$c1 run=101 stepped_over=0"
[ ! -s "$err" ] || fail 'an application commit: wrote to stderr'
call_count '^gh ' 2
grep -q -F -x -- "gh <run> <list> <--repo> <fixture/repo> <--workflow> <ci.yml> <--branch> <main> <--event> <push> <--commit> <$c1> <--limit> <20> <--json> <databaseId,headSha,headBranch,event,status,conclusion>" "$calls" ||
  { cat "$calls" >&2; fail 'an application commit: the runs were not asked for by commit, branch, event and workflow'; }
grep -q -F -x -- 'gh <run> <view> <101> <--repo> <fixture/repo> <--json> <jobs>' "$calls" || fail 'an application commit: the jobs of its run were not read'

# Above it: an app commit, a brochure commit, a research document and an app commit are stepped over.
run_case 'four commits that change no product file' 0 -- "$c5" --repo fixture/repo
passed "commit=$c1 run=101 stepped_over=4"
cat > "$work_dir/stepped.expected" << STEPPED
nearest-application-run: stepped over ${c5:0:8} (app-only, CI run 105)
nearest-application-run: stepped over ${c4:0:8} (research-docs-only, CI run 104)
nearest-application-run: stepped over ${c3:0:8} (brochure-only, CI run 103)
nearest-application-run: stepped over ${c2:0:8} (app-only, CI run 102)
STEPPED
cmp -s "$work_dir/stepped.expected" "$err" || { cat "$err" >&2; fail 'four commits: stderr does not name the four commits stepped over, newest first'; }
call_count '<run> <list>' 5
call_count '<run> <view>' 5
call_count '<run> <view> <101>' 1

# A commit's own run comes first. One that ran the product's checks with success is the proof,
# whatever the commit changed: nothing below it is read, and the classifier is not asked.
new_data
printf '%s\n' "$ran" > "$data/jobs-105"
edit_run "$c1" '101 push main completed failure'
drop_run "$c3"
run_case 'an app commit whose own run ran the product checks' 0 PATH="$fake_node:$bin:$PATH" FAKE_NODE_EXIT=1 FAKE_NODE_ANSWER='' -- "$c5" --repo fixture/repo
passed "commit=$c5 run=105 stepped_over=0"
[ ! -s "$err" ] || fail 'an app commit whose own run ran the product checks: wrote to stderr'
call_count '^gh ' 2
new_data
printf '%s\n' "$ran" > "$data/jobs-103"
edit_run "$c1" '101 push main completed failure'
run_case 'a brochure commit below, whose own run ran the product checks' 0 -- "$c5" --repo fixture/repo
passed "commit=$c3 run=103 stepped_over=2"
call_count '<run> <list>' 3
new_data

# The answer is held to the commit, the event and the branch here, not only by what GitHub was asked.
run_case 'GitHub answers with every run' 0 FAKE_GH_UNFILTERED=true -- "$c5" --repo fixture/repo
passed "commit=$c1 run=101 stepped_over=4"
# An upper-case commit id is the same commit.
run_case 'an upper-case commit id' 0 -- "$(printf '%s' "$c2" | tr 'a-f' 'A-F')" --repo fixture/repo
passed "commit=$c1 run=101 stepped_over=1"

# The bound: the application commit is found as the fiftieth commit, not as the fifty-first.
run_case 'the fiftieth commit' 0 -- "$c50" --repo fixture/repo
passed "commit=$c1 run=101 stepped_over=49"
run_case 'no application run within fifty commits' 1 -- "$c51" --repo fixture/repo
refused "no application run within 50 commits of ${c51:0:8}"
call_count '<run> <list>' 50
call_count '<run> <view>' 50

# Every commit on the way needs its own complete, successful run: the commit asked about, a
# commit stepped over, and the commit the walk ends at.
for where in start between landing; do
  # The runs above the commit were read, jobs and all, before its own run stops the walk.
  case "$where" in
    start) sha=$c5 id=105 above=0 ;; between) sha=$c3 id=103 above=2 ;; landing) sha=$c1 id=101 above=4 ;;
  esac
  new_data
  drop_run "$sha"
  run_case "no run ($where)" 1 -- "$c5" --repo fixture/repo
  refused "no ci push run on main for ${sha:0:8}"
  # A run that is not complete is not read as passed, whatever conclusion it still carries.
  for state in 'in_progress none' 'in_progress null' 'in_progress success' 'queued none' 'queued success' \
    'completed failure' 'completed cancelled' 'completed timed_out' 'completed skipped'; do
    new_data
    edit_run "$sha" "$id push main $state"
    run_case "a run that is $state ($where)" 1 -- "$c5" --repo fixture/repo
    refused "ci on ${sha:0:8} is '${state% *} $(printf '%s' "${state#* }" | sed 's/^null$/none/')' (run $id)"
    call_count '<run> <view>' "$above"
  done
  # A run of another event or of another branch is not the commit's run on main.
  for other in 'workflow_dispatch main' 'pull_request main' 'push release'; do
    for filtered in false true; do
      new_data
      edit_run "$sha" "$id $other completed success"
      run_case "only a $other run ($where, unfiltered=$filtered)" 1 FAKE_GH_UNFILTERED="$filtered" -- "$c5" --repo fixture/repo
      refused "no ci push run on main for ${sha:0:8}"
    done
  done
  # A second run of the commit that failed is not outvoted by the one that passed.
  new_data
  add_run "$sha 2$id push main completed failure"
  run_case "a second, failed run ($where)" 1 -- "$c5" --repo fixture/repo
  refused "ci on ${sha:0:8} is 'completed failure' (run 2$id)"
done

# A run that skipped go-rest took a lane. For a commit whose own change is an application change
# that is refused: the product's checks did not run for it.
new_data
cp "$base/jobs-102" "$data/jobs-101"
run_case 'an application change whose run took a lane' 1 -- "$c1" --repo fixture/repo
refused "CI run 101 on ${c1:0:8} skipped go-rest, and its change is an application change (application-or-shared-change)"
run_case 'an application change whose run took a lane, below commits stepped over' 1 -- "$c5" --repo fixture/repo
refused "CI run 101 on ${c1:0:8} skipped go-rest, and its change is an application change (application-or-shared-change)"
# Any other state of that job in a successful run is not one this script knows how to read.
for where in start landing; do
  case "$where" in start) sha=$c5 id=105 ;; landing) sha=$c1 id=101 ;; esac
  for conclusion in failure cancelled timed_out neutral; do
    new_data
    printf '{"jobs":[{"name":"go-rest","conclusion":"%s"},{"name":"go","conclusion":"success"}]}\n' "$conclusion" > "$data/jobs-$id"
    run_case "go-rest $conclusion ($where)" 1 -- "$c5" --repo fixture/repo
    refused "CI run $id on ${sha:0:8} is successful, but its job go-rest is '$conclusion'"
  done
  for conclusion in '""' null; do
    new_data
    printf '{"jobs":[{"name":"go-rest","conclusion":%s}]}\n' "$conclusion" > "$data/jobs-$id"
    run_case "go-rest without a conclusion ($conclusion, $where)" 1 -- "$c5" --repo fixture/repo
    refused "CI run $id on ${sha:0:8} is successful, but its job go-rest is 'none'"
  done
  new_data
  printf '{"jobs":[{"name":"go","conclusion":"success"},{"name":"go-rest-localcell (1)","conclusion":"success"},{"name":"go-rest (linux)","conclusion":"success"}]}\n' > "$data/jobs-$id"
  run_case "no go-rest job, only names that contain it ($where)" 1 -- "$c5" --repo fixture/repo
  refused "CI run $id on ${sha:0:8} has no job named go-rest"
  new_data
  printf '{"jobs":[{"name":"go-rest","conclusion":"success"},{"name":"go-rest","conclusion":"success"}]}\n' > "$data/jobs-$id"
  run_case "two go-rest jobs ($where)" 1 -- "$c5" --repo fixture/repo
  refused "CI run $id on ${sha:0:8} has more than one job named go-rest"
  new_data
  printf '{"jobs":[{"name":"go-rest","conclusion":"skipped"},{"name":"go-rest","conclusion":"success"}]}\n' > "$data/jobs-$id"
  run_case "two go-rest jobs, one skipped ($where)" 1 -- "$c5" --repo fixture/repo
  refused "CI run $id on ${sha:0:8} has more than one job named go-rest"
done
# With two successful runs of a commit, the newer is the one read.
new_data
add_run "$c1 201 push main completed success"
printf '%s\n' "$ran" > "$data/jobs-201"
run_case 'two successful runs, the newer ran go-rest' 0 -- "$c5" --repo fixture/repo
passed "commit=$c1 run=201 stepped_over=4"
call_count '<run> <view> <101>' 0
cp "$base/jobs-102" "$data/jobs-201"
run_case 'two successful runs, the newer skipped go-rest' 1 -- "$c5" --repo fixture/repo
refused "CI run 201 on ${c1:0:8} skipped go-rest, and its change is an application change (application-or-shared-change)"

# A read that fails is an error, never "no run" and never "not an application change".
new_data
run_case 'GitHub refuses the runs' 1 FAKE_GH_FAIL=list -- "$c5" --repo fixture/repo
refused "cannot read the CI runs of ${c5:0:8}"
run_case 'GitHub answers the runs with something else' 1 FAKE_GH_MALFORMED=list -- "$c5" --repo fixture/repo
refused "cannot read the CI runs of ${c5:0:8}"
run_case 'GitHub refuses the jobs' 1 FAKE_GH_FAIL=view -- "$c5" --repo fixture/repo
refused 'cannot read the jobs of CI run 105'
run_case 'GitHub answers the jobs with something else' 1 FAKE_GH_MALFORMED=view -- "$c5" --repo fixture/repo
refused 'cannot read the jobs of CI run 105'
new_data
rm "$data/jobs-103"
run_case 'the jobs of a run on the way are missing' 1 -- "$c5" --repo fixture/repo
refused 'cannot read the jobs of CI run 103'
new_data
rm "$data/jobs-101"
run_case 'the jobs of the run are missing' 1 -- "$c5" --repo fixture/repo
refused 'cannot read the jobs of CI run 101'
new_data
edit_run "$c3" 'x103 push main completed success'
run_case 'a run without a number' 1 -- "$c5" --repo fixture/repo
refused "cannot read the CI runs of ${c3:0:8}"
new_data
for answer in '' '{}' '[]' 'null' '{"application":"false","reason":"app-only"}' '{"application":false}' \
  '{"application":false,"reason":"comparison-unavailable"}' '{"application":true,"reason":"comparison-unavailable"}' \
  '{"application":false,"reason":"App Only"}'; do
  run_case "the classifier answers [$answer]" 1 PATH="$fake_node:$bin:$PATH" FAKE_NODE_ANSWER="$answer" -- "$c5" --repo fixture/repo
  refused "cannot classify the change of ${c5:0:8}"
  call_count '<run> <view>' 1
done
run_case 'the classifier fails' 1 PATH="$fake_node:$bin:$PATH" FAKE_NODE_EXIT=1 FAKE_NODE_ANSWER='{"application":false,"reason":"app-only"}' -- "$c5" --repo fixture/repo
refused "cannot classify the change of ${c5:0:8}"
# The first commit of a repository has no parent to compare with: its lane run proves nothing.
run_case 'a commit without a parent' 1 -- "$root" --repo fixture/repo
refused "cannot classify the change of ${root:0:8}"
new_data
printf '%s\n' "$ran" > "$data/jobs-100"
run_case 'a commit without a parent whose run ran the product checks' 0 -- "$root" --repo fixture/repo
passed "commit=$root run=100 stepped_over=0"
# Main's own line of commits is the first-parent line: the commits a merge brought in from its
# other side have no run on main, and are not asked about. Here a merge of an app change sits on
# c5, and its other side is a newer commit that has no run.
new_data
later=$(($(git -C "$repo" show -s --format=%ct "$c51") + 1000))
side=$(GIT_AUTHOR_DATE="@$later +0000" GIT_COMMITTER_DATE="@$later +0000" \
  git -C "$repo" commit-tree -p "$c1" -m side "$c6^{tree}")
merged=$(GIT_AUTHOR_DATE="@$((later + 1000)) +0000" GIT_COMMITTER_DATE="@$((later + 1000)) +0000" \
  git -C "$repo" commit-tree -p "$c5" -p "$side" -m merge "$c6^{tree}")
[ "$(git -C "$repo" rev-list -n 2 "$merged" | tail -n 1)" = "$side" ] || fail 'the fixture merge does not list its other side first'
add_run "$merged 301 push main completed success"
cp "$base/jobs-102" "$data/jobs-301"
run_case 'a merge whose other side has no run' 0 -- "$merged" --repo fixture/repo
passed "commit=$c1 run=101 stepped_over=5"
grep -q -F -x -- "nearest-application-run: stepped over ${merged:0:8} (app-only, CI run 301)" "$err" || fail 'a merge: it was not stepped over as an app change'
call_count "<--commit> <$side>" 0
new_data
run_case 'a commit this checkout does not have' 1 -- 0123456789abcdef0123456789abcdef01234567 --repo fixture/repo
refused 'cannot read the history of 01234567'
call_count '^gh ' 0

# A missing tool is an error before anything is read.
tools=$work_dir/tools
mkdir "$tools"
for tool in git jq node bash env cat dirname grep sed; do
  ln -s "$(command -v "$tool")" "$tools/$tool"
done
run_case 'no gh' 1 PATH="$tools" -- "$c5" --repo fixture/repo
refused 'gh is missing'
rm "$tools/node"
run_case 'no node' 1 PATH="$bin:$tools" -- "$c5" --repo fixture/repo
refused 'node is missing'
call_count '^gh ' 0

# A wrong call is a usage error and reads nothing.
run_case 'no commit' 2 -- --repo fixture/repo
run_case 'a short commit id' 2 -- "${c5:0:12}" --repo fixture/repo
run_case 'a branch name' 2 -- main --repo fixture/repo
run_case 'two commits' 2 -- "$c5" "$c4" --repo fixture/repo
run_case 'an unknown option' 2 -- "$c5" --wait
run_case 'no value for --repo' 2 -- "$c5" --repo
run_case 'a repository that is no OWNER/NAME' 2 -- "$c5" --repo fixture
run_case 'a repository that begins like an option' 2 -- "$c5" --repo -x/y
grep -q -F -x 'nearest-application-run: invalid repository' "$err" || fail 'a repository that begins like an option: no usage error'
call_count '^gh ' 0
run_case 'help' 0 -- --help
[ "$(cat "$out")" = 'usage: scripts/nearest-application-run.sh COMMIT [--repo OWNER/NAME]' ] || fail 'help: the usage line changed'
# The default repository is the product's.
new_data
run_case 'the default repository' 1 -- "$c5"
grep -q -F -- '<--repo> <witwave-ai/witself>' "$calls" || fail 'the default repository: GitHub was not asked about witwave-ai/witself'

# It only reads.
[ "$(git -C "$repo" rev-parse HEAD)" = "$before" ] || fail 'the script moved the checkout'
[ -z "$(git -C "$repo" status --porcelain)" ] || fail 'the script changed the checkout'

printf 'nearest-application-run regression: PASS (%s cases)\n' "$cases"
