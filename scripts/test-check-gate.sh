#!/usr/bin/env bash
set -eu
here=${BASH_SOURCE[0]%/*}
exec python3 -B "$here/testdata/check-gate-test.py" --entry "$@"
