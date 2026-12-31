#!/usr/bin/env bash
set -euo pipefail

if [[ $# -lt 1 || $# -gt 2 ]]; then
  echo "usage: $0 OUTPUT [SOURCE_CONFIG]" >&2
  exit 2
fi

output=$1
source_config=${2:-.goreleaser.yaml}

if [[ ! -f "$source_config" ]]; then
  echo "GoReleaser source config not found: $source_config" >&2
  exit 1
fi

extract_item() {
  local section=$1
  local id=$2
  awk -v section="$section" -v id="$id" '
    $0 == section ":" { in_section = 1; next }
    in_section && /^[^ ]/ { exit }
    in_section && $0 == "  - id: " id { capture = 1 }
    in_section && capture && /^  - id:/ && $0 != "  - id: " id { exit }
    capture { print }
  ' "$source_config"
}

extract_section() {
  local section=$1
  awk -v section="$section" '
    $0 == section ":" { capture = 1 }
    capture && $0 != section ":" && /^[^ ]/ { exit }
    capture { print }
  ' "$source_config"
}

# Only a product tag (v*) names a version. The WitSelf app's tags
# (witself-ios-*) are on the same history, and GoReleaser takes the nearest
# tag as the current one: with an app tag nearest, a smoke build would be
# "witself-ios-...-SNAPSHOT-...", which no installer or contract accepts.
# The pattern reaches `git describe --exclude`, by which GoReleaser finds the
# nearest tag. A tag on the very commit being built is compared by its whole
# name instead, so every app tag on that commit is also named in full.
ignore_app_tags() {
  local tag
  printf '\ngit:\n  ignore_tags:\n    - "witself-ios-*"\n'
  git -C "$(dirname -- "$source_config")" tag --points-at HEAD --list 'witself-ios-*' 2>/dev/null |
    while IFS= read -r tag; do
      [[ $tag =~ ^witself-ios-[0-9A-Za-z.+-]+$ ]] && printf '    - "%s"\n' "$tag"
    done || true
}

{
  grep -m1 '^version:' "$source_config"
  grep -m1 '^project_name:' "$source_config"
  ignore_app_tags
  printf '\nbuilds:\n'
  extract_item builds witself
  printf '\narchives:\n'
  extract_item archives witself
  printf '\n'
  extract_section checksum
} >"$output"

[[ $(grep -c '^  - id: witself$' "$output") -eq 2 ]]
grep -q '^git:$' "$output"
grep -Fxq '    - "witself-ios-*"' "$output"
grep -q '^      - windows$' "$output"
grep -q '^          - zip$' "$output"
grep -q '^    files:$' "$output"
grep -q '^      - none\*$' "$output"
if grep -q 'witself-server\|witself-worker\|witself-admin\|witself-infra\|dockers' "$output"; then
  echo "rendered smoke config contains a non-CLI release pipeline" >&2
  exit 1
fi
