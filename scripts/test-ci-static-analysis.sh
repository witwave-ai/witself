#!/usr/bin/env bash
set -euo pipefail

source_root=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
bash "$source_root/scripts/check-conflict-markers.sh"
bash "$source_root/scripts/test-conflict-markers.sh"
# shellcheck source=scripts/lib/static-analysis.sh
source "$source_root/scripts/lib/static-analysis.sh"

fail() {
  printf 'static analysis: %s\n' "$1" >&2
  exit 1
}

[[ $(uname -s) == Linux && $(uname -m) == x86_64 ]] \
  || fail "the pinned tool bundle currently supports Linux x86_64 only"

work_dir=$(mktemp -d "${TMPDIR:-/tmp}/witself-static-analysis.XXXXXX")
cleanup() {
  find "$work_dir" -depth -mindepth 1 -delete 2>/dev/null || true
  rmdir "$work_dir" 2>/dev/null || true
}
trap cleanup EXIT INT TERM

shellcheck_version=$STATIC_SHELLCHECK_VERSION
shellcheck_archive="shellcheck-v${shellcheck_version}.linux.x86_64.tar.gz"
shellcheck_sha256=b7af85e41cc99489dcc21d66c6d5f3685138f06d34651e6d34b42ec6d54fe6f6
curl --fail --silent --show-error --location \
  --retry 12 --retry-all-errors --retry-delay 10 --retry-max-time 120 \
  --connect-timeout 10 --max-time 60 \
  "https://github.com/koalaman/shellcheck/releases/download/v${shellcheck_version}/${shellcheck_archive}" \
  --output "$work_dir/$shellcheck_archive"
printf '%s  %s\n' "$shellcheck_sha256" "$work_dir/$shellcheck_archive" | sha256sum --check --status \
  || fail "ShellCheck archive checksum mismatch"
tar -xzf "$work_dir/$shellcheck_archive" -C "$work_dir"

actionlint_version=$STATIC_ACTIONLINT_VERSION
actionlint_archive="actionlint_${actionlint_version}_linux_amd64.tar.gz"
actionlint_sha256=8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8
curl --fail --silent --show-error --location \
  --retry 12 --retry-all-errors --retry-delay 10 --retry-max-time 120 \
  --connect-timeout 10 --max-time 60 \
  "https://github.com/rhysd/actionlint/releases/download/v${actionlint_version}/${actionlint_archive}" \
  --output "$work_dir/$actionlint_archive"
printf '%s  %s\n' "$actionlint_sha256" "$work_dir/$actionlint_archive" | sha256sum --check --status \
  || fail "actionlint archive checksum mismatch"
tar -xzf "$work_dir/$actionlint_archive" -C "$work_dir"

static_analysis_run "$work_dir/shellcheck-v${shellcheck_version}/shellcheck" "$work_dir/actionlint"

printf 'pinned ShellCheck %s and actionlint %s passed\n' "$shellcheck_version" "$actionlint_version"
