#!/usr/bin/env bash
# All data exchanged between jobs is in flat directories outside the checkout.
set -euo pipefail
export LC_ALL=C
shopt -s dotglob
verb=${1:-unknown}
case $verb in
  rebuild-guard|guard|ordinary|host|postgresql|pack|sign|publish) ;;
  *) verb=unknown ;;
esac
repo=witwave-ai/witself
scratch=
reason='unexpected command failure'
resume=
# Tool output, which can hold API bodies and digests, goes to the diagnostics
# log. The lines this script prints itself carry no digest.
exec 3>&2 >/dev/null 2>&1
finish() {
  local status=$?
  if [[ -n $scratch ]]; then rm -rf "$scratch" || :; fi
  if [[ $status != 0 ]]; then
    printf '%s: %s%s\n' "$verb" "$reason" "$resume" >&3
  fi
}
trap finish EXIT

refuse() {
  reason=$1
  exit 1
}

[[ ${RUNNER_TEMP:-} == /* ]] || refuse 'missing runner temporary directory'
scratch=$(mktemp -d "$RUNNER_TEMP/component-set.XXXXXXXX") || refuse 'cannot create scratch directory'
diagnostics=$RUNNER_TEMP/diagnostics
mkdir -p "$diagnostics"
exec 2> "$diagnostics/$verb.log"
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)
checks=component-set-checksums.txt
bundle=$checks.sigstore.json
license=component-set-licenses.txt
sbom=component-set.sbom.json

# A 404 is final. Only a missing release in rebuild-guard is acceptable.
api() {
  local dest=$1 path=$2 attempt line answer='no answer'
  local pattern='(^gh: |\()HTTP ([0-9]{3})(\)|$)'
  shift 2
  for attempt in 1 2 3; do
    if gh api "$@" "repos/$repo/$path" > "$dest" 2> "$scratch/api-error"; then
      if jq -es 'length == 1' "$dest"; then return 0; fi
    elif grep -Eq '\(HTTP 404\)|^gh: HTTP 404$' "$scratch/api-error"; then
      if [[ $verb == rebuild-guard && $path == releases/tags/* ]]; then exit 0; fi
      cat "$scratch/api-error" >&2
      refuse "not found ($path, HTTP 404)"
    fi
    if [[ $attempt != 3 ]]; then sleep 3; fi
  done
  cat "$scratch/api-error" >&2
  # Repeat only the status. The rest of the answer stays in the diagnostics log.
  while IFS= read -r line; do
    if [[ $line =~ $pattern ]]; then answer="HTTP ${BASH_REMATCH[2]}"; fi
  done < "$scratch/api-error"
  refuse "API read failed ($path, $answer)"
}

release_assets() {
  api "$scratch/release" "releases/tags/$tag"
  release_id=$(jq -er --arg tag "$tag" '
    select(.tag_name == $tag) | .id | select(type == "number" and . > 0 and floor == .)
  ' "$scratch/release") || refuse 'invalid release'
  if [[ $verb != rebuild-guard ]]; then
    jq -e '.draft == false and .prerelease == false and .immutable != true' \
      "$scratch/release" || refuse 'draft, prerelease or immutable release'
  fi
  api "$scratch/assets" "releases/$release_id/assets?per_page=100" --paginate --slurp
  jq -e '
    if type != "array" or length == 0 or any(.[]; type != "array") then error("pages") else add end
    | if any(.[]; (.name | type) != "string" or .name == "") then error("asset") else . end
    | map(select(.name | test("^(component-set|witself-set-|postgresql-)")))
  ' "$scratch/assets" > "$scratch/existing" || refuse 'invalid release assets'
  if [[ $verb != publish ]]; then
    jq -e 'length == 0' "$scratch/existing" || refuse 'release already carries component set files'
  fi
}

dispatch() {
  [[ ${GITHUB_REPOSITORY:-} == "$repo" ]] || refuse 'wrong repository'
  [[ ${GITHUB_EVENT_NAME:-} == workflow_dispatch ]] || refuse 'wrong event'
  case ${GITHUB_REF_TYPE:-} in
    tag)
      tag=$GITHUB_REF_NAME
      [[ $GITHUB_REF == "refs/tags/$tag" ]] || refuse 'inconsistent tag ref'
      [[ -z ${INPUT_TAG:-} || $INPUT_TAG == "$tag" ]] || refuse 'input differs from tag'
      ;;
    branch)
      [[ -n ${GITHUB_REF_NAME:-} && $GITHUB_REF == "refs/heads/$GITHUB_REF_NAME" ]] || refuse 'inconsistent branch ref'
      tag=${INPUT_TAG:-}
      ;;
    *) refuse 'expected tag or branch' ;;
  esac
}

set_names() {
  [[ $tag =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$ ]] || refuse 'invalid component tag'
  version=${tag#v}
  suffix=${version}_linux_amd64
  channel=witself_$suffix.tar.gz
  app=witself-set-app_$suffix.tar.gz
  service=witself-set-service-host_$suffix.zip
  server=witself-set-server_$suffix.zip
  worker=witself-set-worker_$suffix.zip
}

check_release() {
  api "$scratch/commit" "commits/$tag"
  resolved=$(jq -er '.sha | select(length == 40 and test("^[a-f0-9]{40}$"))' "$scratch/commit") || refuse 'invalid tag commit'
  if [[ $GITHUB_REF_TYPE == tag ]]; then
    [[ $resolved == "$GITHUB_SHA" ]] || refuse 'tag commit differs from dispatch'
  fi
  release_assets
  # Keep all states. A newer in-progress or failed run supersedes a green one.
  api "$scratch/runs" "actions/workflows/release.yml/runs?branch=$tag&event=push&per_page=100" --paginate --slurp
  local failed='newest release run is not successful for tag commit'
  jq -e --arg tag "$tag" --arg repo "$repo" '
    .[0].total_count as $total
    | select(all(.[]; .total_count == $total and (.workflow_runs | type) == "array"))
    | map(.workflow_runs) | add
    | select(length == $total and length > 0)
    | select(all(.[]; .head_branch == $tag and .event == "push" and
        .path == ".github/workflows/release.yml" and .repository.full_name == $repo and
        (.run_number | type == "number" and floor == . and . > 0)))
  ' "$scratch/runs" > "$scratch/pushes" || refuse "$failed"
  # An older run can still be working after a newer one has ended.
  jq -e 'all(.[]; .status == "completed")' "$scratch/pushes" || refuse 'a release run is still running, wait for it'
  if ! jq -e --arg commit "$resolved" 'max_by([.run_number, .id])
    | .head_sha == $commit and .conclusion == "success"' "$scratch/pushes"; then
    # Once a set file exists, the ordinary release refuses to rebuild and stays red.
    if jq -e 'length > 0' "$scratch/existing"; then
      resume=
      failed+=': if it refused to rebuild, use a new release; otherwise repair that run,'
      failed+=' then "Re-run failed jobs" here, never "Re-run all jobs"'
    fi
    refuse "$failed"
  fi
}

download() {
  local attempt file complete
  local -a patterns
  for file in "$@"; do patterns+=(--pattern "$file"); done
  for attempt in 1 2 3; do
    downloaded=$scratch/download-$attempt
    mkdir "$downloaded"
    if gh release download "$tag" --repo "$repo" --dir "$downloaded" "${patterns[@]}"; then
      # Some patterns may have matched even if another asset is still missing.
      complete=yes
      for file in "$@"; do
        [[ ! -L $downloaded/$file ]] || refuse 'linked download'
        if [[ ! -f $downloaded/$file ]]; then complete=no; fi
      done
      if [[ $complete == yes ]]; then return 0; fi
    fi
    if [[ $attempt != 3 ]]; then sleep 3; fi
  done
  refuse 'release download failed'
}

digest() {
  local result
  result=$(shasum -a 256 < "$1") || return 1
  printf '%s\n' "${result%% *}"
}

# Regenerate the complete manifest instead of following names in the download.
manifest() (
  cd "$1" || exit 1
  local name
  local -a files
  for name in *; do
    [[ -f $name && ! -L $name && $name =~ ^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$ ]] || exit 1
    if [[ $name != SHA256SUMS ]]; then files+=("$name"); fi
  done
  [[ -n ${files[0]:-} ]] || exit 1
  shasum -a 256 "${files[@]}"
)

handover() {
  local sum
  manifest "$1" > "$scratch/sums" || refuse 'invalid output files'
  mv "$scratch/sums" "$1/SHA256SUMS"
  sum=$(digest "$1/SHA256SUMS")
  printf 'sums=%s\n' "$sum" >> "$GITHUB_OUTPUT"
}

receive() {
  local sum
  [[ -d $1 && ! -L $1 && -f $1/SHA256SUMS && ! -L $1/SHA256SUMS ]] || refuse 'missing or linked manifest'
  sum=$(digest "$1/SHA256SUMS")
  [[ $sum == "$2" ]] || refuse 'unexpected manifest digest'
  manifest "$1" > "$scratch/sums" || refuse 'invalid artifact entry'
  cmp -s "$1/SHA256SUMS" "$scratch/sums" || refuse 'artifact contents differ'
}

verify_blob() {
  local file=$1 workflow=$2 ref=$3 sha=$4 trigger=$5
  cosign verify-blob --bundle "$file.sigstore.json" \
    --certificate-identity "https://github.com/$repo/.github/workflows/$workflow.yml@$ref" \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com \
    --certificate-github-workflow-repository "$repo" \
    --certificate-github-workflow-ref "$ref" \
    --certificate-github-workflow-sha "$sha" \
    --certificate-github-workflow-trigger "$trigger" "$file" || refuse 'signature verification failed'
}

read_version() {
  local line pattern
  pattern='^witself ([0-9.]+) \(commit ([a-f0-9]{7,40}), built ([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z)\)$'
  IFS= read -r line < "$1" || refuse 'missing version line'
  [[ $line =~ $pattern ]] || refuse 'invalid version line'
  short=${BASH_REMATCH[2]}
  built=${BASH_REMATCH[3]}
  [[ ${BASH_REMATCH[1]} == "$version" && $COMMIT == "$short"* ]] || refuse 'wrong version or commit'
  printf '%s\n' "$line" | cmp -s - "$1" || refuse 'extra version output'
  ruby -rdate -e 'exit(DateTime.iso8601(ARGV[0]).strftime("%FT%TZ") == ARGV[0])' "$built" || refuse 'invalid build date'
}

extract_program() {
  local file=$1 program=$2 dest=$3
  printf '%s\n' "$program" > "$scratch/member"
  tar -tzf "$file" | cmp -s - "$scratch/member" || refuse "unexpected members for $program"
  tar -tvzf "$file" | awk 'NR == 1 && /^-/ {ok=1} END {exit !ok}' || refuse "nonregular member for $program"
  tar -xOzf "$file" "$program" > "$dest" || refuse "cannot extract $program"
}

ordinary() {
  local out=$1 program archive file sum
  download checksums.txt checksums.txt.sigstore.json "$channel" "witself-server_$suffix.tar.gz" "witself-worker_$suffix.tar.gz"
  verify_blob "$downloaded/checksums.txt" release "refs/tags/$tag" "$COMMIT" push
  mkdir "$out" "$scratch/home"
  for program in witself witself-server witself-worker; do
    archive=${program}_$suffix.tar.gz
    file=$downloaded/$archive
    sum=$(digest "$file")
    awk -v name="$archive" -v sum="$sum" '
      $2 == name { count++; if (NF != 2 || $1 != sum) bad=1 }
      END { exit(count != 1 || bad) }
    ' "$downloaded/checksums.txt" || refuse "checksum mismatch for $program"
    extract_program "$file" "$program" "$out/$program"
    chmod 755 "$out/$program"
  done
  cp "$downloaded/$channel" "$out/"
  # Execute with only HOME, including when the job itself holds an API token.
  ruby -e 'exec({"HOME"=>ARGV[0]}, ARGV[1], "--version", unsetenv_others: true)' \
    "$scratch/home" "$out/witself" 3>&- > "$out/version.txt" || refuse 'version command failed'
  read_version "$out/version.txt"
  handover "$out"
}

check_source() {
  local head shallow
  head=$(git -C "$1" rev-parse --verify HEAD) || refuse 'cannot read source commit'
  [[ $head == "$COMMIT" ]] || refuse 'wrong source commit'
  shallow=$(git -C "$1" rev-parse --is-shallow-repository) || refuse 'cannot check source history'
  [[ $shallow == false ]] || refuse 'shallow source checkout'
  git -C "$1" status --porcelain --ignored > "$scratch/status" || refuse 'cannot check source status'
  [[ ! -s $scratch/status ]] || refuse 'dirty source checkout'
}

host() {
  local input=$1 source=$2 out=$3 symbol=github.com/witwave-ai/witself/internal/version
  receive "$input" "$ORDINARY_SUMS"
  read_version "$input/version.txt"
  mkdir "$out"
  check_source "$source"
  (cd "$source" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
    -ldflags "-s -w -X $symbol.Version=$version -X $symbol.Commit=$short -X $symbol.Date=$built" \
    -o "$out/witself-service-host" ./cmd/witself-service-host) || refuse 'service host build failed'
  check_source "$source"
  "$out/witself-service-host" --version 3>&- > "$scratch/version" || refuse 'host version command failed'
  sed 's/^witself /witself-service-host /' "$input/version.txt" | cmp -s - "$scratch/version" || refuse 'host version differs'
  cp "$source/LICENSE" "$out/"
  handover "$out"
}

postgres_name() {
  [[ $1 =~ ^postgresql-16\.[0-9]+-linux-amd64\.zip$ ]] || refuse 'invalid PostgreSQL archive name'
  pg=$1
}

postgresql() {
  local build=$1 out=$2 name size sum
  [[ $build == "$RUNNER_TEMP/"* && ! -e $build && ! -L $build ]] || refuse 'need fresh PostgreSQL build directory'
  bash "$root/scripts/build-postgres16-linux.sh" --out "$build" > "$scratch/receipt" || refuse 'PostgreSQL build failed'
  read -r name _ < "$scratch/receipt" || refuse 'missing PostgreSQL receipt'
  postgres_name "$name"
  [[ -f $build/$pg && ! -L $build/$pg ]] || refuse 'missing PostgreSQL archive'
  size=$(wc -c < "$build/$pg")
  sum=$(digest "$build/$pg")
  printf '%s %d %s\n' "$pg" "$size" "$sum" | cmp -s - "$scratch/receipt" || refuse 'PostgreSQL receipt differs'
  mkdir "$out"
  cp "$build/$pg" "$out/"
  handover "$out"
}

# Derive the public list independently of the manifest or checksum text.
payload_names() {
  local dir=$1 path name
  local -a matches=("$dir"/postgresql-*.zip)
  [[ ${#matches[@]} -eq 1 ]] || refuse 'expected one PostgreSQL archive'
  path=${matches[0]}
  postgres_name "${path##*/}"
  {
    printf '%s\n' "$license" "$sbom"
    for name in "$app" "$service" "$server" "$worker" "$pg"; do
      printf '%s\n' "$name" "$name.sbom.json"
    done
  } | sort > "$scratch/names"
  payload=()
  while IFS= read -r name; do payload+=("$name"); done < "$scratch/names"
}

check_set() {
  local dir=$1
  shift
  payload_names "$dir"
  printf '%s\n' "${payload[@]}" "$checks" "$@" | sort > "$scratch/expected"
  (cd "$dir" && printf '%s\n' *) | cmp -s - "$scratch/expected" || refuse 'unexpected component file list'
  (cd "$dir" && shasum -a 256 "${payload[@]}") | cmp -s - "$dir/$checks" || refuse 'component checksums differ'
}

refuse_sbom() {
  if [[ -f $1 ]]; then cp "$1" "$diagnostics/"; fi
  refuse "$2"
}

check_sbom() {
  jq -es --arg name "$2" --arg member "$3" '
    length == 1 and (.[0] | .spdxVersion == "SPDX-2.3" and .name == $name and
      ($member == "" or [.files[].fileName] == [$member]))
  ' "$1" || refuse_sbom "$1" "invalid SBOM for $2"
}

archive_sbom() {
  (cd "$1" && syft "$2" --output "spdx-json=$2.sbom.json" --enrich all) ||
    refuse_sbom "$1/$2.sbom.json" "SBOM failed for $2"
  check_sbom "$1/$2.sbom.json" "$2" "$3"
}

pack_program() {
  local role=$1 program=$2 archive=$3 member=$4
  shift 4
  "$tool" "$role" --program "$program" --out "$out/$archive" "$@" || refuse "packer refused $role"
  jq -es --arg commit "$COMMIT" '
    length == 1 and .[0].vcs_revision == $commit and .[0].vcs_modified == "false"
  ' "$out/$archive.info.json" || refuse "invalid build record for $role"
  mv "$out/$archive.info.json" "$records/"
  if [[ $role == set-app ]]; then
    tar -xzf "$out/$archive" -C "$tree" "$member" || refuse "cannot unpack $role"
  else
    unzip -q "$out/$archive" "$member" -d "$tree" || refuse "cannot unpack $role"
  fi
  readelf -lW "$tree/$member" > "$scratch/headers" || refuse "cannot inspect $role"
  awk '$1 == "LOAD" {load=1} $1 == "INTERP" || $1 == "DYNAMIC" {bad=1}
       END {exit(!load || bad)}' "$scratch/headers" || refuse "expected static ELF for $role"
  archive_sbom "$out" "$archive" "$member"
}

prove_handover() {
  local tree_path=$1 pack_path=$2 stream=$scratch/handover.json
  local suite=TestHostHandoverRelease
  local pkg=github.com/witwave-ai/witself/internal/localcell/install
  local leaf row status=0
  (
    cd "$root" || exit 1
    WITSELF_HANDOVER_TREE="$tree_path" WITSELF_HANDOVER_PACK="$pack_path" \
      go test -mod=readonly -json -count=1 -timeout=15m -run '^TestHostHandoverRelease$' ./internal/localcell/install
  ) 3>&- > "$stream" 2> "$scratch/handover.err" || status=$?
  for leaf in own previous marked repeated bad_marker other exec_failure previous_binding previous_binding_and_entry; do
    row=$suite/$leaf
    jq -es --arg pkg "$pkg" --arg row "$row" '
      map(select(.Package == $pkg)) |
      ([.[] | select(.Test == $row and .Action != "output") | .Action] == ["run","pass"]) and
      all(.[]; (((.Test // "") | startswith($row + "/")) and
        (.Action == "skip" or .Action == "fail")) | not)
    ' "$stream" 2> "$scratch/handover-jq.err" || refuse "handover proof failed for $row"
  done
  jq -es --arg pkg "$pkg" --arg suite "$suite" '
    map(select(.Package == $pkg)) |
    ([.[] | select(.Test == $suite and .Action != "output") | .Action] == ["run","pass"]) and
    ([.[] | select(.Test == null and .Action != "output") | .Action] == ["start","pass"]) and
    all(.[]; .Action != "skip" and .Action != "fail")
  ' "$stream" 2> "$scratch/handover-jq.err" || refuse "handover proof failed for $suite"
  [[ $status == 0 ]] || refuse "go test failed for $suite"
}

pack() {
  local input=$1 hosts=$2 postgres=$3 out=$4 records=$5
  local tool=$scratch/component-release tree=$scratch/unpacked member
  [[ $(uname -s) == Linux && $(uname -m) == x86_64 ]] || refuse 'handover proof requires Linux amd64'
  receive "$input" "$ORDINARY_SUMS"
  receive "$hosts" "$HOST_SUMS"
  receive "$postgres" "$POSTGRESQL_SUMS"
  payload_names "$postgres"
  mkdir "$out" "$records" "$tree"
  (cd "$root" && go build -buildvcs=false -o "$tool" ./tools/component-release) || refuse 'cannot build packer'
  pack_program set-app "$input/witself" "$app" witself --channel-archive "$input/$channel"
  pack_program service-host "$hosts/witself-service-host" "$service" service_host/witself-service-host
  pack_program server "$input/witself-server" "$server" server/witself-server
  pack_program worker "$input/witself-worker" "$worker" worker/witself-worker
  cp "$postgres/$pg" "$out/"
  archive_sbom "$out" "$pg" ''
  unzip -q "$out/$pg" -d "$tree" || refuse 'cannot unpack PostgreSQL'
  syft "dir:$tree" --source-name component-set --source-version "$version" \
    --output "spdx-json=$out/$sbom" --enrich all || refuse_sbom "$out/$sbom" 'set SBOM failed'
  check_sbom "$out/$sbom" component-set ''
  unzip -Z1 "$out/$pg" | grep '^postgresql/share/licenses/.*[^/]$' > "$scratch/licenses" || refuse 'missing PostgreSQL licenses'
  cp "$hosts/LICENSE" "$out/$license"
  while IFS= read -r member; do
    printf '\n==== %s ====\n' "$member" >> "$out/$license"
    cat "$tree/$member" >> "$out/$license"
  done < "$scratch/licenses"
  (cd "$out" && shasum -a 256 "${payload[@]}" > "$checks")
  check_set "$out"

  # Exercise the real consumer. Only the separately issued document has authority.
  if ! "$tool" set --app "$out/$app" --service-host "$out/$service" --server "$out/$server" \
    --worker "$out/$worker" --postgresql "$out/$pg" --checksums "$out/$checks" \
    --sbom "$out/$sbom" --license "$out/$license" --tag "$tag" --commit "$COMMIT" \
    --delegation "$root/internal/localcell/trust/testdata/vectors/setup-delegation.json" \
    --issued-at 2026-01-01T00:00:00Z --expires-at 2026-01-02T00:00:00Z \
    --out "$scratch/component-set.json" 2> "$scratch/trial"; then
    cat "$scratch/trial" >&2
    if grep -Fxq 'component-release: set refused: program' "$scratch/trial"; then refuse 'assembler refused program'; fi
    refuse 'assembler refused set'
  fi
  cmp -s "$hosts/witself-service-host" "$tree/service_host/witself-service-host" ||
    refuse 'packed service host differs from host artifact'
  prove_handover "$tree" "$out"
  check_set "$out"
  handover "$out"
}

sign() {
  local input=$1 out=$2 name
  receive "$input" "$PACK_SUMS"
  check_set "$input" SHA256SUMS
  mkdir "$out"
  for name in "${payload[@]}" "$checks"; do cp "$input/$name" "$out/"; done
  cosign sign-blob "--bundle=$out/$bundle" "$out/$checks" --yes || refuse 'signing failed'
  [[ -s $out/$bundle && ! -L $out/$bundle ]] || refuse 'missing signature bundle'
  verify_blob "$out/$checks" component-set "$GITHUB_REF" "$GITHUB_SHA" workflow_dispatch
  check_set "$out" "$bundle"
  handover "$out"
}

# Name the first of our files that the release does not hold as we do.
missing_file() {
  jq -r --rawfile local "$scratch/local" '
    [$local | split("\n")[] | select(length > 0) | split("\t")
      | {name: .[0], state: "uploaded", size: (.[1] | tonumber), digest: .[2]}]
      - map({name, state, size, digest})
    | .[0].name // empty
  ' "$scratch/existing"
}

check_existing() {
  local name reason_prefix='unexpected or mismatched set asset'
  # The owner adds the set document. Its state is not ours to judge, and once
  # any of it is there, this run only compares.
  jq 'map(select(.name != "component-set.json" and .name != "component-set.json.sig.json"))' \
    "$scratch/existing" > "$scratch/ours" || refuse "$reason_prefix"
  if ! cmp -s "$scratch/existing" "$scratch/ours"; then
    name=$(missing_file) || refuse "$reason_prefix"
    if [[ -n $name ]]; then
      resume=
      refuse "a set document is on this release: this run changes nothing ($name missing or different)"
    fi
  fi
  # Keep the first conflict in API order, including a repeated name.
  jq --rawfile local "$scratch/local" '
    ($local | split("\n") | map(select(length > 0) | split("\t")
      | {key: .[0], value: {size: (.[1] | tonumber), digest: .[2]}}) | from_entries) as $expected
    | reduce .[] as $asset ({seen: {}};
        if .conflict then .
        elif .seen[$asset.name] or $asset.state != "uploaded" or
          $expected[$asset.name] != ($asset | {size, digest})
        then .conflict = $asset
        else .seen[$asset.name] = true end)
    | .conflict // empty
  ' "$scratch/ours" > "$scratch/conflict" || refuse "$reason_prefix"
  if [[ -s $scratch/conflict ]]; then
    resume=
    # Check before shell expansion, which would strip trailing newlines.
    name=$(jq -er '.name | if test("\\A[A-Za-z0-9._-]{1,120}\\z") and (test("[a-fA-F0-9]{64}") | not)
      then . else "with an unprintable name" end' "$scratch/conflict")
    if ! jq -e '.state == "uploaded"' "$scratch/conflict"; then
      refuse "$reason_prefix $name (unfinished upload): if no set document is signed, delete only this file, then \"Re-run failed jobs\""
    fi
    refuse "$reason_prefix $name (different or unknown): if another set run published these files, nothing is needed here; otherwise use a new release"
  fi
  jq -r '.[].name' "$scratch/ours" > "$scratch/present"
}

check_ordinary() {
  local dir=$1
  download "$channel"
  extract_program "$downloaded/$channel" witself "$scratch/ordinary"
  extract_program "$dir/$app" witself "$scratch/app"
  # The final download retries with these same directory names.
  rm -rf "$scratch"/download-*
  cmp -s "$scratch/ordinary" "$scratch/app" || {
    [[ $? == 1 ]] || refuse 'unexpected command failure'
    resume=
    if [[ -s $scratch/present ]]; then refuse 'ordinary release was rebuilt, use a new release'; fi
    refuse 'ordinary release was rebuilt, start a new set run'
  }
}

publish() {
  local dir=$1 name sum size id
  [[ ${GITHUB_REF_TYPE:-} == tag && $GITHUB_REF == "refs/tags/$tag" && $GITHUB_REF_NAME == "$tag" ]] || refuse 'tag ref required'
  [[ $GITHUB_SHA == "$COMMIT" ]] || refuse 'wrong publishing commit'
  INPUT_TAG=$tag
  dispatch
  receive "$dir" "$SIGN_SUMS"
  check_set "$dir" SHA256SUMS "$bundle"
  local -a files=("${payload[@]}" "$checks" "$bundle")
  # Validate the entire remote subset before uploading even the first gap.
  for name in "${files[@]}"; do
    sum=$(digest "$dir/$name")
    size=$(wc -c < "$dir/$name")
    printf '%s\t%d\tsha256:%s\n' "$name" "$size" "$sum"
  done > "$scratch/local"
  resume='; finish with "Re-run failed jobs", never with "Re-run all jobs"'
  check_release
  id=$release_id
  check_existing
  check_ordinary "$dir"
  for name in "${files[@]}"; do
    if grep -Fxq "$name" "$scratch/present"; then continue; fi
    gh release upload "$tag" "$dir/$name" --repo "$repo" || refuse "upload failed for $name"
  done
  # The uploads and the download below go by tag. Look at the checked release too.
  release_assets
  name=$(missing_file) || refuse 'invalid release assets'
  [[ $release_id == "$id" && -z $name ]] || refuse 'uploaded files are not on the checked release'
  # A set file that appeared meanwhile would stop the owner's tool later.
  check_existing
  download "${files[@]}"
  for name in "${files[@]}"; do
    cmp -s "$dir/$name" "$downloaded/$name" || refuse "published bytes differ for $name"
  done
}

shift || refuse 'missing verb'
case $verb in
  rebuild-guard)
    repo=$GITHUB_REPOSITORY
    tag=$GITHUB_REF_NAME
    [[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || refuse 'expected stable release tag'
    release_assets
    ;;
  guard)
    dispatch
    set_names
    check_release
    printf 'tag=%s\ncommit=%s\n' "$tag" "$resolved" >> "$GITHUB_OUTPUT"
    ;;
  postgresql) postgresql "$@" ;;
  ordinary|host|pack|sign|publish)
    tag=$TAG
    set_names
    "$verb" "$@"
    ;;
  *) refuse 'unknown verb' ;;
esac
