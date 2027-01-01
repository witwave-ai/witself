#!/usr/bin/env bash
# The nearest application run of a commit on main: the commit, at or before it on main's
# first-parent line, whose ci run last ran the product's own checks, and that run.
#
# A commit that changes only the brochure, the audited research documents or the WitSelf app is
# checked in its own lane: its ci run is green without the product's checks having run. Proof of
# the product's code at such a commit comes only from the nearest earlier commit whose run did run
# them, and only while every commit between changed no product file. This finds that commit and
# run, or refuses.
#
#   scripts/nearest-application-run.sh COMMIT [--repo OWNER/NAME]
#
# From COMMIT backwards, for each commit:
#   - its ci push run on main must be complete and successful. A missing, running, cancelled or
#     failed run stops the walk, on a commit that would be stepped over as well;
#   - if that run ran the job go-rest with success, the walk ends here: only a run that took the
#     application path runs it, so the run proved the product's code at this commit, whatever
#     the commit changed;
#   - if the run skipped go-rest it took a lane. That is believed only where
#     scripts/ci-product-scope.mjs, asked in this checkout about the commit's own change against
#     its first parent, also says that it is not an application change. Then the commit is
#     stepped over. Where it says otherwise, the walk refuses.
# It refuses after 50 commits, and on every read that fails: a failed read is never "none found".
#
# On success it prints one line on stdout:
#   nearest-application-run: PASS commit=<40 hex> run=<id> stepped_over=<n>
# Otherwise it prints "nearest-application-run: FAIL <reason>" on stderr and exits 1, or 2 for a
# wrong call. It only reads: GitHub through gh, and this checkout's history.
set -euo pipefail

unset CONTROL_PLANE_EDGE_TOKEN WITSELF_FLEET_TOKEN CLOUDFLARE_API_TOKEN CLOUDFLARE_API_TOKEN_OLD
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)
NAME='nearest-application-run'
MAX_COMMITS=50
# The job of ci.yml that only the application path runs; scripts/ci-product-workflow.test.mjs
# holds this name to the workflow.
APPLICATION_JOB='go-rest'

usage() { printf 'usage: scripts/nearest-application-run.sh COMMIT [--repo OWNER/NAME]\n'; }
usage_error() { usage >&2; printf '%s: %s\n' "$NAME" "$*" >&2; exit 2; }
die() { printf '%s: FAIL %s\n' "$NAME" "$*" >&2; exit 1; }

COMMIT='' REPO=witwave-ai/witself
while [ "$#" -gt 0 ]; do
  case "$1" in
    --help) usage; exit 0 ;;
    --repo)
      [ "$#" -ge 2 ] && [ -n "$2" ] || usage_error 'missing value for --repo'
      REPO=$2; shift 2 ;;
    -*) usage_error 'unknown option' ;;
    *) [ -z "$COMMIT" ] || usage_error 'unexpected argument'; COMMIT=$1; shift ;;
  esac
done
[[ "$COMMIT" =~ ^[0-9a-fA-F]{40}$ ]] || usage_error 'COMMIT must be a 40-hex commit'
[[ "$REPO" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ && "$REPO" != -* ]] || usage_error 'invalid repository'
for tool in git gh jq node; do
  command -v "$tool" > /dev/null 2>&1 || die "$tool is missing"
done

history=$(git -C "$ROOT" rev-list --first-parent -n "$MAX_COMMITS" "$COMMIT^{commit}" -- 2> /dev/null) \
  || die "cannot read the history of ${COMMIT:0:8}"
[ -n "$history" ] || die "cannot read the history of ${COMMIT:0:8}"

stepped=0
while IFS= read -r sha; do
  [[ "$sha" =~ ^[0-9a-f]{40}$ ]] || die "cannot read the history of ${COMMIT:0:8}"

  # The commit's own run: every ci push run on main for exactly this commit, all of them complete
  # and successful. gh is asked for this commit only, and its answer is held to that here.
  runs=$(gh run list --repo "$REPO" --workflow ci.yml --branch main --event push --commit "$sha" --limit 20 \
    --json databaseId,headSha,headBranch,event,status,conclusion 2> /dev/null) || die "cannot read the CI runs of ${sha:0:8}"
  summary=$(printf '%s\n' "$runs" | jq -er --arg sha "$sha" '
    if type != "array" then error("runs") else . end
    | map(select(.headSha == $sha and .event == "push" and .headBranch == "main"))
    | if any(.[]; (.databaseId | type) != "number" or (.status | type) != "string") then error("runs") else . end
    | (map(select(.status != "completed" or .conclusion != "success")) | first) as $bad
    | [length, (map(.databaseId) | max // 0), ($bad.databaseId // 0), ($bad.status // "none"),
       ($bad.conclusion // "none" | if . == "" then "none" else . end)]
    | map(tostring) | join(" ")' 2> /dev/null) || die "cannot read the CI runs of ${sha:0:8}"
  [[ "$summary" =~ ^([0-9]+)\ ([0-9]+)\ ([0-9]+)\ ([a-z_]+)\ ([a-z_]+)$ ]] || die "cannot read the CI runs of ${sha:0:8}"
  count=${BASH_REMATCH[1]} run=${BASH_REMATCH[2]} bad=${BASH_REMATCH[3]}
  bad_status=${BASH_REMATCH[4]} bad_conclusion=${BASH_REMATCH[5]}
  [ "$count" != 0 ] || die "no ci push run on main for ${sha:0:8}"
  [ "$bad" = 0 ] || die "ci on ${sha:0:8} is '$bad_status $bad_conclusion' (run $bad)"
  [ "$run" != 0 ] || die "cannot read the CI runs of ${sha:0:8}"

  # What the run itself did: the job that only the application path runs.
  jobs=$(gh run view "$run" --repo "$REPO" --json jobs 2> /dev/null) || die "cannot read the jobs of CI run $run"
  job=$(printf '%s\n' "$jobs" | jq -er --arg name "$APPLICATION_JOB" '
    if type == "object" and (.jobs | type) == "array" then . else error("jobs") end
    | [.jobs[] | select(.name == $name)]
    | if length == 1 then "1 \(.[0].conclusion // "none" | if . == "" then "none" else . end)" else "\(length) none" end' 2> /dev/null) \
    || die "cannot read the jobs of CI run $run"
  [[ "$job" =~ ^([0-9]+)\ ([a-z_]+)$ ]] || die "cannot read the jobs of CI run $run"
  case "${BASH_REMATCH[1]}" in
    1) ;;
    0) die "CI run $run on ${sha:0:8} has no job named $APPLICATION_JOB" ;;
    *) die "CI run $run on ${sha:0:8} has more than one job named $APPLICATION_JOB" ;;
  esac
  conclusion=${BASH_REMATCH[2]}
  if [ "$conclusion" = success ]; then
    printf '%s: PASS commit=%s run=%s stepped_over=%s\n' "$NAME" "$sha" "$run" "$stepped"
    exit 0
  fi
  [ "$conclusion" = skipped ] || die "CI run $run on ${sha:0:8} is successful, but its job $APPLICATION_JOB is '$conclusion'"

  # The run took a lane. The commit's own change, as the classifier in this checkout reads it,
  # must agree that the product's checks had nothing to run for.
  scope=$(cd "$ROOT" && node scripts/ci-product-scope.mjs --commit "$sha" 2> /dev/null) \
    || die "cannot classify the change of ${sha:0:8}"
  verdict=$(printf '%s\n' "$scope" | jq -er '
    if type == "object" and (.application | type) == "boolean" and (.reason | type) == "string" and (.reason | test("^[a-z-]+$"))
    then "\(.application) \(.reason)" else error("scope") end' 2> /dev/null) || die "cannot classify the change of ${sha:0:8}"
  application=${verdict%% *} reason=${verdict#* }
  # The classifier answers "everything" when it could not compare; that is a failed read.
  [ "$reason" != comparison-unavailable ] || die "cannot classify the change of ${sha:0:8}"
  [ "$application" = false ] \
    || die "CI run $run on ${sha:0:8} skipped $APPLICATION_JOB, and its change is an application change ($reason)"
  printf '%s: stepped over %s (%s, CI run %s)\n' "$NAME" "${sha:0:8}" "$reason" "$run" >&2
  stepped=$((stepped + 1))
done <<< "$history"
die "no application run within $MAX_COMMITS commits of ${COMMIT:0:8}"
