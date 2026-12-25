#!/usr/bin/env bash
# Hermetic fixtures: stub curl, helm, kubeconform and sleep; no network, no chart.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/witself-chart-schemas-test.XXXXXX")"
tmp="$(cd "$tmp" && pwd -P)"
trap 'rm -rf "$tmp"' EXIT
case_name=wiring
cases=0
fail() {
  printf 'chart schema contract: FAIL (%s): %s\n' "$case_name" "$1" >&2
  if [[ -s "$tmp/output" ]]; then cat "$tmp/output" >&2; fi
  exit 1
}
pass() { cases=$((cases + 1)); }
sha256_file() {
  local checksum
  if command -v sha256sum >/dev/null 2>&1; then
    checksum="$(sha256sum "$1")"
  else
    checksum="$(shasum -a 256 "$1")"
  fi
  printf '%s\n' "${checksum%% *}"
}

# CI and the release run the one script in one bounded step and never call
# kubeconform themselves.
for workflow in ci release; do
  file="$repo_root/.github/workflows/$workflow.yml"
  [[ "$(grep -Fc 'bash scripts/check-chart-schemas.sh' "$file")" == 1 ]] || fail "$workflow.yml must run the check exactly once"
  grep -A3 -Fx '      - name: helm template + kubeconform' "$file" >"$tmp/step"
  [[ "$(cat "$tmp/step")" == '      - name: helm template + kubeconform
        timeout-minutes: 15
        run: bash scripts/check-chart-schemas.sh' ]] || fail "$workflow.yml step"
  if grep -Eq 'kubeconform +-|missing-schemas' "$file"; then fail "$workflow.yml calls kubeconform itself"; fi
done
grep -Fxq '        run: bash scripts/test-check-chart-schemas.sh' "$repo_root/.github/workflows/ci.yml" || fail 'this test left ci.yml'
grep -Fxq $'\tbash scripts/test-check-chart-schemas.sh' "$repo_root/Makefile" || fail 'this test left make check-infra'
pass

case_name='production pins'
rows=0
while IFS= read -r line; do
  [[ "$line" == \#* ]] && continue
  [[ "$line" =~ ^[a-z0-9]+(-[a-z0-9]+)*-v[0-9]+\.json\ [0-9a-f]{40}\ [0-9a-f]{64}$ ]] || fail "row: $line"
  rows=$((rows + 1))
done <"$repo_root/scripts/testdata/kubernetes-schemas.pins"
[[ "$rows" == 9 ]] || fail "expected nine rows, found $rows"
pass

mkdir -p "$tmp/repo/scripts/testdata" "$tmp/bin" "$tmp/schemas" "$tmp/good"
cp "$repo_root/scripts/check-chart-schemas.sh" "$tmp/repo/scripts/"
check="$tmp/repo/scripts/check-chart-schemas.sh"
pins="$tmp/repo/scripts/testdata/kubernetes-schemas.pins"
commit=0123456789abcdef0123456789abcdef01234567
printf '# schema commit sha256\n' >"$tmp/good.pins"
for schema in service-v1 deployment-apps-v1; do
  printf '{"fixture":"%s"}\n' "$schema" >"$tmp/schemas/$schema.json"
  printf '%s.json %s %s\n' "$schema" "$commit" "$(sha256_file "$tmp/schemas/$schema.json")" >>"$tmp/good.pins"
done
resource() { printf -- '---\napiVersion: %s\nkind: %s\n' "$1" "$2"; }
for label in default self-hosted-values cloud-values gcp-rollout-values; do
  { resource v1 Service; resource apps/v1 Deployment; } >"$tmp/good/$label"
done
resource monitoring.coreos.com/v1 ServiceMonitor >>"$tmp/good/cloud-values"

# Restrict PATH so an installed helm, kubeconform or curl can never answer.
for tool in bash dirname mkdir rm mktemp cp cat grep ls tr cmp sha256sum shasum; do
  if command -v "$tool" >/dev/null 2>&1; then ln -s "$(command -v "$tool")" "$tmp/bin/$tool"; fi
done
cat >"$tmp/bin/curl" <<'CURL'
#!/usr/bin/env bash
set -euo pipefail
[[ "$#" == 10 && "$1 $2 $3 $4 $5 $6 $7" == '-fsSL --retry 0 --connect-timeout 10 --max-time 20' && "$9" == -o ]]
schema="${8##*/}"
[[ "$8" == "https://raw.githubusercontent.com/yannh/kubernetes-json-schema/$TEST_COMMIT/master-standalone-strict/$schema" ]]
printf '%s\n' "$schema" >>"$TEST_LOG/fetches"
fetch="$(grep -c . "$TEST_LOG/fetches")"
if [[ "$fetch" -le "$TEST_FAULTS" && "$fetch" != "$TEST_GOOD_FETCH" ]]; then
  printf 'half a sch' >"${10}"
  exit 18
fi
if [[ "$schema" == "$TEST_CORRUPT" ]]; then printf 'complete but wrong\n' >"${10}"; else cp "$TEST_SCHEMAS/$schema" "${10}"; fi
CURL
cat >"$tmp/bin/sleep" <<'SLEEP'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$TEST_LOG/sleeps"
SLEEP
cat >"$tmp/bin/helm" <<'HELM'
#!/usr/bin/env bash
set -euo pipefail
[[ "$1 $2 $3 $4 $5" == "template r $TEST_CHART -n witself" ]]
label=default
if [[ "$#" != 5 ]]; then
  [[ "$#" == 7 && "$6" == --values && "$7" == "$TEST_CHART/ci/"*.yaml ]]
  label="${7##*/}" label="${label%.yaml}"
fi
printf '%s\n' "$label" >>"$TEST_LOG/renderings"
cat "$TEST_RENDERINGS/$label"
[[ "$label" != "$TEST_HELM_FAILS" ]]
HELM
# Follows kubeconform v0.8.0: a kind on the skip list is skipped, a kind without
# a schema file is an error that names it, an empty stream passes, and an
# unknown argument is refused. -ignore-missing-schemas is therefore refused too.
cat >"$tmp/bin/kubeconform" <<'KUBECONFORM'
#!/usr/bin/env bash
set -euo pipefail
[[ "$#" == 6 && "$1 $2 $3 $4 $5" == '-strict -summary -skip monitoring.coreos.com/v1/ServiceMonitor -schema-location' ]] || { echo 'unexpected arguments'; exit 2; }
folder="${6%/*}"
[[ "$folder" == /* && "$6" == "$folder/{{ .ResourceKind }}{{ .KindSuffix }}.json" ]] || { echo 'schema location is not a local folder'; exit 2; }
status=0 valid=0 skipped=0 version=
while IFS= read -r line; do
  case "$line" in
    'apiVersion: '*) version="${line#* }" ;;
    'kind: '*)
      kind="${line#* }" group=
      if [[ "$version" == */* ]]; then group="${version%%/*}" group="-${group%%.*}"; fi
      file="$(tr 'A-Z' 'a-z' <<<"$kind")$group-${version##*/}.json"
      if [[ ",$4," == *",$version/$kind,"* || ",$4," == *",$kind,"* ]]; then
        skipped=$((skipped + 1))
      elif [[ ! -f "$folder/$file" ]]; then
        printf 'could not find schema for %s\n' "$kind"; status=1
      elif ! cmp -s "$folder/$file" "$TEST_SCHEMAS/$file"; then
        printf 'unverified schema for %s\n' "$kind"; status=1
      else
        valid=$((valid + 1))
      fi ;;
    'invalid: '*) printf '%s is invalid\n' "$kind"; status=1 ;;
  esac
done
printf 'Valid: %s, Skipped: %s\n' "$valid" "$skipped"
exit "$status"
KUBECONFORM
chmod +x "$tmp/bin/curl" "$tmp/bin/sleep" "$tmp/bin/helm" "$tmp/bin/kubeconform"
export PATH="$tmp/bin" TMPDIR="$tmp/work"
export TEST_COMMIT="$commit" TEST_CHART="$tmp/repo/charts/witself-server" TEST_SCHEMAS="$tmp/schemas"
export TEST_LOG="$tmp/log" TEST_RENDERINGS="$tmp/renderings" WITSELF_TEST_ASSET_CACHE="$tmp/cache"
export TEST_FAULTS TEST_GOOD_FETCH TEST_CORRUPT TEST_HELM_FAILS
cache="$tmp/cache/kubernetes-schemas"

reset_case() {
  case_name="$1"
  rm -rf "$tmp/cache" "$TEST_LOG" "$TEST_RENDERINGS" "$TMPDIR"
  mkdir -p "$TEST_LOG" "$TMPDIR" "$cache"
  cp -R "$tmp/good" "$TEST_RENDERINGS"
  cp "$tmp/good.pins" "$pins"
  TEST_FAULTS=0 TEST_GOOD_FETCH='' TEST_CORRUPT='' TEST_HELM_FAILS=''
}
seed_cache() { cp "$tmp/schemas/service-v1.json" "$tmp/schemas/deployment-apps-v1.json" "$cache/"; }
lines() { if [[ -f "$TEST_LOG/$1" ]]; then grep -c . "$TEST_LOG/$1"; else echo 0; fi; }
expect() {
  # $1 wanted exit status, $2 wanted renderings; the scratch folder never survives.
  local status=0
  bash "$check" >"$tmp/output" 2>&1 || status=$?
  [[ "$status" == "$1" ]] || fail "exit $status, expected $1"
  [[ "$(lines renderings)" == "$2" ]] || fail "$(lines renderings) renderings, expected $2"
  [[ -z "$(ls -A "$TMPDIR")" ]] || fail 'scratch folder survived'
}
assert_output() { [[ "$(cat "$tmp/output")" == *"$1"* ]] || fail "missing output: $1"; }
assert_fetches() {
  [[ "$(lines fetches)" == "$1" ]] || fail "$(lines fetches) fetches, expected $1"
  [[ "$(lines sleeps)" == "$2" ]] || fail "$(lines sleeps) pauses, expected $2"
}

reset_case 'empty cache, all four renderings'
expect 0 4
assert_fetches 2 0
[[ "$(cat "$TEST_LOG/renderings")" == $'default\nself-hosted-values\ncloud-values\ngcp-rollout-values' ]] || fail 'renderings'
[[ "$(grep -c '^Valid: 2, Skipped: 0$' "$tmp/output")" == 3 ]] || fail 'counts without a custom kind'
[[ "$(grep -c '^Valid: 2, Skipped: 1$' "$tmp/output")" == 1 ]] || fail 'counts with the custom kind'
cmp -s "$tmp/schemas/service-v1.json" "$cache/service-v1.json" || fail 'schema not cached'
pass

reset_case 'verified cached copy'
seed_cache
expect 0 4
assert_fetches 0 0
pass

reset_case 'damaged cached copy'
seed_cache
printf 'torn' >"$cache/service-v1.json"
expect 0 4
assert_fetches 1 0
cmp -s "$tmp/schemas/service-v1.json" "$cache/service-v1.json" || fail 'damaged copy not replaced'
pass

reset_case 'fault that ends'
TEST_FAULTS=11
expect 0 4
assert_fetches 13 11
[[ "$(grep -cx 30 "$TEST_LOG/sleeps")" == 11 ]] || fail 'pause length'
assert_output 'fetch of service-v1.json failed (fault 11/12)'
pass

reset_case 'fault that lasts'
TEST_FAULTS=1000
expect 1 0
assert_fetches 12 11
assert_output 'gave up on service-v1.json after 12 faults'
[[ ! -e "$cache/service-v1.json" ]] || fail 'partial download cached'
pass

reset_case 'faults shared by both schemas'
TEST_FAULTS=1000 TEST_GOOD_FETCH=7
expect 1 0
assert_fetches 13 11
assert_output 'gave up on deployment-apps-v1.json after 12 faults'
pass

reset_case 'wrong checksum'
TEST_CORRUPT=deployment-apps-v1.json
expect 1 0
assert_fetches 2 0
assert_output 'checksum mismatch for deployment-apps-v1.json; expected sha256 '
[[ ! -e "$cache/deployment-apps-v1.json" ]] || fail 'unverified schema cached'
pass

for label in default gcp-rollout-values; do
  reset_case "invalid manifest ($label)"
  printf 'invalid: true\n' >>"$TEST_RENDERINGS/$label"
  if [[ "$label" == default ]]; then expect 1 1; else expect 1 4; fi
  assert_output 'Deployment is invalid'
  assert_output "kubeconform failed for "
  pass
done

reset_case 'built-in kind without a pin'
resource networking.k8s.io/v1 Ingress >>"$TEST_RENDERINGS/self-hosted-values"
# A schema that other pins left in the cache must not stand in for the pin.
printf '{}\n' >"$cache/ingress-networking-v1.json"
cp "$cache/ingress-networking-v1.json" "$tmp/schemas/"
expect 1 2
assert_output 'could not find schema for Ingress'
rm "$tmp/schemas/ingress-networking-v1.json"
pass

for changed in 'monitoring.coreos.com/v1 PodMonitor' 'monitoring.coreos.com/v1beta1 ServiceMonitor'; do
  reset_case "changed custom kind ($changed)"
  { resource v1 Service; resource "${changed% *}" "${changed#* }"; } >"$TEST_RENDERINGS/cloud-values"
  expect 1 3
  assert_output "could not find schema for ${changed#* }"
  pass
done

for label in default cloud-values; do
  # The stub prints a complete, valid manifest first, as helm can in a pipe.
  reset_case "helm template fails ($label)"
  TEST_HELM_FAILS="$label"
  if [[ "$label" == default ]]; then expect 1 1; else expect 1 3; fi
  assert_output 'helm template failed for '
  pass
done

reset_case 'helm template renders nothing'
printf '\n' >"$TEST_RENDERINGS/cloud-values"
expect 1 3
assert_output 'helm template rendered nothing for ci/cloud-values.yaml'
pass

for defect in fields checksum commit name duplicate; do
  reset_case "malformed pins ($defect)"
  case "$defect" in
    fields) row="pod-v1.json $commit" ;;
    checksum) row="pod-v1.json $commit $commit" ;;
    commit) row="pod-v1.json master $(sha256_file "$tmp/good.pins")" ;;
    name) row="../pod-v1.json $commit $(sha256_file "$tmp/good.pins")" ;;
    duplicate) row="$(grep service-v1 "$pins")" ;;
  esac
  printf '%s\n' "$row" >>"$pins"
  expect 1 0
  assert_output 'malformed pins file at line 4'
  pass
done

printf 'chart schema contract: PASS (%s cases)\n' "$cases"
