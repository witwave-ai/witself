#!/usr/bin/env bash
# Exercise each boundary offline. No runner, toolchain, container or account needed.
set -euo pipefail
export LC_ALL=C
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)
work=$(mktemp -d "${TMPDIR:-/tmp}/component-release.XXXXXXXX")
work=$(cd "$work" && pwd -P)
trap 'rm -rf "$work"' EXIT
export work
mkdir "$work/bin" "$work/home" "$work/remote" "$work/source" "$work/runner temp"
export PATH="$work/bin:$PATH" HOME="$work/home" GIT_CONFIG_NOSYSTEM=1
export RUNNER_TEMP="$work/runner temp" GITHUB_OUTPUT="$work/output"
export GITHUB_REPOSITORY=witwave-ai/witself GITHUB_EVENT_NAME=workflow_dispatch
export TAG=v9.9.9 INPUT_TAG='' GITHUB_REF_TYPE=tag GITHUB_REF_NAME=v9.9.9 GITHUB_REF=refs/tags/v9.9.9
export scenario=ok
source_dir=$work/source
script=$source_dir/scripts/component-set-release.sh
mkdir "$source_dir/scripts"
cp "$root/scripts/component-set-release.sh" "$script"

fail() {
  printf 'component set test (%s): %s\n' "$scenario" "$1" >&2
  exit 1
}

# Check the client protocol, including retries into fresh directories and exact
# page requests. Only the stand-in can write the simulated release.
cat > "$work/bin/gh" <<'RUBY'
#!/usr/bin/ruby
require 'json'
require 'open3'
require 'fileutils'
Dir.chdir(ENV.fetch('work'))
scenario = ENV.fetch('scenario')
repo = 'witwave-ai/witself'
tag = ENV.fetch('TAG')
commit = ENV.fetch('COMMIT')
def record(file, text)
  File.open(file, 'a') { |f| f.puts text }
end
def require_call(condition)
  return if condition
  record('invalid', 'unexpected gh arguments')
  exit 1
end
require_call(!ARGV.include?('--clobber'))
case ARGV.shift
when 'api'
  path = ARGV.pop
  require_call(path.start_with?("repos/#{repo}/"))
  path = path.delete_prefix("repos/#{repo}/")
  record('calls', path)
  paged = %w[--paginate --slurp]
  case path
  when "commits/#{tag}"
    require_call(ARGV.empty?)
    answer = {sha: scenario == 'bad-sha' ? 'short' : commit}
    answer[:sha] = 'd' * 40 if scenario == 'retagged'
  when "releases/tags/#{tag}"
    require_call(ARGV.empty?)
    if %w[404 403 500].include?(scenario) || (scenario == 'transient' && File.readlines('calls').length == 1)
      warn "gh: failed (HTTP #{scenario == 'transient' ? '500' : scenario})"
      exit 1
    end
    answer = {id: 7, tag_name: scenario == 'wrong-tag' ? 'other' : tag, draft: scenario == 'draft',
              prerelease: scenario == 'prerelease', immutable: scenario == 'immutable'}
  when 'releases/7/assets?per_page=100'
    require_call(ARGV == paged)
    if %w[asset-404 asset-500].include?(scenario)
      puts '[[]]'
      warn "gh: page failed (HTTP #{scenario.delete_prefix('asset-')})"
      exit 1
    end
    names = Dir.children('remote').sort
    assets = names.map do |name|
      file = "remote/#{name}"
      sum, status = Open3.capture2('shasum', '-a', '256', file)
      require_call(status.success?)
      {name: name, size: File.size(file), state: 'uploaded', digest: "sha256:#{sum.split.first}"}
    end
    case scenario
    when 'starter' then assets.last[:state] = 'starter'
    when 'size' then assets.last[:size] += 1
    when 'digest' then assets.last[:digest] = 'sha256:' + '0' * 64
    when 'extra' then assets << {name: 'component-set-unknown'}
    when 'component-set', 'witself-set-', 'postgresql-' then assets << {name: scenario + 'partial'}
    end
    answer = [[{name: 'checksums.txt'}], assets]
  when "actions/workflows/release.yml/runs?branch=#{tag}&event=push&per_page=100"
    require_call(ARGV == paged)
    current = {id: 11, run_number: 9, head_sha: commit, head_branch: tag, event: 'push',
               path: '.github/workflows/release.yml', repository: {full_name: repo},
               status: 'completed', conclusion: 'success'}
    older = current.merge(id: 99, run_number: 8, conclusion: 'failure')
    case scenario
    when 'running' then current[:status] = 'in_progress'
    when 'failed' then current[:conclusion] = 'failure'
    when 'newer-red'
      current[:conclusion] = 'failure'
      older[:conclusion] = 'success'
    when 'run-commit' then current[:head_sha] = 'b' * 40
    when 'run-event' then current[:event] = 'workflow_dispatch'
    when 'run-tag' then current[:head_branch] = 'another'
    end
    answer = [{total_count: 2, workflow_runs: [older]}, {total_count: 2, workflow_runs: [current]}]
    answer.reverse! if scenario == 'newer-red'
    answer.pop if scenario == 'short-page'
  else
    require_call(false)
  end
  puts JSON.generate(answer)
when 'release'
  operation = ARGV.shift
  require_call(ARGV.shift == tag)
  case operation
  when 'download'
    require_call(ARGV.shift(3) == ['--repo', repo, '--dir'])
    dir = ARGV.shift
    require_call(Dir.empty?(dir))
    record('downloads', dir)
    if scenario == 'retry-download' && File.readlines('downloads').length < 3
      File.write("#{dir}/partial", 'partial')
      exit 1
    end
    if scenario == 'partial-download'
      File.write("#{dir}/checksums.txt", 'partial')
      exit 0
    end
    from = ARGV.include?('checksums.txt') ? 'release' : 'remote'
    ARGV.each_slice(2) do |flag, name|
      require_call(flag == '--pattern' && File.file?("#{from}/#{name}"))
      FileUtils.cp("#{from}/#{name}", dir)
      File.write("#{dir}/#{name}", 'changed') if scenario == 'different-download'
    end
  when 'upload'
    file = ARGV.shift
    require_call(ARGV == ['--repo', repo] && File.file?(file))
    name = File.basename(file)
    require_call(!File.exist?("remote/#{name}"))
    record('uploads', name)
    exit 1 if scenario == 'third' && File.readlines('uploads').length == 3
    FileUtils.cp(file, 'remote')
  else
    require_call(false)
  end
else
  require_call(false)
end
RUBY
cat > "$work/bin/sleep" <<'SH'
#!/bin/bash
echo pause >> "$work/pauses"
SH
cat > "$work/bin/cosign" <<'SH'
#!/bin/bash
set -eu
printf '%s\n' "$@" >> "$work/cosign"
case $1 in
  sign-blob)
    [[ $scenario != signing ]] || exit 1
    printf 'bundle\n' > "${2#--bundle=}" ;;
  verify-blob)
    [[ -s $3 && $scenario != verify ]] || exit 1 ;;
  *) exit 1 ;;
esac
SH
cat > "$work/bin/syft" <<'SH'
#!/bin/bash
set -eu
name=$1
member=
case $name in
  dir:*)
    tree=${name#dir:}
    for file in witself service_host/witself-service-host server/witself-server worker/witself-worker postgresql/bin/postgres; do
      [[ -s $tree/$file ]] || exit 1
    done
    [[ $2 == --source-name && $3 == component-set && $4 == --source-version && $5 == 9.9.9 ]] || exit 1
    name=$3
    shift 4
    [[ $scenario != set-name ]] || name=wrong ;;
  *)
    [[ -s $name && $3 == "spdx-json=$name.sbom.json" ]] || exit 1
    case $name in
      *.tar.gz) member=witself ;;
      witself-set-service-host*) member=service_host/witself-service-host ;;
      witself-set-server*) member=server/witself-server ;;
      witself-set-worker*) member=worker/witself-worker ;;
    esac
    [[ $scenario != sbom-name ]] || name=wrong
    [[ $scenario != member ]] || member=wrong ;;
esac
[[ $# == 5 && $2 == --output && $4 == --enrich && $5 == all ]] || exit 1
format=SPDX-2.3
[[ $scenario != spdx ]] || format=wrong
printf '{"spdxVersion":"%s","name":"%s","files":[{"fileName":"%s"}]}\n' "$format" "$name" "$member" > "${3#spdx-json=}"
SH
cat > "$work/bin/go" <<'SH'
#!/bin/bash
set -eu
symbol=github.com/witwave-ai/witself/internal/version
if [[ $2 == -buildvcs=false ]]; then
  [[ $# == 5 && $1 == build && $3 == -o && $4 == "$RUNNER_TEMP/"* && $5 == ./tools/component-release ]] || exit 1
  cp "$work/bin/packer" "$4"
  exit
fi
[[ $PWD == "$work/source" && $CGO_ENABLED == 0 && $GOOS == linux && $GOARCH == amd64 ]] || exit 1
[[ $# == 6 && $1 == build && $2 == -ldflags && $3 == "-s -w -X $symbol.Version=9.9.9 -X $symbol.Commit=${COMMIT:0:7} -X $symbol.Date=2026-01-01T03:04:05Z" ]] || exit 1
[[ $4 == -o && $5 == "$work/host/witself-service-host" && $6 == ./cmd/witself-service-host ]] || exit 1
if [[ $scenario == after ]]; then touch ignored; fi
sed '/GITHUB_REF/d;s/witself /witself-service-host /' "$work/programs/witself" > "$5"
if [[ $scenario == host-version ]]; then echo 'echo extra' >> "$5"; fi
chmod +x "$5"
SH
cat > "$work/bin/readelf" <<'SH'
#!/bin/bash
set -eu
[[ $# == 2 && $1 == -lW && -s $2 ]] || exit 1
if [[ $scenario != empty ]]; then echo '  LOAD 0'; fi
case $scenario in
  INTERP|DYNAMIC) echo "  $scenario 0" ;;
esac
SH
cat > "$work/bin/packer" <<'SH'
#!/bin/bash
set -eu
role=$1
[[ $role != "$scenario" ]] || exit 1
if [[ $role == set ]]; then
  shift
  [[ $# == 28 ]] || exit 1
  while [[ $# -gt 0 ]]; do
    case $1 in
      --commit) [[ $2 == "$COMMIT" ]] || exit 1 ;;
      --tag) [[ $2 == "$TAG" ]] || exit 1 ;;
      --issued-at) [[ $2 == 2026-01-01T00:00:00Z ]] || exit 1 ;;
      --expires-at) [[ $2 == 2026-01-02T00:00:00Z ]] || exit 1 ;;
      --delegation) [[ $2 == "$work/source/internal/localcell/trust/testdata/vectors/setup-delegation.json" ]] || exit 1 ;;
      --out) [[ $2 == "$RUNNER_TEMP/"*/component-set.json ]] || exit 1; echo trial > "$2" ;;
      --app|--service-host|--server|--worker|--postgresql|--license|--sbom|--checksums)
        [[ $2 == "$work/pack/"* && -s $2 ]] || exit 1 ;;
      *) exit 1 ;;
    esac
    shift 2
  done
  exit 0
fi
[[ $2 == --program && -s $3 && $4 == --out ]] || exit 1
if [[ $role == set-app ]]; then
  [[ $6 == --channel-archive && -s $7 ]] || exit 1
  tar -czf "$5" -C "$(dirname "$3")" witself
else
  dest=$RUNNER_TEMP/packer-$$
  mkdir -p "$dest/${role/-/_}"
  cp "$3" "$dest/${role/-/_}/"
  (cd "$dest" && zip -q "$5" "${role/-/_}/${3##*/}")
fi
revision=$COMMIT
modified=false
if [[ $scenario == modified ]]; then modified=true; fi
if [[ $scenario == revision ]]; then revision=other; fi
printf '{"vcs_revision":"%s","vcs_modified":"%s"}\n' "$revision" "$modified" > "$5.info.json"
SH
cat > "$source_dir/scripts/build-postgres16-linux.sh" <<'SH'
#!/bin/bash
set -eu
[[ $1 == --out && ! -e $2 && $2 == "$RUNNER_TEMP/"* && $scenario != build ]] || exit 1
mkdir "$2"
name=postgresql-16.16-linux-amd64.zip
cp "$work/database.zip" "$2/$name"
size=$(wc -c < "$2/$name")
sum=$(shasum -a 256 < "$2/$name")
if [[ $scenario == pg-size ]]; then size=1; fi
if [[ $scenario == pg-digest ]]; then sum=wrong; fi
printf '%s %d %s\n' "$name" "$size" "${sum%% *}"
if [[ $scenario == two-lines ]]; then echo extra; fi
SH
chmod +x "$work/bin/"*
cd "$source_dir"
git init -q
printf 'ignored\n' > .gitignore
printf 'license\n' > LICENSE
git add scripts LICENSE .gitignore
git -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm initial
COMMIT=$(git rev-parse HEAD)
export COMMIT GITHUB_SHA=$COMMIT
other=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
cd "$work"

# Require the specific refusal, no outputs, and no side effects before publish.
invoke() {
  local expected=$1
  shift
  local file
  for file in calls pauses uploads downloads invalid cosign output err; do : > "$work/$file"; done
  if bash "$script" "$@" > "$work/stdout" 2> "$work/err"; then
    [[ -z $expected && ! -s $work/err ]] || fail "$1 should refuse $expected"
  else
    [[ -n $expected ]] || fail "$1 should pass"
    [[ $(wc -l < "$work/err") -eq 1 && ! -s $GITHUB_OUTPUT ]] || fail "$1 must refuse once without outputs"
    grep -Fq "$1: $expected" "$work/err" || fail "$1 refused for another reason, wanted $expected"
  fi
  [[ ! -s $work/invalid && ! -s $work/stdout ]] || fail "unexpected command or output from $1"
  if [[ $1 != publish || ( -n $expected && $scenario != third && $scenario != different-download ) ]]; then
    [[ ! -s $work/uploads ]] || fail 'uploaded before preflight'
  fi
}

pass() { invoke '' "$@"; }
sums() {
  local result
  result=$(shasum -a 256 < "$1/SHA256SUMS") || exit 1
  grep -Fxq "sums=${result%% *}" "$GITHUB_OUTPUT" || exit 1
  printf '%s\n' "${result%% *}"
}

pass guard
printf 'tag=%s\ncommit=%s\n' "$TAG" "$COMMIT" | cmp -s - output || fail 'guard outputs'
INPUT_TAG=$TAG pass guard
GITHUB_REPOSITORY=other invoke 'wrong repository' guard
GITHUB_EVENT_NAME=push invoke 'wrong event' guard
GITHUB_REF_TYPE=other invoke 'expected tag or branch' guard
GITHUB_REF=refs/tags/wrong invoke 'inconsistent tag' guard
INPUT_TAG=v1.2.3 invoke 'input differs' guard
GITHUB_SHA=$other invoke 'tag commit differs' guard
for bad in untagged v01.2.3 v1.02.3 v1.2.03 v1.1000000.3 v1.2.1000000 v1.2.3-rc1; do
  GITHUB_REF_NAME=$bad GITHUB_REF=refs/tags/$bad invoke 'invalid component tag' guard
done
(
  export GITHUB_REF_TYPE=branch GITHUB_REF_NAME=topic GITHUB_REF=refs/heads/topic GITHUB_SHA=$other
  invoke 'invalid component tag' guard
  INPUT_TAG=$TAG pass guard
  grep -Fxq "commit=$COMMIT" output || fail 'branch must use tag commit'
  GITHUB_REF=refs/heads/other invoke 'inconsistent branch' guard
)
scenario=bad-sha invoke 'invalid tag commit' guard
scenario=wrong-tag invoke 'invalid release' guard
for bad in draft prerelease immutable; do scenario=$bad invoke 'draft, prerelease or immutable' guard; done
for bad in running failed run-commit newer-red run-tag run-event short-page; do
  scenario=$bad invoke 'newest release run' guard
done
for bad in component-set witself-set- postgresql-; do
  scenario=$bad invoke 'release already carries' guard
done
scenario=404 invoke 'not found' guard
[[ $(wc -l < calls) -eq 2 && ! -s pauses ]] || fail 'guard retried 404'

# Run from inside a committed repository, with all refusal logs outside it.
(
  cd "$source_dir"
  scenario=404 pass rebuild-guard
  [[ $(wc -l < "$work/calls") -eq 1 && ! -s $work/pauses ]] || fail 'rebuild retried 404'
  scenario=asset-404 invoke 'not found' rebuild-guard
  [[ $(wc -l < "$work/calls") -eq 2 && ! -s $work/pauses ]] || fail 'asset 404 retry'
  scenario=asset-500 invoke 'API read failed' rebuild-guard
  [[ $(wc -l < "$work/calls") -eq 4 && $(wc -l < "$work/pauses") -eq 2 ]] || fail 'partial page retry'
  pass rebuild-guard
  TAG=v01.002.1000000 GITHUB_REF_NAME=v01.002.1000000 pass rebuild-guard
  GITHUB_REF_NAME=v1.0.0-rc1 invoke 'expected stable release tag' rebuild-guard
  scenario=transient pass rebuild-guard
  [[ $(wc -l < "$work/calls") -eq 3 && $(wc -l < "$work/pauses") -eq 1 ]] || fail 'transient retry count'
  git status --porcelain --ignored > "$work/status"
  [[ ! -s $work/status ]] || fail 'success dirtied checkout'
  for bad in 403 500; do
    scenario=$bad invoke 'API read failed' rebuild-guard
    [[ $(wc -l < "$work/calls") -eq 3 && $(wc -l < "$work/pauses") -eq 2 ]] || fail 'API retry count'
  done
  for bad in component-set witself-set- postgresql-; do
    scenario=$bad invoke 'release already carries' rebuild-guard
  done
  git status --porcelain --ignored > "$work/status"
  [[ ! -s $work/status ]] || fail 'refusal dirtied checkout'
)

mkdir programs release
cat > programs/witself <<SH
#!/bin/bash
[[ \$1 == --version && -d \$HOME && -z \${GITHUB_REF:-} ]] || exit 1
echo warning >&2
echo 'witself 9.9.9 (commit ${COMMIT:0:7}, built 2026-01-01T03:04:05Z)'
SH
cp programs/witself programs/witself-server
cp programs/witself programs/witself-worker
chmod 755 programs/*
echo bundle > release/checksums.txt.sigstore.json
channel=witself_9.9.9_linux_amd64.tar.gz
for program in witself witself-server witself-worker; do
  tar -czf "release/${program}_9.9.9_linux_amd64.tar.gz" -C programs "$program"
done
fixture_checksums() { (cd release && shasum -a 256 witself*.tar.gz > checksums.txt); }
fixture_checksums

verify_args() {
  local file=$1 workflow=$2 ref=$3 sha=$4 trigger=$5
  printf '%s\n' verify-blob --bundle "$file.sigstore.json" \
    --certificate-identity "https://github.com/witwave-ai/witself/.github/workflows/$workflow.yml@$ref" \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com \
    --certificate-github-workflow-repository witwave-ai/witself \
    --certificate-github-workflow-ref "$ref" --certificate-github-workflow-sha "$sha" \
    --certificate-github-workflow-trigger "$trigger" "$file"
}

ord=$work/ordinary
host=$work/host
postgres=$work/postgresql
pack=$work/pack
records=$work/records
signed=$work/sign
scenario=verify invoke 'signature verification' ordinary "$ord"
scenario=partial-download invoke 'release download failed' ordinary "$ord"
[[ $(sort -u downloads | wc -l) -eq 3 && $(wc -l < pauses) -eq 2 ]] || fail 'partial download retry'
for bad in missing duplicate digest extra link version commit date output; do
  cp "release/$channel" backup
  case $bad in
    missing) sed '/  witself_/d' release/checksums.txt > changed; mv changed release/checksums.txt ;;
    duplicate) grep '  witself_' release/checksums.txt > line; cat line >> release/checksums.txt ;;
    digest) echo changed >> "release/$channel" ;;
    extra) tar -czf "release/$channel" -C programs witself witself-server; fixture_checksums ;;
    link) mkdir linked; ln -s witself-server linked/witself
      tar -czf "release/$channel" -C linked witself; fixture_checksums ;;
    *)
      mkdir -p other
      case $bad in
        version) sed 's/9\.9\.9/9.9.8/' programs/witself > other/witself ;;
        commit) sed "s/${COMMIT:0:7}/eeeeeee/" programs/witself > other/witself ;;
        date) sed 's/01-01/13-01/' programs/witself > other/witself ;;
        output) cp programs/witself other/witself; echo echo >> other/witself ;;
      esac
      tar -czf "release/$channel" -C other witself
      fixture_checksums ;;
  esac
  case $bad in
    missing|duplicate|digest) expected='checksum mismatch' ;;
    extra) expected='unexpected members' ;;
    link) expected='nonregular member' ;;
    date) expected='invalid build date' ;;
    output) expected='extra version output' ;;
    *) expected='wrong version or commit' ;;
  esac
  scenario=$bad invoke "$expected" ordinary "$ord"
  rm -rf "$ord"
  mv backup "release/$channel"
  fixture_checksums
done
GITHUB_SHA=$other scenario=retry-download pass ordinary "$ord"
[[ $(sort -u downloads | wc -l) -eq 3 && $(wc -l < pauses) -eq 2 ]] || fail 'download retry directories'
verify_args "$(tail -1 downloads)/checksums.txt" release refs/tags/v9.9.9 "$COMMIT" push | cmp -s - cosign || fail 'ordinary cosign arguments'
ORDINARY_SUMS=$(sums "$ord")
export ORDINARY_SUMS
host_args=(host "$ord" "$source_dir" "$host")
ORDINARY_SUMS=other invoke 'unexpected manifest digest' "${host_args[@]}"
cp "$ord/witself" original
for bad in changed missing extra linked directory; do
  case $bad in
    changed) echo changed >> "$ord/witself" ;;
    missing) rm "$ord/witself" ;;
    extra) touch "$ord/.extra" ;;
    linked) rm "$ord/witself"; ln -s "$work/original" "$ord/witself" ;;
    directory) mkdir "$ord/dir" ;;
  esac
  case $bad in
    changed|missing) expected='artifact contents differ' ;;
    *) expected='invalid artifact entry' ;;
  esac
  scenario=$bad invoke "$expected" "${host_args[@]}"
  rm -rf "$ord/witself" "$ord/.extra" "$ord/dir"
  cp original "$ord/witself"
done
for bad in changed ignored after shallow head host-version; do
  case $bad in
    changed) echo dirty >> "$source_dir/LICENSE" ;;
    ignored) touch "$source_dir/ignored" ;;
    shallow) echo "$COMMIT" > "$source_dir/.git/shallow" ;;
    head) git -C "$source_dir" -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm second --allow-empty ;;
  esac
  case $bad in
    shallow) expected='shallow source' ;;
    head) expected='wrong source commit' ;;
    host-version) expected='host version differs' ;;
    *) expected='dirty source' ;;
  esac
  scenario=$bad invoke "$expected" "${host_args[@]}"
  rm -rf "$host" "$source_dir/ignored" "$source_dir/.git/shallow"
  echo license > "$source_dir/LICENSE"
  if [[ $bad == head ]]; then git -C "$source_dir" update-ref HEAD "$COMMIT"; fi
done
pass "${host_args[@]}"
HOST_SUMS=$(sums "$host")
export HOST_SUMS

mkdir -p postgresql/bin postgresql/share/licenses
echo database > postgresql/bin/postgres
zip -q database.zip postgresql/bin/postgres
mv postgresql db-tree
mv database.zip no-licenses.zip
pg_build() {
  invoke "$1" postgresql "$RUNNER_TEMP/build" "$postgres"
  rm -rf "$RUNNER_TEMP/build"
}
cp no-licenses.zip database.zip
scenario=build pg_build 'PostgreSQL build failed'
for bad in pg-size pg-digest two-lines; do scenario=$bad pg_build 'PostgreSQL receipt differs'; done
pg_build ''
POSTGRESQL_SUMS=$(sums "$postgres")
export POSTGRESQL_SUMS
pack_args=(pack "$ord" "$host" "$postgres" "$pack" "$records")
invoke 'missing PostgreSQL licenses' "${pack_args[@]}"
rm -rf "$postgres" "$pack" "$records"
mv db-tree postgresql
echo Z > postgresql/share/licenses/z
echo A > postgresql/share/licenses/a
zip -q database.zip postgresql/share/licenses/z postgresql/share/licenses/a
mv postgresql db-tree
pg_build ''
POSTGRESQL_SUMS=$(sums "$postgres")
for bad in set-app service-host server worker modified revision INTERP DYNAMIC empty sbom-name member spdx set-name set; do
  case $bad in
    modified|revision) expected='invalid build record' ;;
    INTERP|DYNAMIC|empty) expected='expected static ELF' ;;
    sbom-name|member|spdx|set-name) expected='invalid SBOM' ;;
    set) expected='assembler refused set' ;;
    *) expected="packer refused $bad" ;;
  esac
  scenario=$bad invoke "$expected" "${pack_args[@]}"
  rm -rf "$pack" "$records"
done
pass "${pack_args[@]}"
PACK_SUMS=$(sums "$pack")
export PACK_SUMS
checks=component-set-checksums.txt
bundle=$checks.sigstore.json
cat > expected <<'EOF'
component-set-licenses.txt
component-set.sbom.json
postgresql-16.16-linux-amd64.zip
postgresql-16.16-linux-amd64.zip.sbom.json
witself-set-app_9.9.9_linux_amd64.tar.gz
witself-set-app_9.9.9_linux_amd64.tar.gz.sbom.json
witself-set-server_9.9.9_linux_amd64.zip
witself-set-server_9.9.9_linux_amd64.zip.sbom.json
witself-set-service-host_9.9.9_linux_amd64.zip
witself-set-service-host_9.9.9_linux_amd64.zip.sbom.json
witself-set-worker_9.9.9_linux_amd64.zip
witself-set-worker_9.9.9_linux_amd64.zip.sbom.json
EOF
(cd "$pack" && xargs shasum -a 256 < "$work/expected") | cmp -s - "$pack/$checks" || fail 'exact checksum bytes'
{ cat expected; echo "$checks"; echo SHA256SUMS; } | sort > names
(cd "$pack" && printf '%s\n' *) | cmp -s - names || fail 'unexpected packed files'
sed -nE '/^witself.*(gz|zip)$/s/$/.info.json/p' expected > infos
(cd "$records" && printf '%s\n' *) | cmp -s - infos || fail 'missing build records'
printf 'license\n\n==== postgresql/share/licenses/z ====\nZ\n\n==== postgresql/share/licenses/a ====\nA\n' |
  cmp -s - "$pack/component-set-licenses.txt" || fail 'license bytes or order'

# Even a consistent artifact digest cannot authorize an extra public file or a
# checksum list with missing, reordered or altered entries.
for bad in extra missing swapped wrong; do
  cp -R "$pack" changed
  rm changed/SHA256SUMS
  case $bad in
    extra) echo other > changed/component-set.json; expected='unexpected component file list' ;;
    missing) rm changed/component-set.sbom.json; expected='unexpected component file list' ;;
    swapped) sort -r "$pack/$checks" > "changed/$checks"; expected='component checksums differ' ;;
    wrong) echo different >> changed/component-set.sbom.json; expected='component checksums differ' ;;
  esac
  (cd changed && shasum -a 256 component-* postgresql-* witself-* > SHA256SUMS)
  actual=$(shasum -a 256 < changed/SHA256SUMS)
  PACK_SUMS=${actual%% *} scenario=$bad invoke "$expected" sign "$work/changed" "$signed"
  [[ ! -s cosign ]] || fail 'signed unchecked files'
  rm -rf changed
done
scenario=signing invoke 'signing failed' sign "$pack" "$signed"
rm -rf "$signed"
scenario=verify invoke 'signature verification' sign "$pack" "$signed"
[[ ! -s output && ! -f $signed/SHA256SUMS ]] || fail 'failed verification exported sums'
rm -rf "$signed"
GITHUB_SHA=$other GITHUB_REF=refs/heads/topic pass sign "$pack" "$signed"
{
  printf '%s\n' sign-blob "--bundle=$signed/$bundle" "$signed/$checks" --yes
  verify_args "$signed/$checks" component-set refs/heads/topic "$other" workflow_dispatch
} | cmp -s - cosign || fail 'rehearsal cosign arguments'
rm -rf "$signed"
pass sign "$pack" "$signed"
SIGN_SUMS=$(sums "$signed")
export SIGN_SUMS
{
  printf '%s\n' sign-blob "--bundle=$signed/$bundle" "$signed/$checks" --yes
  verify_args "$signed/$checks" component-set refs/tags/v9.9.9 "$COMMIT" workflow_dispatch
} | cmp -s - cosign || fail 'tag cosign arguments'

GITHUB_REF=refs/heads/topic invoke 'tag ref required' publish "$signed"
GITHUB_SHA=$other invoke 'wrong publishing commit' publish "$signed"
scenario=retagged invoke 'tag commit differs' publish "$signed"
scenario=running invoke 'newest release run' publish "$signed"
scenario=immutable invoke 'draft, prerelease or immutable' publish "$signed"
{ cat expected; echo "$checks"; echo "$bundle"; } > order
scenario=third invoke 'upload failed for postgresql-16.16-linux-amd64.zip' publish "$signed"
grep -Fq 'finish with "Re-run failed jobs", never with "Re-run all jobs"' err || fail 'missing recovery instruction'
head -3 order | cmp -s - uploads || fail 'did not stop on third upload'
invoke 'release already carries' guard
# Leave a gap before a conflict, so a check interleaved with uploads fails.
mv remote/component-set-licenses.txt saved
for bad in digest size starter; do
  scenario=$bad invoke 'unexpected or mismatched set asset' publish "$signed"
done
mv saved remote/component-set-licenses.txt
pass publish "$signed"
tail -n +3 order | cmp -s - uploads || fail 'retry did not upload exactly the missing files'
while IFS= read -r file; do
  cmp -s "$signed/$file" "remote/$file" || fail "retry changed $file"
done < order
scenario=extra invoke 'unexpected or mismatched set asset' publish "$signed"
pass publish "$signed"
[[ ! -s uploads && -s downloads ]] || fail 'complete release must only verify'
rm remote/*
scenario=different-download invoke 'published bytes differ' publish "$signed"
cmp -s order uploads || fail 'fresh publication order'
grep -Fq 'Re-run failed jobs' err || fail 'download mismatch recovery instruction'
echo 'component set release checks passed'
