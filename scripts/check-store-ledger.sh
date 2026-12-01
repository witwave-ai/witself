#!/usr/bin/env bash
# Verifies the assigned and observed rows without reading the legacy worker N: line.

fail() {
  printf 'store-ledger: FAIL %s\n' "$1" >&2
  exit 1
}

ledger=${1:-}
[[ $# == 1 && -f "$ledger" && -r "$ledger" ]] || fail absent
LC_ALL=C tr -cd '\000\015' < "$ledger" | cmp -s - /dev/null || fail 'invalid bytes'
[[ ${PIPESTATUS[0]} == 0 ]] || fail absent

# fileLedger adds the package header before the summary from FormatLedger.
failure=$(LC_ALL=C awk '
  function reject(message) {
    reason = message
    exit
  }
  function valid_worker(phase, slot) {
    if (phase == "exclusive") return slot ~ /^0$/
    return phase == "parallel" && slot ~ /^(0|[1-9][0-9]*)$/ && length(slot) <= 9
  }
  NR == 1 && $0 != "package github.com/witwave-ai/witself/internal/store" {
    reject("not the store package")
  }
  NR == 2 {
    reason = "tests missing"
    # Nine digits at most: larger counts would not compare exactly as awk numbers.
    if ($0 ~ /^store-runner: listed=[0-9]+ pass=[0-9]+ skip=[0-9]+ fail=[0-9]+( |$)/ &&
        length($2) <= 16 && length($3) <= 14 && length($4) <= 14 && length($5) <= 14) {
      listed = substr($2, 8) + 0
      passed = substr($3, 6) + 0
      skipped = substr($4, 6) + 0
      failed = substr($5, 6) + 0
      if (listed == 0) reason = "empty"
      else if (listed == passed + skipped + failed) reason = ""
    }
    if (reason != "") exit
    next
  }
  receipt != "" { reject("accounting receipt not last") }
  $1 == "listed" {
    if (NF != 2) reject("invalid accounting row")
    if ($2 in names) reject("duplicate listed name")
    names[$2] = 1
    listed_rows++
  }
  $1 == "assigned" {
    if (NF != 4 || !valid_worker($2, $3)) reject("invalid accounting row")
    if ($4 in assignments) reject("duplicate assignment")
    worker = $2 SUBSEP $3
    assignments[$4] = worker
    if (!(worker in workers)) {
      workers[worker] = 1
      if ($2 == "parallel") {
        parallel_workers++
        if ($3 + 0 > max_parallel) max_parallel = $3 + 0
      } else {
        exclusive_workers++
      }
    }
  }
  $1 == "observed" {
    if (NF != 7 || !valid_worker($2, $3)) reject("invalid accounting row")
    if ($4 in observations) reject("duplicate observation")
    if ($5 !~ /^1$/) reject("start count is not one")
    if ($6 !~ /^1$/) reject("terminal count is not one")
    if ($7 !~ /^(pass|skip|fail)$/) reject("invalid terminal status")
    observations[$4] = $2 SUBSEP $3
    status[$7]++
    started += $5
    completed += $6
  }
  $1 == "store-runner-accounting:" { receipt = $0 }

  function check_accounting(  name, expected) {
    if (receipt == "") return "accounting receipt absent"
    if (listed_rows != listed) return "listed count mismatch"
    for (name in assignments) if (!(name in names)) return "unlisted assignment"
    for (name in observations) if (!(name in names)) return "unlisted observation"
    for (name in names) {
      if (!(name in assignments)) return "missing assignment"
      if (!(name in observations)) return "missing observation"
      if (assignments[name] != observations[name]) return "wrong worker"
    }
    if (parallel_workers != max_parallel + 1) return "invalid worker slots"
    if (status["pass"] != passed || status["skip"] != skipped || status["fail"] != failed)
      return "terminal status totals mismatch"
    expected = sprintf("store-runner-accounting: listed=%d started=%d completed=%d duplicate=0 missing=0 unexpected=0 wrong-worker=0 parallel-workers=%d exclusive-workers=%d",
                       listed_rows, started, completed, parallel_workers, exclusive_workers)
    if (receipt != expected) return "accounting receipt mismatch"
    return ""
  }
  END {
    if (reason == "") {
      if (NR < 2) reason = "empty"
      else reason = check_accounting()
    }
    print reason
  }
' 2>/dev/null < "$ledger") || fail absent
[[ -z "$failure" ]] || fail "$failure"

printf 'store-ledger: PASS\n'
