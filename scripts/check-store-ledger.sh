#!/usr/bin/env bash

fail() {
  printf 'store-ledger: FAIL %s\n' "$1" >&2
  exit 1
}

ledger=${1:-}
[[ $# == 1 && -f "$ledger" && -r "$ledger" ]] || fail absent

# fileLedger adds the package header before the summary from FormatLedger.
failure=$(LC_ALL=C awk '
  NR == 1 && $0 != "package github.com/witwave-ai/witself/internal/store" {
    reason = "not the store package"
    exit
  }
  NR == 2 {
    reason = "tests missing"
    # Nine digits at most: larger counts would not compare exactly as awk numbers.
    if ($0 ~ /^store-runner: listed=[0-9]+ pass=[0-9]+ skip=[0-9]+ fail=[0-9]+( |$)/ &&
        length($2) <= 16 && length($3) <= 14 && length($4) <= 14 && length($5) <= 14) {
      listed = substr($2, 8) + 0
      accounted = substr($3, 6) + substr($4, 6) + substr($5, 6)
      if (listed == 0) reason = "empty"
      else if (listed == accounted) reason = ""
    }
    exit
  }
  END {
    if (NR < 2 && reason == "") reason = "empty"
    print reason
  }
' 2>/dev/null < "$ledger") || fail absent
[[ -z "$failure" ]] || fail "$failure"

printf 'store-ledger: PASS\n'
