#!/usr/bin/env bash
set -euo pipefail

SOURCE_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
TEST_ROOT_RAW="$(mktemp -d "${TMPDIR:-/tmp}/witself-roll-train-test.XXXXXX")"
TEST_ROOT="$(cd "$TEST_ROOT_RAW" && pwd -P)"

fail() {
  printf 'roll train test: FAIL: %s\n' "$1" >&2
  if [ -f "$TEST_ROOT/output" ]; then cat "$TEST_ROOT/output" >&2; fi
  exit 1
}

cleanup() {
  local status=$?
  trap - EXIT INT TERM
  find "$TEST_ROOT" -depth -mindepth 1 -delete 2>/dev/null || true
  rmdir "$TEST_ROOT" 2>/dev/null || true
  exit "$status"
}
trap cleanup EXIT INT TERM

command -v jq >/dev/null 2>&1 || fail 'jq is required'
command -v yq >/dev/null 2>&1 || fail 'yq is required'
ROLL_TRAIN_REAL_YQ=$(command -v yq)
export ROLL_TRAIN_REAL_YQ
# This suite rotted once because no gate ran it. These two checks prove only
# that each wiring line is present as a whole line somewhere in its file.
grep -Fxq $'\tbash scripts/test-roll-train.sh' "$SOURCE_ROOT/Makefile" \
  || fail 'the roll train wiring line is not present as a whole line in Makefile'
grep -Fxq '        run: bash scripts/test-roll-train.sh' "$SOURCE_ROOT/.github/workflows/ci.yml" \
  || fail 'the roll train wiring line is not present as a whole line in .github/workflows/ci.yml'
FIXTURE_ROOT="$TEST_ROOT/repo"
STUB_BIN="$TEST_ROOT/bin"
STATE_DIR="$TEST_ROOT/state"
TRAIN="$FIXTURE_ROOT/scripts/roll-train.sh"
BACKUP=civo-sandbox-use1-backup
SERVING=civo-sandbox-use1-serving
PRODUCTION=civo-prod-use1-serving
VERSION=1.2.3
ROLL_OID=cccccccccccccccccccccccccccccccccccccccc
DESCENDANT_OID=dddddddddddddddddddddddddddddddddddddddd
OLDER_DESCENDANT_OID=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
UNRELATED_OID=ffffffffffffffffffffffffffffffffffffffff
BELOW_OID=9999999999999999999999999999999999999999
CI_RUN_ID=424242
export ROLL_OID DESCENDANT_OID OLDER_DESCENDANT_OID UNRELATED_OID BELOW_OID CI_RUN_ID
OLD_DIGEST="sha256:$(printf 'a%.0s' {1..64})"
BACKUP_DIGEST="sha256:$(printf 'b%.0s' {1..64})"
SERVING_DIGEST="sha256:$(printf 'c%.0s' {1..64})"
CONFIG_DIGEST="sha256:$(printf 'd%.0s' {1..64})"
export OLD_DIGEST BACKUP_DIGEST SERVING_DIGEST CONFIG_DIGEST
ORIGINAL_PATH=$PATH
mkdir -p "$FIXTURE_ROOT/scripts" "$FIXTURE_ROOT/.git" "$STUB_BIN" "$STATE_DIR"
mkdir -p "$FIXTURE_ROOT/.gitops/charts/apps"
cp "$SOURCE_ROOT/.gitops/charts/apps/values.yaml" "$FIXTURE_ROOT/.gitops/charts/apps/values.yaml"
cp "$SOURCE_ROOT/scripts/roll-train.sh" "$TRAIN"
for cell in "$BACKUP" "$SERVING" "$PRODUCTION"; do
  # The production fixture pins an older release than the sandbox pair, as a
  # production cell that lags the sandbox pair does, so the per-cell guards see different pins.
  pin=1.2.2
  [ "$cell" != "$PRODUCTION" ] || pin=1.2.1
  mkdir -p "$FIXTURE_ROOT/.gitops/cells/$cell"
  cat >"$FIXTURE_ROOT/.gitops/cells/$cell/values.yaml" <<EOF_VALUES
cell:
  name: $cell
  apiHost: api.$cell.invalid
apps:
  witselfServer:
    enabled: true
    namespace: witself
    chartVersion: $pin
    imageTag: $pin
    worker:
      enabled: true
EOF_VALUES
done

# Every operational command is intercepted, including git commit. No test
# reaches a network, a cell, the operator's credentials, or the source index.
cat >"$STUB_BIN/git" <<'EOF_GIT'
#!/usr/bin/env bash
set -euo pipefail
printf 'git' >>"$TEST_LOG"
printf ' <%s>' "$@" >>"$TEST_LOG"
printf '\n' >>"$TEST_LOG"
cwd=$FIXTURE_ROOT
while [ "$#" -gt 0 ]; do
  case "$1" in
    -C) cwd=$2; shift 2 ;;
    -c) shift 2 ;;
    *) break ;;
  esac
done
case "$1" in
  rev-parse)
    case "$*" in
      *--show-toplevel*) printf '%s\n' "$cwd" ;;
      *--git-common-dir*) printf '%s\n' "$FIXTURE_ROOT/.git" ;;
      *HEAD^*|*origin/main*) printf 'eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee\n' ;;
      *HEAD*) printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n' ;;
      *) exit 64 ;;
    esac
    ;;
  fetch)
    if [ "$SCENARIO" = one_shot_reads ]; then
      # The first fetch at each of the three sites before the backup cell's
      # merge (preconditions, worktree, pre-merge) fails as git does when
      # GitHub cannot be reached: a fatal error, exit 128.
      printf 'fetch\n' >>"$STATE_DIR/fetches"
      case "$(wc -l <"$STATE_DIR/fetches" | tr -d ' ')" in
        1|3|5)
          printf 'fatal: Could not read from remote repository.\n' >&2
          exit 128
          ;;
      esac
    fi
    if [ "$*" = 'fetch origin main' ] && [ -f "$STATE_DIR/descendant_listed" ]; then
      touch "$STATE_DIR/descendant_fetched"
    fi
    ;;
  merge-base)
    [ "$2" = --is-ancestor ] && [ "$3" = "$ROLL_OID" ] || exit 64
    [ -f "$STATE_DIR/descendant_fetched" ] || exit 64
    # Equality is an ancestor in Git, but is not a later covering run.
    case "$4" in
      "$ROLL_OID"|"$DESCENDANT_OID"|"$OLDER_DESCENDANT_OID") ;;
      *) exit 1 ;;
    esac
    ;;
  add|commit|push|branch|switch) ;;
  check-attr)
    attr=unspecified
    [ "$SCENARIO" != unsafe_merge_driver ] || attr=union
    printf '%s: merge: %s\n' "${!#}" "$attr"
    ;;
  update-ref) [ "$SCENARIO" != cleanup_failure ] || exit 1 ;;
  status) printf ' M .gitops/cells/%s/values.yaml\n' "$(cat "$STATE_DIR/cell")" ;;
  log)
    case "$*" in
      *--format=%H*)
        # Resume looks up the commit that last changed a cell's values.
        [[ "$SCENARIO" = resume_* ]] || exit 64
        printf '%s\n' "$ROLL_OID"
        ;;
      *) printf 'Signed-off-by: Fixture Operator <operator@example.invalid>\n' ;;
    esac
    ;;
  ls-remote)
    if [ "$SCENARIO" = one_shot_reads ] && [ ! -f "$STATE_DIR/ls_remote_failed" ]; then
      # The backup wave's cleanup reads the remote branch once in vain.
      touch "$STATE_DIR/ls_remote_failed"
      printf 'fatal: Could not read from remote repository.\n' >&2
      exit 128
    fi
    printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\t%s\n' "$4"
    ;;
  show)
    path=${2#*:}
    if [ "$SCENARIO" = concurrent_pins ] && [ -f "$STATE_DIR/checks_seen" ]; then
      sed 's/1.2.2/1.2.4/g' "$FIXTURE_ROOT/$path"
    elif [[ "$SCENARIO" = resume_* ]] && [ "$SCENARIO" != resume_not_pinned ] &&
      [ "$path" = .gitops/cells/civo-sandbox-use1-backup/values.yaml ] &&
      { [ "${2%%:*}" != "$ROLL_OID^" ] || [ "$SCENARIO" = resume_parent_at_target ]; }; then
      # Wave 1 already merged: main pins the target, and the roll commit's
      # parent pins the older release unless the scenario says otherwise.
      pins='s/1\.2\.2/1.2.3/g'
      [ "$SCENARIO" != resume_main_partial ] || pins='s/chartVersion: 1\.2\.2/chartVersion: 1.2.3/'
      case "$SCENARIO" in
        resume_success|resume_digest_kept|resume_first_digest|resume_first_digest_empty)
          sed "$pins" "$FIXTURE_ROOT/$path" | "$ROLL_TRAIN_REAL_YQ" '.apps.witselfServer.imageDigest = strenv(BACKUP_DIGEST)'
          ;;
        *) sed "$pins" "$FIXTURE_ROOT/$path" ;;
      esac
    elif [ "$SCENARIO" = resume_parent_above ] &&
      [ "$path" = .gitops/cells/civo-sandbox-use1-backup/values.yaml ]; then
      sed 's/1\.2\.2/1.2.4/g' "$FIXTURE_ROOT/$path"
    elif [ "$SCENARIO" = resume_parent_partial ] &&
      [ "$path" = .gitops/cells/civo-sandbox-use1-backup/values.yaml ]; then
      # Before the roll commit, only the image tag was already at the target.
      sed 's/imageTag: 1\.2\.2/imageTag: 1.2.3/' "$FIXTURE_ROOT/$path"
    elif [ "$path" = .gitops/cells/civo-sandbox-use1-backup/values.yaml ] &&
      [[ "$SCENARIO" = resume_success || "$SCENARIO" = resume_digest_kept || "$SCENARIO" = resume_first_digest_empty ]]; then
      # A real roll changes its digest; gaining a first digest also qualifies.
      digest=$OLD_DIGEST
      [ "$SCENARIO" != resume_digest_kept ] || digest=$BACKUP_DIGEST
      [ "$SCENARIO" != resume_first_digest_empty ] || digest=''
      DIGEST=$digest "$ROLL_TRAIN_REAL_YQ" '.apps.witselfServer.imageDigest = strenv(DIGEST)' "$FIXTURE_ROOT/$path"
    elif [[ "$SCENARIO" = resume_wave2_* || "$SCENARIO" = wave2_merged_no_resume ]] &&
      [ "$path" = .gitops/cells/civo-sandbox-use1-serving/values.yaml ]; then
      # Main and its resolved OID pin the merged target; only the roll parent
      # keeps the old pins, unless this scenario makes that roll unprovable.
      if [ "${2%%:*}" != "$ROLL_OID^" ] || [ "$SCENARIO" = resume_wave2_parent_at_target ]; then
        pins='s/1\.2\.2/1.2.3/g'
        [ "$SCENARIO" != resume_wave2_main_partial ] || pins='s/chartVersion: 1\.2\.2/chartVersion: 1.2.3/'
        sed "$pins" "$FIXTURE_ROOT/$path"
      else
        cat "$FIXTURE_ROOT/$path"
      fi
    else
      cat "$FIXTURE_ROOT/$path"
    fi
    ;;
  diff)
    case "$*" in
      *--name-only*) printf '.gitops/cells/%s/values.yaml\n' "$(cat "$STATE_DIR/cell")" ;;
      *--quiet*) exit 1 ;;
      *) printf 'fixture values diff\n' ;;
    esac
    ;;
  worktree)
    case "$2" in
      add)
        # add -b BRANCH PATH BASE_OID
        path=${5}
        mkdir -p "$path/scripts"
        cp "$FIXTURE_ROOT/scripts/roll-cell.sh" "$path/scripts/roll-cell.sh"
        cp -R "$FIXTURE_ROOT/.gitops" "$path/.gitops"
        case "$SCENARIO:$path" in
          backup_chart_newer:*|backup_image_newer:*|partial_pin:*)
            field=chartVersion; pin=1.2.4
            [ "$SCENARIO" != backup_image_newer ] || field=imageTag
            [ "$SCENARIO" != partial_pin ] || pin=1.2.3
            sed "s/$field: 1.2.2/$field: $pin/" \
              "$path/.gitops/cells/civo-sandbox-use1-backup/values.yaml" >"$STATE_DIR/new-values"
            cp "$STATE_DIR/new-values" "$path/.gitops/cells/civo-sandbox-use1-backup/values.yaml"
            ;;
          serving_pins_newer:*wave-2-*)
            sed 's/1.2.2/1.2.4/g' "$path/.gitops/cells/civo-sandbox-use1-serving/values.yaml" >"$STATE_DIR/new-values"
            cp "$STATE_DIR/new-values" "$path/.gitops/cells/civo-sandbox-use1-serving/values.yaml"
            ;;
          resume_wave2_main_partial:*wave-2-*)
            # A checkout of main must preserve its partly pinned serving values.
            sed 's/chartVersion: 1\.2\.2/chartVersion: 1.2.3/' \
              "$path/.gitops/cells/civo-sandbox-use1-serving/values.yaml" >"$STATE_DIR/new-values"
            cp "$STATE_DIR/new-values" "$path/.gitops/cells/civo-sandbox-use1-serving/values.yaml"
            ;;
          production_backup_at_target:*)
            sed 's/1\.2\.2/1.2.3/g' \
              "$path/.gitops/cells/civo-sandbox-use1-backup/values.yaml" >"$STATE_DIR/new-values"
            cp "$STATE_DIR/new-values" "$path/.gitops/cells/civo-sandbox-use1-backup/values.yaml"
            ;;
          production_pins_newer:*wave-2-*)
            sed 's/1\.2\.1/1.2.4/g' "$path/.gitops/cells/civo-prod-use1-serving/values.yaml" >"$STATE_DIR/new-values"
            cp "$STATE_DIR/new-values" "$path/.gitops/cells/civo-prod-use1-serving/values.yaml"
            ;;
        esac
        printf '%s\n' "$path" >>"$STATE_DIR/worktrees"
        ;;
      remove)
        path=$3
        find "$path" -depth -mindepth 1 -delete
        rmdir "$path"
        ;;
      *) exit 64 ;;
    esac
    ;;
  config)
    case "$*" in
      *user.email*) printf 'operator@example.invalid\n' ;;
      *user.name*) printf 'Fixture Operator\n' ;;
      *) exit 64 ;;
    esac
    ;;
  *) printf 'unhandled git: %s\n' "$*" >&2; exit 64 ;;
esac
EOF_GIT

cat >"$STUB_BIN/gh" <<'EOF_GH'
#!/usr/bin/env bash
set -euo pipefail
printf 'gh' >>"$TEST_LOG"
printf ' <%s>' "$@" >>"$TEST_LOG"
printf '\n' >>"$TEST_LOG"
# one_shot_reads: the first read that reaches each key fails as a GitHub outage
# does: an error on standard error, nothing on standard output, exit 1.
fail_once() {
  if [ "$SCENARIO" = one_shot_reads ] && [ ! -f "$STATE_DIR/failed-$1" ]; then
    touch "$STATE_DIR/failed-$1"
    printf 'HTTP 502: fixture bad gateway\n' >&2
    exit 1
  fi
}
case "$1 $2" in
  'auth status') ;;
  'api repos/{owner}/{repo}')
    [ "$*" = 'api repos/{owner}/{repo} --jq .full_name' ] || exit 64
    fail_once repository-name
    if [ "$SCENARIO" = repository_unnamed ]; then printf 'not a repository name\n'; exit 0; fi
    printf 'fixture/repo\n'
    ;;
  'release view')
    fail_once release-view
    printf '{"tagName":"v1.2.3","isDraft":false}\n'
    ;;
  'run list')
    case "$*" in
      *release.yml*)
        if [ "$SCENARIO" = release_missing ]; then printf '[]\n'; exit 0; fi
        if [ "$SCENARIO" = one_shot_reads ]; then
          # After the failed first read, GitHub lists no run, then the run
          # still in progress, and only then the completed run.
          fail_once release-run
          printf 'read\n' >>"$STATE_DIR/release-reads"
          case "$(wc -l <"$STATE_DIR/release-reads" | tr -d ' ')" in
            1) printf '[]\n'; exit 0 ;;
            2) printf '[{"status":"in_progress","conclusion":"","headSha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","event":"push"}]\n'; exit 0 ;;
          esac
        fi
        conclusion=success
        [ "$SCENARIO" != release_failure ] || conclusion=failure
        event=push
        if [ "$SCENARIO" = release_dispatch_first ] && [[ " $* " != *' --event push '* ]]; then
          # The newest tag run is a successful manual dispatch. With limit 1,
          # the older successful push appears only when the query filters it.
          event=workflow_dispatch
        fi
        printf '[{"status":"completed","conclusion":"%s","headSha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","event":"%s"}]\n' "$conclusion" "$event"
        ;;
      *ci.yml*)
        [[ " $* " = *' --branch main '* ]] && [[ " $* " = *' --event push '* ]] || exit 64
        if [ "$SCENARIO" = slow_ci ]; then /bin/sleep 3; fi
        if [[ " $* " != *' --commit '* ]]; then
          [[ "$SCENARIO" = postmerge_cancelled* ]] || exit 64
          [[ " $* " = *' --json headSha,status,conclusion,createdAt '* ]] || exit 64
          touch "$STATE_DIR/descendant_listed"
          rm -f "$STATE_DIR/descendant_fetched"
          if [ "$SCENARIO" = postmerge_cancelled_history ] && [[ " $* " = *' --limit 100 '* ]]; then
            # Recent reruns of the cancelled own head can fill a result window;
            # equality must not count and older coverage must still be searched.
            jq -n --arg roll "$ROLL_OID" '[range(100) | {
              headSha: $roll, status: "completed", conclusion: "cancelled", createdAt: "2026-09-29T00:04:00Z"
            }]'
            exit
          fi
          status=completed conclusion=success
          case "$SCENARIO" in
            postmerge_cancelled_failure) conclusion=failure ;;
            postmerge_cancelled_again) conclusion=cancelled ;;
            postmerge_cancelled_wait)
              polled="$STATE_DIR/descendant_polled-$(cat "$STATE_DIR/cell")"
              if [ ! -f "$polled" ]; then
                touch "$polled"
                status=in_progress conclusion=''
              fi
              ;;
            postmerge_cancelled_timed_out) conclusion=timed_out ;;
            postmerge_cancelled_again_rerun)
              # The newest descendant was cancelled; its re-run then passes.
              polled="$STATE_DIR/descendant_polled-$(cat "$STATE_DIR/cell")"
              if [ ! -f "$polled" ]; then
                touch "$polled"
                conclusion=cancelled
              fi
              ;;
          esac
          # Deliberately out of creation order: an older green descendant must
          # not hide the newest descendant's pending or failed state. A newer
          # unrelated green run must be rejected by the ancestry check.
          jq -n --arg roll "$ROLL_OID" --arg head "$DESCENDANT_OID" \
            --arg older "$OLDER_DESCENDANT_OID" --arg unrelated "$UNRELATED_OID" \
            --arg status "$status" --arg conclusion "$conclusion" --arg scenario "$SCENARIO" '[
              {headSha: $older, status: "completed", conclusion: "success", createdAt: "2026-09-29T00:01:00Z"},
              {headSha: $roll, status: "completed", conclusion: "cancelled", createdAt: "2026-09-29T00:00:00Z"},
              {headSha: $head, status: $status, conclusion: $conclusion, createdAt: "2026-09-29T00:02:00Z"},
              {headSha: $unrelated, status: "completed", conclusion: "success", createdAt: "2026-09-29T00:03:00Z"}
            ] | if $scenario == "postmerge_cancelled_unrelated" then
              map(select(.headSha == $roll or .headSha == $unrelated))
            elif $scenario == "postmerge_cancelled_missing" then [] else . end'
          exit
        fi
        [[ " $* " = *' --json headSha,status,conclusion,databaseId,attempt '* ]] || {
          printf 'own-run gh stub requires --json headSha,status,conclusion,databaseId,attempt\n' >&2
          exit 64
        }
        if [ "$SCENARIO" = transient_reads ] || [ "$SCENARIO" = ci_read_down ]; then
          # transient_reads: the train's first two own-run reads fail as a
          # GitHub outage does; later reads answer. ci_read_down: every one fails.
          printf 'read\n' >>"$STATE_DIR/ci-reads"
          if [ "$SCENARIO" = ci_read_down ] || [ "$(wc -l <"$STATE_DIR/ci-reads" | tr -d ' ')" -le 2 ]; then
            printf 'HTTP 502: fixture bad gateway\n' >&2
            exit 1
          fi
        fi
        status=completed conclusion=success attempt=1
        oid=cccccccccccccccccccccccccccccccccccccccc
        [[ "$SCENARIO" != postmerge_cancelled* ]] || conclusion=cancelled
        [[ "$SCENARIO" != postmerge_failure* ]] || conclusion=failure
        [ "$SCENARIO" != postmerge_timed_out ] || conclusion=timed_out
        [ "$SCENARIO" != postmerge_wrong_sha ] || oid=dddddddddddddddddddddddddddddddddddddddd
        if [ "$SCENARIO" = postmerge_failure_rerun ]; then
          # Both failures are polled twice; attempt 2 runs before failing,
          # and attempt 3 finally succeeds after the second operator re-run.
          polls="$STATE_DIR/own_polls-$(cat "$STATE_DIR/cell")"
          printf 'poll\n' >>"$polls"
          case "$(wc -l <"$polls" | tr -d ' ')" in
            1|2) ;;
            3) status=in_progress conclusion='' attempt=2 ;;
            4|5) attempt=2 ;;
            *) conclusion=success attempt=3 ;;
          esac
        fi
        jq -n --arg status "$status" --arg conclusion "$conclusion" --arg oid "$oid" \
          --argjson id "$CI_RUN_ID" --argjson attempt "$attempt" --arg scenario "$SCENARIO" \
          '[{status: $status, conclusion: $conclusion, headSha: $oid, event: "push", databaseId: $id, attempt: $attempt}] |
          if $scenario == "postmerge_failure_missing_id" then map(del(.databaseId))
          elif $scenario == "postmerge_failure_missing_attempt" then map(del(.attempt))
          else . end'
        ;;
      *) exit 64 ;;
    esac
    ;;
  'pr create')
    while [ "$#" -gt 0 ]; do
      if [ "$1" = --head ]; then printf '%s\n' "$2" >"$STATE_DIR/branch"; break; fi
      shift
    done
    printf 'https://github.com/fixture/repo/pull/42\n'
    ;;
  'pr checks')
    touch "$STATE_DIR/checks_seen"
    [[ " $* " = *' --json name,bucket,state,link '* ]] || {
      printf 'PR checks gh stub requires --json name,bucket,state,link\n' >&2
      exit 64
    }
    if [ "$SCENARIO" = transient_reads ] && [ ! -f "$STATE_DIR/checks_failed_once" ]; then
      # The train's first checks read fails as a GitHub outage does: an error
      # on standard error, nothing on standard output, exit 1.
      touch "$STATE_DIR/checks_failed_once"
      printf 'HTTP 502: fixture bad gateway\n' >&2
      exit 1
    fi
    if [ "$SCENARIO" = checks_transport_failure ]; then
      printf 'HTTP 503: fixture GitHub service unavailable\n' >&2
      exit 1
    fi
    if [ "$SCENARIO" = delayed_checks ] && [ ! -f "$STATE_DIR/registration_delayed" ]; then
      touch "$STATE_DIR/registration_delayed"
      printf "no checks reported on the '%s' branch\n" "$(cat "$STATE_DIR/branch")" >&2
      exit 1
    fi
    if [ "$SCENARIO" = delayed_required ] && [[ "$*" = *--required* ]] && [ ! -f "$STATE_DIR/registration_delayed" ]; then
      touch "$STATE_DIR/registration_delayed"
      printf "no required checks reported on the '%s' branch\n" "$(cat "$STATE_DIR/branch")" >&2
      exit 1
    fi
    checks='[{"name":"go","bucket":"pass","state":"SUCCESS"},{"name":"release-config","bucket":"pass","state":"SUCCESS"},{"name":"homebrew-formula","bucket":"pass","state":"SUCCESS"},{"name":"helm","bucket":"pass","state":"SUCCESS"},{"name":"avatar-renderer-portability (ubuntu-latest)","bucket":"pass","state":"SUCCESS"},{"name":"avatar-renderer-portability (ubuntu-24.04-arm)","bucket":"pass","state":"SUCCESS"}]'
    case "$SCENARIO" in
      check_failure) printf '%s\n' "$checks" | jq '.[0].bucket = "fail" | .[0].state = "FAILURE"' ;;
      check_failure_rerun)
        # Run CI_RUN_ID fails, is re-run, fails again and passes on the second
        # re-run. A poll is one read of all checks, then one of the required.
        polls="$STATE_DIR/pr_polls-$(cat "$STATE_DIR/cell")"
        [[ " $* " = *' --required '* ]] || printf 'poll\n' >>"$polls"
        bucket=pass state=SUCCESS job=1003
        case "$(wc -l <"$polls" | tr -d ' ')" in
          1|2) bucket=fail state=FAILURE job=1001 ;;
          3) bucket=pending state=IN_PROGRESS job=1002 ;;
          4) bucket=fail state=FAILURE job=1002 ;;
        esac
        printf '%s\n' "$checks" | jq --arg bucket "$bucket" --arg state "$state" \
          --arg link "https://github.com/fixture/repo/actions/runs/$CI_RUN_ID/job/$job" \
          '.[0] += {bucket: $bucket, state: $state, link: $link}'
        # gh exits 0 under --json whatever the checks' state.
        ;;
      checks_pending_exit8)
        # a gh that reports pending as 8; read_checks accepts it
        polls="$STATE_DIR/pr_polls-$(cat "$STATE_DIR/cell")"
        [[ " $* " = *' --required '* ]] || printf 'poll\n' >>"$polls"
        if [ "$(wc -l <"$polls" | tr -d ' ')" -eq 1 ]; then
          printf '%s\n' "$checks" | jq '.[0].bucket = "pending" | .[0].state = "PENDING"'
          exit 8
        fi
        printf '%s\n' "$checks"
        ;;
      check_failure_partial_rerun)
        # go-rest fails first; the go aggregator that needs it fails when the
        # run ends. While go-rest runs again, gh still shows go's old failure:
        # go's new job has not started. go-rest is not a required check.
        polls="$STATE_DIR/pr_polls-$(cat "$STATE_DIR/cell")"
        only_required=false
        if [[ " $* " = *' --required '* ]]; then only_required=true; else printf 'poll\n' >>"$polls"; fi
        printf '%s\n' "$checks" | jq --argjson poll "$(wc -l <"$polls" | tr -d ' ')" \
          --argjson only_required "$only_required" --arg runs "https://github.com/fixture/repo/actions/runs/$CI_RUN_ID" '
          if $poll >= 4 then . else
            (if $poll == 1 then del(.[0])
              else .[0] += {bucket: "fail", state: "FAILURE", link: ($runs + "/job/3002")} end) |
            if $only_required then . else
              . + [{name: "go-rest"} + (if $poll == 3
                then {bucket: "pending", state: "IN_PROGRESS", link: ($runs + "/job/3003")}
                else {bucket: "fail", state: "FAILURE", link: ($runs + "/job/3001")} end)]
            end
          end'
        ;;
      check_failure_wait)
        # A check outside the required floor fails and is never re-run.
        if [[ " $* " = *' --required '* ]]; then
          printf '%s\n' "$checks"
        else
          printf '%s\n' "$checks" | jq --arg link "https://github.com/fixture/repo/actions/runs/$CI_RUN_ID/job/2001" \
            '. + [{name: "static-analysis", bucket: "fail", state: "FAILURE", link: $link}]'
        fi
        ;;
      check_failure_foreign_link|check_timed_out|check_cancelled)
        bucket=fail state=FAILURE repo=https://github.com/fixture/repo
        [ "$SCENARIO" != check_failure_foreign_link ] || repo=https://github.com/fixture/other
        [ "$SCENARIO" != check_timed_out ] || state=TIMED_OUT
        [ "$SCENARIO" != check_cancelled ] || { bucket=cancel; state=CANCELLED; }
        printf '%s\n' "$checks" | jq --arg bucket "$bucket" --arg state "$state" \
          --arg link "$repo/actions/runs/$CI_RUN_ID/job/1001" \
          '.[0] += {bucket: $bucket, state: $state, link: $link}'
        ;;
      required_skipped)
        if [[ " $* " = *' --required '* ]]; then
          printf '%s\n' "$checks" | jq '.[0] += {bucket: "skipping", state: "SKIPPED"}'
        else
          printf '%s\n' "$checks"
        fi
        ;;
      missing_matrix) printf '%s\n' "$checks" | jq '.[0:5]' ;;
      required_pending)
        # gh exits 0 under --json whatever the checks' state.
        printf '%s\n' "$checks" | jq '.[0].bucket = "pending" | .[0].state = "PENDING"'
        exit 0
        ;;
      *) printf '%s\n' "$checks" ;;
    esac
    ;;
  'pr view')
    oid=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    if [ "$SCENARIO" = moved_head ] && [ -f "$STATE_DIR/checks_seen" ]; then
      oid=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
    fi
    state=MERGED
    if [ "$(cat "$STATE_DIR/cell")" = civo-sandbox-use1-backup ]; then
      if [ ! -f "$STATE_DIR/merged-civo-sandbox-use1-backup" ]; then
        fail_once pr-view-head
      else
        # After the backup cell's merge. one_shot_reads: the first read fails,
        # and the next still shows the pull request open, as GitHub can for a
        # moment. merged_pr_read_down: every read fails.
        fail_once pr-view-merged
        if [ "$SCENARIO" = merged_pr_read_down ]; then
          printf 'HTTP 502: fixture bad gateway\n' >&2
          exit 1
        fi
        if [ "$SCENARIO" = one_shot_reads ] && [ ! -f "$STATE_DIR/pr_shown_open" ]; then
          touch "$STATE_DIR/pr_shown_open"
          state=OPEN
        fi
      fi
    fi
    printf '{"baseRefName":"main","headRefOid":"%s","state":"%s","mergeCommit":{"oid":"cccccccccccccccccccccccccccccccccccccccc"}}\n' "$oid" "$state"
    ;;
  'pr merge') touch "$STATE_DIR/merged" "$STATE_DIR/merged-$(cat "$STATE_DIR/cell")"; printf 'merged\n' ;;
  *) printf 'unhandled gh: %s\n' "$*" >&2; exit 64 ;;
esac
EOF_GH

cat >"$STUB_BIN/kubectl" <<'EOF_KUBECTL'
#!/usr/bin/env bash
set -euo pipefail
printf 'kubectl' >>"$TEST_LOG"
printf ' <%s>' "$@" >>"$TEST_LOG"
printf '\n' >>"$TEST_LOG"
version=1.2.3
case "$SCENARIO:$*" in
  backup_live_newer:*witself-civo-sandbox-use1-backup*) version=1.2.4 ;;
  serving_live_newer:*witself-civo-sandbox-use1-serving*) version=1.2.4 ;;
  production_live_newer:*witself-civo-prod-use1-serving*) version=1.2.4 ;;
  concurrent_live:*) [ ! -f "$STATE_DIR/checks_seen" ] || version=1.2.4 ;;
esac
cell=$(printf '%s\n' "$*" | sed -nE 's/.*--context witself-([a-z0-9-]+).*/\1/p')
# After the backup cell's merge, its only reads are its Argo wait's. Each
# branch counts the reads it intercepts in argo-reads.
# transient_reads: the first two Application reads fail as an unreachable API
# server does (an error on standard error, nothing on standard output, exit 1).
# argo_read_down: every pod list read fails as a kubectl list read does when
# its request fails: the error, an empty List on standard output, exit 1.
# argo_read_interrupted: every Application read exits 130, as run_before does
# when the operator presses Ctrl-C.
if [ "$cell" = civo-sandbox-use1-backup ] && [ -f "$STATE_DIR/merged-$cell" ]; then
  case "$SCENARIO:$*" in
    transient_reads:*'get applications.argoproj.io witself-server '*)
      printf 'read\n' >>"$STATE_DIR/argo-reads"
      if [ "$(wc -l <"$STATE_DIR/argo-reads" | tr -d ' ')" -le 2 ]; then
        printf 'Unable to connect to the server: dial tcp: i/o timeout\n' >&2
        exit 1
      fi
      ;;
    argo_read_down:*'get pods -l '*)
      printf 'read\n' >>"$STATE_DIR/argo-reads"
      printf '{"apiVersion":"v1","items":[],"kind":"List","metadata":{"resourceVersion":""}}\n'
      printf 'Unable to connect to the server: dial tcp: i/o timeout\n' >&2
      exit 1
      ;;
    argo_read_interrupted:*'get applications.argoproj.io witself-server '*)
      printf 'read\n' >>"$STATE_DIR/argo-reads"
      exit 130
      ;;
  esac
fi
image="ghcr.io/witwave-ai/witself-server:$version"
if [[ "$SCENARIO" = digest_* ]] && { [ "$SCENARIO" != digest_from_tag ] || [ -f "$STATE_DIR/merged-$cell" ]; }; then
  digest=$OLD_DIGEST
  if [ -f "$STATE_DIR/merged-$cell" ]; then
    digest=$BACKUP_DIGEST
    # Wave two is whichever serving cell the train selected.
    [ "$cell" = civo-sandbox-use1-backup ] || digest=$SERVING_DIGEST
  elif [ "$SCENARIO" = digest_concurrent_live ] && [ -f "$STATE_DIR/checks_seen" ]; then
    digest=$SERVING_DIGEST
  fi
  image="ghcr.io/witwave-ai/witself-server@$digest"
fi
case "$SCENARIO:$cell" in
  resume_success:civo-sandbox-use1-backup|resume_digest_kept:civo-sandbox-use1-backup|resume_first_digest*:civo-sandbox-use1-backup)
    image="ghcr.io/witwave-ai/witself-server@$BACKUP_DIGEST"
    ;;
esac
case "$*" in
  *'get ns argocd'*)
    if [ "$SCENARIO" = one_shot_reads ] && [ ! -f "$STATE_DIR/ns_failed" ]; then
      # The first cell's API server cannot be reached once.
      touch "$STATE_DIR/ns_failed"
      printf 'Unable to connect to the server: dial tcp: i/o timeout\n' >&2
      exit 1
    fi
    printf '{"metadata":{"name":"argocd"}}\n'
    ;;
  *'get application'*|*'get applications'*|*'get app '*)
    if [ "$SCENARIO" = slow_argo ] && [ -f "$STATE_DIR/merged" ]; then /bin/sleep 3; fi
    revision=$version
    if [[ "$SCENARIO" = digest_bare_* ]] && [ ! -f "$STATE_DIR/merged-$cell" ]; then revision=1.2.2; fi
    [ "$SCENARIO" != argo_timeout ] || revision=1.2.2
    # Label the Application with the cell named by the kube context, as the live
    # platform chart does; the train binds every live read to that label.
    cell_label=$(printf '%s\n' "$*" | sed -nE 's/.*--context witself-([a-z0-9-]+).*/\1/p')
    printf '{"metadata":{"labels":{"witself.io/cell":"%s"}},"status":{"sync":{"status":"Synced","revision":"%s"},"health":{"status":"Healthy"}}}\n' "$cell_label" "$revision"
    ;;
  *'get pods -l app.kubernetes.io/name in (witself-server,witself-worker),app.kubernetes.io/instance=witself-server'*)
    if [ "$SCENARIO" = malformed_running_inventory ]; then
      printf '{"items":[{"spec":{"containers":[{"name":"witself-server","image":"ghcr.io/witwave-ai/witself-server:1.2.3"}]},"status":{"containerStatuses":false}}]}\n'
      exit
    fi
    spec_version=$version; running_version=$version
    [ "$SCENARIO" != newer_pod_spec ] || spec_version=1.2.4
    [ "$SCENARIO" != newer_running_image ] || running_version=1.2.4
    spec_image="ghcr.io/witwave-ai/witself-server:$spec_version"
    running_image="ghcr.io/witwave-ai/witself-server:$running_version"
    image_id=''
    if [[ "$SCENARIO" = digest_* ]]; then
      spec_image=$image; running_image=$image
      if [ -f "$STATE_DIR/merged-$cell" ]; then
        # Container runtimes can retain a tag in status.image after a digest
        # pull. Certify these pods using the runtime's imageID instead.
        running_image="ghcr.io/witwave-ai/witself-server:1.2.2"
        image_id=$image
        case "$SCENARIO" in
          digest_pod_spec_mismatch) spec_image="ghcr.io/witwave-ai/witself-server@$OLD_DIGEST" ;;
          digest_pod_status_mismatch) image_id="ghcr.io/witwave-ai/witself-server@$OLD_DIGEST" ;;
          digest_tag_mismatch) spec_image="ghcr.io/witwave-ai/witself-server:$version"; running_image=$spec_image ;;
        esac
      fi
    fi
    if [[ "$SCENARIO" = digest_bare_* ]]; then
      running_image=$CONFIG_DIGEST
      image_id=$image
    fi
    case "$SCENARIO:$cell" in
      resume_success:civo-sandbox-use1-backup|resume_digest_kept:civo-sandbox-use1-backup|resume_first_digest*:civo-sandbox-use1-backup)
        spec_image=$image; running_image=$image
        ;;
    esac
    jq -n --arg spec_image "$spec_image" --arg running_image "$running_image" --arg image_id "$image_id" \
      --arg scenario "$SCENARIO" --arg unknown_digest "$CONFIG_DIGEST" '{items: [
      ("witself-server", "witself-worker") as $name | {
        metadata: {name: ($name + "-pod"), labels: {
          "app.kubernetes.io/name": $name, "app.kubernetes.io/instance": "witself-server",
          "app.kubernetes.io/component": (if $name == "witself-worker" then "worker" else "server" end)
        }},
        spec: {containers: [{name: $name, image: $spec_image}]},
        status: {phase: "Running", conditions: [{type: "Ready", status: "True"}],
          containerStatuses: [{name: $name, image: $running_image,
            imageID: (if $image_id != "" and $name == "witself-worker" then "docker-pullable://" + $image_id else $image_id end),
            ready: true, state: {running: {}}}]}
      }
    ]} |
      # Keep the server valid so it cannot hide a bad worker status.
      if $scenario == "digest_bare_unknown" then
        .items[1].status.containerStatuses[0].imageID = ("ghcr.io/witwave-ai/witself-server@" + $unknown_digest)
      elif $scenario == "digest_bare_missing" then
        del(.items[1].status.containerStatuses[0].imageID)
      elif $scenario == "digest_bare_malformed" then
        .items[1].status.containerStatuses[0].imageID = ("bad reference@" + $unknown_digest)
      else . end'
    ;;
  *'get deployments -l app.kubernetes.io/name in (witself-server,witself-worker),app.kubernetes.io/instance=witself-server'*)
    [ "$SCENARIO" != newer_deployment ] || image="ghcr.io/witwave-ai/witself-server:1.2.4"
    if [ "$SCENARIO" = digest_deployment_mismatch ] && [ -f "$STATE_DIR/merged-$cell" ]; then
      image="ghcr.io/witwave-ai/witself-server@$OLD_DIGEST"
    fi
    jq -n --arg image "$image" '{items: [
      ("witself-server", "witself-worker") as $name | {
        metadata: {name: $name, generation: 1},
        spec: {replicas: 1, selector: {matchLabels: ({
          "app.kubernetes.io/name": $name, "app.kubernetes.io/instance": "witself-server"
        } + if $name == "witself-worker" then {"app.kubernetes.io/component": "worker"} else {} end)},
        template: {spec: {containers: [
          {name: $name, image: $image}
        ]}}},
        status: {observedGeneration: 1, replicas: 1, updatedReplicas: 1, readyReplicas: 1, availableReplicas: 1}
      }
    ]}'
    ;;
  *) printf 'unhandled kubectl: %s\n' "$*" >&2; exit 64 ;;
esac
EOF_KUBECTL

cat >"$STUB_BIN/curl" <<'EOF_CURL'
#!/usr/bin/env bash
set -euo pipefail
printf 'curl' >>"$TEST_LOG"
printf ' <%s>' "$@" >>"$TEST_LOG"
printf '\n' >>"$TEST_LOG"
case "${!#}" in */v1/version) ;; *) printf 'unexpected curl URL\n' >&2; exit 97 ;; esac
if [ "$SCENARIO" = one_shot_reads ]; then
  # The first read before the train and the first after both merges fail as
  # curl does when the connection is refused: exit 7.
  moment=before
  [ ! -f "$STATE_DIR/merged-civo-sandbox-use1-serving" ] || moment=after
  if [ ! -f "$STATE_DIR/curl_failed-$moment" ]; then
    touch "$STATE_DIR/curl_failed-$moment"
    printf 'curl: (7) Failed to connect to fixture port 443: Connection refused\n' >&2
    exit 7
  fi
fi
# Fixture hosts are api.<cell>.invalid. Answer for the cell that the requested
# host names: its own older release until that cell has been rolled. A URL taken
# from another cell's values can then never certify the serving wave.
host_cell=$(printf '%s\n' "${!#}" | sed -nE 's#^https://api\.([a-z0-9-]+)\.invalid/v1/version$#\1#p')
version=1.2.2
[ "$host_cell" != civo-prod-use1-serving ] || version=1.2.1
if [ -n "$host_cell" ] && [ -f "$STATE_DIR/cell" ] && [ "$(cat "$STATE_DIR/cell")" = "$host_cell" ]; then version=1.2.3; fi
if [ "$host_cell" = civo-sandbox-use1-serving ] &&
  [[ "$SCENARIO" = resume_wave2_* || "$SCENARIO" = wave2_merged_no_resume ]]; then
  version=1.2.3
  case "$SCENARIO" in
    resume_wave2_serving_lower)
      if [ ! -f "$STATE_DIR/serving_version_read" ]; then
        touch "$STATE_DIR/serving_version_read"
        version=1.2.2
      fi
      ;;
    resume_wave2_serving_newer) version=1.2.4 ;;
    resume_wave2_main_partial) version=1.2.2 ;;
  esac
fi
printf '{"version":"%s"}\n' "$version"
EOF_CURL

cat >"$STUB_BIN/yq" <<'EOF_YQ'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
  *'-o=json .apps.witselfServer'*) exec "$ROLL_TRAIN_REAL_YQ" "$@" ;;
  *'.cell.apiHost'*)
    file=${!#}
    if [[ "$file" = - || "$file" = .* ]]; then
      awk '/apiHost:/ { print $2; found=1 } END { if (!found) exit 65 }'
    else
      awk '/apiHost:/ { print $2; found=1 } END { if (!found) exit 65 }' "$file"
    fi
    ;;
  *'.apps.witselfServer.chartVersion'*|*'.apps.witselfServer.imageTag'*)
    field=${2##*.}
    awk -v field="$field:" '$1 == field { print $2; found=1 } END { if (!found) exit 65 }' "${!#}"
    ;;
  *'.apps.witselfServer.namespace'*) printf 'witself\n' ;;
  *'.apps.witselfServer.worker.enabled | select(tag == "!!bool") | to_string'*)
    exec "$ROLL_TRAIN_REAL_YQ" "$@"
    ;;
  *) printf 'unhandled yq: %s\n' "$*" >&2; exit 64 ;;
esac
EOF_YQ

cat >"$STUB_BIN/witself-infra" <<'EOF_INFRA'
#!/usr/bin/env bash
set -euo pipefail
printf 'witself-infra' >>"$TEST_LOG"
printf ' <%s>' "$@" >>"$TEST_LOG"
printf '\n' >>"$TEST_LOG"
record() { printf '{"name":"%s","state":"%s","latency_ms":1,"checked_at":"2026-10-01T00:00:00Z"}\n' "$1" "$2"; }
if [ "$#" -ne 4 ] || [ "$1 $2 $3" != 'health --json -cell' ]; then
  # The whole operator inventory also holds an entry that no up has registered
  # yet, as on provisioning day: a report over every entry fails.
  record cell-not-yet-registered down
  record control-plane:cp.invalid ok
  printf 'witself-infra: one or more health targets are not ok: 1 of 2 targets\n' >&2
  exit 1
fi
case "$SCENARIO:$4" in
  health_cell_absent:civo-sandbox-use1-serving)
    printf 'witself-infra: cell "%s" is not in the infra inventory\n' "$4" >&2
    exit 1
    ;;
  health_cell_down:civo-sandbox-use1-serving)
    # The cell is reachable but not ok, which stops at once; the scenario
    # name predates the health re-run.
    record "$4" degraded
    record control-plane:cp.invalid ok
    printf 'witself-infra: one or more health targets are not ok: 1 of 2 targets\n' >&2
    exit 1
    ;;
  health_cell_flaky:civo-sandbox-use1-serving)
    if [ ! -f "$STATE_DIR/serving_health_failed" ]; then
      touch "$STATE_DIR/serving_health_failed"
      record "$4" timeout
      record control-plane:cp.invalid ok
      printf 'witself-infra: one or more health targets are not ok: 1 of 2 targets\n' >&2
      exit 1
    fi
    ;;
  health_degraded_and_down:civo-sandbox-use1-serving)
    record "$4" degraded
    record control-plane:cp.invalid down
    printf 'witself-infra: one or more health targets are not ok: 2 of 2 targets\n' >&2
    exit 1
    ;;
  health_timeout_other_error:civo-sandbox-use1-serving)
    record "$4" timeout
    record control-plane:cp.invalid ok
    printf 'witself-infra: health report unavailable\n' >&2
    exit 1
    ;;
  health_cell_unreachable:civo-sandbox-use1-serving)
    record "$4" down
    record control-plane:cp.invalid ok
    printf 'witself-infra: one or more health targets are not ok: 1 of 2 targets\n' >&2
    exit 1
    ;;
  health_inventory_missing:*)
    # The start of the real message; the train must stop on any text but the
    # exact refusal, so the rest of it does not matter here.
    printf 'witself-infra: no config file at /nonexistent/infra.yaml\n' >&2
    exit 1
    ;;
esac
record "$4" ok
record control-plane:cp.invalid ok
EOF_INFRA

cat >"$STUB_BIN/sleep" <<'EOF_SLEEP'
#!/usr/bin/env bash
exec /bin/sleep "$@"
EOF_SLEEP

cat >"$FIXTURE_ROOT/scripts/roll-cell.sh" <<'EOF_ROLL_CELL'
#!/usr/bin/env bash
set -euo pipefail
printf 'roll-cell' >>"$TEST_LOG"
printf ' <%s>' "$@" >>"$TEST_LOG"
printf '\n' >>"$TEST_LOG"
if [ "$SCENARIO" = evidence_ages_out ] && [ "$1" = civo-sandbox-use1-serving ]; then
  printf 'roll-cell: backup evidence exceeds max age at wave 2\n' >&2
  exit 1
fi
printf '%s\n' "$1" >"$STATE_DIR/cell"
if [[ "$SCENARIO" = digest_* ]]; then
  pin=$BACKUP_DIGEST
  [ "$1" = civo-sandbox-use1-backup ] || pin=$SERVING_DIGEST
  PIN=$pin "$ROLL_TRAIN_REAL_YQ" -i '
    .apps.witselfServer.chartVersion = "1.2.3" |
    .apps.witselfServer.imageTag = "1.2.3" |
    .apps.witselfServer.imageDigest = strenv(PIN)
  ' ".gitops/cells/$1/values.yaml"
fi
EOF_ROLL_CELL

# Stands in for scripts/nearest-application-run.sh, which has its own test. The train asks it
# about the newest later commit whose run is green, when the roll commit's own run was cancelled.
cat >"$FIXTURE_ROOT/scripts/nearest-application-run.sh" <<'EOF_NEAREST'
#!/usr/bin/env bash
set -euo pipefail
printf 'nearest-application-run' >>"$TEST_LOG"
printf ' <%s>' "$@" >>"$TEST_LOG"
printf '\n' >>"$TEST_LOG"
[ "$#" = 3 ] && [ "$1" = "$DESCENDANT_OID" ] && [ "$2" = --repo ] && [ "$3" = fixture/repo ] || exit 64
case "$SCENARIO" in
  postmerge_cancelled_lane)
    # The later commit's run took a lane, and the walk below it meets the cancelled run.
    printf "nearest-application-run: FAIL ci on %s is 'completed cancelled' (run %s)\n" "${ROLL_OID:0:8}" "$CI_RUN_ID" >&2
    exit 1
    ;;
  postmerge_cancelled_lane_above_full)
    # The later commit's run took a lane; the commit below it ran the product's own checks.
    printf 'nearest-application-run: stepped over %s (app-only, CI run 7)\n' "${DESCENDANT_OID:0:8}" >&2
    printf 'nearest-application-run: PASS commit=%s run=6 stepped_over=1\n' "$OLDER_DESCENDANT_OID"
    ;;
  postmerge_cancelled_below)
    # The product's own checks ran only at a commit that does not contain the roll.
    printf 'nearest-application-run: PASS commit=%s run=5 stepped_over=2\n' "$BELOW_OID"
    ;;
  postmerge_cancelled_unreadable)
    printf 'nearest-application-run: PASS commit=%s run=8\n' "$DESCENDANT_OID"
    ;;
  postmerge_cancelled_failed_answer)
    # A whole answer from a run of the script that then failed is no answer.
    printf 'nearest-application-run: PASS commit=%s run=8 stepped_over=0\n' "$DESCENDANT_OID"
    exit 1
    ;;
  postmerge_cancelled_note_before)
    # The answer is the script's whole output: a line before it makes it another answer.
    printf 'a note\n'
    printf 'nearest-application-run: PASS commit=%s run=8 stepped_over=0\n' "$DESCENDANT_OID"
    ;;
  postmerge_cancelled_word_after)
    printf 'nearest-application-run: PASS commit=%s run=8 stepped_over=0 and more\n' "$DESCENDANT_OID"
    ;;
  *) printf 'nearest-application-run: PASS commit=%s run=8 stepped_over=0\n' "$DESCENDANT_OID" ;;
esac
EOF_NEAREST
chmod +x "$STUB_BIN/"* "$FIXTURE_ROOT/scripts/roll-cell.sh" "$FIXTURE_ROOT/scripts/nearest-application-run.sh"

export FIXTURE_ROOT STATE_DIR
export PATH="$STUB_BIN:$ORIGINAL_PATH"
export TEST_LOG="$TEST_ROOT/calls"
export SCENARIO=success

reset_case() {
  find "$STATE_DIR" -depth -mindepth 1 -delete
  if [ -d "$TEST_ROOT/work" ]; then
    find "$TEST_ROOT/work" -depth -mindepth 1 -delete
    rmdir "$TEST_ROOT/work"
  fi
  : >"$TEST_LOG"
  SCENARIO=success
  for cell in "$BACKUP" "$SERVING" "$PRODUCTION"; do
    "$ROLL_TRAIN_REAL_YQ" -i 'del(.apps.witselfServer.imageDigest)' "$FIXTURE_ROOT/.gitops/cells/$cell/values.yaml"
  done
}

pin_fixture_cells() {
  for cell in "$BACKUP" "$SERVING" "$PRODUCTION"; do
    "$ROLL_TRAIN_REAL_YQ" -i '.apps.witselfServer.imageDigest = strenv(OLD_DIGEST)' "$FIXTURE_ROOT/.gitops/cells/$cell/values.yaml"
  done
}

expect_failure() {
  local result=0
  bash "$TRAIN" "$@" >"$TEST_ROOT/output" 2>&1 || result=$?
  [ "$result" -ne 0 ] || fail "expected refusal: $*"
}

assert_no_wave() {
  if grep -Eq '^(roll-cell|git.*<(worktree|commit|push)>|gh <pr> <(create|merge)>)' "$TEST_LOG"; then
    fail 'refusal performed a wave mutation'
  fi
}

# Compare every recorded roll-cell call, in order, with the expected calls as
# whole lines. A missing, extra, reordered or changed argument fails, and so
# does a missing, repeated or out-of-order call.
assert_roll_cell_calls() {
  local label=$1 expected actual
  shift
  expected=$(printf '%s\n' "$@")
  actual=$(grep '^roll-cell ' "$TEST_LOG" || true)
  if [ "$actual" != "$expected" ]; then
    printf 'roll train test: expected roll-cell calls:\n%s\n' "$expected" >&2
    printf 'roll train test: recorded roll-cell calls:\n%s\n' "${actual:-<none>}" >&2
    fail "$label"
  fi
}

# When both waves merged, resume proves their roll commits and convergence
# without creating or cleaning up a wave worktree.
for scenario in resume_wave2_success resume_wave2_serving_lower; do
  reset_case
  SCENARIO=$scenario
  bash "$TRAIN" "$VERSION" --no-schema-change --resume --workdir "$TEST_ROOT/work" --poll-interval 1 \
    >"$TEST_ROOT/output" 2>&1 || fail "$scenario did not finish the train"
  grep -Fxq "roll-train: Resuming wave 1: $BACKUP already pins $VERSION on origin/main (roll commit $ROLL_OID); verifying instead of rolling" \
    "$TEST_ROOT/output" || fail "$scenario did not announce resumed wave 1"
  grep -Fxq "roll-train: Resuming wave 2: $SERVING already pins $VERSION on origin/main (roll commit $ROLL_OID); verifying instead of rolling" \
    "$TEST_ROOT/output" || fail "$scenario did not announce resumed wave 2"
  grep -Fxq "roll-train: --resume: $SERVING already pins $VERSION on origin/main; wave 2 will be verified, not rolled" \
    "$TEST_ROOT/output" || fail "$scenario did not choose wave 2 verification during preconditions"
  current=1.2.3
  [ "$scenario" != resume_wave2_serving_lower ] || current=1.2.2
  grep -Fxq "roll-train: Preconditions verified; serving version $current -> $VERSION" "$TEST_ROOT/output" \
    || fail "$scenario did not accept the expected serving precondition"
  grep -Fxq "git <log> <-1> <--format=%H> <eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee> <--> <.gitops/cells/$SERVING/values.yaml>" "$TEST_LOG" \
    || fail "$scenario did not find the last change of the serving values"
  grep -Fxq "git <show> <$ROLL_OID^:.gitops/cells/$SERVING/values.yaml>" "$TEST_LOG" \
    || fail "$scenario did not read the serving roll parent"
  if grep -Eq '^(roll-cell|gh <pr>)|^git .*<(worktree|commit|push|ls-remote|switch|update-ref)>' "$TEST_LOG"; then
    fail "$scenario mutated or cleaned up an already merged wave"
  fi
  [ "$(grep -Fxc "roll-train: Post-merge CI verified: $ROLL_OID" "$TEST_ROOT/output")" -eq 2 ] \
    || fail "$scenario did not verify post-merge CI twice"
  # The roll commit's own green run decides: no later run is listed or asked about.
  if grep -Fq 'createdAt' "$TEST_LOG" || grep -Fq 'nearest-application-run <' "$TEST_LOG"; then
    fail "$scenario read a later run although the roll commit's own run was green"
  fi
  grep -Fq "roll-train: CELL $BACKUP VERIFIED:" "$TEST_ROOT/output" \
    || fail "$scenario did not verify the backup cell"
  grep -Fq "roll-train: CELL $SERVING VERIFIED:" "$TEST_ROOT/output" \
    || fail "$scenario did not verify the serving cell"
  awk -v backup="<witself-$BACKUP>" -v serving="<witself-$SERVING>" '
    /^kubectl/ && index($0, backup) && /<get> <deployments>/ { verified++ }
    /^kubectl/ && index($0, serving) && /applications.argoproj.io/ {
      if (verified < 1) exit 1
      serving_seen=1
    }
    END { if (!serving_seen) exit 1 }
  ' "$TEST_LOG" || fail "$scenario checked serving Argo before backup verification"
  grep -Fxq 'roll-train: Serving /v1/version: {"version":"1.2.3"}' "$TEST_ROOT/output" \
    || fail "$scenario did not verify the final serving version"
  [ "$(grep '^witself-infra ' "$TEST_LOG")" = "$(printf 'witself-infra <health> <--json> <-cell> <%s>\n' "$BACKUP" "$SERVING")" ] \
    || fail "$scenario did not check health in wave order"
  grep -Eq "^roll-train: Both waves verified at $VERSION\. Run record: /" "$TEST_ROOT/output" \
    || fail "$scenario changed the checked success line"
  [ ! -e "$STATE_DIR/worktrees" ] || fail "$scenario created a worktree"
done
printf 'roll train test: resume_wave2_success and resume_wave2_serving_lower verify both merged waves without writes or cleanup\n'

reset_case
SCENARIO=resume_wave2_main_partial
expect_failure "$VERSION" --no-schema-change --resume --workdir "$TEST_ROOT/work" --poll-interval 1
if grep -Fq 'roll-train: --resume:' "$TEST_ROOT/output"; then
  fail 'resume_wave2_main_partial selected resume with only one serving pin at the target'
fi
grep -Fq "roll-train: CELL $BACKUP VERIFIED:" "$TEST_ROOT/output" \
  || fail 'resume_wave2_main_partial did not verify wave 1 first'
[ "$(grep -Fc 'git <worktree> <add>' "$TEST_LOG")" -eq 1 ] \
  || fail 'resume_wave2_main_partial did not take the normal wave 2 roll path'
grep -Fxq "roll-train: ERROR: $SERVING desired chartVersion '1.2.3' must be strictly lower than 1.2.3; inspect already or partly pinned cells manually" "$TEST_ROOT/output" \
  || fail 'resume_wave2_main_partial missed the existing partial-pin roll guard'
grep -Fxq "roll-train: stopped during wave 2 ($SERVING): version guards (exit 1)." "$TEST_ROOT/output" \
  || fail 'resume_wave2_main_partial stopped outside the normal wave 2 version guards'
if grep -Eq '^(roll-cell|gh <pr>|witself-infra)' "$TEST_LOG"; then
  fail 'resume_wave2_main_partial rolled pins or checked health after refusal'
fi
printf 'roll train test: resume_wave2_main_partial takes the normal wave 2 path and stops at the partial-pin guard\n'

reset_case
SCENARIO=resume_wave2_serving_newer
expect_failure "$VERSION" --no-schema-change --resume --workdir "$TEST_ROOT/work" --poll-interval 1
grep -Fxq "roll-train: ERROR: serving version '1.2.4' must equal or be lower than 1.2.3 to verify an already merged wave 2" "$TEST_ROOT/output" \
  || fail 'resume_wave2_serving_newer did not refuse the newer serving version'
grep -Fxq 'roll-train: stopped during preconditions (exit 1).' "$TEST_ROOT/output" \
  || fail 'resume_wave2_serving_newer stopped after preconditions'
if grep -Eq -- '--format=%H|<ci.yml>|applications.argoproj.io' "$TEST_LOG"; then
  fail 'resume_wave2_serving_newer began roll verification'
fi
assert_no_wave
printf 'roll train test: resume_wave2_serving_newer stops in preconditions before roll verification\n'

reset_case
SCENARIO=wave2_merged_no_resume
expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --poll-interval 1
grep -Fxq "roll-train: ERROR: serving version '1.2.3' must be strictly lower than 1.2.3" "$TEST_ROOT/output" \
  || fail 'wave2_merged_no_resume relaxed the strictly-lower serving precondition'
grep -Fxq 'roll-train: stopped during preconditions (exit 1).' "$TEST_ROOT/output" \
  || fail 'wave2_merged_no_resume stopped after preconditions'
if grep -Fq -- '--resume:' "$TEST_ROOT/output"; then fail 'wave2_merged_no_resume detected a merged wave 2 without --resume'; fi
assert_no_wave
printf 'roll train test: wave2_merged_no_resume keeps the strictly-lower serving precondition\n'

reset_case
SCENARIO=resume_wave2_parent_at_target
expect_failure "$VERSION" --no-schema-change --resume --workdir "$TEST_ROOT/work" --poll-interval 1
grep -Fxq "roll-train: Resuming wave 1: $BACKUP already pins $VERSION on origin/main (roll commit $ROLL_OID); verifying instead of rolling" "$TEST_ROOT/output" \
  || fail 'resume_wave2_parent_at_target did not resume wave 1'
grep -Fq "roll-train: CELL $BACKUP VERIFIED:" "$TEST_ROOT/output" \
  || fail 'resume_wave2_parent_at_target did not verify wave 1 first'
grep -Fxq "roll-train: ERROR: --resume cannot verify $SERVING: commit $ROLL_OID last changed its values but did not raise chartVersion from a lower release (parent pins '1.2.3'); inspect the cell manually" "$TEST_ROOT/output" \
  || fail 'resume_wave2_parent_at_target accepted a serving commit that did not raise the pins'
grep -Fxq "roll-train: stopped during wave 2 ($SERVING): resume checks (exit 1)." "$TEST_ROOT/output" \
  || fail 'resume_wave2_parent_at_target stopped outside wave 2 resume checks'
if grep -Eq '^(roll-cell|gh <pr>|witself-infra)' "$TEST_LOG"; then
  fail 'resume_wave2_parent_at_target rolled a wave or checked health after refusal'
fi
printf 'roll train test: resume_wave2_parent_at_target verifies backup then refuses an unproven serving roll\n'

reset_case
SCENARIO=health_degraded_and_down
expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --poll-interval 1
[ "$(grep -c '^witself-infra ' "$TEST_LOG")" -eq 2 ] \
  || fail 'health_degraded_and_down retried a report containing a degraded target'
[ "$(grep '^witself-infra ' "$TEST_LOG")" = "$(printf 'witself-infra <health> <--json> <-cell> <%s>\n' "$BACKUP" "$SERVING")" ] \
  || fail 'health_degraded_and_down did not probe each cell once in order'
if grep -Fq 'read failed' "$TEST_ROOT/output"; then
  fail 'health_degraded_and_down entered read retry handling'
fi
grep -Fxq "roll-train: ERROR: witself-infra health failed for $SERVING (exit 1)" "$TEST_ROOT/output" \
  || fail 'health_degraded_and_down lost the terminal health failure'
grep -Fxq 'roll-train: stopped during final serving verification (exit 1).' "$TEST_ROOT/output" \
  || fail 'health_degraded_and_down stopped in another phase'
printf 'roll train test: health_degraded_and_down stops without retrying despite a down control plane\n'

reset_case
SCENARIO=health_timeout_other_error
expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --poll-interval 1
[ "$(grep -c '^witself-infra ' "$TEST_LOG")" -eq 2 ] \
  || fail 'health_timeout_other_error retried a failure without the exact summary'
[ "$(grep '^witself-infra ' "$TEST_LOG")" = "$(printf 'witself-infra <health> <--json> <-cell> <%s>\n' "$BACKUP" "$SERVING")" ] \
  || fail 'health_timeout_other_error did not probe each cell once in order'
if grep -Fq 'read failed' "$TEST_ROOT/output"; then
  fail 'health_timeout_other_error entered read retry handling'
fi
grep -Fxq "roll-train: ERROR: witself-infra health failed for $SERVING (exit 1)" "$TEST_ROOT/output" \
  || fail 'health_timeout_other_error lost the terminal health failure'
grep -Fxq 'roll-train: stopped during final serving verification (exit 1).' "$TEST_ROOT/output" \
  || fail 'health_timeout_other_error stopped in another phase'
printf 'roll train test: health_timeout_other_error stops without retrying a different stderr summary\n'

reset_case
SCENARIO=health_cell_flaky
bash "$TRAIN" "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --poll-interval 1 \
  >"$TEST_ROOT/output" 2>&1 || fail 'health_cell_flaky did not finish after the serving health recovered'
[ "$(grep '^witself-infra ' "$TEST_LOG")" = "$(printf 'witself-infra <health> <--json> <-cell> <%s>\n' "$BACKUP" "$SERVING" "$SERVING")" ] \
  || fail 'health_cell_flaky did not probe backup, serving, serving in order'
[ "$(grep -Fxc "roll-train: fleet health ($SERVING): read failed with exit 1 (failure 1 of 5 in a row); retrying within the same deadline" "$TEST_ROOT/output")" -eq 1 ] \
  || fail 'health_cell_flaky did not log exactly one retry'
grep -Fxq "{\"name\":\"$SERVING\",\"state\":\"timeout\",\"latency_ms\":1,\"checked_at\":\"2026-10-01T00:00:00Z\"}" "$TEST_ROOT/output" \
  || fail 'health_cell_flaky did not print the serving timeout record'
if grep -Fq 'witself-infra health failed' "$TEST_ROOT/output"; then fail 'health_cell_flaky reported a terminal health failure'; fi
grep -Eq "^roll-train: Both waves verified at $VERSION\. Run record: /" "$TEST_ROOT/output" \
  || fail 'health_cell_flaky did not report fully checked success'
printf 'roll train test: health_cell_flaky retries a serving timeout once and completes after recovery\n'

reset_case
SCENARIO=health_cell_unreachable
expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --poll-interval 1
[ "$(grep '^witself-infra ' "$TEST_LOG")" = "$(printf 'witself-infra <health> <--json> <-cell> <%s>\n' "$BACKUP" "$SERVING" "$SERVING" "$SERVING" "$SERVING" "$SERVING")" ] \
  || fail 'health_cell_unreachable did not probe backup once then serving five times'
for failure in 1 2 3 4; do
  grep -Fxq "roll-train: fleet health ($SERVING): read failed with exit 1 (failure $failure of 5 in a row); retrying within the same deadline" "$TEST_ROOT/output" \
    || fail "health_cell_unreachable failure $failure was not retried"
done
[ "$(grep -Fxc "roll-train: fleet health ($SERVING): read failed with exit 1 (failure 5 of 5 in a row); stopping" "$TEST_ROOT/output")" -eq 1 ] \
  || fail 'health_cell_unreachable did not stop exactly once at the fifth failed run'
grep -Fxq "roll-train: ERROR: witself-infra health failed for $SERVING (exit 1)" "$TEST_ROOT/output" \
  || fail 'health_cell_unreachable lost the terminal health failure'
grep -Fxq 'roll-train: stopped during final serving verification (exit 1).' "$TEST_ROOT/output" \
  || fail 'health_cell_unreachable stopped in another phase'
[ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 2 ] \
  || fail 'health_cell_unreachable did not merge both waves first'
if grep -Fq 'Both waves verified' "$TEST_ROOT/output"; then fail 'health_cell_unreachable reported success'; fi
printf 'roll train test: health_cell_unreachable stops after five serving failures and both merges\n'

reset_case
SCENARIO=checks_pending_exit8
pr=https://github.com/fixture/repo/pull/42
bash "$TRAIN" "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --poll-interval 1 \
  >"$TEST_ROOT/output" 2>&1 || fail 'checks_pending_exit8 did not finish the train'
[ "$(grep -Fxc "roll-train: Waiting for required PR checks: $pr" "$TEST_ROOT/output")" -eq 2 ] \
  || fail 'checks_pending_exit8 did not wait for pending checks once per wave'
if grep -Eq 'read failed with exit 8|PR checks failed' "$TEST_ROOT/output"; then
  fail 'checks_pending_exit8 treated pending as a failed read or check'
fi
[ "$(grep -Fc 'gh <pr> <checks>' "$TEST_LOG")" -eq 8 ] \
  || fail 'checks_pending_exit8 did not read checks twice per poll, two polls per wave'
[ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 2 ] \
  || fail 'checks_pending_exit8 did not merge both waves'
printf 'roll train test: checks_pending_exit8 accepts pending exit 8 without transport retries and waits once per wave\n'

# Check both query arguments and behavior independently so removing the event
# filter proves both regressions in one mutation run.
reset_case
SCENARIO=release_dispatch_first
release_dispatch_status=0
bash "$TRAIN" "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" \
  >"$TEST_ROOT/output" 2>&1 || release_dispatch_status=$?
release_dispatch_failed=0
release_query=$(grep -F '<--workflow> <release.yml>' "$TEST_LOG" || true)
if [[ "$release_query" != *'<--event> <push>'* ]]; then
  printf 'roll train test: FAIL: release run query did not pass --event push\n' >&2
  release_dispatch_failed=1
fi
if [ "$release_dispatch_status" -ne 0 ] || \
  [ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -ne 2 ] || \
  ! grep -Eq "^roll-train: Both waves verified at $VERSION\. Run record: /" "$TEST_ROOT/output"; then
  printf 'roll train test: FAIL: release_dispatch_first did not complete both waves (train exit %s)\n' "$release_dispatch_status" >&2
  release_dispatch_failed=1
fi
[ "$release_dispatch_failed" -eq 0 ] || fail 'release push query checks failed'
printf 'roll train test: release query passes --event push and a newer manual dispatch does not block either wave\n'

for scenario in backup_chart_newer backup_image_newer partial_pin backup_live_newer \
  newer_pod_spec newer_running_image newer_deployment malformed_running_inventory unsafe_merge_driver; do
  reset_case
  SCENARIO=$scenario
  expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work"
  grep -Eq 'strictly lower|newer than|standard text merge|invalid live workload' "$TEST_ROOT/output" || fail "$scenario missed version/merge guard"
  if grep -Eq '^(roll-cell|git <(add|commit|push)>|gh <pr> <(create|merge)>)' "$TEST_LOG"; then
    fail "$scenario edited pins or published a wave"
  fi
done
printf 'roll train test: per-cell desired and live downgrade guards stop before pin edits\n'

for scenario in serving_pins_newer serving_live_newer; do
  reset_case
  SCENARIO=$scenario
  expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work"
  [ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 1 ] || fail "$scenario did not verify backup first"
  if grep -Fq "roll-cell <$SERVING>" "$TEST_LOG"; then fail "$scenario overwrote a newer serving cell"; fi
  grep -Eq 'strictly lower|newer than' "$TEST_ROOT/output" || fail "$scenario missed the wave-two version guard"
done
printf 'roll train test: serving advancement between waves stops before serving pin edits\n'

for scenario in concurrent_pins concurrent_live; do
  reset_case
  SCENARIO=$scenario
  expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work"
  [ -f "$STATE_DIR/checks_seen" ] || fail "$scenario did not reach PR checks"
  grep -Eq 'desired values changed|newer than' "$TEST_ROOT/output" || fail "$scenario missed pre-merge revalidation"
  if grep -Fq 'gh <pr> <merge>' "$TEST_LOG"; then fail "$scenario merged over concurrent advancement"; fi
done
printf 'roll train test: concurrent desired and live advancement during checks stops before merge\n'

for args in '' 'v1.2.3' '1.2' '1.2.3 --unknown' '1.2.3 --cells' '1.2.3 --cells one' \
  '1.2.3 --cells one,one' '1.2.3 --cells ../escape,serving' '1.2.3 --workdir' \
  '1.2.3 --serving-url' '1.2.3 --ci-timeout 0' '1.2.3 --argo-timeout -1' \
  '1.2.3 --poll-interval nope' '1.2.3 --backup-evidence'; do
  reset_case
  # Inputs are fixed test tokens, deliberately split into argv.
  # shellcheck disable=SC2086
  expect_failure $args
  assert_no_wave
done
printf 'roll train test: usage refusals passed\n'

# Age validation must finish before any operational command or desired-state
# edit, even when valid evidence paths have already been supplied.
mkdir -p "$TEST_ROOT/evidence backup" "$TEST_ROOT/evidence serving" "$TEST_ROOT/validation-values"
for cell in "$BACKUP" "$SERVING" "$PRODUCTION"; do
  cp "$FIXTURE_ROOT/.gitops/cells/$cell/values.yaml" "$TEST_ROOT/validation-values/$cell.yaml"
done
assert_age_usage_refusal() {
  local status=0 cell
  bash "$TRAIN" "$VERSION" --workdir "$TEST_ROOT/work" "$@" >"$TEST_ROOT/output" 2>&1 || status=$?
  [ "$status" -eq 2 ] || fail 'evidence age validation did not return usage exit 2'
  [ ! -s "$TEST_LOG" ] || fail 'evidence age validation reached an operational command'
  [ ! -e "$TEST_ROOT/work" ] || fail 'evidence age validation created a workdir'
  for cell in "$BACKUP" "$SERVING" "$PRODUCTION"; do
    cmp -s "$FIXTURE_ROOT/.gitops/cells/$cell/values.yaml" "$TEST_ROOT/validation-values/$cell.yaml" \
      || fail 'evidence age validation changed values'
  done
}
for invalid in 0 0h 0m 73h 4321m 1.5h -1h 24 1d 24H '' --dry-run \
  00h 024h 0001m 999999999999999999999999999999h; do
  reset_case
  assert_age_usage_refusal --backup-evidence "$TEST_ROOT/evidence backup" \
    --backup-evidence "$TEST_ROOT/evidence serving" --evidence-max-age "$invalid"
done
reset_case
assert_age_usage_refusal --backup-evidence "$TEST_ROOT/evidence backup" --evidence-max-age
reset_case
assert_age_usage_refusal --no-schema-change --evidence-max-age 24h
reset_case
assert_age_usage_refusal --first-sync --evidence-max-age 24h
reset_case
assert_age_usage_refusal --evidence-max-age 24h --dry-run
reset_case
assert_age_usage_refusal --backup-evidence "$TEST_ROOT/evidence backup" --evidence-max-age 1h --evidence-max-age 24h
printf 'roll train test: evidence age invalid spellings and incompatible routes refuse before operations or edits\n'

reset_case
bash "$TRAIN" "$VERSION" --no-schema-change --dry-run --workdir "$TEST_ROOT/work" >"$TEST_ROOT/output" 2>&1 \
  || fail 'dry run failed'
grep -Fq "$BACKUP" "$TEST_ROOT/output" || fail 'dry run omitted backup wave'
grep -Fq "$SERVING" "$TEST_ROOT/output" || fail 'dry run omitted serving wave'
grep -Fq "$VERSION" "$TEST_ROOT/output" || fail 'dry run omitted target version'
[ ! -e "$TEST_ROOT/work" ] || fail 'dry run created its work directory'
[ ! -e "$STATE_DIR/worktrees" ] || fail 'dry run created a worktree'
if grep -Eq '^(gh|kubectl|curl|roll-cell|witself-infra)|git.*<(fetch|worktree|commit|push|add|branch)>' "$TEST_LOG"; then
  fail 'dry run invoked an operational command'
fi
if grep -q '^Resume:' "$TEST_ROOT/output"; then fail 'dry run without --resume printed the resume plan'; fi
grep -Fxq 'Finally: print serving /v1/version; witself-infra health --json -cell for both cells if available.' "$TEST_ROOT/output" \
  || fail 'dry run does not plan the per-cell health report'
grep -Fxq 'Retries: a failed read of GitHub, a cluster, origin or the serving /v1/version (not gh auth status)' "$TEST_ROOT/output" \
  || fail 'dry run omitted the read retry plan'
grep -Fxq 'is tried again within its deadline, and so is a health run whose not-ok targets are timeout or down.' "$TEST_ROOT/output" \
  || fail 'dry run omitted the bounded health retry plan'
grep -Fxq 'A PR check or post-merge CI run that failed waits, until its deadline, for an operator re-run.' "$TEST_ROOT/output" \
  || fail 'dry run omitted the operator re-run plan'
grep -Fxq 'Any other failure stops the train and retains the current worktree for inspection.' "$TEST_ROOT/output" \
  || fail 'dry run omitted the remaining failure plan'
if grep -Fq 'Any failure stops the train' "$TEST_ROOT/output"; then fail 'dry run retained the obsolete failure plan'; fi
printf 'roll train test: dry run is read-only and prints both waves\n'

reset_case
SCENARIO=repository_unnamed
# What gh prints is a repository's name or it is nothing: the train stops before it reads a release.
expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --poll-interval 1
assert_no_wave
grep -Fxq "roll-train: ERROR: GitHub did not name this checkout's repository" "$TEST_ROOT/output" \
  || fail 'repository_unnamed did not stop with its own message'
if grep -Fq '<release> <view>' "$TEST_LOG"; then fail 'repository_unnamed read the release'; fi
printf 'roll train test: a checkout whose repository GitHub does not name stops before wave mutations\n'

reset_case
# Every tool the train names but node: it stops before its first question to GitHub.
no_node=$TEST_ROOT/no-node
mkdir "$no_node"
for tool in bash cat dirname git gh jq yq kubectl curl; do ln -s "$(command -v "$tool")" "$no_node/$tool"; done
if PATH="$no_node" bash "$TRAIN" "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --poll-interval 1 \
  >"$TEST_ROOT/output" 2>&1; then fail 'a host without node started a train'; fi
assert_no_wave
grep -Fxq 'roll-train: ERROR: node is required' "$TEST_ROOT/output" || fail 'a host without node did not stop with its own message'
if grep -Eq '^(gh|kubectl|curl) ' "$TEST_LOG"; then fail 'a host without node asked a question first'; fi
printf 'roll train test: a host without node stops before wave mutations\n'

release_refusal="roll-train: ERROR: release run is not green for v$VERSION (latest release.yml push run must be completed success)"
release_wait="roll-train: Waiting for release run: v$VERSION"
reset_case
SCENARIO=release_failure
# The poll interval only bounds a regression that waits on a completed failure.
expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --poll-interval 1
grep -Eiq 'release.*(success|green|fail)|release.yml' "$TEST_ROOT/output" || fail 'release refusal lacks clear message'
assert_no_wave
grep -Fxq "$release_refusal" "$TEST_ROOT/output" || fail 'a failed release run changed the existing message'
[ "$(grep -Fc '<--workflow> <release.yml>' "$TEST_LOG")" -eq 1 ] || fail 'a completed failed release run was read again'
if grep -Fq "$release_wait" "$TEST_ROOT/output"; then fail 'a completed failed release run was awaited'; fi
printf 'roll train test: failed release run stops before wave mutations\n'

reset_case
SCENARIO=release_missing
# GitHub never lists the run: the train reads it again once per poll interval
# while a pause and one more read fit in eight intervals (at most six waits),
# then stops with the existing message.
expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --poll-interval 1
assert_no_wave
grep -Fxq "$release_refusal" "$TEST_ROOT/output" || fail 'release_missing did not stop with the existing message'
if grep -Fq 'timed out' "$TEST_ROOT/output"; then fail 'release_missing ran into a read deadline'; fi
release_waits=$(grep -Fxc "$release_wait" "$TEST_ROOT/output" || true)
if [ "$release_waits" -lt 2 ] || [ "$release_waits" -gt 6 ]; then
  fail "release_missing waited $release_waits poll intervals, not 2 to 6"
fi
[ "$(grep -Fc '<--workflow> <release.yml>' "$TEST_LOG")" -eq "$((release_waits + 1))" ] \
  || fail 'release_missing did not read the release run once more than it waited'
grep -Fq "Run artifacts retained: $TEST_ROOT/work/train-$VERSION." "$TEST_ROOT/output" \
  || fail 'a stop in the preconditions did not name its run directory'
printf 'roll train test: missing release run fails closed\n'
printf 'roll train test: a release run that is not listed is awaited within eight poll intervals; a failed one stops at once\n'

reset_case
SCENARIO=moved_head
expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --poll-interval 1
grep -Eiq 'head.*(mov|chang|match)|mov.*head' "$TEST_ROOT/output" || fail 'moved head refusal lacks clear message'
if grep -Fq 'gh <pr> <merge>' "$TEST_LOG"; then fail 'moved head reached merge'; fi
[ -f "$STATE_DIR/worktrees" ] || fail 'moved head fixture never reached a worktree'
while IFS= read -r path; do [ -d "$path" ] || fail 'failed wave worktree was removed'; done <"$STATE_DIR/worktrees"
if grep -Fq "roll-cell <$SERVING>" "$TEST_LOG"; then fail 'moved backup head started serving wave'; fi
printf 'roll train test: moved head stops before merge and retains worktree\n'

# A failed check waits for a re-run only when it is a FAILURE that names a
# GitHub Actions job of this repository. Every other failed state stops at once.
for scenario in check_failure check_failure_foreign_link check_timed_out check_cancelled required_skipped; do
  reset_case
  SCENARIO=$scenario
  # The CI deadline only bounds a regression that waits on a check it must refuse.
  expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --ci-timeout 30 --poll-interval 1
  refusal='roll-train: ERROR: PR checks failed, cancelled, or returned an unknown state: https://github.com/fixture/repo/pull/42'
  [ "$scenario" != required_skipped ] ||
    refusal='roll-train: ERROR: required PR check failed, skipped, or cancelled: https://github.com/fixture/repo/pull/42'
  grep -Fxq "$refusal" "$TEST_ROOT/output" || fail "$scenario did not stop at once with the existing message"
  [ "$(grep -Fc 'gh <pr> <checks>' "$TEST_LOG")" -eq 2 ] || fail "$scenario polled a check it must refuse"
  if grep -Fq 'ACTION REQUIRED' "$TEST_ROOT/output"; then fail "$scenario asked for a re-run"; fi
  if grep -Fq 'gh <pr> <merge>' "$TEST_LOG"; then fail "$scenario reached merge"; fi
done
printf 'roll train test: failed, foreign, timed-out, cancelled and skipped required checks stop before merge\n'

for scenario in required_pending missing_matrix; do
  reset_case
  SCENARIO=$scenario
  expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --ci-timeout 1 --poll-interval 1
  grep -Fq 'timed out' "$TEST_ROOT/output" || fail "$scenario did not honor the CI deadline"
  if grep -Fq 'gh <pr> <merge>' "$TEST_LOG"; then fail "$scenario reached merge"; fi
done
printf 'roll train test: pending and missing matrix checks time out before merge\n'

reset_case
SCENARIO=checks_transport_failure
# A transport failure that never clears is retried after each poll interval
# and stops at the fifth failed read in a row. The deadline is long enough that
# only that cap can stop it; SECONDS has one-second resolution, so a one-second
# deadline could pass inside a single stub call.
pr=https://github.com/fixture/repo/pull/42
expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --ci-timeout 30 --poll-interval 1
if grep -Fq 'gh <pr> <merge>' "$TEST_LOG"; then fail 'checks transport failure reached merge'; fi
if grep -Fq 'timed out' "$TEST_ROOT/output"; then fail 'checks transport failure was retried past its cap'; fi
[ "$(grep -Fc 'gh <pr> <checks>' "$TEST_LOG")" -eq 5 ] || fail 'checks transport failure was not read exactly five times'
for failure in 1 2 3 4; do
  grep -Fxq "roll-train: PR checks ($pr): read failed with exit 1 (failure $failure of 5 in a row); retrying within the same deadline" "$TEST_ROOT/output" \
    || fail "checks transport failure $failure was not retried"
done
grep -Fxq "roll-train: PR checks ($pr): read failed with exit 1 (failure 5 of 5 in a row); stopping" "$TEST_ROOT/output" \
  || fail 'checks transport failure did not stop at the fifth failed read'
grep -Fxq "roll-train: ERROR: PR checks failed for $pr (gh exit 1)" "$TEST_ROOT/output" \
  || fail 'checks transport failure lost the CLI error'
[ "$(grep -Fxc 'HTTP 503: fixture GitHub service unavailable' "$TEST_ROOT/output")" -eq 5 ] \
  || fail 'a failed checks read hid the CLI error'
printf 'roll train test: a checks transport failure is retried four times within the deadline, then stops\n'

# A read-only poll that fails is retried within the same deadline. In wave 1
# the first PR checks read fails once, and the first two post-merge CI reads
# and the first two Argo Application reads fail; the train completes, and no
# write is repeated.
read_poll_interval=1
retried='; retrying within the same deadline'
reset_case
SCENARIO=transient_reads
bash "$TRAIN" "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" \
  --ci-timeout 30 --argo-timeout 30 --poll-interval "$read_poll_interval" \
  >"$TEST_ROOT/output" 2>&1 || fail 'transient_reads did not continue after reads that failed and then succeeded'
for line in \
  "roll-train: PR checks ($pr): read failed with exit 1 (failure 1 of 5 in a row)$retried" \
  "roll-train: post-merge CI ($ROLL_OID): read failed with exit 1 (failure 1 of 5 in a row)$retried" \
  "roll-train: post-merge CI ($ROLL_OID): read failed with exit 1 (failure 2 of 5 in a row)$retried" \
  "roll-train: Argo convergence ($BACKUP): read failed with exit 1 (failure 1 of 5 in a row)$retried" \
  "roll-train: Argo convergence ($BACKUP): read failed with exit 1 (failure 2 of 5 in a row)$retried"; do
  [ "$(grep -Fxc "$line" "$TEST_ROOT/output")" -eq 1 ] || fail "transient_reads did not log exactly once: $line"
done
[ "$(grep -Fc 'read failed with exit' "$TEST_ROOT/output")" -eq 5 ] || fail 'transient_reads logged an unexpected retry'
[ "$(grep -Fxc 'HTTP 502: fixture bad gateway' "$TEST_ROOT/output")" -eq 3 ] || fail 'a failed GitHub read hid the CLI error'
[ "$(grep -Fxc 'Unable to connect to the server: dial tcp: i/o timeout' "$TEST_ROOT/output")" -eq 2 ] \
  || fail 'a failed Argo read hid the kubectl error'
[ "$(grep -Fc 'gh <pr> <checks>' "$TEST_LOG")" -eq 5 ] || fail 'transient_reads did not read PR checks five times'
[ "$(grep -Fc "<--commit> <$ROLL_OID>" "$TEST_LOG")" -eq 4 ] || fail 'transient_reads did not read post-merge CI four times'
[ "$(wc -l <"$STATE_DIR/argo-reads" | tr -d ' ')" -eq 3 ] || fail 'transient_reads did not read the backup Application three times'
[ "$(grep -Fc 'gh <pr> <create>' "$TEST_LOG")" -eq 2 ] || fail 'transient_reads repeated a pull request creation'
[ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 2 ] || fail 'transient_reads did not merge exactly two waves'
grep -Eq "^roll-train: Both waves verified at $VERSION\. Run record: /" "$TEST_ROOT/output" \
  || fail 'transient_reads changed the success line'
printf 'roll train test: PR checks, post-merge CI and Argo reads that fail once or twice are retried, and the train completes\n'

# A read that keeps failing stops the train at the fifth failed read in a row,
# or at the phase deadline when that comes first. The deadline never moves.
# argo_read_down fails every pod list read the way kubectl does: an error and
# an empty List. The List is not an answer, so the read is retried as well.
reset_case
SCENARIO=argo_read_down
# The Argo deadline only bounds a regression that retries without a cap.
expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --argo-timeout 30 --poll-interval "$read_poll_interval"
for failure in 1 2 3 4; do
  grep -Fxq "roll-train: Argo convergence ($BACKUP): read failed with exit 1 (failure $failure of 5 in a row)$retried" "$TEST_ROOT/output" \
    || fail "argo_read_down did not retry failed pod list read $failure"
done
grep -Fxq "roll-train: Argo convergence ($BACKUP): read failed with exit 1 (failure 5 of 5 in a row); stopping" "$TEST_ROOT/output" \
  || fail 'argo_read_down did not stop at the fifth failed read'
grep -Fxq "roll-train: stopped during wave 1 ($BACKUP): Argo convergence (exit 1)." "$TEST_ROOT/output" \
  || fail 'argo_read_down stopped in another phase or with another status'
if grep -Fq 'timed out' "$TEST_ROOT/output"; then fail 'argo_read_down waited for its deadline instead of stopping at the cap'; fi
[ "$(wc -l <"$STATE_DIR/argo-reads" | tr -d ' ')" -eq 5 ] || fail 'argo_read_down did not read the pod list exactly five times'
[ "$(grep -Fxc 'Unable to connect to the server: dial tcp: i/o timeout' "$TEST_ROOT/output")" -eq 5 ] \
  || fail 'a failed pod list read hid the kubectl error'
[ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 1 ] || fail 'argo_read_down did not stop after the first merge'
if grep -Fq "roll-cell <$SERVING>" "$TEST_LOG"; then fail 'argo_read_down started the serving wave'; fi
while IFS= read -r path; do [ -d "$path" ] || fail 'argo_read_down removed its failed worktree'; done <"$STATE_DIR/worktrees"

reset_case
SCENARIO=ci_read_down
# Five failed reads need four poll intervals; this deadline is three, so the
# deadline stops the train first. A read that fails just before the deadline
# is neither retried nor reported as timed out, so no assertion depends on
# which of the two stops it is.
expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" \
  --ci-timeout "$((3 * read_poll_interval))" --poll-interval "$read_poll_interval"
grep -Fxq "roll-train: post-merge CI ($ROLL_OID): read failed with exit 1 (failure 1 of 5 in a row)$retried" "$TEST_ROOT/output" \
  || fail 'ci_read_down did not retry the failed read'
if grep -Fq '; stopping' "$TEST_ROOT/output"; then fail 'ci_read_down reached the cap before its deadline'; fi
ci_reads=$(grep -Fc "<--commit> <$ROLL_OID>" "$TEST_LOG")
if [ "$ci_reads" -lt 1 ] || [ "$ci_reads" -gt 4 ]; then fail "ci_read_down read post-merge CI $ci_reads times, not 1 to 4"; fi
grep -Fxq "roll-train: stopped during wave 1 ($BACKUP): post-merge CI (exit 1)." "$TEST_ROOT/output" \
  || fail 'ci_read_down stopped in another phase'
[ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 1 ] || fail 'ci_read_down did not stop after the first merge'
printf 'roll train test: a read that keeps failing, including a pod list read that prints an empty List, stops at the fifth failed read or at the deadline, whichever comes first\n'

# An interrupted read (exit 130, as run_before exits after Ctrl-C) is the
# operator's: it is not retried, and the train stops at once with its status.
reset_case
SCENARIO=argo_read_interrupted
# The Argo deadline only bounds a regression that retries the read.
expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --argo-timeout 30 --poll-interval "$read_poll_interval"
if grep -Fq 'read failed with exit' "$TEST_ROOT/output"; then fail 'argo_read_interrupted retried an interrupted read'; fi
grep -Fxq "roll-train: stopped during wave 1 ($BACKUP): Argo convergence (exit 130)." "$TEST_ROOT/output" \
  || fail 'argo_read_interrupted did not stop at once with status 130'
[ "$(wc -l <"$STATE_DIR/argo-reads" | tr -d ' ')" -eq 1 ] || fail 'argo_read_interrupted read the Application more than once'
printf 'roll train test: an interrupted read stops at once with its status\n'

# Every one-shot read that the train retries fails once before the backup
# cell's merge or after both merges, and GitHub lists the release run late and
# shows the merged backup pull request open once. The train completes, and no
# write is repeated.
reset_case
SCENARIO=one_shot_reads
bash "$TRAIN" "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --poll-interval "$read_poll_interval" \
  >"$TEST_ROOT/output" 2>&1 || fail 'one_shot_reads did not continue after one-shot reads that failed and then succeeded'
for line in \
  "roll-train: repository name: read failed with exit 1 (failure 1 of 5 in a row)$retried" \
  "roll-train: published release (v$VERSION): read failed with exit 1 (failure 1 of 5 in a row)$retried" \
  "roll-train: release run (v$VERSION): read failed with exit 1 (failure 1 of 5 in a row)$retried" \
  "roll-train: argocd access ($BACKUP): read failed with exit 1 (failure 1 of 5 in a row)$retried" \
  "roll-train: PR head ($pr): read failed with exit 1 (failure 1 of 5 in a row)$retried" \
  "roll-train: merged PR ($pr): read failed with exit 1 (failure 1 of 5 in a row)$retried" \
  "roll-train: Waiting for merged PR state: $pr"; do
  [ "$(grep -Fxc "$line" "$TEST_ROOT/output")" -eq 1 ] || fail "one_shot_reads did not log exactly once: $line"
done
[ "$(grep -Fxc "roll-train: origin/main fetch: read failed with exit 128 (failure 1 of 5 in a row)$retried" "$TEST_ROOT/output")" -eq 3 ] \
  || fail 'one_shot_reads did not retry each of the three fetches once'
[ "$(grep -Fxc "roll-train: serving /v1/version: read failed with exit 7 (failure 1 of 5 in a row)$retried" "$TEST_ROOT/output")" -eq 2 ] \
  || fail 'one_shot_reads did not retry both serving version reads once'
[ "$(grep -Ec "^roll-train: remote branch \(roll-train/train-$VERSION\.[^/]+/wave-1-$BACKUP\): read failed with exit 128 \(failure 1 of 5 in a row\)$retried\$" "$TEST_ROOT/output")" -eq 1 ] \
  || fail 'one_shot_reads did not retry the remote branch read once'
[ "$(grep -Fxc "roll-train: Waiting for release run: v$VERSION" "$TEST_ROOT/output")" -eq 2 ] \
  || fail 'one_shot_reads did not wait for the release run twice'
[ "$(grep -Fc 'read failed with exit' "$TEST_ROOT/output")" -eq 12 ] || fail 'one_shot_reads logged an unexpected retry'
[ "$(grep -Fc 'gh <api> <repos/{owner}/{repo}>' "$TEST_LOG")" -eq 2 ] || fail 'one_shot_reads did not ask for the repository name twice'
[ "$(grep -Fc '<release> <view>' "$TEST_LOG")" -eq 2 ] || fail 'one_shot_reads did not read the release twice'
[ "$(grep -Fc '<--workflow> <release.yml>' "$TEST_LOG")" -eq 4 ] || fail 'one_shot_reads did not read the release run four times'
[ "$(grep -Fc '<get> <ns> <argocd>' "$TEST_LOG")" -eq 3 ] || fail 'one_shot_reads did not read the argocd namespaces three times'
[ "$(grep -c '^git <fetch>' "$TEST_LOG")" -eq 8 ] || fail 'one_shot_reads did not fetch origin/main eight times'
[ "$(grep -c '^curl ' "$TEST_LOG")" -eq 4 ] || fail 'one_shot_reads did not read the serving version four times'
[ "$(grep -Fc 'gh <pr> <view>' "$TEST_LOG")" -eq 7 ] || fail 'one_shot_reads did not read the pull requests seven times'
[ "$(grep -c '^git <ls-remote>' "$TEST_LOG")" -eq 3 ] || fail 'one_shot_reads did not read the remote branches three times'
[ "$(grep -Fc 'gh <pr> <create>' "$TEST_LOG")" -eq 2 ] || fail 'one_shot_reads repeated a pull request creation'
[ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 2 ] || fail 'one_shot_reads repeated a merge'
[ "$(grep -c '^git <push>' "$TEST_LOG")" -eq 4 ] || fail 'one_shot_reads repeated a push or a branch deletion'
grep -Eq "^roll-train: Both waves verified at $VERSION\. Run record: /" "$TEST_ROOT/output" \
  || fail 'one_shot_reads changed the success line'
printf 'roll train test: one-shot reads that fail once are retried, a late release run and a merged pull request shown open are awaited, and the train completes\n'

# A merged pull request that cannot be read stops the train at the fifth failed
# read, in the merge phase, before post-merge CI.
reset_case
SCENARIO=merged_pr_read_down
expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --poll-interval "$read_poll_interval"
grep -Fxq "roll-train: merged PR ($pr): read failed with exit 1 (failure 5 of 5 in a row); stopping" "$TEST_ROOT/output" \
  || fail 'merged_pr_read_down did not stop at the fifth failed read'
grep -Fxq "roll-train: stopped during wave 1 ($BACKUP): squash merge (exit 1)." "$TEST_ROOT/output" \
  || fail 'merged_pr_read_down stopped in another phase or with another status'
if grep -Fq 'PR is not merged at the checked head' "$TEST_ROOT/output"; then fail 'merged_pr_read_down judged a failed read'; fi
if grep -Fq 'timed out' "$TEST_ROOT/output"; then fail 'merged_pr_read_down waited for its deadline instead of stopping at the cap'; fi
[ "$(grep -Fc 'gh <pr> <view>' "$TEST_LOG")" -eq 6 ] || fail 'merged_pr_read_down did not read the merged pull request exactly five times'
if grep -Fq '<--workflow> <ci.yml>' "$TEST_LOG"; then fail 'merged_pr_read_down read post-merge CI'; fi
[ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 1 ] || fail 'merged_pr_read_down merged again'
while IFS= read -r path; do [ -d "$path" ] || fail 'merged_pr_read_down removed its worktree'; done <"$STATE_DIR/worktrees"
printf 'roll train test: a merged pull request that cannot be read stops at the fifth failed read, before post-merge CI\n'

# A failed check is never accepted. The train names the failed run, asks for a
# re-run once for each newly failed job, and merges only after every check
# passes.
checks_poll_interval=1
pr=https://github.com/fixture/repo/pull/42
check_action() {
  printf 'roll-train: ACTION REQUIRED: PR check run %s failed for %s: %s. When that run has completed, if the failure is unrelated to the change, re-run it: gh run rerun %s --failed (after a provider integration failure, the whole run: gh run rerun %s). The train waits for the checks to pass until the PR checks deadline.' \
    "$CI_RUN_ID" "$pr" "$1" "$CI_RUN_ID" "$CI_RUN_ID"
}
reset_case
SCENARIO=check_failure_wait
expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" \
  --ci-timeout "$((4 * checks_poll_interval))" --poll-interval "$checks_poll_interval"
grep -Fq "PR checks ($pr) timed out" "$TEST_ROOT/output" || fail 'check_failure_wait did not wait until the PR checks deadline'
[ "$(grep -Fxc "$(check_action "static-analysis (https://github.com/fixture/repo/actions/runs/$CI_RUN_ID/job/2001)")" "$TEST_ROOT/output")" -eq 1 ] \
  || fail 'a failed check outside the floor was not announced exactly once'
[ "$(grep -Fc 'ACTION REQUIRED' "$TEST_ROOT/output")" -eq 1 ] || fail 'one failed attempt was announced more than once'
[ "$(grep -Fxc "roll-train: Waiting for required PR checks: $pr (failed: static-analysis; waiting for a re-run)" "$TEST_ROOT/output")" -ge 2 ] \
  || fail 'failed check was not repolled'
if grep -Fq 'gh <pr> <merge>' "$TEST_LOG"; then fail 'a failed check outside the required floor was accepted'; fi
if grep -Fq 'gh <run> <rerun>' "$TEST_LOG"; then fail 'the train re-ran a check itself'; fi
while IFS= read -r path; do [ -d "$path" ] || fail 'check_failure_wait removed its failed worktree'; done <"$STATE_DIR/worktrees"

reset_case
SCENARIO=check_failure_rerun
rerun_checks_polls_per_wave=5
bash "$TRAIN" "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" \
  --ci-timeout "$((5 * rerun_checks_polls_per_wave * checks_poll_interval))" --poll-interval "$checks_poll_interval" \
  >"$TEST_ROOT/output" 2>&1 || fail 'check_failure_rerun did not continue after a successful re-run'
for wave in 1 2; do
  for job in 1001 1002; do
    expected=$(check_action "go (https://github.com/fixture/repo/actions/runs/$CI_RUN_ID/job/$job)")
    [ "$(awk -v wave="$wave" -v expected="$expected" '
      /^roll-train: Wave [12] PR: / { active = ($3 == wave) }
      active && $0 == expected { count++ }
      END { print count + 0 }
    ' "$TEST_ROOT/output")" -eq 1 ] || fail "PR check job $job was not announced exactly once in wave $wave"
  done
done
[ "$(grep -Fc 'ACTION REQUIRED' "$TEST_ROOT/output")" -eq 4 ] || fail 'failed checks produced unexpected action notices'
[ "$(grep -Fxc "roll-train: Waiting for required PR checks: $pr (failed: go; waiting for a re-run)" "$TEST_ROOT/output")" -eq 6 ] \
  || fail 'failed checks were not polled three times per wave'
[ "$(grep -Fxc "roll-train: Waiting for required PR checks: $pr" "$TEST_ROOT/output")" -eq 2 ] \
  || fail 'running re-run was not awaited once per wave'
[ "$(grep -Fc 'gh <pr> <checks>' "$TEST_LOG")" -eq "$((4 * rerun_checks_polls_per_wave))" ] \
  || fail 'PR checks were not read twice per poll, five polls per wave'
for cell in "$BACKUP" "$SERVING"; do
  [ "$(wc -l <"$STATE_DIR/pr_polls-$cell" | tr -d ' ')" -eq "$rerun_checks_polls_per_wave" ] \
    || fail "$cell did not exercise every failed and passing check state"
done
if grep -Fq 'gh <run> <rerun>' "$TEST_LOG"; then fail 'the train re-ran a check itself'; fi
[ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 2 ] || fail 'check_failure_rerun did not complete both waves'
grep -Fq '"version":"1.2.3"' "$TEST_ROOT/output" || fail 'check_failure_rerun did not finish serving verification'
printf 'roll train test: a failed PR check waits for a passing re-run, announced once per newly failed job, and is never accepted\n'

reset_case
SCENARIO=check_failure_partial_rerun
partial_checks_polls_per_wave=4
bash "$TRAIN" "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" \
  --ci-timeout "$((5 * partial_checks_polls_per_wave * checks_poll_interval))" --poll-interval "$checks_poll_interval" \
  >"$TEST_ROOT/output" 2>&1 || fail 'check_failure_partial_rerun did not continue after a successful re-run'
rest_link="https://github.com/fixture/repo/actions/runs/$CI_RUN_ID/job/3001"
go_link="https://github.com/fixture/repo/actions/runs/$CI_RUN_ID/job/3002"
[ "$(grep -Fxc "$(check_action "go-rest ($rest_link)")" "$TEST_ROOT/output")" -eq 2 ] \
  || fail 'a failed needed job was not announced once per wave'
[ "$(grep -Fxc "$(check_action "go-rest ($rest_link), go ($go_link)")" "$TEST_ROOT/output")" -eq 2 ] \
  || fail 'a job that failed later in the same run was not announced once per wave'
[ "$(grep -Fc 'ACTION REQUIRED' "$TEST_ROOT/output")" -eq 4 ] \
  || fail 'an old failure shown while its re-run started was announced again'
[ "$(grep -Fxc "roll-train: Waiting for required PR checks: $pr (failed: go; waiting for a re-run)" "$TEST_ROOT/output")" -eq 2 ] \
  || fail 'an old failure shown while its re-run started was not awaited once per wave'
for cell in "$BACKUP" "$SERVING"; do
  [ "$(wc -l <"$STATE_DIR/pr_polls-$cell" | tr -d ' ')" -eq "$partial_checks_polls_per_wave" ] \
    || fail "$cell did not exercise every partial re-run state"
done
[ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 2 ] || fail 'check_failure_partial_rerun did not complete both waves'
printf 'roll train test: a job that fails later in a run is announced; an old failure during its re-run is not\n'

for scenario in postmerge_wrong_sha postmerge_timed_out postmerge_failure_missing_id postmerge_failure_missing_attempt argo_timeout; do
  reset_case
  SCENARIO=$scenario
  # The CI deadline only bounds a regression that waits on a run it must refuse.
  expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --ci-timeout 30 --argo-timeout 1 --poll-interval 1
  [ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 1 ] || fail "$scenario did not stop after the first merge"
  if grep -Fq "roll-cell <$SERVING>" "$TEST_LOG"; then fail "$scenario started serving wave"; fi
  while IFS= read -r path; do [ -d "$path" ] || fail "$scenario removed its failed worktree"; done <"$STATE_DIR/worktrees"
  if [ "$scenario" = argo_timeout ]; then
    grep -Fq 'Argo convergence' "$TEST_ROOT/output" || fail 'Argo timeout lacks convergence context'
    grep -Fq 'timed out' "$TEST_ROOT/output" || fail 'Argo did not honor convergence deadline'
  else
    grep -Fxq "roll-train: ERROR: post-merge CI failed or returned an unexpected run for $ROLL_OID" "$TEST_ROOT/output" \
      || fail "$scenario changed the own-run failure message"
    if grep -Fq 'createdAt' "$TEST_LOG"; then fail "$scenario looked for a covering run"; fi
    [ "$(grep -Fc "<--commit> <$ROLL_OID>" "$TEST_LOG")" -eq 1 ] || fail "$scenario polled a run it must refuse"
    if grep -Fq 'ACTION REQUIRED' "$TEST_ROOT/output"; then fail "$scenario asked for a re-run"; fi
  fi
done
printf 'roll train test: unrelated, timed-out or unidentified merge CI and Argo timeout block serving wave\n'

for scenario in postmerge_cancelled_success postmerge_cancelled_wait postmerge_cancelled_history postmerge_cancelled_again_rerun; do
  reset_case
  SCENARIO=$scenario
  bash "$TRAIN" "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --ci-timeout 30 --poll-interval 1 \
    >"$TEST_ROOT/output" 2>&1 || fail "$scenario did not continue after covering CI"
  [ "$(grep -Fxc "roll-train: Post-merge CI verified: $ROLL_OID (own run cancelled; covered by $DESCENDANT_OID)" "$TEST_ROOT/output")" -eq 2 ] \
    || fail "$scenario did not certify both waves with the newest descendant"
  [ "$(grep -Fxc "nearest-application-run <$DESCENDANT_OID> <--repo> <fixture/repo>" "$TEST_LOG")" -eq 2 ] \
    || fail "$scenario did not ask once per wave whether the newest descendant's run ran the product's checks"
  [ "$(grep -Fxc 'gh <api> <repos/{owner}/{repo}> <--jq> <.full_name>' "$TEST_LOG")" -eq 1 ] \
    || fail "$scenario did not ask for its repository's name once"
  [ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 2 ] || fail "$scenario did not complete both waves"
  grep -Fq '"version":"1.2.3"' "$TEST_ROOT/output" || fail "$scenario did not finish serving verification"
  if [ "$scenario" = postmerge_cancelled_wait ]; then
    [ "$(grep -Fxc "roll-train: Waiting for post-merge CI: $ROLL_OID (own run cancelled; waiting on $DESCENDANT_OID)" "$TEST_ROOT/output")" -eq 2 ] \
      || fail 'pending descendant did not wait once per wave before success'
    [ "$(grep -Fc 'createdAt' "$TEST_LOG")" -eq 4 ] || fail 'pending descendant was not polled again for both waves'
  fi
  if [ "$scenario" = postmerge_cancelled_history ]; then
    [ "$(grep -Fc '<--limit> <200>' "$TEST_LOG")" -eq 2 ] || fail 'full CI history window was not widened for both waves'
  fi
  if [ "$scenario" = postmerge_cancelled_again_rerun ]; then
    [ "$(grep -Fxc "roll-train: Waiting for post-merge CI: $ROLL_OID (own run cancelled; run on $DESCENDANT_OID cancelled; waiting for a newer run)" "$TEST_ROOT/output")" -eq 2 ] \
      || fail 'cancelled newest descendant did not wait once per wave before its re-run passed'
    [ "$(grep -Fc 'createdAt' "$TEST_LOG")" -eq 4 ] || fail 'cancelled newest descendant was not polled again for both waves'
  fi
done
printf 'roll train test: cancelled own CI accepts newest green coverage, waits for running or cancelled coverage, and searches beyond a full window\n'

# A later commit's green run is not proof by itself: a brochure, document or app change is green
# without the product's own checks having run. It counts only where those checks ran at the roll
# commit or at a commit that contains it.
reset_case
SCENARIO=postmerge_cancelled_lane_above_full
bash "$TRAIN" "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --ci-timeout 30 --poll-interval 1 \
  >"$TEST_ROOT/output" 2>&1 || fail 'a lane run above a full run that contains the roll did not certify it'
[ "$(grep -Fxc "roll-train: Post-merge CI verified: $ROLL_OID (own run cancelled; covered by $OLDER_DESCENDANT_OID)" "$TEST_ROOT/output")" -eq 2 ] \
  || fail 'the commit that ran the product checks was not named as the cover in both waves'
[ "$(grep -Fxc "git <merge-base> <--is-ancestor> <$ROLL_OID> <$OLDER_DESCENDANT_OID>" "$TEST_LOG")" -eq 2 ] \
  || fail 'the commit that ran the product checks was not checked to contain the roll'
[ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 2 ] || fail 'postmerge_cancelled_lane_above_full did not complete both waves'
ci_poll_interval=1
for scenario in postmerge_cancelled_lane postmerge_cancelled_below postmerge_cancelled_unreadable postmerge_cancelled_failed_answer \
    postmerge_cancelled_note_before postmerge_cancelled_word_after postmerge_cancelled_no_script; do
  reset_case
  SCENARIO=$scenario
  if [ "$scenario" = postmerge_cancelled_no_script ]; then
    mv "$FIXTURE_ROOT/scripts/nearest-application-run.sh" "$TEST_ROOT/nearest-application-run.sh.away"
  fi
  # Room for two whole polls on a loaded machine: each one asks the stand-in as well.
  expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" \
    --ci-timeout "$((8 * ci_poll_interval))" --poll-interval "$ci_poll_interval"
  if [ "$scenario" = postmerge_cancelled_no_script ]; then
    mv "$TEST_ROOT/nearest-application-run.sh.away" "$FIXTURE_ROOT/scripts/nearest-application-run.sh"
  fi
  grep -Fq "post-merge CI ($ROLL_OID) timed out" "$TEST_ROOT/output" \
    || fail "$scenario did not retain the original post-merge deadline"
  [ "$(grep -Fxc "roll-train: Waiting for post-merge CI: $ROLL_OID (own run cancelled; the run on $DESCENDANT_OID does not prove the product's checks for it; waiting for a newer run)" "$TEST_ROOT/output")" -ge 2 ] \
    || fail "$scenario did not keep waiting for a run of the product's checks"
  if grep -Fq 'covered by' "$TEST_ROOT/output"; then fail "$scenario certified the roll with a run that does not prove it"; fi
  if grep -Fq 'post-merge CI failed for' "$TEST_ROOT/output"; then fail "$scenario stopped the train as a failure"; fi
  [ "$(grep -Fc 'createdAt' "$TEST_LOG")" -ge 2 ] || fail "$scenario did not repoll for a newer run"
  [ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 1 ] || fail "$scenario did not stop after the first merge"
  if grep -Fq "roll-cell <$SERVING>" "$TEST_LOG"; then fail "$scenario started serving wave"; fi
  case "$scenario" in
    postmerge_cancelled_no_script)
      if grep -Fq 'nearest-application-run <' "$TEST_LOG"; then fail "$scenario ran a script that is not there"; fi ;;
    *)
      [ "$(grep -Fxc "nearest-application-run <$DESCENDANT_OID> <--repo> <fixture/repo>" "$TEST_LOG")" -ge 2 ] \
        || fail "$scenario did not ask again about the newest descendant" ;;
  esac
  if [ "$scenario" = postmerge_cancelled_below ]; then
    grep -Fxq "git <merge-base> <--is-ancestor> <$ROLL_OID> <$BELOW_OID>" "$TEST_LOG" \
      || fail 'the commit that ran the product checks was not checked to contain the roll'
  fi
done
printf "roll train test: after cancelled own CI a later lane run certifies nothing; a run of the product's checks counts only at or above the roll\n"

for scenario in postmerge_cancelled_failure postmerge_cancelled_timed_out; do
  reset_case
  SCENARIO=$scenario
  expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --ci-timeout 30 --poll-interval 1
  grep -Fxq "roll-train: ERROR: post-merge CI failed for $DESCENDANT_OID, which contains $ROLL_OID" "$TEST_ROOT/output" \
    || fail "$scenario did not refuse the newest descendant with the exact message"
  [ "$(grep -Fc 'createdAt' "$TEST_LOG")" -eq 1 ] || fail "$scenario retried a completed descendant"
  [ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 1 ] || fail "$scenario did not stop after the first merge"
  if grep -Fq "roll-cell <$SERVING>" "$TEST_LOG"; then fail "$scenario started serving wave"; fi
done
printf 'roll train test: failed or timed-out newest descendant blocks serving despite older green coverage\n'

ci_poll_interval=1
for scenario in postmerge_cancelled_unrelated postmerge_cancelled_missing postmerge_cancelled_again; do
  reset_case
  SCENARIO=$scenario
  expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" \
    --ci-timeout "$((4 * ci_poll_interval))" --poll-interval "$ci_poll_interval"
  grep -Fq "post-merge CI ($ROLL_OID) timed out" "$TEST_ROOT/output" \
    || fail "$scenario did not retain the original post-merge deadline"
  [ "$(grep -Fc 'createdAt' "$TEST_LOG")" -ge 2 ] || fail "$scenario did not repoll for descendant coverage"
  [ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 1 ] || fail "$scenario did not stop after the first merge"
  if grep -Fq "roll-cell <$SERVING>" "$TEST_LOG"; then fail "$scenario started serving wave"; fi
  if grep -Fq 'covered by' "$TEST_ROOT/output"; then fail "$scenario certified without a descendant"; fi
  if [ "$scenario" = postmerge_cancelled_unrelated ]; then
    grep -Fxq "git <merge-base> <--is-ancestor> <$ROLL_OID> <$UNRELATED_OID>" "$TEST_LOG" \
      || fail 'unrelated green CI never reached the ancestry check'
  fi
  if [ "$scenario" = postmerge_cancelled_again ]; then
    [ "$(grep -Fxc "roll-train: Waiting for post-merge CI: $ROLL_OID (own run cancelled; run on $DESCENDANT_OID cancelled; waiting for a newer run)" "$TEST_ROOT/output")" -ge 2 ] \
      || fail 'cancelled newest descendant was not repolled until the deadline'
    if grep -Fq 'post-merge CI failed for' "$TEST_ROOT/output"; then fail 'cancelled newest descendant stopped the train as a failure'; fi
  fi
done
printf 'roll train test: unrelated green runs, missing descendants and a cancelled newest descendant time out after cancelled own CI\n'

# A failed own run is never accepted. The train names the run, asks for a
# re-run once per failed attempt, and continues only on a successful attempt.
action="roll-train: ACTION REQUIRED: post-merge CI run $CI_RUN_ID attempt 1 failed for $ROLL_OID. If the failure is unrelated to the change, re-run it: gh run rerun $CI_RUN_ID --failed (after a provider integration failure, the whole run: gh run rerun $CI_RUN_ID). The train waits for a successful attempt until the post-merge CI deadline."
failed_wait="roll-train: Waiting for post-merge CI: $ROLL_OID (run $CI_RUN_ID attempt 1 failed; waiting for a re-run)"
reset_case
SCENARIO=postmerge_failure_rerun
rerun_polls_per_wave=6
bash "$TRAIN" "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" \
  --ci-timeout "$((5 * rerun_polls_per_wave * ci_poll_interval))" --poll-interval "$ci_poll_interval" \
  >"$TEST_ROOT/output" 2>&1 || fail 'postmerge_failure_rerun did not continue after a successful re-run'
for wave in 1 2; do
  for attempt in 1 2; do
    expected_action=${action/attempt 1/attempt $attempt}
    [ "$(awk -v wave="$wave" -v expected="$expected_action" '
      /^roll-train: Wave [12] PR: / { active = ($3 == wave) }
      active && $0 == expected { count++ }
      END { print count + 0 }
    ' "$TEST_ROOT/output")" -eq 1 ] || fail "attempt $attempt was not announced exactly once in wave $wave"
  done
done
[ "$(grep -Fc 'ACTION REQUIRED' "$TEST_ROOT/output")" -eq 4 ] || fail 'failed attempts produced unexpected action notices'
for attempt in 1 2; do
  expected_wait=${failed_wait/attempt 1/attempt $attempt}
  [ "$(grep -Fxc "$expected_wait" "$TEST_ROOT/output")" -eq 4 ] \
    || fail "failed attempt $attempt was not polled twice per wave"
done
[ "$(grep -Fxc "roll-train: Waiting for post-merge CI: $ROLL_OID" "$TEST_ROOT/output")" -eq 2 ] \
  || fail 'running re-run was not awaited once per wave'
[ "$(grep -Fxc "roll-train: Post-merge CI verified: $ROLL_OID (run $CI_RUN_ID attempt 3)" "$TEST_ROOT/output")" -eq 2 ] \
  || fail 'successful re-run did not verify both waves by run and attempt'
[ "$(grep -Fc "<--commit> <$ROLL_OID>" "$TEST_LOG")" -eq "$((2 * rerun_polls_per_wave))" ] \
  || fail 'own run was not polled six times per wave'
for cell in "$BACKUP" "$SERVING"; do
  [ "$(wc -l <"$STATE_DIR/own_polls-$cell" | tr -d ' ')" -eq "$rerun_polls_per_wave" ] \
    || fail "$cell did not exercise all failed and successful attempts"
done
if grep -Fq 'createdAt' "$TEST_LOG"; then fail 'failed own run looked for covering runs'; fi
[ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 2 ] || fail 'postmerge_failure_rerun did not complete both waves'
grep -Fq '"version":"1.2.3"' "$TEST_ROOT/output" || fail 'postmerge_failure_rerun did not finish serving verification'

reset_case
SCENARIO=postmerge_failure
expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" \
  --ci-timeout "$((4 * ci_poll_interval))" --poll-interval "$ci_poll_interval"
grep -Fq "post-merge CI ($ROLL_OID) timed out" "$TEST_ROOT/output" || fail 'failed own run did not wait until the post-merge deadline'
[ "$(grep -Fxc "$action" "$TEST_ROOT/output")" -eq 1 ] || fail 'one failed attempt was announced more than once'
[ "$(grep -Fxc "$failed_wait" "$TEST_ROOT/output")" -ge 2 ] || fail 'failed own run was not repolled'
if grep -Fq 'Post-merge CI verified' "$TEST_ROOT/output"; then fail 'failed own run was accepted'; fi
if grep -Fq 'createdAt' "$TEST_LOG"; then fail 'failed own run looked for covering runs'; fi
[ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 1 ] || fail 'postmerge_failure did not stop after the first merge'
if grep -Fq "roll-cell <$SERVING>" "$TEST_LOG"; then fail 'postmerge_failure started serving wave'; fi
while IFS= read -r path; do [ -d "$path" ] || fail 'postmerge_failure removed its failed worktree'; done <"$STATE_DIR/worktrees"
printf 'roll train test: failed own merge CI waits for a successful re-run, announced once per attempt, and never passes without one\n'

# A provider returning success after the deadline must still fail. Real sleep
# also exercises the watchdog for a read-only provider call that is hung.
# Allow the preceding PR checks two seconds so the three-second provider
# delay exercises the intended post-merge watchdog under normal test load.
for scenario in slow_ci slow_argo; do
  reset_case
  SCENARIO=$scenario
  expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" \
    --ci-timeout 2 --argo-timeout 1 --poll-interval 1
  grep -Fq 'timed out' "$TEST_ROOT/output" || fail "$scenario accepted a success after its deadline"
  if grep -Fq 'read failed with exit' "$TEST_ROOT/output"; then fail "$scenario retried a read that timed out"; fi
  [ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 1 ] || fail "$scenario did not reach the intended post-merge deadline"
  if grep -Fq "roll-cell <$SERVING>" "$TEST_LOG"; then fail "$scenario started serving wave"; fi
  while IFS= read -r path; do [ -d "$path" ] || fail "$scenario removed its failed worktree"; done <"$STATE_DIR/worktrees"
done
printf 'roll train test: slow GitHub and kubectl success cannot bypass polling deadlines\n'

reset_case
SCENARIO=cleanup_failure
expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work"
grep -Fq '<switch> <--detach> <aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa>' "$TEST_LOG" \
  || fail 'cleanup did not detach the verified worktree at its exact head'
grep -Fq '<update-ref> <-d>' "$TEST_LOG" || fail 'cleanup failure fixture never reached local ref deletion'
if grep -Fq '<worktree> <remove>' "$TEST_LOG"; then fail 'failed branch cleanup removed the worktree'; fi
if grep -Fq "roll-cell <$SERVING>" "$TEST_LOG"; then fail 'failed backup cleanup started serving wave'; fi
while IFS= read -r path; do [ -d "$path" ] || fail 'failed cleanup did not retain its worktree'; done <"$STATE_DIR/worktrees"
printf 'roll train test: branch cleanup failure retains worktree and stops the train\n'

# macOS Bash 3.2 drops function-local variables before an EXIT trap when a
# sourced subshell helper exits. Check the direct call with nounset enabled,
# outside the main train's dynamic scope, and preserve gh's pending exit code.
mkdir -p "$TEST_ROOT/direct-watchdog"
if ! /bin/bash -u -s -- "$TRAIN" "$TEST_ROOT/direct-watchdog" \
  >"$TEST_ROOT/direct-watchdog.stdout" 2>"$TEST_ROOT/direct-watchdog.stderr" <<'EOF_WATCHDOG'
source "$1"
RUN_DIR=$2
result=0
run_before "$((SECONDS + 10))" 'fixture pending command' \
  /bin/bash -c 'printf "pending fixture\n"; exit 8' || result=$?
[ "$result" -eq 8 ] || { printf 'pending exit code became %s\n' "$result" >&2; exit 1; }
EOF_WATCHDOG
then
  cat "$TEST_ROOT/direct-watchdog.stderr" >&2
  fail 'direct watchdog helper failed to preserve pending exit code'
fi
[ "$(cat "$TEST_ROOT/direct-watchdog.stdout")" = 'pending fixture' ] || fail 'direct watchdog lost command stdout'
[ ! -s "$TEST_ROOT/direct-watchdog.stderr" ] || fail 'direct watchdog emitted a trap or unbound variable error'
printf 'roll train test: sourced watchdog preserves pending exit code and stdout under nounset\n'

# Import in an isolated shell so the script's helper names cannot overwrite
# this harness. Importing the script must not start a train.
run_predicate() {
  bash -c 'source "$1"; "$2" "$3" "$4"' _ "$TRAIN" "$1" "$VERSION" "${2:-}"
}
argo_good='{"status":{"sync":{"status":"Synced","revision":"1.2.3"},"health":{"status":"Healthy"}}}'
printf '%s\n' "$argo_good" | run_predicate argo_converged || fail 'converged Argo fixture refused'
for bad in '{}' '{"status":{"sync":{"status":"OutOfSync","revision":"1.2.3"},"health":{"status":"Healthy"}}}' \
  '{"status":{"sync":{"status":"Synced","revision":"1.2.2"},"health":{"status":"Healthy"}}}' \
  '{"status":{"sync":{"status":"Synced","revision":"1.2.3"},"health":{"status":"Progressing"}}}' \
  '{"status":{"sync":{"status":"Synced","revision":"1.2.3"}}}' 'invalid JSON'; do
  if printf '%s\n' "$bad" | run_predicate argo_converged >/dev/null 2>&1; then fail 'nonconverged Argo fixture accepted'; fi
done
printf 'roll train test: Argo sync, health, revision, and malformed JSON predicates passed\n'

pods_good='{"items":[{"spec":{"containers":[{"name":"witself-server","image":"ghcr.io/witwave-ai/witself-server:1.2.3"}]},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}],"containerStatuses":[{"name":"witself-server","image":"ghcr.io/witwave-ai/witself-server:1.2.3","ready":true,"state":{"running":{}}}]}}]}'
printf '%s\n' "$pods_good" | run_predicate pods_converged || fail 'matching pod images refused'
for bad in '{}' '{"items":[]}' '{"items":[{"spec":{"containers":[]}}]}' \
  '{"items":[{"spec":{"containers":[{"image":"ghcr.io/witwave-ai/witself-server:1.2.2"}]}}]}' \
  '{"items":[{"spec":{"containers":[{"image":"ghcr.io/witwave-ai/witself-server:11.2.3"}]}}]}' \
  '{"items":[{"spec":{"containers":[{"image":"ghcr.io/witwave-ai/witself-server:1.2.3"}]}},{"spec":{"containers":[{"image":"ghcr.io/witwave-ai/witself-server:1.2.2"}]}}]}' \
  'invalid JSON'; do
  if printf '%s\n' "$bad" | run_predicate pods_converged >/dev/null 2>&1; then fail 'nonconverged pod fixture accepted'; fi
done
printf 'roll train test: pod images require nonempty exact-version matches\n'

pods_digest=$(printf '%s\n' "$pods_good" | jq --arg image "ghcr.io/witwave-ai/witself-server@$BACKUP_DIGEST" '
  .items += [.items[0] | .spec.containers[0].name = "witself-worker" |
    .status.containerStatuses[0].name = "witself-worker"] |
  .items[].spec.containers[0].image = $image |
  .items[].status.containerStatuses[0].image = $image
')
printf '%s\n' "$pods_digest" | run_predicate pods_converged "$BACKUP_DIGEST" || fail 'matching server and worker digests refused'
if printf '%s\n' "$pods_digest" | jq --arg image "ghcr.io/witwave-ai/witself-server@$OLD_DIGEST" \
  '.items[1].status.containerStatuses[0].image = $image' | run_predicate pods_converged "$BACKUP_DIGEST"; then
  fail 'correct server digest hid a stale running worker digest'
fi
printf 'roll train test: matching server digest cannot hide a stale running worker digest\n'

for image_id in "ghcr.io/witwave-ai/witself-server@$BACKUP_DIGEST" \
  "docker-pullable://ghcr.io/witwave-ai/witself-server@$BACKUP_DIGEST" \
  "$BACKUP_DIGEST" "docker://$BACKUP_DIGEST"; do
  pods_image_id=$(printf '%s\n' "$pods_digest" | jq --arg image_id "$image_id" '
    .items[].status.containerStatuses[0] |=
      (.image = "ghcr.io/witwave-ai/witself-server:1.2.2" | .imageID = $image_id)
  ')
  printf '%s\n' "$pods_image_id" | run_predicate pods_converged "$BACKUP_DIGEST" || fail 'tagged status with matching runtime imageID refused'
  if printf '%s\n' "$pods_image_id" | jq '.items[1].spec.containers[0].image = "ghcr.io/witwave-ai/witself-server:1.2.3"' \
    | run_predicate pods_converged "$BACKUP_DIGEST"; then
    fail 'matching imageID hid an unpinned worker spec'
  fi
  if printf '%s\n' "$pods_image_id" | jq --arg image_id "$OLD_DIGEST" '.items[1].status.containerStatuses[0].imageID = $image_id' \
    | run_predicate pods_converged "$BACKUP_DIGEST"; then
    fail 'tagged status with stale worker imageID accepted'
  fi
done
if printf '%s\n' "$pods_good" | jq --arg image_id "$BACKUP_DIGEST" '
  .items[0].status.containerStatuses[0] |= (.image = "ghcr.io/witwave-ai/witself-server:1.2.2" | .imageID = $image_id)
' | run_predicate pods_converged; then
  fail 'runtime imageID bypassed tag-only status validation'
fi
printf 'roll train test: runtime imageID certifies pinned status while spec, worker digest, and tag-mode guards remain enforced\n'

pods_bare=$(printf '%s\n' "$pods_digest" | jq --arg config "$CONFIG_DIGEST" '
  .items[].status.containerStatuses[0] |= (.imageID = .image | .image = $config)
')
printf '%s\n' "$pods_bare" | run_predicate pods_converged "$BACKUP_DIGEST" || fail 'bare config status with matching manifest imageID refused'
for bad_id in null false 42 '""' '"sha256:short"' \
  "\"$BACKUP_DIGEST\"" "\"bad reference@$BACKUP_DIGEST\"" \
  "\"repo@@$BACKUP_DIGEST\"" "\"repo@$OLD_DIGEST\""; do
  if printf '%s\n' "$pods_bare" | jq --argjson bad "$bad_id" \
    '.items[1].status.containerStatuses[0].imageID = $bad' | run_predicate pods_converged "$BACKUP_DIGEST"; then
    fail 'bare worker status accepted missing, malformed, or stale manifest imageID'
  fi
done
if printf '%s\n' "$pods_bare" | jq 'del(.items[1].status.containerStatuses)' | run_predicate pods_converged "$BACKUP_DIGEST"; then
  fail 'bare status fixture converged with missing worker statuses'
fi
if printf '%s\n' "$pods_bare" | jq '.items[1].status.containerStatuses = []' | run_predicate pods_converged "$BACKUP_DIGEST"; then
  fail 'bare status fixture converged vacuously with empty worker statuses'
fi
if printf '%s\n' "$pods_bare" | run_predicate pods_converged; then
  fail 'bare status imageID bypassed tag-only convergence'
fi
printf 'roll train test: bare config status requires a matching manifest imageID and complete worker statuses\n'

cp "$FIXTURE_ROOT/.gitops/cells/$BACKUP/values.yaml" "$TEST_ROOT/inconsistent-pin.yaml"
"$ROLL_TRAIN_REAL_YQ" -i '
  .apps.witselfServer.imageDigest = strenv(BACKUP_DIGEST) |
  .apps.witselfServer.chartVersion = "1.2.3"
' "$TEST_ROOT/inconsistent-pin.yaml"
result=0
bash -c '
  source "$1"
  VERSION=1.2.3 ARGO_TIMEOUT=1
  cell_worker_enabled() { printf "true\n"; }
  wait_argo "$2" witself "$3"
' _ "$TRAIN" "$BACKUP" "$TEST_ROOT/inconsistent-pin.yaml" >"$TEST_ROOT/output" 2>&1 || result=$?
[ "$result" -ne 0 ] || fail 'inconsistent digest release pin accepted'
grep -Fq 'invalid or inconsistent chartVersion/imageTag for digest pin' "$TEST_ROOT/output" || fail 'digest release validation lost its original failure'
if grep -Fq 'does not record target release' "$TEST_ROOT/output"; then fail 'digest release failure was mislabeled as a target release mismatch'; fi
printf 'roll train test: inconsistent digest release pin preserves its validation error\n'

reset_case
bash "$TRAIN" "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --poll-interval 1 >"$TEST_ROOT/output" 2>&1 \
  || fail 'offline two-wave train failed'
[ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 2 ] || fail 'train did not merge exactly two waves'
assert_roll_cell_calls 'schema attestation was not forwarded exactly, once per wave' \
  "roll-cell <$BACKUP> <$VERSION> <--no-schema-change>" \
  "roll-cell <$SERVING> <$VERSION> <--no-schema-change>"
[ "$(grep -Fc '<--match-head-commit> <aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa>' "$TEST_LOG")" -eq 2 ] \
  || fail 'merges were not fenced to the approved OID'
[ "$(grep -Fc '<--workflow> <ci.yml>' "$TEST_LOG")" -eq 2 ] || fail 'post-merge CI was not verified for both waves'
grep -Fq '<--commit> <cccccccccccccccccccccccccccccccccccccccc>' "$TEST_LOG" || fail 'post-merge CI was not pinned to merge OID'
awk -v serving="$SERVING" '
  /^gh <pr> <merge>/ { merged++ }
  /^kubectl/ && /<get> <deployments>/ && merged > 0 { verified++ }
  /^roll-cell/ && index($0, "<" serving ">") { if (verified < 1) exit 1; serving_seen=1 }
  END { if (!serving_seen) exit 1 }
' "$TEST_LOG" || fail 'serving wave preceded backup pod verification'
while IFS= read -r path; do [ ! -d "$path" ] || fail 'successful wave retained its worktree'; done <"$STATE_DIR/worktrees"
grep -Fq '"version":"1.2.3"' "$TEST_ROOT/output" || fail 'train omitted final serving version'
[ "$(grep '^witself-infra ' "$TEST_LOG")" = "$(printf 'witself-infra <health> <--json> <-cell> <%s>\n' "$BACKUP" "$SERVING")" ] \
  || fail 'infra health did not probe exactly the two train cells, in wave order'
grep -Fxq "{\"name\":\"$SERVING\",\"state\":\"ok\",\"latency_ms\":1,\"checked_at\":\"2026-10-01T00:00:00Z\"}" "$TEST_ROOT/output" \
  || fail 'serving health record was not printed'
grep -Eq "^roll-train: Both waves verified at $VERSION\. Run record: /" "$TEST_ROOT/output" \
  || fail 'checked train changed its success line'
if grep -Eq '<(--force|--force-with-lease|-f)>' "$TEST_LOG"; then fail 'train used force'; fi
printf 'roll train test: offline two-wave success, merge fences, CI, order, cleanup, and health passed\n'

# The health step judges only the train's cells. A train cell that the local
# inventory lacks is reported and named in the summary; any other health
# failure stops the train after both waves merged.
reset_case
SCENARIO=health_cell_absent
bash "$TRAIN" "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --poll-interval 1 >"$TEST_ROOT/output" 2>&1 \
  || fail 'a train cell missing from the inventory stopped the train'
grep -Fxq "roll-train: Fleet health not checked for $SERVING: the local witself-infra inventory has no entry for it" "$TEST_ROOT/output" \
  || fail 'missing inventory entry was not reported'
grep -Eq "^roll-train: Both waves verified at $VERSION\. Fleet health was not checked for $SERVING\. Run record: /" "$TEST_ROOT/output" \
  || fail 'final summary did not name the unchecked cell'
if grep -Fq 'is not in the infra inventory' "$TEST_ROOT/output"; then fail 'the inventory refusal was printed as an error'; fi
grep -Fq "{\"name\":\"$BACKUP\",\"state\":\"ok\"" "$TEST_ROOT/output" || fail 'backup health record was not printed'
while IFS= read -r path; do [ ! -d "$path" ] || fail 'health_cell_absent retained a verified worktree'; done <"$STATE_DIR/worktrees"

for scenario in health_cell_down health_inventory_missing; do
  reset_case
  SCENARIO=$scenario
  expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --poll-interval 1
  cell=$SERVING calls=2
  [ "$scenario" != health_inventory_missing ] || { cell=$BACKUP calls=1; }
  grep -Fxq "roll-train: ERROR: witself-infra health failed for $cell (exit 1)" "$TEST_ROOT/output" \
    || fail "$scenario did not stop on the failed health of $cell"
  grep -Fxq 'roll-train: stopped during final serving verification (exit 1).' "$TEST_ROOT/output" \
    || fail "$scenario stopped in another phase"
  [ "$(grep -c '^witself-infra ' "$TEST_LOG")" -eq "$calls" ] || fail "$scenario probed the wrong cells"
  [ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 2 ] || fail "$scenario did not merge both waves first"
  if grep -Fq 'Both waves verified' "$TEST_ROOT/output"; then fail "$scenario reported success"; fi
done
grep -Fxq 'witself-infra: no config file at /nonexistent/infra.yaml' "$TEST_ROOT/output" \
  || fail 'the health error was not shown'
printf 'roll train test: fleet health covers only the train cells: a missing inventory entry is reported and skipped, other failures stop\n'

for scenario in digest_success digest_from_tag digest_bare_success; do
  reset_case
  SCENARIO=$scenario
  if [ "$scenario" != digest_from_tag ]; then pin_fixture_cells; fi
  bash "$TRAIN" "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --poll-interval 1 \
    >"$TEST_ROOT/output" 2>&1 || fail "$scenario two-wave train failed"
  [ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 2 ] || fail "$scenario did not merge both waves"
  [ "$(grep -Fc 'image digests match the cell values pin' "$TEST_ROOT/output")" -eq 2 ] || fail "$scenario did not verify both cell-specific digests"
  [ "$(grep -Fxc "ghcr.io/witwave-ai/witself-server@$BACKUP_DIGEST" "$TEST_ROOT/output")" -eq 1 ] || fail "$scenario omitted or duplicated the certified backup image"
  [ "$(grep -Fxc "ghcr.io/witwave-ai/witself-server@$SERVING_DIGEST" "$TEST_ROOT/output")" -eq 1 ] || fail "$scenario omitted or duplicated the certified serving image"
  while IFS= read -r path; do [ ! -d "$path" ] || fail "$scenario retained its worktree"; done <"$STATE_DIR/worktrees"
done
printf 'roll train test: pinned and first-pin waves preserve live version evidence and converge on each written cell pin\n'

for scenario in digest_bare_unknown digest_bare_missing digest_bare_malformed; do
  reset_case
  SCENARIO=$scenario
  pin_fixture_cells
  expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work"
  if [ "$scenario" = digest_bare_unknown ]; then
    grep -Fq "$BACKUP live image digest has no matching release pin in the cell values" "$TEST_ROOT/output" \
      || fail 'bare status with unknown manifest missed the existing pin refusal'
  else
    grep -Fq 'pod witself-worker-pod container witself-worker: bare status image requires a valid repository@sha256 imageID' "$TEST_ROOT/output" \
      || fail "$scenario did not identify the pod and container"
  fi
  if grep -Eq '^(roll-cell|git <(add|commit|push)>|gh <pr> <(create|merge)>)' "$TEST_LOG"; then
    fail "$scenario edited pins or published a wave"
  fi
done
printf 'roll train test: bare status with unknown, missing, or malformed imageID stops before pin edits\n'

for scenario in digest_pod_spec_mismatch digest_pod_status_mismatch digest_deployment_mismatch digest_tag_mismatch; do
  reset_case
  SCENARIO=$scenario
  pin_fixture_cells
  expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --argo-timeout 2 --poll-interval 1
  [ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 1 ] || fail "$scenario failed before convergence"
  grep -Fq 'Argo convergence' "$TEST_ROOT/output" || fail "$scenario missed convergence check"
  grep -Fq 'timed out' "$TEST_ROOT/output" || fail "$scenario failed without waiting for the written digest"
  if grep -Fq "roll-cell <$SERVING>" "$TEST_LOG"; then fail "$scenario started serving wave"; fi
done
printf 'roll train test: stale requested, running, deployment digests and matching tags cannot certify a pinned wave\n'

reset_case
SCENARIO=digest_concurrent_live
pin_fixture_cells
expect_failure "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work"
grep -Fq 'no matching release pin' "$TEST_ROOT/output" || fail 'unmapped concurrent live digest was not refused'
if grep -Fq 'gh <pr> <merge>' "$TEST_LOG"; then fail 'unmapped live digest reached merge'; fi
printf 'roll train test: concurrent unknown live digest stops before merge\n'

reset_case
mkdir -p "$TEST_ROOT/evidence backup" "$TEST_ROOT/evidence serving"
(
  cd "$TEST_ROOT"
  bash "$TRAIN" "$VERSION" --backup-evidence 'evidence backup' --backup-evidence 'evidence serving' \
    --workdir relative-work --poll-interval 1
) >"$TEST_ROOT/output" 2>&1 || fail 'backup evidence train failed'
evidence_gate="<--evidence-cells> <$BACKUP,$SERVING> <--backup-evidence> <$TEST_ROOT/evidence backup> <--backup-evidence> <$TEST_ROOT/evidence serving>"
assert_roll_cell_calls 'backup evidence gate arguments were not forwarded exactly, once per wave' \
  "roll-cell <$BACKUP> <$VERSION> $evidence_gate" \
  "roll-cell <$SERVING> <$VERSION> $evidence_gate"
[ -d "$TEST_ROOT/relative-work" ] || fail 'relative --workdir was not resolved from invocation directory'
if grep -Fq '<--no-schema-change>' "$TEST_LOG"; then fail 'evidence path introduced a schema attestation'; fi
printf 'roll train test: evidence pair and paths with spaces reach both gates exactly; relative workdir preserved\n'

# The default call above deliberately contains no age override. Explicit bounds
# retain their spelling, including minute units, in both separate wave calls.
for age in 1m 1h 1439m 72h 4320m; do
  reset_case
  bash "$TRAIN" "$VERSION" --backup-evidence "$TEST_ROOT/evidence backup" \
    --backup-evidence "$TEST_ROOT/evidence serving" --evidence-max-age "$age" \
    --workdir "$TEST_ROOT/work" --poll-interval 1 >"$TEST_ROOT/output" 2>&1 \
    || fail 'valid evidence age override was rejected'
  age_gate="<--evidence-cells> <$BACKUP,$SERVING> <--evidence-max-age> <$age> <--backup-evidence> <$TEST_ROOT/evidence backup> <--backup-evidence> <$TEST_ROOT/evidence serving>"
  assert_roll_cell_calls 'evidence age override was not forwarded byte-for-byte once per wave' \
    "roll-cell <$BACKUP> <$VERSION> $age_gate" \
    "roll-cell <$SERVING> <$VERSION> $age_gate"
done
printf 'roll train test: evidence age boundaries and minute override reach both waves unchanged\n'

reset_case
SCENARIO=evidence_ages_out
expect_failure "$VERSION" --backup-evidence "$TEST_ROOT/evidence backup" \
  --backup-evidence "$TEST_ROOT/evidence serving" --evidence-max-age 1439m \
  --workdir "$TEST_ROOT/work" --poll-interval 1
age_gate="<--evidence-cells> <$BACKUP,$SERVING> <--evidence-max-age> <1439m> <--backup-evidence> <$TEST_ROOT/evidence backup> <--backup-evidence> <$TEST_ROOT/evidence serving>"
assert_roll_cell_calls 'wave 2 did not independently check its evidence age gate' \
  "roll-cell <$BACKUP> <$VERSION> $age_gate" \
  "roll-cell <$SERVING> <$VERSION> $age_gate"
grep -Fq 'backup evidence exceeds max age at wave 2' "$TEST_ROOT/output" \
  || fail 'wave 2 evidence age failure was not propagated'
[ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 1 ] || fail 'stale wave 2 evidence was merged'
[ "$(grep -Fc 'gh <pr> <create>' "$TEST_LOG")" -eq 1 ] || fail 'stale wave 2 evidence reached PR creation'
printf 'roll train test: evidence aging out at the second wave stops before its PR\n'

for scenario in delayed_checks delayed_required; do
  reset_case
  SCENARIO=$scenario
  bash "$TRAIN" "$VERSION" --no-schema-change --workdir "$TEST_ROOT/work" --poll-interval 1 \
    >"$TEST_ROOT/output" 2>&1 || fail "$scenario was not treated as pending registration"
  [ -f "$STATE_DIR/registration_delayed" ] || fail "$scenario fixture was not exercised"
  [ "$(grep -Fc 'gh <pr> <checks>' "$TEST_LOG")" -ge 6 ] || fail "$scenario skipped rechecking before merge"
  [ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 2 ] || fail "$scenario did not complete both waves"
done
printf 'roll train test: initial missing checks and required checks wait for registration\n'

# The production pair keeps the shared backup cell as wave one and rolls the
# production serving cell as wave two. That cell pins an older release than the
# backup cell. Every name, kube context and URL must come from the selected
# pair: the default serving cell must not appear anywhere.
reset_case
mkdir -p "$TEST_ROOT/evidence backup" "$TEST_ROOT/evidence production"
production_args=("$VERSION" --cells "$BACKUP,$PRODUCTION"
  --backup-evidence "$TEST_ROOT/evidence backup" --backup-evidence "$TEST_ROOT/evidence production"
  --workdir "$TEST_ROOT/work")
bash "$TRAIN" "${production_args[@]}" --dry-run >"$TEST_ROOT/output" 2>&1 || fail 'production pair dry run failed'
grep -Fxq "Wave 1: $BACKUP (context witself-$BACKUP)" "$TEST_ROOT/output" \
  || fail 'production pair plan lost the backup wave'
grep -Fxq "Wave 2: $PRODUCTION (context witself-$PRODUCTION), only after wave 1 verified." "$TEST_ROOT/output" \
  || fail 'production pair plan lost the production wave'
grep -Fxq "Serving origin: https://<origin/main .gitops/cells/$PRODUCTION/values.yaml cell.apiHost>" "$TEST_ROOT/output" \
  || fail 'production pair plan does not read the serving origin from the production cell'
SCENARIO=digest_success
pin_fixture_cells
bash "$TRAIN" "${production_args[@]}" --poll-interval 1 >"$TEST_ROOT/output" 2>&1 \
  || fail 'production pair train failed'
production_gate="<--evidence-cells> <$BACKUP,$PRODUCTION> <--backup-evidence> <$TEST_ROOT/evidence backup> <--backup-evidence> <$TEST_ROOT/evidence production>"
assert_roll_cell_calls 'production pair gate arguments were not forwarded exactly, once per wave' \
  "roll-cell <$BACKUP> <$VERSION> $production_gate" \
  "roll-cell <$PRODUCTION> <$VERSION> $production_gate"
[ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 2 ] || fail 'production pair train did not merge exactly two waves'
[ "$(grep -Fc '<--match-head-commit> <aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa>' "$TEST_LOG")" -eq 2 ] \
  || fail 'production pair merges were not fenced to the approved OID'
for title in "Roll $BACKUP to v$VERSION (wave 1)" "Roll $PRODUCTION to v$VERSION (wave 2)"; do
  [ "$(grep -Fc "<--title> <$title>" "$TEST_LOG")" -eq 1 ] || fail "production pair train did not open exactly one PR titled: $title"
done
awk -v serving="$PRODUCTION" '
  /^gh <pr> <merge>/ { merged++ }
  /^kubectl/ && /<get> <deployments>/ && merged > 0 { verified++ }
  /^roll-cell/ && index($0, "<" serving ">") { if (verified < 1) exit 1; serving_seen=1 }
  END { if (!serving_seen) exit 1 }
' "$TEST_LOG" || fail 'production wave preceded backup pod verification'
if grep -Fq "$SERVING" "$TEST_LOG" "$TEST_ROOT/output"; then fail 'production pair train touched the default serving cell'; fi
outside=$(grep '^kubectl ' "$TEST_LOG" \
  | grep -Fvc -e "<--context> <witself-$BACKUP>" -e "<--context> <witself-$PRODUCTION>" || true)
[ "$outside" = 0 ] || fail 'production pair train used a kube context outside the selected pair'
for cell in "$BACKUP" "$PRODUCTION"; do
  grep -Fxq "kubectl <--context> <witself-$cell> <--request-timeout=20s> <get> <ns> <argocd>" "$TEST_LOG" \
    || fail "production pair train did not check the argocd namespace of $cell"
done
production_version="curl <--fail> <--silent> <--show-error> <--connect-timeout> <10> <--max-time> <20> <https://api.$PRODUCTION.invalid/v1/version>"
[ "$(grep '^curl ' "$TEST_LOG")" = "$(printf '%s\n%s' "$production_version" "$production_version")" ] \
  || fail 'serving version was not read exactly twice from the production cell host'
grep -Fxq "roll-train: Preconditions verified; serving version 1.2.1 -> $VERSION" "$TEST_ROOT/output" \
  || fail 'production pair train did not start from the older production release'
[ "$(grep -Fc 'image digests match the cell values pin' "$TEST_ROOT/output")" -eq 2 ] \
  || fail 'production pair train did not verify both cell-specific digests'
[ "$(grep -Fxc "ghcr.io/witwave-ai/witself-server@$BACKUP_DIGEST" "$TEST_ROOT/output")" -eq 1 ] \
  || fail 'production pair train omitted or duplicated the certified backup image'
[ "$(grep -Fxc "ghcr.io/witwave-ai/witself-server@$SERVING_DIGEST" "$TEST_ROOT/output")" -eq 1 ] \
  || fail 'production pair train omitted or duplicated the certified production image'
grep -Fq '"version":"1.2.3"' "$TEST_ROOT/output" || fail 'production pair train omitted final serving version'
[ "$(grep '^witself-infra ' "$TEST_LOG")" = "$(printf 'witself-infra <health> <--json> <-cell> <%s>\n' "$BACKUP" "$PRODUCTION")" ] \
  || fail 'production pair train did not probe exactly its two cells'
while IFS= read -r path; do [ ! -d "$path" ] || fail 'production pair train retained a verified worktree'; done <"$STATE_DIR/worktrees"
printf 'roll train test: production pair train forwards its pair, reads only its contexts and host, and rolls backup first\n'

# Guards compare each cell with the target, never with the other cell. With the
# backup cell already on the target release, wave one refuses before any edit
# and the older production cell stays untouched.
reset_case
SCENARIO=production_backup_at_target
expect_failure "${production_args[@]}"
grep -Fq "$BACKUP desired chartVersion '1.2.3' must be strictly lower than $VERSION" "$TEST_ROOT/output" \
  || fail 'backup cell on the target release was not refused by its own pin guard'
if grep -Eq '^(roll-cell|git <(add|commit|push)>|gh <pr> <(create|merge)>)' "$TEST_LOG"; then
  fail 'production_backup_at_target edited pins or published a wave'
fi
for scenario in production_pins_newer production_live_newer; do
  reset_case
  SCENARIO=$scenario
  expect_failure "${production_args[@]}"
  refusal="$PRODUCTION desired chartVersion '1.2.4' must be strictly lower than $VERSION"
  [ "$scenario" != production_live_newer ] || refusal="$PRODUCTION live Argo revision '1.2.4' is invalid or newer than $VERSION"
  grep -Fq "$refusal" "$TEST_ROOT/output" || fail "$scenario missed the production version guard"
  [ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 1 ] || fail "$scenario did not verify backup first"
  if grep -Fq "roll-cell <$PRODUCTION>" "$TEST_LOG"; then fail "$scenario overwrote a newer production cell"; fi
done
printf 'roll train test: production pair guards are per cell: backup on target refuses wave one; newer production stops wave two\n'
# A stopped train whose wave 1 merged continues with --resume: wave 1 is
# verified, not rolled, and only when main's last change of the backup cell's
# values raised both pins to the target.
for scenario in resume_success resume_success_tag resume_first_digest resume_first_digest_empty; do
  reset_case
  SCENARIO=$scenario
  bash "$TRAIN" "$VERSION" --no-schema-change --resume --workdir "$TEST_ROOT/work" --poll-interval 1 \
    >"$TEST_ROOT/output" 2>&1 || fail "$scenario did not finish the train"
  grep -Fxq "roll-train: Resuming wave 1: $BACKUP already pins $VERSION on origin/main (roll commit $ROLL_OID); verifying instead of rolling" \
    "$TEST_ROOT/output" || fail 'resume did not announce the verified roll commit'
  grep -Fxq "git <log> <-1> <--format=%H> <eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee> <--> <.gitops/cells/$BACKUP/values.yaml>" "$TEST_LOG" \
    || fail 'resume did not find the last change of the backup values'
  grep -Fxq "git <show> <$ROLL_OID^:.gitops/cells/$BACKUP/values.yaml>" "$TEST_LOG" \
    || fail 'resume did not read the pins before the roll commit'
  assert_roll_cell_calls 'resume rolled wave 1 again or lost wave 2' "roll-cell <$SERVING> <$VERSION> <--no-schema-change>"
  [ "$(grep -Fc 'gh <pr> <create>' "$TEST_LOG")" -eq 1 ] || fail 'resume did not open exactly one pull request'
  [ "$(grep -Fc "<--title> <Roll $SERVING to v$VERSION (wave 2)>" "$TEST_LOG")" -eq 1 ] || fail 'resume did not open the wave 2 pull request'
  [ "$(grep -Fc 'gh <pr> <merge>' "$TEST_LOG")" -eq 1 ] || fail 'resume did not merge exactly one wave'
  [ "$(grep -Fxc "roll-train: Post-merge CI verified: $ROLL_OID" "$TEST_ROOT/output")" -eq 2 ] \
    || fail 'resume did not verify post-merge CI of both waves'
  grep -Fq "roll-train: CELL $BACKUP VERIFIED: Synced Healthy revision $VERSION" "$TEST_ROOT/output" \
    || fail 'resume did not verify the backup cell in Argo'
  awk -v backup="<witself-$BACKUP>" -v serving="<$SERVING>" '
    /^kubectl/ && index($0, backup) && /<get> <deployments>/ { verified++ }
    /^roll-cell/ && index($0, serving) { if (verified < 1) exit 1; serving_seen=1 }
    END { if (!serving_seen) exit 1 }
  ' "$TEST_LOG" || fail 'resumed serving wave preceded backup verification'
  if grep -Fq "wave-1-$BACKUP" "$STATE_DIR/worktrees"; then fail 'resume created a wave 1 worktree'; fi
  grep -Fq '"version":"1.2.3"' "$TEST_ROOT/output" || fail 'resume did not finish serving verification'
done

for scenario in resume_not_pinned resume_main_partial resume_parent_at_target resume_parent_partial resume_parent_above; do
  reset_case
  SCENARIO=$scenario
  expect_failure "$VERSION" --no-schema-change --resume --workdir "$TEST_ROOT/work"
  case $scenario in
    resume_not_pinned) field=chartVersion pin=1.2.2 ;;
    resume_main_partial) field=imageTag pin=1.2.2 ;;
    resume_parent_at_target) field=chartVersion pin=1.2.3 ;;
    resume_parent_partial) field=imageTag pin=1.2.3 ;;
    resume_parent_above) field=chartVersion pin=1.2.4 ;;
  esac
  refusal="roll-train: ERROR: --resume requires $BACKUP to pin $VERSION on origin/main; its $field is '$pin'"
  [[ "$scenario" != resume_parent_* ]] ||
    refusal="roll-train: ERROR: --resume cannot verify $BACKUP: commit $ROLL_OID last changed its values but did not raise $field from a lower release (parent pins '$pin'); inspect the cell manually"
  grep -Fxq "$refusal" "$TEST_ROOT/output" || fail "$scenario missed the resume refusal"
  assert_no_wave
  if grep -Fq '<ci.yml>' "$TEST_LOG"; then fail "$scenario verified CI for a roll it refused"; fi
done

reset_case
SCENARIO=resume_digest_kept
expect_failure "$VERSION" --no-schema-change --resume --workdir "$TEST_ROOT/work"
grep -Fxq "roll-train: ERROR: --resume cannot verify $BACKUP: commit $ROLL_OID raised the pins to $VERSION but kept the previous imageDigest; inspect the cell manually" \
  "$TEST_ROOT/output" || fail 'resume_digest_kept missed the digest refusal'
assert_no_wave
if grep -Fq '<ci.yml>' "$TEST_LOG"; then fail 'resume_digest_kept queried post-merge CI'; fi
if grep -Eq '^kubectl .*<get> <(application|applications(\.argoproj\.io)?|app|pods|deployments)>' "$TEST_LOG"; then
  fail 'resume_digest_kept queried Argo or workloads'
fi

reset_case
expect_failure "$VERSION" --no-schema-change --resume --cells "$BACKUP,$PRODUCTION" --workdir "$TEST_ROOT/work"
grep -Fxq 'roll-train: --resume requires the default cell pair' "$TEST_ROOT/output" \
  || fail 'resume accepted the production cell pair'
assert_no_wave

reset_case
bash "$TRAIN" "$VERSION" --no-schema-change --resume --dry-run --workdir "$TEST_ROOT/work" >"$TEST_ROOT/output" 2>&1 \
  || fail 'resume dry run failed'
[ "$(tail -2 "$TEST_ROOT/output" | head -1)" = "Resume: wave 1 is verified, not rolled: the last commit that changed its values on origin/main must raise both pins to $VERSION, pass post-merge CI, and converge in Argo." ] \
  || fail 'resume dry run did not keep the wave 1 resume plan second to last'
[ "$(tail -1 "$TEST_ROOT/output")" = "Resume: wave 2 is verified, not rolled, only when origin/main already pins $SERVING at $VERSION: the last commit that changed its values must raise both pins to $VERSION, pass post-merge CI, and converge in Argo; the serving /v1/version may then already equal $VERSION." ] \
  || fail 'resume dry run did not end with the wave 2 resume plan'
if grep -Eq '^(gh|kubectl|curl|roll-cell|witself-infra)|git.*<(fetch|worktree|commit|push|add|branch|log|show)>' "$TEST_LOG"; then
  fail 'resume dry run invoked an operational command'
fi
bash "$TRAIN" --help >"$TEST_ROOT/output" 2>&1 || fail 'usage failed'
grep -Fxq '  --resume                Verify already merged waves instead of rolling them (default pair only)' "$TEST_ROOT/output" \
  || fail 'usage does not document --resume'
printf 'roll train test: --resume verifies merged waves, rolls an unmerged wave 2, refuses an unpinned, partly pinned or unproven roll, and is planned and documented\n'
PATH="$ORIGINAL_PATH" bash "$SOURCE_ROOT/scripts/test-roll-train-evidence.sh"
PATH="$ORIGINAL_PATH" bash "$SOURCE_ROOT/scripts/test-roll-train-readiness.sh"
PATH="$ORIGINAL_PATH" bash "$SOURCE_ROOT/scripts/test-roll-train-values.sh"
PATH="$ORIGINAL_PATH" bash "$SOURCE_ROOT/scripts/test-roll-train-downgrade.sh"
PATH="$ORIGINAL_PATH" bash "$SOURCE_ROOT/scripts/test-roll-train-merge-fence.sh"
PATH="$ORIGINAL_PATH" bash "$SOURCE_ROOT/scripts/test-roll-train-poll.sh"
printf 'roll train tests passed\n'
