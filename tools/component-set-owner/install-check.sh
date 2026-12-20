#!/bin/sh
set -eu
umask 077
[ "$#" -eq 1 ] || { echo "Supply the release tag." >&2; exit 1; }
CDPATH='' cd -P "$(dirname "$0")"
base=$(pwd -P)
platform=$(uname -s -m)
[ "$platform" = "Linux x86_64" ] || { echo "Run this check on Linux x86_64." >&2; exit 1; }
if [ -e installed ] || [ -L installed ]; then
    echo "Remove the 'installed' directory here, or copy the original folder again." >&2
    exit 1
fi
mkdir installed
answer=$(env -i PATH=/usr/bin:/bin HOME="$base/installed" WS_INSTALL_DIR="$base/installed" \
    WS_COMPONENT_SET_DIR="$base" WS_RELEASE_DIR="$base" WS_TRUST_ROOT_PEM_FILE="$base/root.pem" \
    sh install.sh witself "$1")
tmp=$(mktemp .new-XXXXXXXX)
trap 'rm -f "$tmp"' EXIT
{
    printf '%s\n' "$platform"
    date -u '+%Y-%m-%dT%H:%M:%SZ'
    sha256sum component-set.json component-set.json.sig.json root.pem installed/witself
    printf '%s\n' "$answer"
    installed/witself version
} >"$tmp"
ln "$tmp" result.txt
