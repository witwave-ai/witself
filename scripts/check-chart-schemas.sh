#!/usr/bin/env bash
# Render charts/witself-server with each CI value set and validate the result
# with kubeconform against Kubernetes schemas pinned by commit and sha256.
# kubeconform's own download stops after three quick attempts and follows a
# moving branch, so it is given only the verified local files. CI and the
# release run this same script.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
pins_file="$repo_root/scripts/testdata/kubernetes-schemas.pins"
chart="$repo_root/charts/witself-server"
schema_source=https://raw.githubusercontent.com/yannh/kubernetes-json-schema
# The only custom kind these renderings contain. A kind that is neither listed
# here nor pinned fails the check, and kubeconform names it.
custom_kinds=monitoring.coreos.com/v1/ServiceMonitor
# Shared by all schemas: 11 pauses of 30 s outlast a fault of five minutes, and
# 12 attempts of at most 20 s keep the whole fetch inside the 15-minute step.
max_faults=12

fail() {
  printf 'chart schemas: %s\n' "$1" >&2
  exit 1
}

sha256_file() {
  local output
  if command -v sha256sum >/dev/null 2>&1; then
    output="$(sha256sum "$1")" || return 1
  else
    output="$(shasum -a 256 "$1")" || return 1
  fi
  printf '%s\n' "${output%% *}"
}

verified() {
  local actual
  actual="$(sha256_file "$1")" || return 1
  [[ "$actual" == "$2" ]]
}

work_dir="$(mktemp -d "${TMPDIR:-/tmp}/witself-chart-schemas.XXXXXX")"
trap 'rm -rf "$work_dir"' EXIT
# kubeconform sees only this folder, which holds exactly the pinned files. A
# schema left in the cache by other pins can therefore not hide a missing pin.
schema_dir="$work_dir/schemas"
mkdir "$schema_dir"
cache_dir="${WITSELF_TEST_ASSET_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/witself/test-assets}/kubernetes-schemas"
mkdir -p "$cache_dir"

faults=0
line_number=0
while IFS= read -r line || [[ -n "$line" ]]; do
  line_number=$((line_number + 1))
  [[ -z "$line" || "$line" == \#* ]] && continue
  read -r schema commit checksum <<< "$line"
  [[ "$schema" =~ ^[a-z0-9-]+\.json$ && "$commit" =~ ^[0-9a-f]{40}$ && "$checksum" =~ ^[0-9a-f]{64}$ \
    && "$line" == "$schema $commit $checksum" && ! -e "$schema_dir/$schema" ]] \
    || fail "malformed pins file at line $line_number"
  # The private copy is what gets verified and used, never the cached file.
  if cp "$cache_dir/$schema" "$schema_dir/$schema" 2>/dev/null \
    && verified "$schema_dir/$schema" "$checksum"; then
    continue
  fi
  until curl -fsSL --retry 0 --connect-timeout 10 --max-time 20 \
    "$schema_source/$commit/master-standalone-strict/$schema" -o "$schema_dir/$schema"; do
    faults=$((faults + 1))
    printf 'chart schemas: fetch of %s failed (fault %s/%s)\n' "$schema" "$faults" "$max_faults" >&2
    [[ "$faults" -lt "$max_faults" ]] || fail "gave up on $schema after $max_faults faults"
    sleep 30
  done
  verified "$schema_dir/$schema" "$checksum" \
    || fail "checksum mismatch for $schema; expected sha256 $checksum"
  cp "$schema_dir/$schema" "$cache_dir/$schema"
done < "$pins_file"

rendering="$work_dir/rendering.yaml"
for values in '' ci/self-hosted-values.yaml ci/cloud-values.yaml ci/gcp-rollout-values.yaml; do
  args=(r "$chart" -n witself)
  label=default
  if [[ -n "$values" ]]; then
    args+=(--values "$chart/$values")
    label="$values"
  fi
  printf '::group::%s\n' "$label"
  helm template "${args[@]}" > "$rendering" || fail "helm template failed for $label"
  # kubeconform passes an empty stream with zero resources.
  grep -q '^kind: ' "$rendering" || fail "helm template rendered nothing for $label"
  kubeconform -strict -summary -skip "$custom_kinds" \
    -schema-location "$schema_dir/{{ .ResourceKind }}{{ .KindSuffix }}.json" < "$rendering" \
    || fail "kubeconform failed for $label; if it could not find a schema, that kind needs a row in ${pins_file#"$repo_root/"}"
  printf '::endgroup::\n'
done
