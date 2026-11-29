#!/usr/bin/env bash
set -eu
here=${BASH_SOURCE[0]%/*}
exec python3 -B "$here/testdata/check-gate-make-test.py" "$@"
