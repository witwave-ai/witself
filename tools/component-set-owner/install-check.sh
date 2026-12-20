#!/bin/sh
set -eu
umask 077
[ "$#" -eq 1 ] || { echo "Supply the release tag." >&2; exit 1; }
CDPATH='' cd -P "$(dirname "$0")"
base=$(pwd -P)
mkdir installed || { echo "Use a fresh copy of this folder." >&2; exit 1; }
answer=$(env -i PATH=/usr/bin:/bin HOME="$base/installed" WS_INSTALL_DIR="$base/installed" \
    WS_COMPONENT_SET_DIR="$base" WS_RELEASE_DIR="$base" WS_TRUST_ROOT_PEM_FILE="$base/root.pem" \
    sh install.sh witself "$1")
tmp=$(mktemp .new-XXXXXXXX)
trap 'rm -f "$tmp"' EXIT
{
    uname -s -m
    date -u '+%Y-%m-%dT%H:%M:%SZ'
    sha256sum component-set.json component-set.json.sig.json root.pem installed/witself
    printf '%s\n' "$answer"
    installed/witself version
} >"$tmp"
ln "$tmp" result.txt
