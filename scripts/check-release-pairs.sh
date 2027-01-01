#!/usr/bin/env bash
# Ask the program of a release commit whether its update pairs are proved, before its tag exists.
# It changes nothing and asks no network; only `go build` may load a module that is missing.
set -euo pipefail

unset CONTROL_PLANE_EDGE_TOKEN WITSELF_FLEET_TOKEN CLOUDFLARE_API_TOKEN CLOUDFLARE_API_TOKEN_OLD
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)
RO_NAME='check-release-pairs'
# shellcheck source=scripts/lib/release-ops.sh
source "$ROOT/scripts/lib/release-ops.sh"

usage() {
  cat <<'USAGE'
usage: scripts/check-release-pairs.sh VERSION --commit SHA [--evidence DIR]
  --evidence DIR  One folder per older tag: set/ as downloaded from its release, and receipt.json
What a mistake in a row of internal/localcell/update/pair.go costs:
  before the tag               nothing; correct the row
  before the set is signed     one version number; the release stays usable and the row does nothing
  after the set is public      the row stays; only a new, higher release helps, with a row from both
USAGE
}

VERSION='' COMMIT='' EVIDENCE=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    --help) usage; exit 0 ;;
    --commit|--evidence)
      [ "$#" -ge 2 ] && [ -n "$2" ] || ro_usage_error "missing value for $1"
      if [ "$1" = --commit ]; then COMMIT=$2; else EVIDENCE=$2; fi
      shift 2 ;;
    -*) ro_usage_error 'unknown option' ;;
    *) [ -z "$VERSION" ] || ro_usage_error 'unexpected argument'; VERSION=$1; shift ;;
  esac
done
ro_valid_version "$VERSION" || ro_usage_error 'VERSION must be a decimal major.minor.patch version'
[[ "$COMMIT" =~ ^[0-9a-f]{40}$ ]] || ro_usage_error '--commit must be a 40-hex commit'
case "$EVIDENCE" in ''|/*) ;; *) EVIDENCE=$PWD/$EVIDENCE ;; esac

TMP='' RO_SUMMARY=''
# shellcheck disable=SC2329
cleanup() {
  local status=$? clean=true
  trap - EXIT INT TERM
  if [ -n "$TMP" ]; then
    [ ! -e "$TMP/worktree" ] || git -C "$ROOT" worktree remove --force "$TMP/worktree" >/dev/null 2>&1 || clean=false
    rm -rf -- "$TMP" 2>/dev/null || clean=false
  fi
  [ "$clean" = true ] || ro_die 'temporary worktree cleanup failed'
  if [ "$status" -eq 0 ] && [ -n "$RO_SUMMARY" ]; then printf '%s: PASS %s\n' "$RO_NAME" "$RO_SUMMARY"; exit 0; fi
  [ "${RO_FAILURE_REPORTED-}" = true ] || ro_die 'unexpected command failure'
  exit "$status"
}
trap cleanup EXIT
trap 'ro_die "interrupted"' INT TERM
TMP=$(mktemp -d "${TMPDIR:-/tmp}/witself-pairs.XXXXXX") || ro_die 'cannot create private temporary directory'

# The manager's checkout may stand at another commit, so the program is never built from it.
(umask 022; git -C "$ROOT" worktree add -q --detach "$TMP/worktree" "$COMMIT") 2>/dev/null || ro_die 'cannot check out the release commit'
(cd "$TMP/worktree" && GOWORK=off go build -buildvcs=true -o "$TMP/component-release" ./tools/component-release) \
  || ro_die 'cannot build the program of the release commit'
lines=$("$TMP/component-release" pairs --tag "v$VERSION" --commit "$COMMIT" --evidence "${EVIDENCE:-$TMP/no-evidence}") \
  || ro_die 'the program of the release commit refuses its update pairs'
if [ "$lines" = 'pairs none' ]; then RO_SUMMARY='no pair'; exit 0; fi
pair='^pair v[0-9]+\.[0-9]+\.[0-9]+ [0-9a-f]{40} [0-9a-f]{64} (none|[0-9a-f]{64})$' count=0
while IFS= read -r line; do
  [[ "$line" =~ $pair ]] || ro_die 'the program of the release commit gave an unknown answer'
  count=$((count + 1))
done <<< "$lines"
RO_SUMMARY="$count pairs at ${COMMIT:0:8}"
