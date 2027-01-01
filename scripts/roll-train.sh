#!/usr/bin/env bash
# Local operator train: GitHub PRs supply desired state; kubectl proves each wave.
# Functions are sourceable so the convergence predicates can be tested offline.

usage() {
  cat <<'EOF'
usage: scripts/roll-train.sh VERSION [options]
  --no-schema-change       Attest that this release cannot advance the DB schema
  --backup-evidence DIR    Forward verified backup artifacts (repeat up to twice)
EOF
  if [ "${SHOW_EVIDENCE_AGE_USAGE:-true}" = true ]; then
    printf '%s\n' '  --evidence-max-age DURATION  Positive whole hours/minutes, no leading zeroes (default 24h; max 72h/4320m)'
  fi
  cat <<'EOF'
  --cells BACKUP,SERVING   Full cell directory names, in wave order
                          Default: civo-sandbox-use1-backup,civo-sandbox-use1-serving
  --serving-url URL        Serving HTTP(S) origin (default: https://cell.apiHost)
  --workdir DIR            Parent for isolated run/worktree directories
                          Default: $(git rev-parse --git-common-dir)/../.roll-train
  --ci-timeout SECONDS     Deadline per PR checks / post-merge CI phase (3600)
  --argo-timeout SECONDS   Deadline per cell convergence phase (1200)
  --poll-interval SECONDS  Poll interval (15)
  --resume                Verify already merged waves instead of rolling them (default pair only)
  --dry-run               Print the plan; no writes or network calls
  --help                  Show this help

VERSION must be MAJOR.MINOR.PATCH without v. A real roll requires either
--no-schema-change or --backup-evidence; these options are mutually exclusive.
Backup evidence requires a reviewed --cells pair in BACKUP,SERVING order: the
default pair or civo-sandbox-use1-backup,civo-prod-use1-serving.
EOF
  if [ "${SHOW_EVIDENCE_AGE_USAGE:-true}" = true ]; then
    printf '%s\n' '--evidence-max-age requires --backup-evidence and cannot accompany --no-schema-change.' \
      'Each wave checks evidence age when it runs; evidence can age out between waves.'
  fi
  cat <<'EOF'
Uses configured Git identity and Signed-off-by, never force-pushes, and leaves
the current worktree and PR for inspection on failure. No automatic resume.
EOF
}

die() { printf 'roll-train: ERROR: %s\n' "$*" >&2; exit 1; }
usage_error() { usage >&2; printf 'roll-train: %s\n' "$*" >&2; exit 2; }
log() { printf 'roll-train: %s\n' "$*"; }

# Bound the digit count before arithmetic to reject overflow and leading zeroes.
valid_evidence_max_age() {
  if [[ "$1" =~ ^[1-9][0-9]?h$ ]]; then
    [ "${1%h}" -le 72 ]
  elif [[ "$1" =~ ^[1-9][0-9]{0,3}m$ ]]; then
    [ "${1%m}" -le 4320 ]
  else
    return 1
  fi
}

valid_version() { [[ "$1" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; }

# Compare decimal components as strings: no shell integer overflow or sort -V
# dependency (the latter is unavailable on stock macOS).
version_lower() {
  local left=$1 right=$2 a b
  valid_version "$left" && valid_version "$right" || return 1
  while :; do
    a=${left%%.*}; b=${right%%.*}
    if [ "${#a}" -ne "${#b}" ]; then [ "${#a}" -lt "${#b}" ]; return; fi
    if [ "$a" != "$b" ]; then [[ "$a" < "$b" ]]; return; fi
    [[ "$left" == *.* ]] || return 1
    left=${left#*.}; right=${right#*.}
  done
}

argo_converged() {
  jq -e --arg version "$1" '
    .status.sync.status == "Synced" and .status.health.status == "Healthy" and
    .status.sync.revision == $version
  ' >/dev/null
}

# The kube context name is operator configuration. Bind every live read to the
# Application's own cell label so an aliased or misconfigured context can never
# certify another cell's healthy workloads as this cell.
require_app_cell_identity() {
  local cell=$1 app=$2 observed
  observed=$(printf '%s\n' "$app" | jq -r '.metadata.labels["witself.io/cell"] // ""')
  [ "$observed" = "$cell" ] ||
    die "Argo Application reached through context witself-$cell identifies cell '${observed:-<none>}', expected $cell: unexpected cell identity"
}

pods_converged() {
  local suffix=":$1" digest=${2:-}
  if [ -n "${2:-}" ]; then
    [[ "$2" =~ ^sha256:[0-9a-f]{64}$ ]] || return 1
    suffix="@$2"
  fi
  jq -e --arg suffix "$suffix" --arg digest "$digest" '
    def image_matches:
      type == "string" and endswith($suffix) and
      (split("@") | length == (if $suffix | startswith("@") then 2 else 1 end)) and
      (split("@")[0] | length > 0);
    (.items | type == "array" and length > 0) and
    all(.items[];
      .metadata.deletionTimestamp == null and .status.phase == "Running" and
      ([.status.conditions[]? | select(.type == "Ready")] |
        length == 1 and all(.[]; .status == "True")) and
      (.spec.containers | type == "array" and length > 0) and
      all(.spec.containers[];
        (.name | type == "string" and length > 0) and
        (.image | image_matches)) and
      (.status.containerStatuses | type == "array") and
      ([.spec.containers[].name] | sort) ==
        ([.status.containerStatuses[].name] | sort) and
      all(.status.containerStatuses[];
        .ready == true and (.state.running | type == "object") and
        .state.waiting == null and .state.terminated == null and
        # Bare status.image is a config digest; imageID identifies the manifest.
        (if (.image | type == "string" and test("^sha256:[0-9a-f]{64}$")) then
          $digest != "" and
          (.imageID | type == "string" and
            test("^[^@[:space:]]+@sha256:[0-9a-f]{64}$") and image_matches)
        else
          # Runtime status.image may retain a tag after a digest-only pull.
          (.image | image_matches) or
            ($digest != "" and (.imageID | type == "string" and endswith($digest)))
        end)))
  ' >/dev/null
}

deployments_converged() {
  local suffix=":$1"
  if [ -n "${2:-}" ]; then
    [[ "$2" =~ ^sha256:[0-9a-f]{64}$ ]] || return 1
    suffix="@$2"
  fi
  jq -e --arg suffix "$suffix" '
    def image_matches:
      type == "string" and endswith($suffix) and
      (split("@") | length == (if $suffix | startswith("@") then 2 else 1 end)) and
      (split("@")[0] | length > 0);
    (.items | type == "array" and length > 0) and
    all(.items[];
      .metadata.deletionTimestamp == null and
      (.metadata.generation | type == "number" and . > 0) and
      .status.observedGeneration == .metadata.generation and
      (.spec.replicas | type == "number" and . > 0 and . == floor) and
      .status.replicas == .spec.replicas and
      .status.updatedReplicas == .spec.replicas and
      .status.readyReplicas == .spec.replicas and
      .status.availableReplicas == .spec.replicas and
      (.status.unavailableReplicas // 0) == 0 and
      (.spec.template.spec.containers | type == "array" and length > 0) and
      all(.spec.template.spec.containers[];
        (.image | image_matches)))
  ' >/dev/null
}

# The chart uses nonempty matchLabels selectors for both workloads. Count each
# pod against its Deployment's complete selector, including the worker component
# label, so surplus replicas cannot hide an absent or undersized workload.
pods_match_deployment_replicas() {
  jq -e --argjson deployments "$1" '
    def matches($pod; $deployment):
      all($deployment.spec.selector.matchLabels | to_entries[];
        $pod.metadata.labels[.key] == .value);
    .items as $pods |
    all($deployments.items[];
      (.spec.selector.matchLabels | type == "object" and length > 0 and
        all(.[]; type == "string")) and
      ((.spec.selector.matchExpressions // []) | length == 0)) and
    all($pods[]; . as $pod |
      [$deployments.items[] | select(matches($pod; .))] | length == 1) and
    all($deployments.items[]; . as $deployment |
      ([$pods[] | select(matches(.; $deployment))] | length) == .spec.replicas)
  ' >/dev/null
}

on_exit() {
  local status=$?
  if [ "$status" -ne 0 ]; then
    printf 'roll-train: stopped during %s (exit %s).\n' "$PHASE" "$status" >&2
    if [ -n "$CURRENT_WT" ]; then
      printf 'Inspect worktree: %s\nBranch: %s\nPR: %s\n' \
        "$CURRENT_WT" "$CURRENT_BRANCH" "${CURRENT_PR:-not created}" >&2
    fi
    [ -z "$RUN_DIR" ] || printf 'Run artifacts retained: %s\n' "$RUN_DIR" >&2
  fi
}

pause_until() {
  local deadline=$1 label=$2 remaining delay
  remaining=$((deadline - SECONDS))
  [ "$remaining" -gt 0 ] || die "$label timed out"
  delay=$POLL_INTERVAL
  [ "$delay" -le "$remaining" ] || delay=$remaining
  sleep "$delay"
  [ "$SECONDS" -lt "$deadline" ] || die "$label timed out"
}

# Bound read-only polling commands too: gh has no default HTTP timeout. A
# subshell isolates traps, and a file captures stdout so an orphaned credential
# helper cannot hold a command-substitution pipe open past the deadline.
run_before() (
  # These belong to this subshell, not function-local scope: Bash 3.2 unwinds
  # locals before executing EXIT traps, which must still see the child PIDs.
  deadline=$1 label=$2 remaining='' output='' command_pid='' timer_pid='' status=0
  shift 2
  remaining=$((deadline - SECONDS))
  [ "$remaining" -gt 0 ] || die "$label timed out"
  output=$(mktemp "$RUN_DIR/poll.XXXXXX") || exit 1
  stop_poll() {
    if [ -n "$command_pid" ]; then
      kill -KILL "$command_pid" 2>/dev/null || :
      wait "$command_pid" 2>/dev/null || :
    fi
    if [ -n "$timer_pid" ]; then
      kill -KILL "$timer_pid" 2>/dev/null || :
      wait "$timer_pid" 2>/dev/null || :
      timer_pid=''
    fi
  }
  trap stop_poll EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  "$@" >"$output" &
  command_pid=$!
  # stop_poll ends the timer with KILL, never a trapped signal: Bash 3.2 can
  # block in wait on a trapped signal that arrives just before it, and so time
  # out a read that already finished. The timer sleeps in short steps, so a
  # sleep it leaves behind ends within 0.2 seconds.
  (
    while [ "$SECONDS" -lt "$deadline" ]; do sleep 0.2 || :; done
    : >"$output.timeout" 2>/dev/null || :
    kill -KILL "$command_pid" 2>/dev/null || :
  ) >/dev/null 2>&1 &
  timer_pid=$!
  wait "$command_pid" 2>/dev/null || status=$?
  command_pid=''
  stop_poll
  if [ -f "$output.timeout" ] || [ "$SECONDS" -ge "$deadline" ]; then
    die "$label timed out (poll output retained at $output)"
  fi
  cat "$output" || exit 1
  rm "$output" || exit 1
  exit "$status"
)

# A read-only poll command failed with exit $3, and $4 reads in a row have
# failed. Succeed after one poll interval when the read may be tried again: it
# exited 125 or lower, or 128, git's status for any fatal error including an
# unreachable remote (not 126 or 127, a command that cannot run, nor above 128,
# an interrupt or a signal), the deadline $1 has not passed, and fewer than
# five reads in a row have failed. What a failed read printed is never judged:
# kubectl prints an empty List when a selector read fails. Only read-only
# commands call this; a write is never retried. Log to standard error: callers
# capture standard output.
retry_read() {
  local deadline=$1 label=$2 status=$3 failures=$4 limit=5
  if { [ "$status" -gt 125 ] && [ "$status" -ne 128 ]; } || [ "$SECONDS" -ge "$deadline" ]; then
    return 1
  fi
  if [ "$failures" -ge "$limit" ]; then
    log "$label: read failed with exit $status (failure $failures of $limit in a row); stopping" >&2
    return 1
  fi
  log "$label: read failed with exit $status (failure $failures of $limit in a row); retrying within the same deadline" >&2
  pause_until "$deadline" "$label"
}

# Run a read-only poll command under run_before and print its standard output.
# A failed read is retried as retry_read allows. Otherwise the last result is
# returned unchanged, so a failure stops the train as before. Call it in a
# command substitution or with its standard output redirected, and never for a
# command that writes.
poll_read() {
  local deadline=$1 label=$2 output status failures=0
  shift 2
  while :; do
    status=0
    output=$(run_before "$deadline" "$label" "$@") || status=$?
    if [ "$status" -ne 0 ]; then
      failures=$((failures + 1))
      if retry_read "$deadline" "$label" "$status" "$failures"; then continue; fi
    fi
    printf '%s\n' "$output"
    return "$status"
  done
}

# Run a one-shot read-only network command as a poll read with a deadline of
# eight poll intervals (two minutes at the default 15 seconds): a failed read is
# tried again as retry_read allows, and a read that hangs is stopped. Call it in
# a command substitution or with its standard output redirected, and never for
# a command that writes.
one_shot_read() {
  local label=$1
  shift
  poll_read "$((SECONDS + 8 * POLL_INTERVAL))" "$label" "$@"
}

# Like one_shot_read, for an answer that can lag behind a change GitHub has
# already made. While jq filter $2 holds for the answer, log line $3 and read
# again after one poll interval, but only while the pause and one more interval
# for that read still fit before the eight-interval deadline (at most six
# waits). Then the last answer is printed and the caller judges it with its own
# message. Call it only in a command substitution.
settled_read() {
  local label=$1 pending=$2 waiting=$3 deadline=$((SECONDS + 8 * POLL_INTERVAL)) output
  shift 3
  while :; do
    output=$(poll_read "$deadline" "$label" "$@") || return
    if [ "$((SECONDS + 2 * POLL_INTERVAL))" -lt "$deadline" ] &&
      printf '%s\n' "$output" | jq -e "$pending" >/dev/null 2>&1; then
      log "$waiting" >&2
      sleep "$POLL_INTERVAL"
      continue
    fi
    printf '%s\n' "$output"
    return
  done
}

read_checks() {
  local deadline=$1 status error_file="$RUN_DIR/checks-last.stderr" error output failures=0
  shift
  while :; do
    status=0
    output=$(run_before "$deadline" "PR checks ($CURRENT_PR)" gh pr checks "$CURRENT_PR" "$@" \
      --json name,bucket,state,link 2>"$error_file") || status=$?
    error=$(cat "$error_file")
    # GitHub needs time to register checks on a new PR. gh returns 1 before
    # JSON export for these two specific empty-result errors. Match the exact
    # branch and message; any other failure is judged below.
    if [ "$status" -eq 1 ] && {
      [ "$error" = "no checks reported on the '$CURRENT_BRANCH' branch" ] ||
      [ "$error" = "no required checks reported on the '$CURRENT_BRANCH' branch" ];
    }; then
      printf '[]\n'
      return
    fi
    [ -z "$error" ] || printf '%s\n' "$error" >&2
    # Under --json gh exits 0 whether checks passed, failed or are pending; 8
    # (pending) is still accepted. Any other failure is retried as retry_read
    # allows, then stops the train. Never turn a failed request into an
    # empty/successful list.
    if [ "$status" -eq 0 ] || [ "$status" -eq 8 ]; then
      printf '%s\n' "$output"
      return
    fi
    failures=$((failures + 1))
    retry_read "$deadline" "PR checks ($CURRENT_PR)" "$status" "$failures" ||
      die "PR checks failed for $CURRENT_PR (gh exit $status)"
  done
}

# Succeed when every check in the JSON list on standard input passed, is
# pending, or was skipped when $2 is true, or failed in a way an operator can
# re-run: state FAILURE with a details link to a GitHub Actions job of the pull
# request's repository $1 ($1/actions/runs/RUN_ID/job/JOB_ID).
pr_checks_acceptable() {
  jq -e --arg repo "$1" --argjson skipping "$2" '
    type == "array" and all(.[];
      .bucket == "pass" or .bucket == "pending" or ($skipping and .bucket == "skipping") or
      (.bucket == "fail" and .state == "FAILURE" and (.name | type == "string" and length > 0) and
        (.link | type == "string" and startswith($repo + "/actions/runs/") and
          (ltrimstr($repo + "/actions/runs/") | test("^[1-9][0-9]*/job/[1-9][0-9]*\\z")))))
  ' >/dev/null
}

wait_pr_checks() {
  local deadline=$((SECONDS + CI_TIMEOUT)) checks required repo names failed run_id run_checks announced=''
  repo=${CURRENT_PR%/pull/*}
  while :; do
    checks=$(read_checks "$deadline")
    required=$(read_checks "$deadline" --required)
    # A failed check is never accepted. Only a failure that names its GitHub
    # Actions run may wait for an operator to re-run that run.
    printf '%s\n' "$checks" | pr_checks_acceptable "$repo" true ||
      die "PR checks failed, cancelled, or returned an unknown state: $CURRENT_PR"
    printf '%s\n' "$required" | pr_checks_acceptable "$repo" false ||
      die "required PR check failed, skipped, or cancelled: $CURRENT_PR"
    names=$(printf '%s\n%s\n' "$checks" "$required" | jq -rs \
      '[.[][] | select(.bucket == "fail") | .name] | unique | join(", ")')
    if [ -n "$names" ]; then
      # One line per failed run that shows a failed job link not announced yet:
      # the run id, then each failed check and its link. A needed job and the
      # go aggregator can fail at different polls, and a failed re-run has new
      # job ids. gh keeps showing a check's old failure until its re-run job
      # starts; that link was announced already.
      failed=$(printf '%s\n%s\n' "$checks" "$required" | jq -rs --arg repo "$repo" --arg announced "$announced" '
        ($announced | split("\n")) as $seen |
        [.[][] | select(.bucket == "fail")] | unique_by(.link) |
        map(. + {run: (.link | ltrimstr($repo + "/actions/runs/") | split("/")[0])}) |
        group_by(.run | tonumber) | .[] | select(any(.[]; .link | IN($seen[]) | not)) |
        [.[0].run, (map(.name + " (" + .link + ")") | join(", "))] | @tsv')
      if [ -n "$failed" ]; then
        while IFS=$'\t' read -r run_id run_checks; do
          log "ACTION REQUIRED: PR check run $run_id failed for $CURRENT_PR: $run_checks. When that run has completed, if the failure is unrelated to the change, re-run it: gh run rerun $run_id --failed (after a provider integration failure, the whole run: gh run rerun $run_id). The train waits for the checks to pass until the PR checks deadline."
        done <<<"$failed"
      fi
      announced=$(printf '%s\n%s\n' "$checks" "$required" | jq -rs --arg announced "$announced" '
        ($announced | split("\n")) + [.[][] | select(.bucket == "fail") | .link] |
        map(select(. != "")) | unique | join("\n")')
      log "Waiting for required PR checks: $CURRENT_PR (failed: $names; waiting for a re-run)"
      pause_until "$deadline" "PR checks ($CURRENT_PR)"
      continue
    fi
    # Do not accept an empty/partial list while GitHub is registering jobs.
    # Preserve the known required-check floor as well as any new ruleset checks.
    if printf '%s\n' "$checks" | jq -e '
      . as $checks | ["go", "release-config", "homebrew-formula", "helm",
        "avatar-renderer-portability (ubuntu-latest)",
        "avatar-renderer-portability (ubuntu-24.04-arm)"] |
      all(.[]; . as $name |
        [$checks[] | select(.name == $name)] |
        length > 0 and all(.[]; .bucket == "pass"))
      ' >/dev/null && printf '%s\n' "$required" | jq -e \
        'length > 0 and all(.[]; .bucket == "pass")' >/dev/null; then
      [ "$SECONDS" -lt "$deadline" ] || die "PR checks ($CURRENT_PR) timed out"
      return
    fi
    log "Waiting for required PR checks: $CURRENT_PR"
    pause_until "$deadline" "PR checks ($CURRENT_PR)"
  done
}

# Print the commit whose CI run proves $2 through the green run of the later commit $3, and
# fail when there is none. A later commit's green run is not proof by itself: a brochure,
# document or app change is green without the product's own checks having run (its run took a
# lane). scripts/nearest-application-run.sh finds the nearest run of those checks at or below
# $3; it counts only when it ran at $2 or at a commit that contains $2.
covering_application_commit() {
  local deadline=$1 oid=$2 head=$3 proof proven
  proof=$(run_before "$deadline" "post-merge CI ($oid)" \
    bash "$REPO_ROOT/scripts/nearest-application-run.sh" "$head" --repo "$REPOSITORY") || return 1
  [[ "$proof" =~ ^nearest-application-run:\ PASS\ commit=([0-9a-f]{40})\ run=[0-9]+\ stepped_over=[0-9]+$ ]] || return 1
  proven=${BASH_REMATCH[1]}
  [ "$proven" = "$oid" ] || run_before "$deadline" "post-merge CI ($oid)" \
    git merge-base --is-ancestor "$oid" "$proven" >/dev/null || return 1
  printf '%s\n' "$proven"
}

wait_merge_ci() {
  local oid=$1 deadline=$((SECONDS + CI_TIMEOUT)) runs candidates head status conclusion waiting limit
  local run_id attempt announced='' covering
  while :; do
    runs=$(poll_read "$deadline" "post-merge CI ($oid)" gh run list \
      --workflow ci.yml --branch main --event push --commit "$oid" \
      --limit 1 --json headSha,status,conclusion,databaseId,attempt)
    # A failed run is never accepted. Re-running it keeps its run id and adds an
    # attempt, so only a failure that names both may wait for a later attempt.
    printf '%s\n' "$runs" | jq -e --arg oid "$oid" '
      def counter: type == "number" and . >= 1 and . == floor;
      type == "array" and all(.[]; .headSha == $oid and
        (.status == "queued" or .status == "in_progress" or
         .status == "waiting" or .status == "pending" or .status == "requested" or
         (.status == "completed" and
           (.conclusion == "success" or .conclusion == "cancelled" or
             (.conclusion == "failure" and (.databaseId | counter) and (.attempt | counter))))))
      ' >/dev/null || die "post-merge CI failed or returned an unexpected run for $oid"
    run_id=$(printf '%s\n' "$runs" | jq -r '.[0].databaseId // "" | tostring')
    attempt=$(printf '%s\n' "$runs" | jq -r '.[0].attempt // "" | tostring')
    if printf '%s\n' "$runs" | jq -e \
      'length == 1 and .[0].status == "completed" and .[0].conclusion == "success"' >/dev/null; then
      [ "$SECONDS" -lt "$deadline" ] || die "post-merge CI ($oid) timed out"
      if [[ "$run_id" =~ ^[1-9][0-9]*$ && "$attempt" =~ ^[1-9][0-9]*$ ]] && [ "$attempt" != 1 ]; then
        log "Post-merge CI verified: $oid (run $run_id attempt $attempt)"
      else
        log "Post-merge CI verified: $oid"
      fi
      return
    fi
    waiting="Waiting for post-merge CI: $oid"
    if printf '%s\n' "$runs" | jq -e \
      'length == 1 and .[0].status == "completed" and .[0].conclusion == "failure"' >/dev/null; then
      if [ "$announced" != "$run_id/$attempt" ]; then
        log "ACTION REQUIRED: post-merge CI run $run_id attempt $attempt failed for $oid. If the failure is unrelated to the change, re-run it: gh run rerun $run_id --failed (after a provider integration failure, the whole run: gh run rerun $run_id). The train waits for a successful attempt until the post-merge CI deadline."
        announced="$run_id/$attempt"
      fi
      waiting="Waiting for post-merge CI: $oid (run $run_id attempt $attempt failed; waiting for a re-run)"
    fi
    if printf '%s\n' "$runs" | jq -e \
      'length == 1 and .[0].status == "completed" and .[0].conclusion == "cancelled"' >/dev/null; then
      limit=100
      while :; do
        runs=$(poll_read "$deadline" "post-merge CI ($oid)" gh run list \
          --workflow ci.yml --branch main --event push --limit "$limit" \
          --json headSha,status,conclusion,createdAt)
        printf '%s\n' "$runs" | jq -e '
          type == "array" and all(.[];
            (.headSha | type == "string" and test("^[0-9a-f]{40}$")) and
            (.createdAt | type == "string" and length > 0))
          ' >/dev/null || die "post-merge CI failed or returned an unexpected run for $oid"
        # Fetch after listing so the returned heads are available for ancestry
        # checks. Both operations share the own run's original deadline.
        poll_read "$deadline" "post-merge CI ($oid)" git fetch origin main >/dev/null
        candidates=$(printf '%s\n' "$runs" | jq -r --arg oid "$oid" '
          sort_by(.createdAt) | reverse | .[] | select(.headSha != $oid) |
          [.headSha, .status, .conclusion] | @tsv')
        while IFS=$'\t' read -r head status conclusion; do
          [[ "$head" =~ ^[0-9a-f]{40}$ ]] || continue
          if run_before "$deadline" "post-merge CI ($oid)" \
            git merge-base --is-ancestor "$oid" "$head" >/dev/null; then
            case "$status/$conclusion" in
              completed/success)
                [ "$SECONDS" -lt "$deadline" ] || die "post-merge CI ($oid) timed out"
                if covering=$(covering_application_commit "$deadline" "$oid" "$head"); then
                  [ "$SECONDS" -lt "$deadline" ] || die "post-merge CI ($oid) timed out"
                  log "Post-merge CI verified: $oid (own run cancelled; covered by $covering)"
                  return
                fi
                waiting="Waiting for post-merge CI: $oid (own run cancelled; the run on $head does not prove the product's checks for it; waiting for a newer run)"
                ;;
              queued/*|in_progress/*|waiting/*|pending/*|requested/*)
                waiting="Waiting for post-merge CI: $oid (own run cancelled; waiting on $head)"
                ;;
              completed/cancelled)
                waiting="Waiting for post-merge CI: $oid (own run cancelled; run on $head cancelled; waiting for a newer run)"
                ;;
              *) die "post-merge CI failed for $head, which contains $oid" ;;
            esac
            # Only the newest descendant run can certify this wave.
            break 2
          fi
        done <<<"$candidates"
        # gh lists newest runs first. Widen a full result window rather than
        # treating a fixed lookback with no descendants as complete history.
        [ "$(printf '%s\n' "$runs" | jq 'length')" -eq "$limit" ] || break
        limit=$((limit * 2))
      done
    fi
    log "$waiting"
    pause_until "$deadline" "post-merge CI ($oid)"
  done
}

# Read the pin written by roll-cell, without another registry lookup. Missing
# and empty pins preserve tag-only cells; malformed pins must never fall back.
cell_image_digest() {
  yq -o=json '.apps.witselfServer' "$1" | jq -er '
    select(type == "object") |
    (if has("imageDigest") then .imageDigest else "" end) |
    select(type == "string") |
    select(. == "" or (length == 71 and test("^sha256:[0-9a-f]{64}$")))
  ' || die "invalid imageDigest in $1"
}

# Only matching recorded pins can give a digest a release version. Keep both
# version fields consistent so neither can conceal a newer or ambiguous pin.
digest_release_version() {
  local values=$1 chart tag
  chart=$(yq -er '.apps.witselfServer.chartVersion' "$values") || return 1
  tag=$(yq -er '.apps.witselfServer.imageTag' "$values") || return 1
  valid_version "$chart" && valid_version "$tag" && [ "$chart" = "$tag" ] ||
    die "invalid or inconsistent chartVersion/imageTag for digest pin in $values"
  printf '%s\n' "$tag"
}

cell_worker_enabled() {
  local values=$1 enabled defaults
  # Resolve defaults from this cell's worktree, then overlay its partial values
  # just as the apps chart does. Validate before stringifying so false passes
  # yq -e while strings such as "false" remain invalid.
  defaults="$(dirname "$values")/../../charts/apps/values.yaml"
  # shellcheck disable=SC2016 # $item is a yq variable.
  enabled=$(yq ea -er '
    . as $item ireduce ({}; . * $item) |
    .apps.witselfServer.worker.enabled | select(tag == "!!bool") | to_string
  ' "$defaults" "$values") || die "cannot read boolean worker.enabled from apps defaults and $values"
  case "$enabled" in
    true|false) printf '%s\n' "$enabled" ;;
    *) die "invalid worker.enabled in $values: expected true or false" ;;
  esac
}

# Unexpected or duplicate deployments are errors. Missing expected workloads
# return false so callers can either wait for them or refuse the version guard.
expected_deployments_present() {
  local cell=$1 worker_enabled=$2 deployments=$3
  printf '%s\n' "$deployments" | jq -e --argjson worker "$worker_enabled" '
    (.items | type == "array") and
    ([.items[].metadata.name] |
      all(.[]; . == "witself-server" or ($worker and . == "witself-worker")) and
      ([.[] | select(. == "witself-server")] | length <= 1) and
      ([.[] | select(. == "witself-worker")] | length <= 1))
  ' >/dev/null || die "unexpected deployments for $cell (worker.enabled=$worker_enabled)"
  printf '%s\n' "$deployments" | jq -e --argjson worker "$worker_enabled" '
    ([.items[].metadata.name] | sort) ==
      (if $worker then ["witself-server", "witself-worker"] else ["witself-server"] end)
  ' >/dev/null
}

wait_argo() {
  local cell=$1 namespace=$2 values=$3 deadline=$((SECONDS + ARGO_TIMEOUT)) app pods deployments worker_enabled digest release_version
  worker_enabled=$(cell_worker_enabled "$values") || die "cannot determine expected workloads for $cell"
  digest=$(cell_image_digest "$values") || die "cannot determine expected image for $cell"
  if [ -n "$digest" ]; then
    release_version=$(digest_release_version "$values") || return 1
    [ "$release_version" = "$VERSION" ] || die "$cell digest pin does not record target release $VERSION"
  fi
  while :; do
    app=$(poll_read "$deadline" "Argo convergence ($cell)" \
      kubectl --context "witself-$cell" --request-timeout=20s -n argocd \
      get applications.argoproj.io witself-server -o json)
    pods=$(poll_read "$deadline" "Argo convergence ($cell)" \
      kubectl --context "witself-$cell" --request-timeout=20s -n "$namespace" \
      get pods -l 'app.kubernetes.io/name in (witself-server,witself-worker),app.kubernetes.io/instance=witself-server' -o json)
    deployments=$(poll_read "$deadline" "Argo convergence ($cell)" \
      kubectl --context "witself-$cell" --request-timeout=20s -n "$namespace" \
      get deployments -l 'app.kubernetes.io/name in (witself-server,witself-worker),app.kubernetes.io/instance=witself-server' -o json)
    # Malformed responses are failures, not convergence delays.
    printf '%s\n' "$app" | jq -e 'type == "object"' >/dev/null || die "invalid Argo JSON for $cell"
    require_app_cell_identity "$cell" "$app"
    printf '%s\n' "$pods" | jq -e '.items | type == "array"' >/dev/null || die "invalid pod JSON for $cell"
    printf '%s\n' "$deployments" | jq -e '.items | type == "array"' >/dev/null || die "invalid deployment JSON for $cell"
    if expected_deployments_present "$cell" "$worker_enabled" "$deployments" &&
       printf '%s\n' "$app" | argo_converged "$VERSION" &&
       printf '%s\n' "$pods" | pods_converged "$VERSION" "$digest" &&
       printf '%s\n' "$deployments" | deployments_converged "$VERSION" "$digest" &&
       printf '%s\n' "$pods" | pods_match_deployment_replicas "$deployments" &&
       [ "$(printf '%s\n' "$pods" | jq '.items | length')" = \
         "$(printf '%s\n' "$deployments" | jq '[.items[].spec.replicas] | add')" ]; then
      [ "$SECONDS" -lt "$deadline" ] || die "Argo convergence ($cell) timed out"
      log "CELL $cell VERIFIED: Synced Healthy revision $VERSION; ready pods and deployment replicas"
      if [ -n "$digest" ]; then
        log "Pod and deployment image digests match the cell values pin"
      fi
      printf '%s\n' "$pods" | jq -r '.items[].spec.containers[].image' | sort -u
      return
    fi
    log "Waiting for Argo, ready server/worker pods, and expected deployment replicas on $cell at $VERSION"
    pause_until "$deadline" "Argo convergence ($cell)"
  done
}

# Both pins must change in this PR. Besides refusing downgrades, this keeps a
# late concurrent upgrade in conflict with our patch at GitHub's three-way
# squash merge. An unchanged pin would leave that field outside the fence.
require_upgrade_pins() {
  local cell=$1 values=$2 field current
  for field in chartVersion imageTag; do
    current=$(yq -er ".apps.witselfServer.$field" "$values")
    version_lower "$current" "$VERSION" ||
      die "$cell desired $field '$current' must be strictly lower than $VERSION; inspect already or partly pinned cells manually"
  done
}

require_live_not_newer() {
  local cell=$1 namespace=$2 values=$3 app pods deployments current images image worker_enabled
  local baseline_values=${4:-$3} digest baseline_digest live_digest pin_values matched
  worker_enabled=$(cell_worker_enabled "$values") || die "cannot determine expected workloads for $cell"
  digest=$(cell_image_digest "$values") || die "cannot read digest pin for $cell"
  baseline_digest=$(cell_image_digest "$baseline_values") || die "cannot read baseline digest pin for $cell"
  app=$(one_shot_read "Argo application ($cell)" kubectl --context "witself-$cell" --request-timeout=20s -n argocd \
    get applications.argoproj.io witself-server -o json)
  printf '%s\n' "$app" | jq -e 'type == "object"' >/dev/null || die "invalid Argo JSON for $cell"
  require_app_cell_identity "$cell" "$app"
  current=$(printf '%s\n' "$app" | jq -er '.status.sync.revision | select(type == "string")')
  if ! valid_version "$current" || version_lower "$VERSION" "$current"; then
    die "$cell live Argo revision '$current' is invalid or newer than $VERSION"
  fi
  pods=$(one_shot_read "live pods ($cell)" kubectl --context "witself-$cell" --request-timeout=20s -n "$namespace" \
    get pods -l 'app.kubernetes.io/name in (witself-server,witself-worker),app.kubernetes.io/instance=witself-server' -o json)
  deployments=$(one_shot_read "live deployments ($cell)" kubectl --context "witself-$cell" --request-timeout=20s -n "$namespace" \
    get deployments -l 'app.kubernetes.io/name in (witself-server,witself-worker),app.kubernetes.io/instance=witself-server' -o json)
  expected_deployments_present "$cell" "$worker_enabled" "$deployments" ||
    die "missing expected deployment for $cell (worker.enabled=$worker_enabled)"
  # Check both requested and running images: a pod can still run a newer
  # image while its spec already requests a lower one. Pending containers may
  # lack status, but their requested images are still checked.
  images=$(printf '%s\n%s\n' "$pods" "$deployments" | jq -ers '
    def containers: type == "array" and length > 0 and
      all(.[]; .image | type == "string");
    if length == 2 and
      (.[0].items | type == "array" and length > 0 and all(.[];
        (.spec.containers | containers) and
        ((.status.containerStatuses | if . == null then [] else . end) | type == "array" and
          all(.[]; .image | type == "string")))) and
      (.[1].items | type == "array" and length > 0 and all(.[];
        .spec.template.spec.containers | containers))
    then .[0].items[] | . as $pod |
      (.spec.containers[].image,
       (.status.containerStatuses[]? |
        if (.image | test("^sha256:[0-9a-f]{64}$")) then
          if (.imageID | type == "string" and test("^[^@[:space:]]+@sha256:[0-9a-f]{64}$")) then
            .imageID
          else error("pod \($pod.metadata.name) container \(.name): bare status image requires a valid repository@sha256 imageID") end
        else .image end))
    else error("invalid live workload image inventory") end,
    (.[1].items[].spec.template.spec.containers[].image)
  ') || die "invalid live workload images for $cell"
  while IFS= read -r image; do
    if [[ "$image" == *@* ]]; then
      [[ "$image" =~ ^[^@[:space:]]+@sha256:[0-9a-f]{64}$ ]] || die "$cell live image digest is invalid"
      live_digest=${image##*@}
      matched=false
      for pin_values in "$values" "$baseline_values"; do
        if { [ "$pin_values" = "$values" ] && [ "$live_digest" = "$digest" ]; } ||
           { [ "$pin_values" = "$baseline_values" ] && [ "$live_digest" = "$baseline_digest" ]; }; then
          matched=true
          current=$(digest_release_version "$pin_values") || die "$cell digest release is invalid"
          if version_lower "$VERSION" "$current"; then
            die "$cell live image digest release '$current' is newer than $VERSION"
          fi
        fi
      done
      [ "$matched" = true ] || die "$cell live image digest has no matching release pin in the cell values"
    else
      current=${image##*:}
      if [[ "$image" != *:* ]] || ! valid_version "$current" || version_lower "$VERSION" "$current"; then
        die "$cell live image '$image' is invalid or newer than $VERSION"
      fi
    fi
  done <<<"$images"
}

roll_wave() {
  local cell=$1 wave=$2 values namespace title body head view merge_oid changed base baseline latest merge_attr baseline_values
  PHASE="wave $wave ($cell): worktree creation"
  CURRENT_BRANCH="roll-train/$RUN_ID/wave-$wave-$cell"
  CURRENT_WT="$RUN_DIR/wave-$wave-$cell"
  CURRENT_PR=
  one_shot_read "origin/main fetch" git fetch origin main >/dev/null
  base=$(git rev-parse origin/main)
  [[ "$base" =~ ^[0-9a-f]{40}$ ]] || die "invalid base OID"
  git worktree add -b "$CURRENT_BRANCH" "$CURRENT_WT" "$base"
  cd "$CURRENT_WT"
  values=".gitops/cells/$cell/values.yaml"
  baseline=$(cat "$values")
  baseline_values="$RUN_DIR/wave-$wave-baseline.yaml"
  printf '%s\n' "$baseline" >"$baseline_values"
  namespace=$(yq -er '.apps.witselfServer.namespace' "$values")
  [[ "$namespace" =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || die "invalid server namespace for $cell"
  PHASE="wave $wave ($cell): version guards"
  merge_attr=$(git check-attr merge -- "$values")
  case "$merge_attr" in
    "$values: merge: unspecified"|"$values: merge: text") ;;
    *) die "standard text merge required to fence concurrent pin changes for $cell" ;;
  esac
  require_upgrade_pins "$cell" "$values"
  require_live_not_newer "$cell" "$namespace" "$values"
  PHASE="wave $wave ($cell): backup gate and commit"
  if [ "${#GATE_ARGS[@]}" -gt 0 ]; then
    bash scripts/roll-cell.sh "$cell" "$VERSION" "${GATE_ARGS[@]}"
  else
    die "rollout gate required"
  fi
  # Stage only the intended values file. A helper changing anything else fails
  # before push instead of silently including unrelated changes in a roll PR.
  changed=$(git status --porcelain --untracked-files=all)
  [ "$changed" = " M $values" ] || die "expected only $values to change; inspect $CURRENT_WT"
  git add -- "$values"
  title="Roll $cell to v$VERSION (wave $wave)"
  git commit -s -m "$title"
  head=$(git rev-parse HEAD)
  [[ "$head" =~ ^[0-9a-f]{40}$ ]] || die "invalid local head OID"
  [ "$(git rev-parse HEAD^)" = "$base" ] || die "wave commit parent moved from the validated base"
  CURRENT_HEAD=$head
  PHASE="wave $wave ($cell): push and PR"
  git push -u origin "$CURRENT_BRANCH"
  body="$RUN_DIR/wave-$wave-pr.md"
  # Literal Markdown backticks in these printf formats are intentional.
  # shellcheck disable=SC2016
  {
    printf 'Wave %s: roll `%s` to `v%s`.\n\n' "$wave" "$cell" "$VERSION"
    printf '%s\n\n' "$SCHEMA_STATEMENT"
    if [ "$wave" -eq 2 ]; then
      printf 'Wave 1 (`%s`) has passed post-merge CI and Argo Synced/Healthy at revision `%s`, with ready server and enabled worker pods, converged expected deployment replicas, and every selected container image on that version.\n\n' "$BACKUP_CELL" "$VERSION"
    fi
    printf 'Local operator roll via `scripts/roll-train.sh`; tracked in #342.\n'
  } >"$body"
  CURRENT_PR=$(gh pr create --base main --head "$CURRENT_BRANCH" --title "$title" --body-file "$body")
  [[ "$CURRENT_PR" =~ ^https://[^[:space:]]+/pull/[0-9]+$ ]] || die "unexpected PR create response"
  log "Wave $wave PR: $CURRENT_PR"
  PHASE="wave $wave ($cell): PR checks"
  wait_pr_checks
  view=$(one_shot_read "PR head ($CURRENT_PR)" gh pr view "$CURRENT_PR" --json headRefOid,baseRefName)
  [ "$(printf '%s\n' "$view" | jq -er '.headRefOid')" = "$head" ] || die "PR head moved before merge: $CURRENT_PR"
  [ "$(printf '%s\n' "$view" | jq -er '.baseRefName')" = main ] || die "PR base moved before merge: $CURRENT_PR"
  one_shot_read "origin/main fetch" git fetch origin main >/dev/null
  latest=$(git show "origin/main:$values")
  [ "$latest" = "$baseline" ] || die "$cell desired values changed before merge; inspect $CURRENT_PR"
  require_live_not_newer "$cell" "$namespace" "$values" "$baseline_values"
  PHASE="wave $wave ($cell): squash merge"
  # Preserve the configured operator's DCO sign-off in the squash commit too.
  git log -1 --format=%b >"$RUN_DIR/wave-$wave-merge.txt"
  gh pr merge "$CURRENT_PR" --squash --match-head-commit "$head" \
    --subject "$title" --body-file "$RUN_DIR/wave-$wave-merge.txt"
  # The merge has happened; GitHub can still show the pull request open for a
  # moment. Any other state is judged at once.
  view=$(settled_read "merged PR ($CURRENT_PR)" '.state == "OPEN"' "Waiting for merged PR state: $CURRENT_PR" \
    gh pr view "$CURRENT_PR" --json state,mergeCommit,headRefOid)
  printf '%s\n' "$view" | jq -e --arg head "$head" \
    '.state == "MERGED" and .headRefOid == $head' >/dev/null || die "PR is not merged at the checked head"
  merge_oid=$(printf '%s\n' "$view" | jq -er '.mergeCommit.oid')
  [[ "$merge_oid" =~ ^[0-9a-f]{40}$ ]] || die "missing squash merge OID"
  PHASE="wave $wave ($cell): post-merge CI"
  wait_merge_ci "$merge_oid"
  PHASE="wave $wave ($cell): Argo convergence"
  wait_argo "$cell" "$namespace" "$values"
}

# Verify an already merged wave 1 or, under --resume, a merged wave 2:
# main's last change of the cell's values must raise both pins to VERSION, and
# its post-merge CI and the cell's Argo convergence must pass.
resume_wave() {
  local cell=$1 wave=$2 base values dir roll field pin namespace digest parent_digest
  PHASE="wave $wave ($cell): resume checks"
  cd "$REPO_ROOT"
  one_shot_read "origin/main fetch" git fetch origin main >/dev/null
  base=$(git rev-parse origin/main)
  [[ "$base" =~ ^[0-9a-f]{40}$ ]] || die "invalid base OID"
  values=".gitops/cells/$cell/values.yaml"
  dir="$RUN_DIR/wave-$wave-resume"
  mkdir -p "$dir/.gitops/cells/$cell" "$dir/.gitops/charts/apps"
  git show "$base:$values" >"$dir/$values"
  git show "$base:.gitops/charts/apps/values.yaml" >"$dir/.gitops/charts/apps/values.yaml"
  for field in chartVersion imageTag; do
    pin=$(yq -er ".apps.witselfServer.$field" "$dir/$values")
    [ "$pin" = "$VERSION" ] || die "--resume requires $cell to pin $VERSION on origin/main; its $field is '$pin'"
  done
  roll=$(git log -1 --format=%H "$base" -- "$values")
  [[ "$roll" =~ ^[0-9a-f]{40}$ ]] || die "--resume cannot find the commit that last changed $values on origin/main"
  git show "$roll^:$values" >"$dir/parent-values.yaml"
  for field in chartVersion imageTag; do
    pin=$(yq -er ".apps.witselfServer.$field" "$dir/parent-values.yaml")
    version_lower "$pin" "$VERSION" ||
      die "--resume cannot verify $cell: commit $roll last changed its values but did not raise $field from a lower release (parent pins '$pin'); inspect the cell manually"
  done
  digest=$(cell_image_digest "$dir/$values")
  if [ -n "$digest" ]; then
    parent_digest=$(cell_image_digest "$dir/parent-values.yaml")
    [ "$digest" != "$parent_digest" ] ||
      die "--resume cannot verify $cell: commit $roll raised the pins to $VERSION but kept the previous imageDigest; inspect the cell manually"
  fi
  namespace=$(yq -er '.apps.witselfServer.namespace' "$dir/$values")
  [[ "$namespace" =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || die "invalid server namespace for $cell"
  log "Resuming wave $wave: $cell already pins $VERSION on origin/main (roll commit $roll); verifying instead of rolling"
  PHASE="wave $wave ($cell): post-merge CI"
  wait_merge_ci "$roll"
  PHASE="wave $wave ($cell): Argo convergence"
  wait_argo "$cell" "$namespace" "$dir/$values"
}

cleanup_wave() {
  local remote_head
  PHASE="verified wave cleanup"
  cd "$REPO_ROOT"
  remote_head=$(one_shot_read "remote branch ($CURRENT_BRANCH)" git ls-remote --heads origin "refs/heads/$CURRENT_BRANCH")
  # GitHub may already have removed the merged branch by repository policy.
  if [ -n "$remote_head" ]; then
    [ "$remote_head" = "$(printf '%s\trefs/heads/%s' "$CURRENT_HEAD" "$CURRENT_BRANCH")" ] ||
      die "remote branch moved after merge; refusing cleanup"
    git push origin --delete "$CURRENT_BRANCH"
  fi
  # Squash merging does not make the original commit an ancestor of main.
  # Detach before deleting only this run's exact local ref. Remove the worktree
  # last, so even a failed ref deletion leaves a checkout for inspection.
  git -C "$CURRENT_WT" switch --detach "$CURRENT_HEAD"
  git update-ref -d "refs/heads/$CURRENT_BRANCH" "$CURRENT_HEAD"
  git worktree remove "$CURRENT_WT"
  CURRENT_WT='' CURRENT_BRANCH='' CURRENT_PR='' CURRENT_HEAD=''
}

health_retryable() {
  local report=$1 error=$2
  local summary='^witself-infra: one or more health targets are not ok: [1-9][0-9]* of [1-9][0-9]* targets$'
  [[ "$(cat "$error")" =~ $summary ]] || return 1
  jq -se 'length > 0 and all(.[]; type == "object" and (.name | type == "string") and (.state == "ok" or .state == "timeout" or .state == "down")) and any(.[]; .state != "ok")' \
    "$report" >/dev/null 2>&1
}

# Print health records and retry the exact not-ok summary only while every
# not-ok target is timeout or down, within the existing read retry bounds.
# Report and skip a cell absent from inventory; any other failure stops the train.
fleet_health() {
  local cell=$1 status report error failures=0 deadline=$((SECONDS + 8 * POLL_INTERVAL))
  report="$RUN_DIR/health-$cell.ndjson"
  error="$RUN_DIR/health-$cell.stderr"
  while :; do
    status=0
    witself-infra health --json -cell "$cell" >"$report" 2>"$error" || status=$?
    if [ "$status" -ne 0 ] && [ ! -s "$report" ] &&
      [ "$(cat "$error")" = "witself-infra: cell \"$cell\" is not in the infra inventory" ]; then
      log "Fleet health not checked for $cell: the local witself-infra inventory has no entry for it"
      HEALTH_UNCHECKED=${HEALTH_UNCHECKED:+$HEALTH_UNCHECKED, }$cell
      return 0
    fi
    cat "$report"
    cat "$error" >&2
    [ "$status" -ne 0 ] || return 0
    failures=$((failures + 1))
    if health_retryable "$report" "$error" &&
      retry_read "$deadline" "fleet health ($cell)" "$status" "$failures"; then
      continue
    fi
    die "witself-infra health failed for $cell (exit $status)"
  done
}

main() {
  set -euo pipefail
  export LC_ALL=C
  VERSION='' NO_SCHEMA_CHANGE=false DRY_RUN=false RESUME=false SERVING_RESUME=false SERVING_URL='' WORKDIR=''
  CI_TIMEOUT=3600 ARGO_TIMEOUT=1200 POLL_INTERVAL=15
  local cells=civo-sandbox-use1-backup,civo-sandbox-use1-serving option value evidence
  local common release runs host live current tool cell values field pin serving_pins_match
  local evidence_max_age='' bypass=false override=false
  local SHOW_EVIDENCE_AGE_USAGE=true
  # Preserve existing bypass-route usage output even on early parse errors.
  for option in "$@"; do
    case "$option" in
      --no-schema-change|--first-sync) bypass=true ;;
      --evidence-max-age) override=true ;;
    esac
  done
  if [ "$bypass" = true ] && [ "$override" = false ]; then SHOW_EVIDENCE_AGE_USAGE=false; fi
  local evidence_dirs=()
  GATE_ARGS=()
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --help) usage; return ;;
      --dry-run) DRY_RUN=true; shift ;;
      --no-schema-change) NO_SCHEMA_CHANGE=true; shift ;;
      --resume) RESUME=true; shift ;;
      --cells|--serving-url|--workdir|--ci-timeout|--argo-timeout|--poll-interval|--backup-evidence|--evidence-max-age)
        option=$1
        [ "$#" -ge 2 ] || usage_error "$option requires a value"
        value=$2
        case "$value" in ''|-*) usage_error "$option requires a non-option value" ;; esac
        case "$option" in
          --cells) cells=$value ;;
          --serving-url) SERVING_URL=$value ;;
          --workdir) WORKDIR=$value ;;
          --ci-timeout|--argo-timeout|--poll-interval)
            [[ "$value" =~ ^[1-9][0-9]{0,5}$ ]] || usage_error "$option requires positive seconds (at most 999999)"
            case "$option" in
              --ci-timeout) CI_TIMEOUT=$value ;;
              --argo-timeout) ARGO_TIMEOUT=$value ;;
              --poll-interval) POLL_INTERVAL=$value ;;
            esac ;;
          --evidence-max-age)
            if [ -n "$evidence_max_age" ] || ! valid_evidence_max_age "$value"; then
              usage_error "--evidence-max-age requires positive whole hours or minutes (1h..72h or 1m..4320m), no leading zeroes, specified once"
            fi
            evidence_max_age=$value ;;
          --backup-evidence)
            [ "${#evidence_dirs[@]}" -lt 2 ] || usage_error "--backup-evidence may be specified at most twice"
            evidence_dirs+=("$value") ;;
        esac
        shift 2 ;;
      -*) usage_error "unknown option: $1" ;;
      *) [ -z "$VERSION" ] || usage_error "unexpected argument: $1"; VERSION=$1; shift ;;
    esac
  done
  valid_version "$VERSION" || usage_error "VERSION must be MAJOR.MINOR.PATCH without v or leading zeroes"
  [[ "$cells" =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?,[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] ||
    usage_error "--cells requires two full cell directory names: BACKUP,SERVING"
  if [ "$RESUME" = true ]; then
    [ "$cells" = civo-sandbox-use1-backup,civo-sandbox-use1-serving ] || usage_error "--resume requires the default cell pair"
  fi
  BACKUP_CELL=${cells%,*}; SERVING_CELL=${cells#*,}
  [ "$BACKUP_CELL" != "$SERVING_CELL" ] || usage_error "backup and serving cells must differ"
  if [ -n "$evidence_max_age" ]; then
    [ "$NO_SCHEMA_CHANGE" = false ] && [ "${#evidence_dirs[@]}" -gt 0 ] ||
      usage_error "--evidence-max-age requires --backup-evidence and cannot accompany --no-schema-change"
  fi
  if [ "$NO_SCHEMA_CHANGE" = true ]; then
    [ "${#evidence_dirs[@]}" -eq 0 ] || usage_error "--no-schema-change and --backup-evidence are mutually exclusive"
    GATE_ARGS=(--no-schema-change)
    SCHEMA_STATEMENT="Schema attestation: operator explicitly attests that release $VERSION cannot advance the database schema (--no-schema-change)."
  else
    # Evidence must cover the selected backup/serving pair, including overlap.
    if [ "${#evidence_dirs[@]}" -gt 0 ]; then
      case "$cells" in
        civo-sandbox-use1-backup,civo-sandbox-use1-serving|civo-sandbox-use1-backup,civo-prod-use1-serving) ;;
        *) usage_error "--backup-evidence requires a reviewed BACKUP,SERVING pair" ;;
      esac
      GATE_ARGS=(--evidence-cells "$cells")
      if [ -n "$evidence_max_age" ]; then GATE_ARGS+=(--evidence-max-age "$evidence_max_age"); fi
    fi
    SCHEMA_STATEMENT="Schema attestation: none; roll-cell.sh must verify backup/restore evidence for the selected pair before editing either pin in each wave."
  fi
  if [ -n "$SERVING_URL" ]; then
    SERVING_URL=${SERVING_URL%/}
    [[ "$SERVING_URL" =~ ^https?://[a-zA-Z0-9.-]+(:[0-9]+)?$ ]] || usage_error "--serving-url must be an HTTP(S) origin without credentials, path, query, or fragment"
  fi
  REPO_ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && git rev-parse --show-toplevel)
  common=$(git -C "$REPO_ROOT" rev-parse --git-common-dir)
  case "$common" in /*) ;; *) common="$REPO_ROOT/$common" ;; esac
  WORKDIR=${WORKDIR:-$common/../.roll-train}
  case "$WORKDIR" in /*) ;; *) WORKDIR="$PWD/$WORKDIR" ;; esac
  if [ "$DRY_RUN" = true ]; then
    cat <<EOF
Dry run: local two-wave roll to v$VERSION
Workdir: $WORKDIR (unique run directory; primary checkout may be dirty)
Preconditions: gh auth status; both witself-CELL contexts reach argocd (20s request timeout);
published release v$VERSION; latest release.yml push run for v$VERSION completed success;
serving /v1/version strictly lower than $VERSION.
Serving origin: ${SERVING_URL:-https://<origin/main .gitops/cells/$SERVING_CELL/values.yaml cell.apiHost>}
$SCHEMA_STATEMENT
Backup evidence directories supplied: ${#evidence_dirs[@]}
Wave 1: $BACKUP_CELL (context witself-$BACKUP_CELL)
Wave 2: $SERVING_CELL (context witself-$SERVING_CELL), only after wave 1 verified.
Each wave: fetch origin/main; isolated worktree at exact base; both desired pins strictly lower;
live Argo and workload versions no newer; roll-cell.sh; signed-off commit;
push branch; create PR; require all required checks to pass (${CI_TIMEOUT}s);
verify head OID/main base; recheck unchanged cell values and live versions;
squash merge --match-head-commit (both pin edits conflict with concurrent upgrades);
verify exact post-merge CI (${CI_TIMEOUT}s); Argo Synced + Healthy + revision $VERSION;
ready, nonterminating Running server pods and ready containers with images matching
the cell's written digest pin, or ending :$VERSION for tag-only cells;
observed deployment generation and all replicas updated/ready/available (${ARGO_TIMEOUT}s);
remove verified worktree/branch. Poll interval: ${POLL_INTERVAL}s.
Finally: print serving /v1/version; witself-infra health --json -cell for both cells if available.
Retries: a failed read of GitHub, a cluster, origin or the serving /v1/version (not gh auth status)
is tried again within its deadline, and so is a health run whose not-ok targets are timeout or down.
A PR check or post-merge CI run that failed waits, until its deadline, for an operator re-run.
Any other failure stops the train and retains the current worktree for inspection.
EOF
    [ "$RESUME" = false ] ||
      printf 'Resume: wave 1 is verified, not rolled: the last commit that changed its values on origin/main must raise both pins to %s, pass post-merge CI, and converge in Argo.\n' "$VERSION"
    [ "$RESUME" = false ] ||
      printf 'Resume: wave 2 is verified, not rolled, only when origin/main already pins %s at %s: the last commit that changed its values must raise both pins to %s, pass post-merge CI, and converge in Argo; the serving /v1/version may then already equal %s.\n' "$SERVING_CELL" "$VERSION" "$VERSION" "$VERSION"
    return
  fi
  PHASE=preconditions CURRENT_WT='' CURRENT_BRANCH='' CURRENT_PR='' CURRENT_HEAD='' RUN_DIR='' HEALTH_UNCHECKED=''
  trap on_exit EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  # node: scripts/nearest-application-run.sh classifies a commit's change with it. Without it a roll
  # commit whose own CI run was cancelled can never be proven, which would show only after the merge.
  for tool in git gh jq yq kubectl curl node; do command -v "$tool" >/dev/null || die "$tool is required"; done
  if [ "$NO_SCHEMA_CHANGE" = false ]; then
    [ "${#evidence_dirs[@]}" -gt 0 ] || die "rollout gate required: provide --backup-evidence directories or attest --no-schema-change"
    # Resolve relative evidence paths before entering wave worktrees.
    for evidence in "${evidence_dirs[@]}"; do
      evidence=$(cd "$evidence" && pwd -P)
      GATE_ARGS+=(--backup-evidence "$evidence")
    done
  fi
  cd "$REPO_ROOT"
  # The run directory exists before the first network read: run_before keeps
  # its output there, and a stop from here on retains it.
  umask 077
  mkdir -p "$WORKDIR"
  RUN_DIR=$(mktemp -d "$WORKDIR/train-$VERSION.XXXXXX")
  RUN_DIR=$(cd "$RUN_DIR" && pwd -P)
  RUN_ID=${RUN_DIR##*/}
  gh auth status
  # scripts/nearest-application-run.sh is told its repository by name. gh fills in these two
  # placeholders as it does for the train's own questions: this checkout's repository, or the one
  # GH_REPO names. (gh repo view does not follow GH_REPO.)
  REPOSITORY=$(one_shot_read "repository name" gh api 'repos/{owner}/{repo}' --jq .full_name)
  [[ "$REPOSITORY" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || die "GitHub did not name this checkout's repository"
  release=$(one_shot_read "published release (v$VERSION)" gh release view "v$VERSION" --json tagName,isDraft)
  printf '%s\n' "$release" | jq -e --arg tag "v$VERSION" \
    '.tagName == $tag and .isDraft == false' >/dev/null || die "published release v$VERSION does not exist"
  # GitHub can list the release run late, or still running for a moment after
  # it completed. A completed run with any other result is judged at once.
  runs=$(settled_read "release run (v$VERSION)" \
    'type == "array" and (length == 0 or (.[0].event == "push" and .[0].status != "completed"))' \
    "Waiting for release run: v$VERSION" \
    gh run list --workflow release.yml --branch "v$VERSION" --event push --limit 1 --json status,conclusion,headSha,event)
  printf '%s\n' "$runs" | jq -e \
    'length == 1 and .[0].status == "completed" and .[0].conclusion == "success" and .[0].event == "push"' \
    >/dev/null || die "release run is not green for v$VERSION (latest release.yml push run must be completed success)"
  for cell in "$BACKUP_CELL" "$SERVING_CELL"; do
    one_shot_read "argocd access ($cell)" kubectl --context "witself-$cell" --request-timeout=20s get ns argocd >/dev/null
  done
  one_shot_read "origin/main fetch" git fetch origin main >/dev/null
  for cell in "$BACKUP_CELL" "$SERVING_CELL"; do
    values=$(git show "origin/main:.gitops/cells/$cell/values.yaml")
    if [ "$RESUME" = true ] && [ "$cell" = "$SERVING_CELL" ]; then
      printf '%s\n' "$values" >"$RUN_DIR/serving-origin-main-values.yaml"
      serving_pins_match=true
      for field in chartVersion imageTag; do
        pin=$(yq -er ".apps.witselfServer.$field" "$RUN_DIR/serving-origin-main-values.yaml") ||
          die "--resume cannot read $field of $SERVING_CELL on origin/main"
        [ "$pin" = "$VERSION" ] || serving_pins_match=false
      done
      if [ "$serving_pins_match" = true ]; then
        SERVING_RESUME=true
        log "--resume: $SERVING_CELL already pins $VERSION on origin/main; wave 2 will be verified, not rolled"
      fi
    fi
    if [ "$cell" = "$SERVING_CELL" ] && [ -z "$SERVING_URL" ]; then
      host=$(printf '%s\n' "$values" | yq -er '.cell.apiHost')
      [[ "$host" =~ ^[a-zA-Z0-9.-]+$ ]] || die "invalid cell.apiHost; supply --serving-url"
      SERVING_URL="https://$host"
    fi
  done
  live=$(one_shot_read "serving /v1/version" \
    curl --fail --silent --show-error --connect-timeout 10 --max-time 20 "$SERVING_URL/v1/version")
  current=$(printf '%s\n' "$live" | jq -er '.version | select(type == "string")')
  if [ "$SERVING_RESUME" = true ]; then
    [ "$current" = "$VERSION" ] || version_lower "$current" "$VERSION" ||
      die "serving version '$current' must equal or be lower than $VERSION to verify an already merged wave 2"
  else
    version_lower "$current" "$VERSION" || die "serving version '$current' must be strictly lower than $VERSION"
  fi
  log "Preconditions verified; serving version $current -> $VERSION"
  if [ "$RESUME" = true ]; then
    resume_wave "$BACKUP_CELL" 1
  else
    roll_wave "$BACKUP_CELL" 1
    cleanup_wave
  fi
  if [ "$SERVING_RESUME" = true ]; then
    resume_wave "$SERVING_CELL" 2
  else
    roll_wave "$SERVING_CELL" 2
  fi
  PHASE="final serving verification"
  live=$(one_shot_read "serving /v1/version" \
    curl --fail --silent --show-error --connect-timeout 10 --max-time 20 "$SERVING_URL/v1/version")
  log "Serving /v1/version: $live"
  printf '%s\n' "$live" | jq -e --arg version "$VERSION" '.version == $version' >/dev/null ||
    die "serving /v1/version does not report $VERSION"
  if command -v witself-infra >/dev/null 2>&1; then
    # Probe only this train's cells. Another inventory entry, such as a cell
    # that no up has registered yet, must not stop a train whose waves merged.
    fleet_health "$BACKUP_CELL"
    fleet_health "$SERVING_CELL"
  else
    log "witself-infra absent; optional health report skipped"
  fi
  if [ "$SERVING_RESUME" = false ]; then
    cleanup_wave
  fi
  if [ -n "$HEALTH_UNCHECKED" ]; then
    log "Both waves verified at $VERSION. Fleet health was not checked for $HEALTH_UNCHECKED. Run record: $RUN_DIR"
  else
    log "Both waves verified at $VERSION. Run record: $RUN_DIR"
  fi
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then main "$@"; fi
