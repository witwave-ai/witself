#!/bin/sh
set -eu

# Preserve the original Xcode failure, even if a partial archive is present.
if [ "$CI_XCODEBUILD_EXIT_CODE" != 0 ]; then
    exit 1
fi
cd "$(dirname "$0")"
case "$CI_XCODEBUILD_ACTION" in
    archive) exec /usr/bin/python3 -B release.py archive ;;
    test-without-building) exec /usr/bin/python3 -B release.py results ;;
esac
