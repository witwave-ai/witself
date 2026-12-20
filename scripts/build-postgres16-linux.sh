#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C
umask 0077

refuse() {
  printf 'PostgreSQL build: %s\n' "$1" >&2
  exit 1
}

[[ $# == 2 && $1 == --out ]] || refuse 'expected --out /absolute/directory'
out=$2
[[ $out == /* && $out != *[!a-zA-Z0-9._/-]* && $out != */ && $out != *//* &&
   /$out/ != */../* && /$out/ != */./* ]] || refuse 'invalid output path'
parent=$(dirname "$out")
[[ -d $parent && ! -e $out && ! -L $out ]] || refuse 'need an existing parent and absent output directory'
[[ $(cd "$parent" && pwd -P) == "$parent" ]] || refuse 'linked output parent'
[[ $(uname -s) == Linux && $(uname -m) == x86_64 ]] || refuse 'requires Linux amd64'
uid=$(id -u)
gid=$(id -g)
[[ $uid != 0 && $gid != 0 ]] || refuse 'requires an unprivileged caller'
scripts=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
cd "$scripts/.."
mkdir -m 700 "$out" || refuse 'cannot create output directory'
mkdir -m 700 "$out/logs" || refuse 'cannot create log directory'
exec 3>&1 4>&2
tools=$out/tools
downloads=$out/downloads
container=
archive=
step=setup
log=$out/logs/setup.log
exec > "$log" 2>&1

finish() {
  local status=$?
  trap '' INT TERM HUP
  trap - EXIT
  local pid
  for pid in $(jobs -p); do
    kill "$pid" 2>/dev/null || :
  done
  if [[ -n $container ]]; then docker rm -f "$container" || :; fi
  wait || :
  # An interrupted docker run can still create the container while we wait.
  if [[ -n $container ]]; then docker rm -f "$container" || :; fi
  if [[ $status != 0 ]]; then
    rm -rf "$out/data"
    rm -f "$out/.archive.tmp"
    if [[ -n $archive ]]; then rm -f "$out/$archive"; fi
    printf 'PostgreSQL build failed at %s (log %s)\n' "$step" "$log" >&4
  fi
  exit "$status"
}
trap finish EXIT
# Ignore further signals first. A second one could otherwise end the shell
# before finish removes the container.
trap 'trap "" INT TERM HUP; exit 130' INT
trap 'trap "" INT TERM HUP; exit 143' TERM
trap 'trap "" INT TERM HUP; exit 129' HUP

begin() {
  step=$1
  log=$out/logs/$step.log
  exec > "$log" 2>&1
}

# A foreground docker exec would defer the shell's signal trap until exit.
run() {
  "$@" &
  wait "$!"
}

begin tools
mkdir "$tools" "$downloads"
cp "$scripts"/{build-postgres16-linux.json,ci-postgres16-windows.json,build-postgres16-linux-steps.sh} "$tools/"
export CGO_ENABLED=0 GOOS=linux GOARCH=amd64
run go build -o "$tools/component-release" ./tools/component-release
run go build -o "$tools/postgresql-stage" ./tools/postgresql-stage
run go test -c -o "$tools/pgstage.test" ./tools/internal/pgstage

begin pins
"$tools/postgresql-stage" plan "$tools/build-postgres16-linux.json" > "$tools/plan"
{
  IFS=$'\t' read -r _ _ archive image
  while IFS=$'\t' read -r name url size digest; do
    begin "download-$name"
    file=$downloads/$name
    run curl --fail --silent --show-error --proto '=https' --tlsv1.2 \
      --connect-timeout 20 --max-time 180 --retry 2 --output "$file" "$url" </dev/null
    [[ $(wc -c < "$file") -eq $size ]] || refuse 'size differs'
    actual=$(shasum -a 256 < "$file")
    [[ ${actual%% *} == "$digest" ]] || refuse 'digest differs'
  done
} < "$tools/plan"

begin image
run docker pull "$image"
run docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$image" > "$out/logs/digests"
grep -Fx "$image" "$out/logs/digests"
begin container
container=postgres16-$$-$RANDOM-$RANDOM
run docker run --detach --rm --name "$container" --network none --user "$uid:$gid" \
  --volume "$out:$out" --volume "$tools:$tools:ro" --volume "$downloads:$downloads:ro" \
  "$image" /bin/sleep 7200

inside() {
  run docker exec --user "$uid:$gid" "$container" /bin/bash --noprofile --norc \
    "$tools/build-postgres16-linux-steps.sh" "$1" "$out" "${@:2}"
}
begin check-before
inside check before
begin packages
# Only this invocation has container root privileges.
run docker exec --user 0:0 "$container" /bin/bash --noprofile --norc -c '
  exec -c /bin/bash --noprofile --norc -eu -c "$1" install "$2" "$3" "$4"
' root '
  umask 0022
  export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C TZ=UTC
  dpkg -i "$1"/*.deb
  printf "pgbuild:x:%s:\n" "$3" >> /etc/group
  printf "pgbuild:x:%s:%s::/nonexistent:/bin/false\n" "$2" "$3" >> /etc/passwd
' "$downloads" "$uid" "$gid"
begin check-after
inside check after
for action in unpack configure make probe install prepare pack; do
  begin "$action"
  inside "$action" floor
done
for test in TestPostgres16NativeInventory TestPostgres16Relocation TestPostgres16RuntimeFloor; do
  begin "$test"
  inside test "$test" floor
done
begin smoke
inside smoke
begin remove
run docker rm -f "$container"
container=
begin publish
cp "$out/artifacts/$archive" "$out/.archive.tmp"
receipt=$("$tools/postgresql-stage" verify "$out" "$out/.archive.tmp")
mv "$out/.archive.tmp" "$out/$archive"
printf '%s\n' "$receipt" >&3
